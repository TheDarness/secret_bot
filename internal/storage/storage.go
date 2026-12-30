// Package storage — потокобезпечне in-memory сховище зашифрованих секретів.
package storage

import (
	"context"
	"sync"
	"time"

	"secretbot/internal/crypto"
	"secretbot/internal/domain"
)

type Repository struct {
	mu       sync.RWMutex
	m        map[string]domain.Record
	bySender map[int64]int
	perUser  int
	total    int
	now      func() time.Time
}

func New() *Repository { return NewWithClock(time.Now) }

func NewWithClock(now func() time.Time) *Repository {
	return NewWithLimits(now, domain.MaxActiveSecretsPerUser, domain.MaxTotalSecrets)
}

// NewWithLimits задає квоти: активних секретів на відправника та загалом (0 = без обмеження).
func NewWithLimits(now func() time.Time, perUser, total int) *Repository {
	return &Repository{m: make(map[string]domain.Record), bySender: make(map[int64]int), perUser: perUser, total: total, now: now}
}

func (r *Repository) drop(hash string, rec domain.Record) {
	delete(r.m, hash)
	if r.bySender[rec.SenderID] <= 1 {
		delete(r.bySender, rec.SenderID)
	} else {
		r.bySender[rec.SenderID]--
	}
}

// ActiveCount — кількість активних секретів відправника.
func (r *Repository) ActiveCount(senderID int64) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.bySender[senderID]
}

// Put додає запис; повертає ErrCodeCollision, якщо такий хеш уже існує
// (унеможливлює видачу однакових кодів для різних секретів).
func (r *Repository) Put(hash string, rec domain.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.m[hash]; exists {
		return domain.ErrCodeCollision
	}
	if r.perUser > 0 && r.bySender[rec.SenderID] >= r.perUser {
		return domain.ErrQuotaExceeded
	}
	if r.total > 0 && len(r.m) >= r.total {
		return domain.ErrStorageFull
	}
	r.m[hash] = rec
	r.bySender[rec.SenderID]++
	return nil
}

// GetAndDelete — атомарне вилучення: повертає запис і одразу стирає ключ.
// Перевірка TTL виконується викликачем (SecretService).
func (r *Repository) GetAndDelete(hash string) (domain.Record, error) {
	r.mu.Lock() // повне ексклюзивне блокування, не RLock
	defer r.mu.Unlock()
	rec, ok := r.m[hash]
	if !ok {
		return domain.Record{}, domain.ErrSecretNotFound
	}
	r.drop(hash, rec)
	return rec, nil
}

// Revoke видаляє запис, лише якщо його автор — senderID.
func (r *Repository) Revoke(hash string, senderID int64) (domain.Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.m[hash]
	if !ok {
		return domain.Record{}, domain.ErrSecretNotFound
	}
	if rec.SenderID != senderID {
		return domain.Record{}, domain.ErrUnauthorizedRevoke
	}
	r.drop(hash, rec)
	crypto.Wipe(rec.Blob)
	rec.Blob = nil
	return rec, nil
}

// SetCodeMessage запам'ятовує ID повідомлення з кодом; false, якщо запису вже немає.
func (r *Repository) SetCodeMessage(hash string, msgID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.m[hash]
	if !ok {
		return false
	}
	rec.CodeMessageID = msgID
	r.m[hash] = rec
	return true
}

// CleanExpired фізично видаляє прострочені записи, повертає їх кількість.
func (r *Repository) CleanExpired() int {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for h, rec := range r.m {
		if !rec.ExpiresAt.After(now) {
			crypto.Wipe(rec.Blob)
			r.drop(h, rec)
			n++
		}
	}
	return n
}

func (r *Repository) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.m)
}

// RunCleaner — фоновий воркер (time.Ticker); завершується разом із ctx.
func (r *Repository) RunCleaner(ctx context.Context, interval time.Duration, onTick func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.CleanExpired()
			if onTick != nil {
				onTick()
			}
		}
	}
}
