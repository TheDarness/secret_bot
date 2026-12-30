package telegram

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"secretbot/internal/crypto"
	"secretbot/internal/domain"
	"secretbot/internal/ratelimit"
	"secretbot/internal/service"
	"secretbot/internal/storage"
)

// Годинник, яким керує тест (FR-09 / FR-10: прострочення без реального очікування).
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newClockHarness збирає реальні service + storage + crypto + ratelimit з керованим часом.
// Підміняється лише Telegram (fakeAPI) і планувальник таймерів.
func newClockHarness(t *testing.T) (*harness, *testClock) {
	t.Helper()
	clk := &testClock{t: time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)}
	key := bytes.Repeat([]byte{0x42}, 32)
	eng, err := crypto.NewEngine(key)
	if err != nil {
		t.Fatal(err)
	}
	repo := storage.NewWithClock(clk.Now)
	lim := ratelimit.NewWithConfig(5, 60*time.Second, 10*time.Minute, clk.Now)
	svc := service.New(eng, repo, lim, clk.Now)
	h := &harness{api: &fakeAPI{}, repo: repo, logs: &bytes.Buffer{}, key: key}
	h.gw = NewGateway(h.api, svc, slog.New(slog.NewTextHandler(h.logs, nil)))
	h.gw.After = func(d time.Duration, f func()) { h.timers = append(h.timers, timer{d, f}) }
	return h, clk
}

func (h *harness) create(t *testing.T, ttlCallback, text string) string {
	t.Helper()
	h.say(sender, "/new")
	h.press(sender, ttlCallback)
	h.say(sender, text)
	msg := h.api.last(sender)
	i, j := strings.Index(msg, "<code>"), strings.Index(msg, "</code>")
	if i < 0 || j < 0 {
		t.Fatalf("code message not delivered: %q", msg)
	}
	return msg[i+6 : j]
}

// FR-10 / THR-01 / THR-04: «не існує», «вже прочитано», «прострочено» мають ОДНАКОВИЙ текст,
// щоб за відповіддю бота не можна було з'ясувати, чи існував код (enumeration).
func TestFR10_IdenticalTextForMissingReadAndExpired(t *testing.T) {
	h, clk := newClockHarness(t)

	// 1. Код, якого ніколи не було (формат валідний).
	h.say(receiver, "/get aB9xK2mP4qRtZZZZZZZZ")
	missing := h.api.last(receiver)

	// 2. Код, який уже прочитали.
	read := h.create(t, "ttl:3600", fixtureSecret)
	h.say(receiver, "/get "+read)
	h.say(receiver+1, "/get "+read)
	alreadyRead := h.api.last(receiver + 1)

	// 3. Код із вичерпаним TTL.
	expiring := h.create(t, "ttl:300", fixtureSecret)
	clk.Add(5*time.Minute + time.Second)
	h.say(receiver+2, "/get "+expiring)
	expired := h.api.last(receiver + 2)

	for name, got := range map[string]string{"already read": alreadyRead, "expired": expired} {
		if got != missing {
			t.Errorf("%s: %q differs from missing-code reply %q", name, got, missing)
		}
	}
}

// FR-08 / FR-10 / THR-04: відкликання чужого існуючого коду не має відрізнятися
// від відкликання неіснуючого. Інакше /revoke працює як оракул існування коду.
func TestFR10_RevokeForeignCodeIndistinguishableFromMissing(t *testing.T) {
	h, _ := newClockHarness(t)
	code := h.create(t, "ttl:3600", fixtureSecret)

	h.say(attacker, "/revoke "+code) // існує, але чужий
	foreign := h.api.last(attacker)
	h.say(attacker+1, "/revoke aB9xK2mP4qRtZZZZZZZZ") // не існує
	missing := h.api.last(attacker + 1)

	if foreign != missing {
		t.Fatalf("revoke reply reveals that the code exists:\n existing/foreign: %q\n missing:          %q", foreign, missing)
	}
	if h.repo.Len() != 1 {
		t.Fatal("foreign revoke must not delete the secret")
	}
}

// FR-10: відповіді користувачеві не містять технічних деталей.
func TestFR10_NoTechnicalDetailsInReplies(t *testing.T) {
	h, _ := newClockHarness(t)
	h.say(receiver, "/get abc")
	h.say(receiver, "/get aB9xK2mP4qRtZZZZZZZZ")
	h.say(receiver, "/revoke aB9xK2mP4qRtZZZZZZZZ")
	h.say(receiver, "/get")
	for _, m := range h.api.sent {
		for _, bad := range []string{"panic", "goroutine", "runtime", ".go:", "nil", "ErrSecret", "secret not found", "decryption failed", "sql"} {
			if strings.Contains(strings.ToLower(m.Text), strings.ToLower(bad)) {
				t.Errorf("technical detail %q in user-facing reply %q", bad, m.Text)
			}
		}
	}
}

var _ = context.Background

// ---- Прогалини покриття, що стосуються вимог ----

func TestRevokeUsageAndMalformedCode(t *testing.T) {
	h, _ := newClockHarness(t)
	h.say(sender, "/revoke")
	if !strings.Contains(h.api.last(sender), "Використання") {
		t.Fatalf("usage expected: %q", h.api.last(sender))
	}
	h.say(sender, "/revoke zzz")
	if h.api.last(sender) != msgBadCode {
		t.Fatalf("got %q", h.api.last(sender))
	}
}

// FR-01: текст з самих пробілів — порожній секрет; сесія зберігається.
func TestWhitespaceOnlySecretRejected(t *testing.T) {
	h, _ := newClockHarness(t)
	h.say(sender, "/new")
	h.press(sender, "ttl:300")
	h.say(sender, "   ")
	if h.api.last(sender) != msgEmpty {
		t.Fatalf("got %q", h.api.last(sender))
	}
	if h.repo.Len() != 0 {
		t.Fatal("nothing must be stored")
	}
	h.say(sender, "real secret")
	if !strings.Contains(h.api.last(sender), "<code>") {
		t.Fatal("dialog must stay alive after the rejected input")
	}
}

// Код не вдалося надіслати взагалі -> секрет знищено, відправнику повідомлено.
func TestUndeliverableCodeDiscardsSecret(t *testing.T) {
	h, _ := newClockHarness(t)
	h.say(sender, "/new")
	h.press(sender, "ttl:300")
	h.api.failAll = true
	h.say(sender, "secret")
	h.api.failAll = false
	if h.repo.Len() != 0 {
		t.Fatal("undeliverable secret must not stay in memory")
	}
}

// FR «автовидалення коду після прочитання»: справжній планувальник (time.AfterFunc),
// затримку скорочено до 30 мс, щоб не чекати 60 с.
func TestRealSchedulerDeletesCodeMessage(t *testing.T) {
	h, _ := newClockHarness(t)
	h.gw.After = func(d time.Duration, f func()) { time.AfterFunc(d, f) } // як у NewGateway
	h.gw.CodeDeleteDelay = 30 * time.Millisecond
	code := h.create(t, "ttl:3600", fixtureSecret)
	h.say(receiver, "/get "+code)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.api.mu.Lock()
		n := len(h.api.deleted)
		h.api.mu.Unlock()
		if n >= 3 { // повідомлення з секретом відправника + секрет отримувача + повідомлення з кодом
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("code and secret messages were not deleted by the real scheduler: %+v", h.api.deleted)
}

func TestDefaultGatewayUsesSpecDelay(t *testing.T) {
	h, _ := newClockHarness(t)
	g := NewGateway(h.api, h.gw.Svc, h.gw.Log)
	if g.CodeDeleteDelay != 60*time.Second || g.After == nil {
		t.Fatalf("default delay must be 60s, got %v", g.CodeDeleteDelay)
	}
}

// Секрет не вдалося доставити отримувачу (Telegram недоступний): запис уже видалено,
// повторного читання немає — це свідомий компроміс одноразовості (security first).
func TestSecretLostButNotReusableWhenDeliveryFails(t *testing.T) {
	h, _ := newClockHarness(t)
	code := h.create(t, "ttl:3600", fixtureSecret)
	h.api.failAll = true
	h.say(receiver, "/get "+code)
	h.api.failAll = false
	if h.repo.Len() != 0 {
		t.Fatal("record must be gone even if delivery failed")
	}
	h.say(receiver, "/get "+code)
	if h.api.last(receiver) != msgNotFound {
		t.Fatalf("second attempt must not resurrect the secret: %q", h.api.last(receiver))
	}
}

// ---- ЛР №11 ----

// DAST-05 / CL-15: після 20 активних секретів /new відхиляється з повідомленням, діалог не починається.
func TestNewIsRefusedAtQuotaWithClearMessage(t *testing.T) {
	h, _ := newClockHarness(t)
	for i := 0; i < domain.MaxActiveSecretsPerUser; i++ {
		h.create(t, "ttl:3600", "s")
	}
	before := len(h.api.sent)
	h.say(sender, "/new")
	if len(h.api.sent) != before+1 || h.api.last(sender) != msgQuota() {
		t.Fatalf("expected quota message, got %q", h.api.last(sender))
	}
	if h.api.sent[len(h.api.sent)-1].Opts.Keyboard != nil {
		t.Fatal("no TTL keyboard must be offered at quota")
	}
}

// DAST-04 / NFR-04: довга або керівна команда не потрапляє в журнал дослівно.
func TestUnknownCommandIsNotLoggedVerbatim(t *testing.T) {
	h, _ := newClockHarness(t)
	h.say(attacker, "/"+strings.Repeat("c", 100_000))
	h.say(attacker, "/x\x1b[31m\nforged")
	logs := h.logs.String()
	if len(logs) > 1024 {
		t.Fatalf("log grew by %d bytes for two unknown commands", len(logs))
	}
	if strings.Contains(logs, "cccccc") || strings.Contains(logs, "forged") || strings.Contains(logs, "\x1b") {
		t.Fatal("attacker-controlled command text reached the log")
	}
	if !strings.Contains(logs, "cmd=unknown") {
		t.Fatalf("expected generic label cmd=unknown in log: %s", logs)
	}
}
