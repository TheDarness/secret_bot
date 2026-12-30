package service

import (
	"errors"
	"sync"
	"testing"
	"time"

	"secretbot/internal/domain"
	"secretbot/internal/ratelimit"
	"secretbot/internal/storage"
)

// ЛР №11, DAST-05 / CL-15: один користувач не може накопичувати секрети без обмежень.
func TestQuotaPerUserStopsNewDialogAfterLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < domain.MaxActiveSecretsPerUser; i++ {
		e.create(t, 1, time.Hour, "s")
	}
	if err := e.svc.StartNew(1); !errors.Is(err, domain.ErrQuotaExceeded) {
		t.Fatalf("21st dialog must be refused with quota error, got %v", err)
	}
	if e.svc.State(1) != StateIdle {
		t.Fatal("refused dialog must not create a session")
	}
	// Інший користувач не страждає.
	if err := e.svc.StartNew(2); err != nil {
		t.Fatalf("quota is per user: %v", err)
	}
}

// Квота звільняється після читання, відкликання та спливу TTL.
func TestQuotaIsReleasedByReadRevokeAndExpiry(t *testing.T) {
	e := newEnv(t)
	var codes []string
	for i := 0; i < domain.MaxActiveSecretsPerUser; i++ {
		codes = append(codes, e.create(t, 1, 5*time.Minute, "s").Code)
	}
	if e.svc.StartNew(1) == nil {
		t.Fatal("quota must be exhausted")
	}
	if _, err := e.svc.Reveal(2, codes[0]); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.StartNew(1); err != nil {
		t.Fatalf("reading one secret must free one slot: %v", err)
	}
	e.svc.Cancel(1)
	if _, err := e.svc.Revoke(1, codes[1]); err != nil {
		t.Fatal(err)
	}
	e.create(t, 1, 5*time.Minute, "s") // після читання й відкликання було 18 → 19
	e.create(t, 1, 5*time.Minute, "s") // → 20
	if e.svc.StartNew(1) == nil {
		t.Fatal("quota must be exhausted again")
	}
	e.clk.Add(6 * time.Minute)
	e.repo.CleanExpired()
	if err := e.svc.StartNew(1); err != nil {
		t.Fatalf("expired secrets must free the quota: %v", err)
	}
}

// Квота виконується атомарно в сховищі, а не лише на старті діалогу: паралельні CreateSecret
// не можуть перевищити ліміт (перевірка гонки між StartNew і Put).
func TestQuotaEnforcedAtomicallyInStorage(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = e.svc.StartNew(7) // відмова на старті діалогу тут очікувана: квота також діє в сховищі
			_ = e.svc.SelectTTL(7, time.Hour)
			if _, err := e.svc.CreateSecret(7, 7, []byte("s")); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok > domain.MaxActiveSecretsPerUser {
		t.Fatalf("%d secrets stored for one user, limit %d", ok, domain.MaxActiveSecretsPerUser)
	}
	if e.repo.ActiveCount(7) > domain.MaxActiveSecretsPerUser {
		t.Fatal("counter exceeds quota")
	}
}

func TestStorageFullIsReportedNotSilentlyDropped(t *testing.T) {
	clk := &clock{t: time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)}
	e := newEnv(t)
	e.repo = storage.NewWithLimits(clk.Now, 0, 3)
	e.svc = New(e.eng, e.repo, ratelimit.New(), clk.Now)
	for u := int64(1); u <= 3; u++ {
		e.create(t, u, time.Hour, "s")
	}
	mustStart(t, e.svc, 4)
	_ = e.svc.SelectTTL(4, time.Hour)
	if _, err := e.svc.CreateSecret(4, 4, []byte("s")); !errors.Is(err, domain.ErrStorageFull) {
		t.Fatalf("want ErrStorageFull, got %v", err)
	}
}

// Діалог без активності скидається: незавершені сесії не накопичуються вічно.
func TestCleanupSessionsDropsIdleDialogs(t *testing.T) {
	e := newEnv(t)
	mustStart(t, e.svc, 1)
	e.clk.Add(10 * time.Minute)
	mustStart(t, e.svc, 2) // свіжа
	e.clk.Add(6 * time.Minute)
	if n := e.svc.CleanupSessions(domain.SessionIdleTimeout); n != 1 {
		t.Fatalf("cleaned %d sessions, want 1 (user 1 idle for 16 min)", n)
	}
	if e.svc.State(1) != StateIdle || e.svc.State(2) != StateChoosingTTL {
		t.Fatal("only the idle session must be dropped")
	}
	if err := e.svc.SelectTTL(1, time.Hour); err != domain.ErrInvalidState {
		t.Fatalf("expired session must not accept input: %v", err)
	}
}
