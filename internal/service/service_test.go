package service

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"secretbot/internal/crypto"
	"secretbot/internal/domain"
	"secretbot/internal/ratelimit"
	"secretbot/internal/storage"
)

const payload = "Integration Test Payload UTF-8: Тестовий секрет №123 "

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	svc  *Service
	repo *storage.Repository
	lim  *ratelimit.Limiter
	eng  *crypto.Engine
	clk  *clock
}

func newEnv(t *testing.T) *env {
	t.Helper()
	clk := &clock{t: time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)}
	eng, err := crypto.NewEngine(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo := storage.NewWithClock(clk.Now)
	lim := ratelimit.NewWithConfig(5, 60*time.Second, 10*time.Minute, clk.Now)
	return &env{svc: New(eng, repo, lim, clk.Now), repo: repo, lim: lim, eng: eng, clk: clk}
}

// create проходить весь діалог /new -> TTL -> текст.
func (e *env) create(t *testing.T, user int64, ttl time.Duration, text string) Created {
	t.Helper()
	mustStart(t, e.svc, user)
	if err := e.svc.SelectTTL(user, ttl); err != nil {
		t.Fatal(err)
	}
	c, err := e.svc.CreateSecret(user, user, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// ---------- FSM (FR-01, FR-02, FR-03) ----------

func TestFSMHappyPath(t *testing.T) {
	e := newEnv(t)
	if e.svc.State(1) != StateIdle {
		t.Fatal("initial state must be idle")
	}
	mustStart(t, e.svc, 1)
	if e.svc.State(1) != StateChoosingTTL {
		t.Fatal("want ChoosingTTL")
	}
	_ = e.svc.SelectTTL(1, time.Hour)
	if e.svc.State(1) != StateAwaitingSecret {
		t.Fatal("want AwaitingSecret")
	}
	if _, err := e.svc.CreateSecret(1, 1, []byte(payload)); err != nil {
		t.Fatal(err)
	}
	if e.svc.State(1) != StateIdle {
		t.Fatal("session must be reset after creation")
	}
}

func TestFSMCustomTTLPath(t *testing.T) {
	e := newEnv(t)
	mustStart(t, e.svc, 1)
	if err := e.svc.AskCustomTTL(1); err != nil || e.svc.State(1) != StateAwaitingCustomTTL {
		t.Fatalf("custom ttl step: %v", err)
	}
	if _, err := e.svc.SubmitCustomTTL(1, "abc"); err != domain.ErrInvalidTTL {
		t.Fatal("garbage must be rejected")
	}
	if e.svc.State(1) != StateAwaitingCustomTTL {
		t.Fatal("state must stay so the user can retry")
	}
	d, err := e.svc.SubmitCustomTTL(1, "90")
	if err != nil || d != 90*time.Minute || e.svc.State(1) != StateAwaitingSecret {
		t.Fatalf("custom ttl: %v %v", d, err)
	}
	c, _ := e.svc.CreateSecret(1, 1, []byte("x"))
	if !c.ExpiresAt.Equal(e.clk.Now().Add(90 * time.Minute)) {
		t.Fatal("expires_at must use custom ttl")
	}
}

func TestFSMInvalidTransitions(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.SelectTTL(1, time.Hour); err != domain.ErrInvalidState {
		t.Fatal("select ttl without /new")
	}
	if _, err := e.svc.CreateSecret(1, 1, []byte("x")); err != domain.ErrInvalidState {
		t.Fatal("create without dialog")
	}
	mustStart(t, e.svc, 1)
	if _, err := e.svc.CreateSecret(1, 1, []byte("x")); err != domain.ErrInvalidState {
		t.Fatal("create before ttl chosen")
	}
	if err := e.svc.SelectTTL(1, 10*time.Second); err != domain.ErrInvalidTTL {
		t.Fatal("ttl below minimum")
	}
	if err := e.svc.SelectTTL(1, 25*time.Hour); err != domain.ErrInvalidTTL {
		t.Fatal("ttl above 24h")
	}
	if _, err := e.svc.SubmitCustomTTL(1, "5"); err != domain.ErrInvalidState {
		t.Fatal("custom ttl submit without asking")
	}
}

func TestCancelClearsDraftAndNothingStored(t *testing.T) {
	e := newEnv(t)
	mustStart(t, e.svc, 1)
	_ = e.svc.SelectTTL(1, time.Hour)
	if !e.svc.Cancel(1) {
		t.Fatal("cancel must report an active session")
	}
	if e.svc.State(1) != StateIdle || e.repo.Len() != 0 {
		t.Fatal("draft must be cleared, nothing stored")
	}
	if e.svc.Cancel(1) {
		t.Fatal("second cancel has nothing to cancel")
	}
}

func TestSessionsAreIsolatedPerUser(t *testing.T) {
	e := newEnv(t)
	mustStart(t, e.svc, 1)
	if e.svc.State(2) != StateIdle {
		t.Fatal("sessions must not leak between users")
	}
}

func TestParseTTL(t *testing.T) {
	ok := map[string]time.Duration{"1": time.Minute, "90": 90 * time.Minute, "1440": 24 * time.Hour,
		" 15 ": 15 * time.Minute, "30m": 30 * time.Minute, "2h": 2 * time.Hour, "1h30m": 90 * time.Minute, "24h": 24 * time.Hour}
	for in, want := range ok {
		if got, err := ParseTTL(in); err != nil || got != want {
			t.Errorf("ParseTTL(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-5", "1441", "25h", "30s", "abc", "1.5", "9999999999999999999"} {
		if _, err := ParseTTL(in); err != domain.ErrInvalidTTL {
			t.Errorf("ParseTTL(%q) must fail, got %v", in, err)
		}
	}
}

// ---------- Валідація довжини (FR-01, NFR-07) ----------

func TestSecretLengthBoundaries(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name string
		text string
		err  error
	}{
		{"1 char", "a", nil},
		{"4096 latin", strings.Repeat("a", 4096), nil},
		{"4096 cyrillic (8192 bytes)", strings.Repeat("ї", 4096), nil},
		{"4096 emoji (16384 bytes)", strings.Repeat("🔐", 4096), nil},
		{"4097", strings.Repeat("a", 4097), domain.ErrTextTooLong},
		{"4300", strings.Repeat("a", 4300), domain.ErrTextTooLong},
		{"empty", "", domain.ErrEmptySecret},
		{"whitespace only", "   \n\t", domain.ErrEmptySecret},
	}
	for _, c := range cases {
		mustStart(t, e.svc, 1)
		_ = e.svc.SelectTTL(1, time.Hour)
		_, err := e.svc.CreateSecret(1, 1, []byte(c.text))
		if err != c.err {
			t.Errorf("%s: got %v want %v", c.name, err, c.err)
		}
	}
}

func TestTooLongKeepsSessionAndStoresNothing(t *testing.T) {
	e := newEnv(t)
	mustStart(t, e.svc, 1)
	_ = e.svc.SelectTTL(1, time.Hour)
	_, _ = e.svc.CreateSecret(1, 1, []byte(strings.Repeat("a", 4300)))
	if e.repo.Len() != 0 || e.svc.State(1) != StateAwaitingSecret {
		t.Fatal("invalid input must not reach storage and session must wait for correct input")
	}
}

// ---------- Створення і розкриття (FR-04..FR-07) ----------

func TestCreateThenRevealOnce(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, payload)
	if len(c.Code) != domain.CodeLen {
		t.Fatalf("code length %d", len(c.Code))
	}
	res, err := e.svc.Reveal(2, c.Code)
	if err != nil || string(res.Plaintext) != payload {
		t.Fatalf("reveal: %v %q", err, res.Plaintext)
	}
	if res.SenderID != 1 || res.ChatID != 1 {
		t.Fatal("sender metadata missing")
	}
	if e.repo.Len() != 0 {
		t.Fatal("record must be removed after first read")
	}
	if _, err := e.svc.Reveal(2, c.Code); err != domain.ErrSecretNotFound {
		t.Fatalf("second read must fail, got %v", err)
	}
}

func TestStoredRecordHasNoPlaintextAndNoCode(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, payload)
	rec, err := e.repo.GetAndDelete(crypto.HashCode(c.Code)) // доступ лише через SHA-256
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rec.Blob, []byte("Тестовий")) || bytes.Contains(rec.Blob, []byte("Integration")) {
		t.Fatal("plaintext found in stored blob")
	}
	if _, err := e.repo.GetAndDelete(c.Code); err == nil {
		t.Fatal("repository must be keyed by hash, not by the raw code")
	}
}

func TestCreateWipesPlaintextBuffer(t *testing.T) {
	e := newEnv(t)
	mustStart(t, e.svc, 1)
	_ = e.svc.SelectTTL(1, time.Hour)
	buf := []byte(payload)
	if _, err := e.svc.CreateSecret(1, 1, buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf, make([]byte, len(buf))) {
		t.Fatal("plaintext buffer must be zeroed after encryption")
	}
}

func TestRevealExpiredSecret(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, 5*time.Minute, payload)
	e.clk.Add(5 * time.Minute)
	if _, err := e.svc.Reveal(2, c.Code); err != domain.ErrTTLAlreadyExpired {
		t.Fatalf("want expired, got %v", err)
	}
	if e.repo.Len() != 0 {
		t.Fatal("expired record must be removed on access")
	}
}

func TestRevealBeforeExpiryWorks(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, 5*time.Minute, payload)
	e.clk.Add(5*time.Minute - time.Second)
	if _, err := e.svc.Reveal(2, c.Code); err != nil {
		t.Fatalf("must still be readable: %v", err)
	}
}

// Race: багато одночасних читачів — рівно один успіх (FR-07).
func TestConcurrentRevealSingleWinner(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, payload)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(uid int64) {
			defer wg.Done()
			if _, err := e.svc.Reveal(uid, c.Code); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}(int64(1000 + i))
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d readers succeeded, want 1", wins)
	}
}

func TestTamperedRecordFailsDecryption(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, payload)
	h := crypto.HashCode(c.Code)
	rec, _ := e.repo.GetAndDelete(h)
	rec.Blob[len(rec.Blob)-1] ^= 1
	_ = e.repo.Put(h, rec)
	if _, err := e.svc.Reveal(2, c.Code); err != domain.ErrDecrypt {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
}

// ---------- Унікальність кодів та прив'язка до відправника ----------

func TestCodesBoundToSenderAndUnique(t *testing.T) {
	e := newEnv(t)
	seen := map[string]bool{}
	tags := map[string]int64{}
	for i := 0; i < 300; i++ {
		sender := int64(100 + i%15) // 15 відправників × 20 = 300: у межах квоти
		c := e.create(t, sender, time.Hour, "s")
		if seen[c.Code] {
			t.Fatal("same code issued for two different secrets")
		}
		seen[c.Code] = true
		tag := c.Code[:domain.CodeTagLen]
		if prev, ok := tags[tag]; ok && prev != sender {
			t.Fatalf("tag %s shared by senders %d and %d", tag, prev, sender)
		}
		tags[tag] = sender
	}
	if e.repo.Len() != 300 {
		t.Fatalf("expected 300 distinct records, got %d", e.repo.Len())
	}
}

type stubCrypto struct {
	codes []string
	n     int
}

func (s *stubCrypto) Encrypt(p []byte) ([]byte, error) { return append([]byte("enc:"), p...), nil }
func (s *stubCrypto) Decrypt(b []byte) ([]byte, error) { return append([]byte(nil), b[4:]...), nil }
func (s *stubCrypto) GenerateCode(int64) (string, error) {
	c := s.codes[s.n%len(s.codes)]
	s.n++
	return c, nil
}

func TestCollisionIsRetriedWithNewCode(t *testing.T) {
	stub := &stubCrypto{codes: []string{"AAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAA", "BBBBBBBBBBBBBBBBBBBB"}}
	repo := storage.New()
	svc := New(stub, repo, ratelimit.New(), nil)

	mustStart(t, svc, 1)
	_ = svc.SelectTTL(1, time.Hour)
	c1, _ := svc.CreateSecret(1, 1, []byte("first"))
	mustStart(t, svc, 2)
	_ = svc.SelectTTL(2, time.Hour)
	c2, err := svc.CreateSecret(2, 2, []byte("second")) // генератор знову дає AAAA… -> колізія -> ретрай
	if err != nil {
		t.Fatal(err)
	}
	if c1.Code == c2.Code {
		t.Fatal("collision must be retried, codes must differ")
	}
	r1, _ := svc.Reveal(9, c1.Code)
	r2, _ := svc.Reveal(9, c2.Code)
	if string(r1.Plaintext) != "first" || string(r2.Plaintext) != "second" {
		t.Fatal("secrets got mixed up")
	}
}

func TestCollisionGivesUpAfterRetries(t *testing.T) {
	stub := &stubCrypto{codes: []string{"AAAAAAAAAAAAAAAAAAAA"}}
	svc := New(stub, storage.New(), ratelimit.New(), nil)
	for u := int64(1); u <= 2; u++ {
		mustStart(t, svc, u)
		_ = svc.SelectTTL(u, time.Hour)
	}
	if _, err := svc.CreateSecret(1, 1, []byte("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateSecret(2, 2, []byte("b")); err != domain.ErrCodeCollision {
		t.Fatalf("want ErrCodeCollision, got %v", err)
	}
}

// ---------- Rate Limiting у зв'язці з Reveal (NFR-03) ----------

func TestBruteForceIsBlockedAfterFiveFailures(t *testing.T) {
	e := newEnv(t)
	real := e.create(t, 1, time.Hour, payload)
	attacker := int64(666)
	for i := 0; i < 5; i++ {
		_, err := e.svc.Reveal(attacker, "aB9xK2mP4qRtZZZZZZZ"+string(rune('0'+i)))
		if err != domain.ErrSecretNotFound {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	// 6-й запит — навіть із ВАЛІДНИМ кодом відхиляється гейтом, і секрет не чіпається.
	if _, err := e.svc.Reveal(attacker, real.Code); err != domain.ErrRateLimitExceeded {
		t.Fatalf("6th attempt must be blocked, got %v", err)
	}
	if e.repo.Len() != 1 {
		t.Fatal("blocked request must not touch the storage")
	}
	// Законний отримувач (інший ID) не постраждав.
	if _, err := e.svc.Reveal(2, real.Code); err != nil {
		t.Fatal(err)
	}
}

func TestMalformedCodesCountAsFailures(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		if _, err := e.svc.Reveal(5, "short"); err != domain.ErrInvalidCode {
			t.Fatalf("want ErrInvalidCode, got %v", err)
		}
	}
	if _, err := e.svc.Reveal(5, "short"); err != domain.ErrRateLimitExceeded {
		t.Fatal("garbage floods must be rate limited too")
	}
	if _, err := e.svc.Reveal(6, "!!!!!!!!!!!!!!!!!!!!"); err != domain.ErrInvalidCode {
		t.Fatal("non-base62 symbols must be rejected")
	}
}

func TestBlockExpiresAfterTenMinutes(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		_, _ = e.svc.Reveal(5, "x")
	}
	e.clk.Add(10*time.Minute + time.Second)
	if _, err := e.svc.Reveal(5, "AAAAAAAAAAAAAAAAAAAA"); err != domain.ErrSecretNotFound {
		t.Fatalf("after unblock a normal not-found is expected, got %v", err)
	}
}

// ---------- Відкликання (FR-08) ----------

func TestRevokeByAuthorOnly(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, payload)
	if _, err := e.svc.Revoke(2, c.Code); err != domain.ErrUnauthorizedRevoke {
		t.Fatalf("stranger must be refused: %v", err)
	}
	if e.repo.Len() != 1 {
		t.Fatal("secret must survive foreign revoke")
	}
	if _, err := e.svc.Revoke(1, c.Code); err != nil {
		t.Fatalf("author revoke: %v", err)
	}
	if _, err := e.svc.Reveal(2, c.Code); err != domain.ErrSecretNotFound {
		t.Fatal("revoked secret must be unreadable")
	}
}

func TestRevokeAfterReadFails(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, payload)
	_, _ = e.svc.Reveal(2, c.Code)
	if _, err := e.svc.Revoke(1, c.Code); err != domain.ErrSecretNotFound {
		t.Fatalf("got %v", err)
	}
}

func TestRevokeProbingIsRateLimited(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, payload)
	for i := 0; i < 5; i++ {
		_, _ = e.svc.Revoke(2, c.Code) // сторонній знає код, але не автор
	}
	if _, err := e.svc.Revoke(2, c.Code); !errors.Is(err, domain.ErrRateLimitExceeded) {
		t.Fatalf("got %v", err)
	}
}

// ---------- Код-повідомлення ----------

func TestAttachCodeMessage(t *testing.T) {
	e := newEnv(t)
	c := e.create(t, 1, time.Hour, "s")
	if !e.svc.AttachCodeMessage(c.Code, 77) {
		t.Fatal("must attach")
	}
	res, _ := e.svc.Reveal(2, c.Code)
	if res.CodeMessageID != 77 {
		t.Fatal("code message id must be returned on reveal")
	}
	if e.svc.AttachCodeMessage(c.Code, 78) {
		t.Fatal("must report false once secret is read")
	}
}

// ---------- Продуктивність (NFR-05) ----------

func TestOperationsUnder50msWith50Goroutines(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var worst time.Duration
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func(uid int64) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				mustStart(t, e.svc, uid)
				_ = e.svc.SelectTTL(uid, time.Hour)
				st := time.Now()
				c, err := e.svc.CreateSecret(uid, uid, []byte(strings.Repeat("я", 1000)))
				d1 := time.Since(st)
				if err != nil {
					t.Error(err)
					return
				}
				st = time.Now()
				_, err = e.svc.Reveal(uid+10000, c.Code)
				d2 := time.Since(st)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				for _, d := range []time.Duration{d1, d2} {
					if d > worst {
						worst = d
					}
				}
				mu.Unlock()
			}
		}(int64(g + 1))
	}
	wg.Wait()
	t.Logf("worst operation latency: %v", worst)
	limit := 50 * time.Millisecond
	if raceEnabled {
		limit *= 10 // детектор гонок уповільнює виконання в рази; жорсткий ліміт перевіряється без -race
	}
	if worst > limit {
		t.Fatalf("operation took %v, limit is %v", worst, limit)
	}
}

func BenchmarkCreateAndReveal(b *testing.B) {
	eng, _ := crypto.NewEngine(bytes.Repeat([]byte{0x42}, 32))
	svc := New(eng, storage.New(), ratelimit.New(), nil)
	text := []byte(strings.Repeat("я", 4096))
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		uid := int64(1)
		for pb.Next() {
			_ = svc.StartNew(uid)
			_ = svc.SelectTTL(uid, time.Hour)
			c, _ := svc.CreateSecret(uid, uid, append([]byte(nil), text...))
			_, _ = svc.Reveal(uid+1, c.Code)
		}
	})
}

// mustStart починає діалог і фіксує помилку, а не ігнорує її (безпечно викликати з горутин).
func mustStart(t *testing.T, s *Service, uid int64) {
	t.Helper()
	if err := s.StartNew(uid); err != nil {
		t.Errorf("StartNew(%d): %v", uid, err)
	}
}
