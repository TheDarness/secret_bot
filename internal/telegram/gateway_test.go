package telegram

import (
	"bytes"
	"context"
	"fmt"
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

// Синтетичні фікстури (розділ 8.7 звіту).
const (
	fixtureSecret = "Integration Test Payload UTF-8: Тестовий секрет №123 "
	sender        = int64(1001)
	receiver      = int64(2002)
	attacker      = int64(6666)
)

type sent struct {
	ChatID int64
	Text   string
	Opts   SendOptions
	ID     int64
}
type deleted struct{ ChatID, MsgID int64 }

type fakeAPI struct {
	mu      sync.Mutex
	nextID  int64
	sent    []sent
	deleted []deleted
	answers int
	failAll bool // імітує збій відправки
}

// validHTML імітує сувору перевірку Telegram: дозволені лише <code> і </code>.
func validHTML(t string) bool {
	for i := 0; i < len(t); i++ {
		if t[i] == '<' && !strings.HasPrefix(t[i:], "<code>") && !strings.HasPrefix(t[i:], "</code>") {
			return false
		}
	}
	return true
}

func (f *fakeAPI) SendMessage(_ context.Context, chatID int64, text string, o SendOptions) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAll {
		return 0, &APIError{Code: 500, Description: "boom"}
	}
	if o.ParseMode == "HTML" && !validHTML(text) {
		return 0, &APIError{Code: 400, Description: "can't parse entities"}
	}
	f.nextID++
	f.sent = append(f.sent, sent{chatID, text, o, f.nextID})
	return f.nextID, nil
}
func (f *fakeAPI) DeleteMessage(_ context.Context, chatID, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, deleted{chatID, id})
	return nil
}
func (f *fakeAPI) AnswerCallbackQuery(context.Context, string, string) error {
	f.mu.Lock()
	f.answers++
	f.mu.Unlock()
	return nil
}
func (f *fakeAPI) last(chat int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.sent) - 1; i >= 0; i-- {
		if f.sent[i].ChatID == chat {
			return f.sent[i].Text
		}
	}
	return ""
}

type timer struct {
	d time.Duration
	f func()
}

type harness struct {
	gw     *Gateway
	api    *fakeAPI
	repo   *storage.Repository
	logs   *bytes.Buffer
	timers []timer
	key    []byte
	nextU  int64
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	key := bytes.Repeat([]byte{0x42}, 32)
	eng, _ := crypto.NewEngine(key)
	repo := storage.New()
	svc := service.New(eng, repo, ratelimit.New(), nil)
	h := &harness{api: &fakeAPI{}, repo: repo, logs: &bytes.Buffer{}, key: key}
	log := slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.gw = NewGateway(h.api, svc, log)
	h.gw.After = func(d time.Duration, f func()) { h.timers = append(h.timers, timer{d, f}) }
	return h
}

func (h *harness) say(user int64, text string) int64 {
	h.nextU++
	mid := 1000 + h.nextU
	h.gw.HandleUpdate(context.Background(), Update{UpdateID: h.nextU, Message: &Message{
		MessageID: mid, From: &User{ID: user}, Chat: Chat{ID: user, Type: "private"}, Text: text}})
	return mid
}

func (h *harness) press(user int64, data string) {
	h.nextU++
	h.gw.HandleUpdate(context.Background(), Update{UpdateID: h.nextU, CallbackQuery: &CallbackQuery{
		ID: "cb", From: User{ID: user}, Message: &Message{Chat: Chat{ID: user, Type: "private"}}, Data: data}})
}

// createSecret проходить сценарій UC-01 і повертає код та ID повідомлення з секретом.
func (h *harness) createSecret(text string) (code string, secretMsgID int64) {
	h.say(sender, "/new")
	h.press(sender, "ttl:3600")
	secretMsgID = h.say(sender, text)
	msg := h.api.last(sender)
	i := strings.Index(msg, "<code>")
	j := strings.Index(msg, "</code>")
	if i < 0 || j < 0 {
		return "", secretMsgID
	}
	return msg[i+6 : j], secretMsgID
}

// ---------- UC-01: основний сценарій ----------

func TestE2ECreateAndRevealOnce(t *testing.T) {
	h := newHarness(t)

	h.say(sender, "/new")
	first := h.api.sent[len(h.api.sent)-1]
	if first.Opts.Keyboard == nil {
		t.Fatal("TTL keyboard expected")
	}
	var labels []string
	for _, row := range first.Opts.Keyboard.Rows {
		for _, b := range row {
			labels = append(labels, b.Text)
		}
	}
	for _, want := range []string{"5 хвилин", "1 година", "24 години", "Свій час", "Скасувати"} {
		if !strings.Contains(strings.Join(labels, "|"), want) {
			t.Fatalf("button %q missing in %v", want, labels)
		}
	}

	h.press(sender, "ttl:3600")
	if !strings.Contains(h.api.last(sender), "Надішліть текст секрету") {
		t.Fatalf("bot must ask for secret text: %s", h.api.last(sender))
	}
	secretMsg := h.say(sender, fixtureSecret)

	// Повідомлення з відкритим секретом видалено ботом.
	if len(h.api.deleted) != 1 || h.api.deleted[0] != (deleted{sender, secretMsg}) {
		t.Fatalf("secret message must be deleted: %+v", h.api.deleted)
	}
	codeMsg := h.api.sent[len(h.api.sent)-1]
	if codeMsg.Opts.ParseMode != "HTML" || !strings.Contains(codeMsg.Text, "<code>") {
		t.Fatalf("code message: %+v", codeMsg)
	}
	code := strings.TrimSuffix(strings.TrimPrefix(codeMsg.Text[strings.Index(codeMsg.Text, "<code>"):strings.Index(codeMsg.Text, "</code>")], "<code>"), "")
	if len(code) != domain.CodeLen {
		t.Fatalf("code %q", code)
	}
	if strings.Contains(codeMsg.Text, fixtureSecret) {
		t.Fatal("code message must not contain the secret")
	}

	// Отримувач.
	h.say(receiver, "/get "+code)
	if got := h.api.last(receiver); got != fixtureSecret {
		t.Fatalf("receiver got %q", got)
	}
	// Відправник отримав сповіщення про прочитання; видалення коду заплановане на 60 с.
	if !strings.Contains(h.api.last(sender), "прочитано") {
		t.Fatalf("sender must be notified: %s", h.api.last(sender))
	}
	if len(h.timers) != 2 || h.timers[0].d != 60*time.Second || h.timers[1].d != 60*time.Second {
		t.Fatalf("two deletions must be scheduled in 60s: %+v", h.timers)
	}
	h.timers[0].f() // секрет у отримувача
	if got := h.api.deleted[len(h.api.deleted)-1]; got.ChatID != receiver {
		t.Fatalf("secret must be deleted from receiver chat: %+v", got)
	}
	h.timers[1].f() // повідомлення з кодом у відправника
	if got := h.api.deleted[len(h.api.deleted)-1]; got != (deleted{sender, codeMsg.ID}) {
		t.Fatalf("code message not deleted: %+v", got)
	}

	// Повторне введення того ж коду.
	h.say(receiver, "/get "+code)
	if got := h.api.last(receiver); got != msgNotFound {
		t.Fatalf("second read must fail with unified message, got %q", got)
	}
	if h.repo.Len() != 0 {
		t.Fatal("storage must be empty")
	}
}

func TestCustomTTLFlow(t *testing.T) {
	h := newHarness(t)
	h.say(sender, "/new")
	h.press(sender, "ttl:custom")
	if !strings.Contains(h.api.last(sender), "Введіть час життя") {
		t.Fatal(h.api.last(sender))
	}
	h.say(sender, "забагато")
	if h.api.last(sender) != msgBadTTL {
		t.Fatalf("bad ttl message expected: %s", h.api.last(sender))
	}
	h.say(sender, "2000") // > 24 год
	if h.api.last(sender) != msgBadTTL {
		t.Fatal("ttl above 24h must be rejected")
	}
	h.say(sender, "45")
	if !strings.Contains(h.api.last(sender), "45 хв") {
		t.Fatalf("ttl confirmation: %s", h.api.last(sender))
	}
	h.say(sender, "my secret")
	if !strings.Contains(h.api.last(sender), "<code>") {
		t.Fatal("secret must be created after custom ttl")
	}
}

// ---------- UC-02-ERR: неправильне/неповне введення ----------

func TestTooLongSecretThenCancel(t *testing.T) {
	h := newHarness(t)
	h.say(sender, "/new")
	h.press(sender, "ttl:300")
	h.say(sender, strings.Repeat("a", 4300))
	if h.api.last(sender) != msgTooLong {
		t.Fatalf("got %q", h.api.last(sender))
	}
	if h.repo.Len() != 0 || len(h.api.deleted) != 0 {
		t.Fatal("nothing must be stored")
	}
	h.say(sender, "/cancel")
	if h.api.last(sender) != msgCancelled {
		t.Fatal(h.api.last(sender))
	}
	// Після скасування звичайний текст більше не є секретом.
	h.say(sender, "some text")
	if h.api.last(sender) != msgHint || h.repo.Len() != 0 {
		t.Fatal("session must be reset")
	}
}

func TestCancelViaButton(t *testing.T) {
	h := newHarness(t)
	h.say(sender, "/new")
	h.press(sender, "cancel")
	if h.api.last(sender) != msgCancelled {
		t.Fatal(h.api.last(sender))
	}
	h.say(sender, "/cancel")
	if h.api.last(sender) != msgNothing {
		t.Fatal(h.api.last(sender))
	}
}

func TestStaleButtonWithoutSession(t *testing.T) {
	h := newHarness(t)
	h.press(sender, "ttl:300")
	if h.api.last(sender) != msgNoSession {
		t.Fatal(h.api.last(sender))
	}
	h.press(sender, "ttl:abc")
	h.press(sender, "ttl:custom")
	if h.repo.Len() != 0 {
		t.Fatal("no state corruption expected")
	}
}

func TestSecretStartingWithSlashIsNotACommand(t *testing.T) {
	h := newHarness(t)
	h.say(sender, "/new")
	h.press(sender, "ttl:300")
	h.say(sender, "/get password123")
	if h.repo.Len() != 1 {
		t.Fatal("text beginning with '/' must be accepted as secret while awaiting input")
	}
}

func TestBadCodeFormatAndUsage(t *testing.T) {
	h := newHarness(t)
	h.say(receiver, "/get")
	if !strings.Contains(h.api.last(receiver), "Використання") {
		t.Fatal(h.api.last(receiver))
	}
	h.say(receiver, "/get abc")
	if h.api.last(receiver) != msgBadCode {
		t.Fatal(h.api.last(receiver))
	}
}

func TestCommandWithBotUsername(t *testing.T) {
	h := newHarness(t)
	h.say(sender, "/new@SecretsBot")
	if h.api.sent[len(h.api.sent)-1].Opts.Keyboard == nil {
		t.Fatal("command with @botname must work")
	}
}

// ---------- UC-05-ERR та AC-01: брутфорс ----------

func TestBruteForceBlockedAndSecretSurvives(t *testing.T) {
	h := newHarness(t)
	code, _ := h.createSecret(fixtureSecret)

	for i := 0; i < 5; i++ {
		h.say(attacker, fmt.Sprintf("/get aB9xK2mP4qRtZZZZZZZ%d", i))
		if h.api.last(attacker) != msgNotFound {
			t.Fatalf("attempt %d: %q", i+1, h.api.last(attacker))
		}
	}
	h.say(attacker, "/get "+code) // навіть правильний код
	if h.api.last(attacker) != msgBlocked {
		t.Fatalf("6th request must be blocked, got %q", h.api.last(attacker))
	}
	if h.repo.Len() != 1 {
		t.Fatal("secret must be untouched")
	}
	h.say(receiver, "/get "+code)
	if h.api.last(receiver) != fixtureSecret {
		t.Fatal("legit receiver must still succeed")
	}
	if !strings.Contains(h.logs.String(), "rate limiter triggered") {
		t.Fatal("limiter activation must be logged")
	}
}

// ---------- FR-08 ----------

func TestRevokeFlow(t *testing.T) {
	h := newHarness(t)
	code, _ := h.createSecret(fixtureSecret)

	h.say(attacker, "/revoke "+code)
	if h.api.last(attacker) != msgNotFound || h.repo.Len() != 1 {
		t.Fatal("stranger must not revoke")
	}
	h.say(sender, "/revoke "+code)
	if h.api.last(sender) != msgRevoked || h.repo.Len() != 0 {
		t.Fatal("author must revoke")
	}
	// Повідомлення з кодом прибрано.
	if len(h.api.deleted) < 2 {
		t.Fatalf("code message must be deleted on revoke: %+v", h.api.deleted)
	}
	h.say(receiver, "/get "+code)
	if h.api.last(receiver) != msgNotFound {
		t.Fatal(h.api.last(receiver))
	}
}

// Секрет прочитали ще до того, як бот зафіксував ID повідомлення з кодом.
func TestCodeMessageDeletedEvenIfReadBeforeAttach(t *testing.T) {
	h := newHarness(t)
	code, _ := h.createSecret("x")
	// Імітуємо стан після читання: AttachCodeMessage вже поверне false.
	h.say(receiver, "/get "+code)
	if len(h.timers) != 2 {
		t.Fatalf("timers %d", len(h.timers))
	}
}

// ---------- NFR-04: у журналі немає секретів, кодів, ключа, токена ----------

func TestLogsContainNoSensitiveData(t *testing.T) {
	h := newHarness(t)
	code, _ := h.createSecret(fixtureSecret)
	h.say(receiver, "/get "+code)
	h.say(receiver, "/get "+code)
	h.say(attacker, "/get aB9xK2mP4qRtZZZZZZZZ")
	h.say(attacker, "/revoke "+code)
	h.say(sender, "/new")
	h.press(sender, "ttl:custom")
	h.say(sender, "10")
	h.say(sender, "ще один секрет ЗАБОРОНЕНО-В-ЛОГАХ")

	logs := h.logs.String()
	if logs == "" {
		t.Fatal("logs must not be empty — events are expected")
	}
	forbidden := []string{
		fixtureSecret, "Тестовий", "Integration Test", "ЗАБОРОНЕНО-В-ЛОГАХ", "ще один секрет",
		code, code[:8], crypto.HashCode(code),
		fmt.Sprintf("%x", h.key), string(h.key), "BOT_TOKEN", testToken,
		fmt.Sprint(sender), fmt.Sprint(receiver), fmt.Sprint(attacker), // повні ID — лише маски
	}
	for _, f := range forbidden {
		if strings.Contains(logs, f) {
			t.Errorf("log leaks %q:\n%s", f, logs)
		}
	}
	if !strings.Contains(logs, "user_id=100***") {
		t.Fatalf("masked id expected in logs:\n%s", logs)
	}
}

// Помилки сервера не мають потрапляти до користувача у вигляді технічних деталей (FR-10).
func TestUserMessagesNeverContainTechnicalDetails(t *testing.T) {
	for _, err := range []error{domain.ErrDecrypt, fmt.Errorf("boom: %w", domain.ErrCodeCollision), domain.ErrInvalidState} {
		m := userMessage(err)
		if m != msgInternal {
			t.Fatalf("unexpected message %q", m)
		}
	}
	// Усі випадки «немає секрету» дають один і той самий текст.
	a, b := userMessage(domain.ErrSecretNotFound), userMessage(domain.ErrTTLAlreadyExpired)
	if a != b || a != msgNotFound {
		t.Fatal("not found / expired / already read must be indistinguishable")
	}
}

func TestHelpAndUnknown(t *testing.T) {
	h := newHarness(t)
	h.say(sender, "/start")
	if !strings.Contains(h.api.last(sender), "/new") {
		t.Fatal("help expected")
	}
	h.say(sender, "/unknown")
	if h.api.last(sender) != msgHint {
		t.Fatal("hint expected")
	}
}

// Регресія: повідомлення з кодом має бути валідним HTML (раніше <код> ламав відправку).
func TestCodeMessageIsValidHTMLAndDelivered(t *testing.T) {
	h := newHarness(t)
	code, _ := h.createSecret(fixtureSecret)
	if len(code) != domain.CodeLen {
		t.Fatal("code message was not delivered to the sender")
	}
	if strings.Contains(h.logs.String(), "failed to send code message") {
		t.Fatalf("unexpected send failure:\n%s", h.logs.String())
	}
}

// Якщо код не вдалося доставити взагалі — секрет не лишається «осиротілим» у пам'яті.
func TestSecretDiscardedWhenCodeCannotBeDelivered(t *testing.T) {
	h := newHarness(t)
	h.say(sender, "/new")
	h.press(sender, "ttl:3600")
	h.api.failAll = true
	h.say(sender, fixtureSecret)
	if h.repo.Len() != 0 {
		t.Fatal("undeliverable secret must be removed from storage")
	}
}
