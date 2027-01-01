// Package service — прикладна логіка: FSM діалогу, створення, розкриття, відкликання.
// Пакет не залежить ні від Telegram, ні від мережі.
package service

import (
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"secretbot/internal/crypto"
	"secretbot/internal/domain"
)

// Crypto — що потрібно сервісу від криптомодуля (дозволяє підміну заглушкою).
type Crypto interface {
	Encrypt(plaintext []byte) ([]byte, error)
	Decrypt(blob []byte) ([]byte, error)
	GenerateCode(senderID int64) (string, error)
}

// Store — що потрібно від сховища.
type Store interface {
	Put(hash string, rec domain.Record) error
	GetAndDelete(hash string) (domain.Record, error)
	Revoke(hash string, senderID int64) (domain.Record, error)
	SetCodeMessage(hash string, msgID int64) bool
	ActiveCount(senderID int64) int
}

// Gate — що потрібно від Rate Limiter.
type Gate interface {
	IsBlocked(id int64) bool
	RecordFailure(id int64) bool
}

// State — стан діалогу створення секрету (FSM).
type State int

const (
	StateIdle State = iota
	StateChoosingTTL
	StateAwaitingCustomTTL
	StateAwaitingSecret
)

const maxCodeGenAttempts = 5

type session struct {
	state State
	ttl   time.Duration
	at    time.Time // остання активність
}

type Service struct {
	crypto Crypto
	store  Store
	gate   Gate
	now    func() time.Time

	mu       sync.Mutex
	sessions map[int64]*session
}

func New(c Crypto, s Store, g Gate, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{crypto: c, store: s, gate: g, now: now, sessions: make(map[int64]*session)}
}

// Created — результат створення секрету.
type Created struct {
	Code      string
	ExpiresAt time.Time
}

// Revealed — результат розкриття секрету.
type Revealed struct {
	Plaintext     []byte // викликач зобов'язаний затерти після використання
	SenderID      int64
	ChatID        int64
	CodeMessageID int64
}

// ---------- FSM ----------

func (s *Service) State(userID int64) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss, ok := s.sessions[userID]; ok {
		return ss.state
	}
	return StateIdle
}

// StartNew починає діалог (скидаючи попередню чернетку).
// Якщо користувач досяг ліміту активних секретів, діалог не починається (ErrQuotaExceeded).
func (s *Service) StartNew(userID int64) error {
	if s.store.ActiveCount(userID) >= domain.MaxActiveSecretsPerUser {
		return domain.ErrQuotaExceeded
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[userID] = &session{state: StateChoosingTTL, at: s.now()}
	return nil
}

// CleanupSessions скидає діалоги, неактивні довше idle; повертає кількість скинутих.
func (s *Service) CleanupSessions(idle time.Duration) int {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, ss := range s.sessions {
		if now.Sub(ss.at) >= idle {
			delete(s.sessions, id)
			n++
		}
	}
	return n
}

// Cancel очищує стан; повертає true, якщо було що скасовувати.
func (s *Service) Cancel(userID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.sessions[userID]
	delete(s.sessions, userID)
	return ok
}

// AskCustomTTL — перехід «вибір TTL» → «введення власного TTL».
func (s *Service) AskCustomTTL(userID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, ok := s.sessions[userID]
	if !ok || ss.state != StateChoosingTTL {
		return domain.ErrInvalidState
	}
	ss.state = StateAwaitingCustomTTL
	ss.at = s.now()
	return nil
}

// SelectTTL — вибір TTL кнопкою (або вже розібраним власним значенням).
func (s *Service) SelectTTL(userID int64, ttl time.Duration) error {
	if ttl < domain.MinTTL || ttl > domain.MaxTTL {
		return domain.ErrInvalidTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, ok := s.sessions[userID]
	if !ok || (ss.state != StateChoosingTTL && ss.state != StateAwaitingCustomTTL) {
		return domain.ErrInvalidState
	}
	ss.ttl = ttl
	ss.state = StateAwaitingSecret
	ss.at = s.now()
	return nil
}

// SubmitCustomTTL розбирає введений текст і, якщо він коректний, зберігає TTL.
// При помилці стан не змінюється — користувач може повторити введення.
func (s *Service) SubmitCustomTTL(userID int64, input string) (time.Duration, error) {
	if s.State(userID) != StateAwaitingCustomTTL {
		return 0, domain.ErrInvalidState
	}
	ttl, err := ParseTTL(input)
	if err != nil {
		return 0, err
	}
	return ttl, s.SelectTTL(userID, ttl)
}

// ParseTTL: ціле число = хвилини ("90"); також "30m", "2h", "1h30m". Діапазон 1 хв … 24 год.
func ParseTTL(input string) (time.Duration, error) {
	in := strings.TrimSpace(strings.ToLower(input))
	if in == "" {
		return 0, domain.ErrInvalidTTL
	}
	var d time.Duration
	if n, err := strconv.Atoi(in); err == nil {
		if n <= 0 || n > int(domain.MaxTTL/time.Minute) {
			return 0, domain.ErrInvalidTTL
		}
		d = time.Duration(n) * time.Minute
	} else {
		pd, err := time.ParseDuration(in)
		if err != nil {
			return 0, domain.ErrInvalidTTL
		}
		d = pd
	}
	if d < domain.MinTTL || d > domain.MaxTTL {
		return 0, domain.ErrInvalidTTL
	}
	return d, nil
}

// ---------- Створення ----------

// CreateSecret валідує, шифрує, генерує код і зберігає запис.
// Відкритий текст затирається одразу після шифрування.
func (s *Service) CreateSecret(userID, chatID int64, secret []byte) (Created, error) {
	defer crypto.Wipe(secret)

	s.mu.Lock()
	ss, ok := s.sessions[userID]
	if !ok || ss.state != StateAwaitingSecret {
		s.mu.Unlock()
		return Created{}, domain.ErrInvalidState
	}
	ttl := ss.ttl
	s.mu.Unlock()

	if len(secret) == 0 || len(strings.TrimSpace(string(secret))) == 0 {
		return Created{}, domain.ErrEmptySecret
	}
	if utf8.RuneCount(secret) >= domain.MaxSecretRunes {
		return Created{}, domain.ErrTextTooLong // сесія зберігається
	}

	blob, err := s.crypto.Encrypt(secret)
	if err != nil {
		return Created{}, err
	}
	crypto.Wipe(secret)

	now := s.now()
	rec := domain.Record{
		Blob: blob, CreatedAt: now, ExpiresAt: now.Add(ttl),
		SenderID: userID, ChatID: chatID,
	}
	for i := 0; i < maxCodeGenAttempts; i++ {
		code, err := s.crypto.GenerateCode(userID)
		if err != nil {
			return Created{}, err
		}
		err = s.store.Put(crypto.HashCode(code), rec)
		if err == domain.ErrCodeCollision {
			continue // ніколи не віддаємо той самий код двом секретам
		}
		if err != nil {
			return Created{}, err
		}
		s.mu.Lock()
		delete(s.sessions, userID)
		s.mu.Unlock()
		return Created{Code: code, ExpiresAt: rec.ExpiresAt}, nil
	}
	return Created{}, domain.ErrCodeCollision
}

// AttachCodeMessage зберігає ID повідомлення з кодом. false — секрет уже прочитано/видалено.
func (s *Service) AttachCodeMessage(code string, msgID int64) bool {
	return s.store.SetCodeMessage(crypto.HashCode(code), msgID)
}

// ---------- Розкриття ----------

// Reveal: гейт → формат → атомарне вилучення → перевірка TTL → розшифрування.
// Запис видаляється ДО розшифрування й відправки (Security First).
func (s *Service) Reveal(userID int64, code string) (Revealed, error) {
	if s.gate.IsBlocked(userID) {
		return Revealed{}, domain.ErrRateLimitExceeded
	}
	if !domain.IsValidCodeFormat(code) {
		s.fail(userID)
		return Revealed{}, domain.ErrInvalidCode
	}
	rec, err := s.store.GetAndDelete(crypto.HashCode(code))
	if err != nil {
		s.fail(userID)
		return Revealed{}, domain.ErrSecretNotFound
	}
	if !rec.ExpiresAt.After(s.now()) {
		crypto.Wipe(rec.Blob)
		s.fail(userID)
		return Revealed{}, domain.ErrTTLAlreadyExpired
	}
	pt, err := s.crypto.Decrypt(rec.Blob)
	crypto.Wipe(rec.Blob)
	if err != nil {
		return Revealed{}, err
	}
	return Revealed{Plaintext: pt, SenderID: rec.SenderID, ChatID: rec.ChatID, CodeMessageID: rec.CodeMessageID}, nil
}

// Revoke — дострокове знищення автором. Невдалі спроби враховуються лімітером.
func (s *Service) Revoke(userID int64, code string) (domain.Record, error) {
	if s.gate.IsBlocked(userID) {
		return domain.Record{}, domain.ErrRateLimitExceeded
	}
	if !domain.IsValidCodeFormat(code) {
		s.fail(userID)
		return domain.Record{}, domain.ErrInvalidCode
	}
	rec, err := s.store.Revoke(crypto.HashCode(code), userID)
	if err != nil {
		s.fail(userID)
		return domain.Record{}, err
	}
	return rec, nil
}

func (s *Service) fail(userID int64) { s.gate.RecordFailure(userID) }
