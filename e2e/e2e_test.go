//go:build e2e

// Package e2e запускає справжній бінарник бота як окремий процес і проходить
// користувацькі сценарії через зовнішній інтерфейс — Telegram Bot API, який
// підмінено локальним сервером (internal/fakegram). Справжній токен не потрібен.
package e2e

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"secretbot/internal/fakegram"
)

const (
	fakeToken = "111111:E2E_FAKE_TOKEN_abc"
	sender    = int64(1001001)
	receiver  = int64(2002002)
	stranger  = int64(6666666)
	secret    = "E2E Payload UTF-8: Тестовий секрет №42 🔐"

	notFoundText = "Помилка: секрет не знайдено або термін його дії вичерпано"
	blockedText  = "Забагато невдалих спроб. Доступ заблоковано на 10 хвилин"
)

var botBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "secretbot-e2e-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	name := "bot"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	botBinary = filepath.Join(dir, name)
	build := exec.Command("go", "build", "-o", botBinary, "./cmd/bot")
	build.Dir = repoRoot()
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "cannot build bot: %v\n%s", err, out)
		os.RemoveAll(dir)
		os.Exit(2)
	}
	code := m.Run()
	os.RemoveAll(dir) // прибираємо лише власні ресурси
	os.Exit(code)
}

func repoRoot() string {
	wd, _ := os.Getwd() // .../e2e
	return filepath.Dir(wd)
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type bot struct {
	fg   *fakegram.Server
	cmd  *exec.Cmd
	logs *syncBuf
	key  string
	done chan error
}

// startBot піднімає окремий процес бота з порожнім робочим каталогом (без .env)
// й чекає готовності з обмеженням у 15 с — без довільних пауз.
func startBot(t *testing.T) *bot { return startBotEnv(t) }

// startBotEnv — як startBot, але з додатковими змінними середовища (наприклад, HEALTH_FILE).
func startBotEnv(t *testing.T, extra ...string) *bot {
	t.Helper()
	kb := make([]byte, 32)
	_, _ = rand.Read(kb)
	b := &bot{fg: fakegram.New(fakeToken), logs: &syncBuf{}, key: hex.EncodeToString(kb), done: make(chan error, 1)}
	b.cmd = exec.Command(botBinary)
	b.cmd.Dir = t.TempDir()
	b.cmd.Env = append(os.Environ(), "BOT_TOKEN="+fakeToken, "MASTER_SECRET_KEY="+b.key, "TELEGRAM_API_URL="+b.fg.URL())
	b.cmd.Env = append(b.cmd.Env, extra...)
	b.cmd.Stdout, b.cmd.Stderr = b.logs, b.logs
	if err := b.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { b.done <- b.cmd.Wait() }()
	t.Cleanup(func() {
		b.stop()
		b.fg.Close()
	})
	if err := b.fg.WaitReady(15 * time.Second); err != nil {
		t.Fatalf("%v\nlogs:\n%s", err, b.logs.String())
	}
	return b
}

func (b *bot) stop() {
	if b.cmd.ProcessState != nil {
		return
	}
	_ = b.cmd.Process.Kill()
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
	}
}

func (b *bot) expect(t *testing.T, chat int64, substr string) string {
	t.Helper()
	m, err := b.fg.Next(chat, 5*time.Second)
	if err != nil {
		t.Fatalf("waiting for %q: %v\nlogs:\n%s", substr, err, b.logs.String())
	}
	if !strings.Contains(m.Text, substr) {
		t.Fatalf("reply %q does not contain %q", m.Text, substr)
	}
	return m.Text
}

func (b *bot) expectExact(t *testing.T, chat int64, want string) {
	t.Helper()
	m, err := b.fg.Next(chat, 5*time.Second)
	if err != nil {
		t.Fatalf("waiting for %q: %v", want, err)
	}
	if m.Text != want {
		t.Fatalf("reply %q, want %q", m.Text, want)
	}
}

// createSecret проходить діалог відправника й повертає код.
func (b *bot) createSecret(t *testing.T, ttlData, text string) string {
	t.Helper()
	b.fg.Say(sender, "/new")
	m, err := b.fg.Next(sender, 5*time.Second)
	if err != nil || !m.HasKeyboard {
		t.Fatalf("TTL keyboard expected: %+v %v", m, err)
	}
	b.fg.Press(sender, ttlData)
	b.expect(t, sender, "Надішліть текст секрету")
	b.fg.Say(sender, text)
	msg := b.expect(t, sender, "<code>")
	i, j := strings.Index(msg, "<code>"), strings.Index(msg, "</code>")
	return msg[i+6 : j]
}

// E2E-01 (UC-01 + UC-05): головний шлях відправник -> код -> отримувач -> одноразовість.
func TestE2E01_MainPath(t *testing.T) {
	b := startBot(t)
	code := b.createSecret(t, "ttl:3600", secret)
	if len(code) != 20 {
		t.Fatalf("code %q", code)
	}
	// Повідомлення відправника з відкритим секретом видалене ботом.
	var deleted bool
	for _, d := range b.fg.Deleted() {
		if d.ChatID == sender {
			deleted = true
		}
	}
	if !deleted {
		t.Fatal("secret message must be deleted from the sender chat")
	}

	b.fg.Say(receiver, "/get "+code)
	b.expect(t, receiver, "буде видалено")      // попередження
	b.expectExact(t, receiver, secret)          // сам секрет
	b.expect(t, sender, "Ваш секрет прочитано") // сповіщення відправнику

	// Повторне читання — відмова, стан не змінюється.
	b.fg.Say(receiver+1, "/get "+code)
	b.expectExact(t, receiver+1, notFoundText)
	// Відкликати вже прочитаний секрет не можна.
	b.fg.Say(sender, "/revoke "+code)
	b.expectExact(t, sender, notFoundText)

	if got := b.fg.Dropped(); got != 0 {
		t.Fatalf("fake transport dropped %d messages", got)
	}
}

// E2E-02: заборонені та некоректні дії — відмова й відсутність небажаних змін.
func TestE2E02_ForbiddenActionsChangeNothing(t *testing.T) {
	b := startBot(t)
	code := b.createSecret(t, "ttl:300", secret)

	// Чужий /revoke: відповідь така сама, як для неіснуючого коду (FR-10), секрет живий.
	b.fg.Say(stranger, "/revoke "+code)
	foreign := b.expect(t, stranger, "")
	b.fg.Say(stranger+1, "/revoke aB9xK2mP4qRtZZZZZZZZ")
	missing := b.expect(t, stranger+1, "")
	if foreign != missing || foreign != notFoundText {
		t.Fatalf("foreign revoke %q vs missing %q", foreign, missing)
	}

	// Некоректний формат коду.
	b.fg.Say(stranger+2, "/get abc")
	b.expect(t, stranger+2, "рівно 20 символів")

	// Секрет пережив усі спроби.
	b.fg.Say(receiver, "/get "+code)
	b.expect(t, receiver, "буде видалено")
	b.expectExact(t, receiver, secret)
}

// E2E-03 (NFR-03): 5 хибних кодів -> 6-й запит блокується навіть із правильним кодом.
func TestE2E03_BruteForceIsBlocked(t *testing.T) {
	b := startBot(t)
	code := b.createSecret(t, "ttl:3600", secret)
	for i := 0; i < 5; i++ {
		b.fg.Say(stranger, fmt.Sprintf("/get aB9xK2mP4qRtZZZZZZZ%d", i))
		b.expectExact(t, stranger, notFoundText)
	}
	b.fg.Say(stranger, "/get "+code)
	b.expectExact(t, stranger, blockedText)

	// Законний отримувач (інший ID) не постраждав, секрет не втрачено.
	b.fg.Say(receiver, "/get "+code)
	b.expect(t, receiver, "буде видалено")
	b.expectExact(t, receiver, secret)
}

// E2E-04 (FR-01/NFR-07): надто довгий секрет відхиляється, діалог живий, нічого не збережено.
func TestE2E04_TooLongSecretRejected(t *testing.T) {
	b := startBot(t)
	b.fg.Say(sender, "/new")
	b.expect(t, sender, "")
	b.fg.Press(sender, "ttl:300")
	b.expect(t, sender, "Надішліть текст секрету")
	b.fg.Say(sender, strings.Repeat("a", 4097))
	b.expect(t, sender, "перевищує ліміт")
	b.fg.Say(sender, "/cancel")
	b.expect(t, sender, "скасовано")
}

// E2E-05 (NFR-04): у журналі процесу немає секрету, коду, ключа й токена.
func TestE2E05_ProcessLogHasNoSensitiveData(t *testing.T) {
	b := startBot(t)
	code := b.createSecret(t, "ttl:3600", secret)
	b.fg.Say(receiver, "/get "+code)
	b.expect(t, receiver, "буде видалено")
	b.expectExact(t, receiver, secret)
	b.fg.Say(stranger, "/get aB9xK2mP4qRtZZZZZZZZ")
	b.expectExact(t, stranger, notFoundText)

	b.stop()
	logs := b.logs.String()
	if !strings.Contains(logs, "bot started") || !strings.Contains(logs, "handled") {
		t.Fatalf("expected log events, got:\n%s", logs)
	}
	for _, forbidden := range []string{"Тестовий секрет", "E2E Payload", code, b.key, fakeToken, "E2E_FAKE_TOKEN",
		fmt.Sprint(sender), fmt.Sprint(receiver), fmt.Sprint(stranger)} {
		if strings.Contains(logs, forbidden) {
			t.Errorf("process log leaks %q", forbidden)
		}
	}
}

// E2E-06 (TASK-01 / NFR-02): без обов'язкових змінних процес не стартує, код завершення != 0.
func TestE2E06_StartupFailsWithoutConfig(t *testing.T) {
	cmd := exec.Command(botBinary)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	out, err := cmd.CombinedOutput()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() == 0 {
		t.Fatalf("expected non-zero exit, got %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "BOT_TOKEN") {
		t.Fatalf("message must name the missing variable:\n%s", out)
	}
}

// E2E-07 (NFR-02): некоректний майстер-ключ відхиляється, його значення не потрапляє в вивід.
func TestE2E07_BadMasterKeyRejectedWithoutEcho(t *testing.T) {
	cmd := exec.Command(botBinary)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "BOT_TOKEN="+fakeToken, "MASTER_SECRET_KEY=not-hex-LEAKCHECK")
	out, err := cmd.CombinedOutput()
	if _, ok := err.(*exec.ExitError); !ok {
		t.Fatalf("expected exit error, got %v", err)
	}
	if strings.Contains(string(out), "LEAKCHECK") || strings.Contains(string(out), "E2E_FAKE_TOKEN") {
		t.Fatalf("startup error leaks configuration values:\n%s", out)
	}
}

// E2E-04b (граничне значення): рівно 4096 символів приймаються, 4097 — ні (див. E2E-04).
func TestE2E04b_ExactLimitAccepted(t *testing.T) {
	b := startBot(t)
	code := b.createSecret(t, "ttl:300", strings.Repeat("щ", 4096))
	b.fg.Say(receiver, "/get "+code)
	b.expect(t, receiver, "буде видалено")
	m, err := b.fg.Next(receiver, 5*time.Second)
	if err != nil || m.Text != strings.Repeat("щ", 4096) {
		t.Fatalf("4096-char secret must round-trip unchanged: %v", err)
	}
}

// E2E-08 (ЛР №11, DAST-05): 21-й активний секрет одного користувача відхиляється через зовнішній інтерфейс.
func TestE2E08_QuotaRefusesTwentyFirstSecret(t *testing.T) {
	b := startBot(t)
	for i := 0; i < 20; i++ {
		if code := b.createSecret(t, "ttl:3600", "s"); len(code) != 20 {
			t.Fatalf("secret %d: code %q", i, code)
		}
	}
	b.fg.Say(sender, "/new")
	m, err := b.fg.Next(sender, 5*time.Second)
	if err != nil || m.HasKeyboard || !strings.Contains(m.Text, "ліміту") {
		t.Fatalf("expected quota refusal without keyboard, got %+v %v", m, err)
	}
}

// ---- ЛР №12: версія, готовність, самоперевірка ----

// E2E-09: «bot -version» друкує commit, підставлений під час складання (-ldflags), і не потребує конфігурації.
func TestE2E09_VersionFlagShowsInjectedCommit(t *testing.T) {
	dir := t.TempDir()
	name := "bot-versioned"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(dir, name)
	build := exec.Command("go", "build", "-ldflags",
		"-X secretbot/internal/version.Version=9.9.9 -X secretbot/internal/version.Commit=e2ecommit123abc -X secretbot/internal/version.BuildTime=2026-12-01T10:00:00Z",
		"-o", bin, "./cmd/bot")
	build.Dir = repoRoot()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "-version")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")} // без BOT_TOKEN і ключа
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("-version must succeed without configuration: %v\n%s", err, out)
	}
	for _, want := range []string{"version=9.9.9", "commit=e2ecommit123abc", "built=2026-12-01T10:00:00Z"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("%q missing in %q", want, out)
		}
	}
	// Звичайний бот без ldflags не вдає, що знає commit: значення за замовчуванням.
	plain, _ := exec.Command(botBinary, "-version").CombinedOutput()
	if strings.Contains(string(plain), "e2ecommit123abc") {
		t.Fatal("version leaked between builds")
	}
}

func healthcheck(t *testing.T, healthFile string) (int, string) {
	t.Helper()
	cmd := exec.Command(botBinary, "-healthcheck")
	cmd.Env = append(os.Environ(), "HEALTH_FILE="+healthFile, "HEALTH_MAX_AGE=2s")
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

// E2E-10: готовність відображає стан залежності. Працює getUpdates — healthy; Telegram відмовляє — unhealthy;
// без файлу стану — unhealthy (процес може бути, але нічого не підтверджено).
func TestE2E10_HealthcheckReflectsTelegramAvailability(t *testing.T) {
	hf := filepath.Join(t.TempDir(), "health")
	if code, _ := healthcheck(t, hf); code == 0 {
		t.Fatal("no health file must mean unhealthy")
	}
	b := startBotEnv(t, "HEALTH_FILE="+hf, "HEALTH_MAX_AGE=2s")

	deadline := time.Now().Add(10 * time.Second)
	healthy := false
	for time.Now().Before(deadline) {
		if code, _ := healthcheck(t, hf); code == 0 {
			healthy = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !healthy {
		t.Fatalf("bot with a working Telegram must become healthy\nlogs:\n%s", b.logs.String())
	}

	// Telegram «падає»: усі getUpdates відповідають 500.
	b.fg.SetFault("getUpdates", fakegram.Fault{Mode: "500", Count: 100000})
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if code, out := healthcheck(t, hf); code != 0 {
			if !strings.Contains(out, "unhealthy") {
				t.Fatalf("unexpected healthcheck output: %q", out)
			}
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("bot must become unhealthy when Telegram stops answering")
}

// E2E-11: «bot -selftest» перевіряє токен і Bot API, не друкує токен; хибний токен — код ≠ 0.
func TestE2E11_SelftestChecksTokenAndNeverPrintsIt(t *testing.T) {
	fg := fakegram.New(fakeToken)
	defer fg.Close()
	kb := make([]byte, 32)
	_, _ = rand.Read(kb)
	run := func(token string) (int, string) {
		cmd := exec.Command(botBinary, "-selftest")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "BOT_TOKEN="+token, "MASTER_SECRET_KEY="+hex.EncodeToString(kb), "TELEGRAM_API_URL="+fg.URL())
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		return 0, string(out)
	}
	if code, out := run(fakeToken); code != 0 || !strings.Contains(out, "selftest ok username=fakegram_bot") {
		t.Fatalf("selftest with valid token: %d %q", code, out)
	}
	code, out := run("999999:WRONG_TOKEN_LEAKCHECK")
	if code == 0 {
		t.Fatalf("selftest with wrong token must fail: %q", out)
	}
	if strings.Contains(out, "WRONG_TOKEN_LEAKCHECK") || strings.Contains(out, fakeToken) {
		t.Fatalf("selftest output leaks token: %q", out)
	}
}
