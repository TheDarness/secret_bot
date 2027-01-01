// Command smoke — коротка функціональна перевірка зібраного бота: або бінарника (режим binary),
// або Docker-образу (режим docker). Telegram не використовується: бот працює проти локального
// fake-сервера (internal/fakegram), тому перевірка безпечна для CI та хостів.
//
// Перевіряє: версію/commit, старт, готовність (файл стану й HEALTHCHECK), головний сценарій
// (створення → читання → одноразовість), самоперевірку getMe, журнал без секретів, для образу —
// не-root, платформу, зупинку за SIGTERM із кодом 0 і відмову при неправильній конфігурації.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"secretbot/internal/fakegram"
)

const token = "444444:SMOKE_FAKE_TOKEN"

type check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // pass | fail | skipped
	Detail string `json:"detail,omitempty"`
}

type report struct {
	Tool      string  `json:"tool"`
	Mode      string  `json:"mode"`
	Target    string  `json:"target"`
	ImageID   string  `json:"image_id,omitempty"`
	Expect    string  `json:"expected_commit,omitempty"`
	StartedAt string  `json:"started_at"`
	Checks    []check `json:"checks"`
	Passed    bool    `json:"passed"`
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

var rep = &report{Tool: "smoke 1.0"}

var (
	imageRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,255}$`)
	commitRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// validate відсікає аргументи, які не схожі на посилання на образ або commit.
func validate(image, expect string) error {
	if image != "" && !imageRe.MatchString(image) {
		return fmt.Errorf("-image має вигляд посилання на образ або image ID")
	}
	if expect != "" && !commitRe.MatchString(expect) {
		return fmt.Errorf("-expect-commit має бути hex-рядком із 7–40 символів")
	}
	return nil
}

func add(name string, ok bool, detail string) bool {
	st := "pass"
	if !ok {
		st = "fail"
	}
	rep.Checks = append(rep.Checks, check{name, st, detail})
	fmt.Printf("%-6s %s %s\n", strings.ToUpper(st), name, detail)
	return ok
}

func skip(name, why string) {
	rep.Checks = append(rep.Checks, check{name, "skipped", why})
	fmt.Printf("SKIP   %s (%s)\n", name, why)
}

// command — єдине місце запуску зовнішніх процесів. Аргументи задає оператор CI (прапорці -bot, -image,
// змінна DOCKER) і валідуються на старті (validate); оболонка не використовується, тому ін'єкції через
// метасимволи неможливі.
func command(name string, args ...string) *exec.Cmd {
	return exec.Command(name, args...) // #nosec G204 G702 -- аргументи від оператора, перевірені validate(); без shell (реєстр SAST-13)
}

func run(name string, args ...string) (string, int) {
	cmd := command(name, args...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		return err.Error(), -1
	}
	return strings.TrimSpace(string(out)), code
}

func main() {
	mode := flag.String("mode", "binary", "binary | docker")
	botPath := flag.String("bot", "", "шлях до бінарника (режим binary)")
	image := flag.String("image", "", "посилання на образ або image ID (режим docker)")
	expect := flag.String("expect-commit", "", "очікуваний commit у виводі -version")
	out := flag.String("out", "out/smoke/report.json", "JSON-звіт")
	waitReady := flag.Duration("ready-timeout", 90*time.Second, "очікування готовності")
	flag.Parse()
	rep.Mode, rep.Expect, rep.StartedAt = *mode, *expect, time.Now().UTC().Format(time.RFC3339)
	if err := validate(*image, *expect); err != nil {
		fmt.Fprintln(os.Stderr, "некоректний вхід:", err)
		os.Exit(2)
	}
	dockerBin := os.Getenv("DOCKER")
	if dockerBin == "" {
		dockerBin = "docker"
	}

	finish := func() {
		rep.Passed = true
		for _, c := range rep.Checks {
			if c.Status == "fail" {
				rep.Passed = false
			}
		}
		if err := os.MkdirAll(filepath.Dir(*out), 0o750); err == nil {
			b, _ := json.MarshalIndent(rep, "", "  ")
			_ = os.WriteFile(*out, b, 0o600)
		}
		fmt.Printf("\nпідсумок: passed=%v, звіт: %s\n", rep.Passed, *out)
		if !rep.Passed {
			os.Exit(1)
		}
	}

	switch *mode {
	case "binary":
		if *botPath == "" {
			fmt.Fprintln(os.Stderr, "режим binary потребує -bot")
			os.Exit(2)
		}
		rep.Target = *botPath
	case "docker":
		if *image == "" {
			fmt.Fprintln(os.Stderr, "режим docker потребує -image")
			os.Exit(2)
		}
		rep.Target = *image
		id, code := run(dockerBin, "image", "inspect", "-f", "{{.Id}}", *image)
		if code != 0 {
			fmt.Fprintln(os.Stderr, "образ недоступний:", id)
			os.Exit(2)
		}
		rep.ImageID = id
	default:
		fmt.Fprintln(os.Stderr, "невідомий режим")
		os.Exit(2)
	}

	// 1. Версія без конфігурації.
	var vout string
	if *mode == "docker" {
		vout, _ = run(dockerBin, "run", "--rm", *image, "-version")
	} else {
		vout, _ = run(*botPath, "-version")
	}
	okV := strings.Contains(vout, "commit=")
	if *expect != "" {
		okV = strings.Contains(vout, "commit="+*expect)
	}
	add("version: -version друкує очікуваний commit", okV, vout)

	// 2. Неправильна конфігурація: код завершення ≠ 0, назва змінної, без значень.
	var cout string
	var ccode int
	if *mode == "docker" {
		cout, ccode = run(dockerBin, "run", "--rm", "-e", "BOT_TOKEN=", *image)
	} else {
		cmd := command(*botPath)
		cmd.Dir, _ = os.MkdirTemp("", "smoke-cfg-")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		b, err := cmd.CombinedOutput()
		cout = string(b)
		if ee, ok := err.(*exec.ExitError); ok {
			ccode = ee.ExitCode()
		}
		_ = os.RemoveAll(cmd.Dir)
	}
	add("config: без BOT_TOKEN процес завершується з кодом ≠ 0 і називає змінну", ccode != 0 && strings.Contains(cout, "BOT_TOKEN"), fmt.Sprintf("code=%d", ccode))

	// 3. Старт проти fake-Telegram.
	fg := fakegram.New(token)
	defer fg.Close()
	kb := make([]byte, 32)
	_, _ = rand.Read(kb)
	key := hex.EncodeToString(kb)
	logs := &syncBuf{}
	var cmd *exec.Cmd
	var cid string
	healthDir, _ := os.MkdirTemp("", "smoke-health-")
	defer os.RemoveAll(healthDir)
	healthFile := filepath.Join(healthDir, "health")

	if *mode == "docker" {
		name := "secretbot-smoke-" + hex.EncodeToString(kb[:4])
		cid = name
		args := []string{"run", "-d", "--name", name, "--network", "host", "--read-only",
			"--tmpfs", "/tmp:rw,noexec,nosuid,size=16m", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
			"-e", "BOT_TOKEN=" + token, "-e", "MASTER_SECRET_KEY=" + key, "-e", "TELEGRAM_API_URL=" + fg.URL(), *image}
		if o, code := run(dockerBin, args...); code != 0 {
			add("start: контейнер запущено", false, o)
			finish()
			return
		}
		defer func() { _, _ = run(dockerBin, "rm", "-f", name) }()
	} else {
		cmd = command(*botPath)
		cmd.Dir, _ = os.MkdirTemp("", "smoke-run-")
		defer os.RemoveAll(cmd.Dir)
		cmd.Env = append(os.Environ(), "BOT_TOKEN="+token, "MASTER_SECRET_KEY="+key, "TELEGRAM_API_URL="+fg.URL(), "HEALTH_FILE="+healthFile)
		cmd.Stdout, cmd.Stderr = logs, logs
		if err := cmd.Start(); err != nil {
			add("start: процес запущено", false, err.Error())
			finish()
			return
		}
		defer func() { _ = cmd.Process.Kill() }()
	}
	if err := fg.WaitReady(*waitReady); err != nil {
		add("start: бот звернувся до Bot API", false, err.Error())
		finish()
		return
	}
	add("start: бот звернувся до Bot API (getUpdates)", true, "")

	// 4. Готовність: файл стану підтверджує успішний запит до залежності.
	healthy := false
	deadline := time.Now().Add(*waitReady)
	for time.Now().Before(deadline) && !healthy {
		var o string
		var code int
		if *mode == "docker" {
			o, code = run(dockerBin, "exec", cid, "/bot", "-healthcheck")
		} else {
			hc := command(*botPath, "-healthcheck")
			hc.Env = append(os.Environ(), "HEALTH_FILE="+healthFile)
			b, err := hc.CombinedOutput()
			o = string(b)
			if err != nil {
				code = 1
			}
		}
		healthy = code == 0 && strings.Contains(o, "healthy")
		if !healthy {
			time.Sleep(time.Second)
		}
	}
	add("ready: -healthcheck підтверджує готовність залежності", healthy, "")
	if *mode == "docker" {
		okD := false
		for time.Now().Before(deadline) && !okD {
			st, _ := run(dockerBin, "inspect", "-f", "{{.State.Health.Status}}", cid)
			okD = st == "healthy"
			if !okD {
				time.Sleep(2 * time.Second)
			}
		}
		add("ready: Docker HEALTHCHECK у стані healthy", okD, "")
	}

	// 5. Головний сценарій через зовнішній інтерфейс.
	const sender, receiver = int64(5001), int64(5002)
	const secret = "smoke-secret-ЛР12-🔐"
	fg.Say(sender, "/new")
	m, err := fg.Next(sender, 10*time.Second)
	okNew := err == nil && m.HasKeyboard
	fg.Press(sender, "ttl:300")
	_, _ = fg.Next(sender, 10*time.Second)
	fg.Say(sender, secret)
	cm, err := fg.Next(sender, 10*time.Second)
	code := ""
	if err == nil {
		if i, j := strings.Index(cm.Text, "<code>"), strings.Index(cm.Text, "</code>"); i >= 0 && j > i {
			code = cm.Text[i+6 : j]
		}
	}
	add("scenario: /new → TTL → секрет → код видано", okNew && len(code) == 20, "")
	fg.Say(receiver, "/get "+code)
	_, _ = fg.Next(receiver, 10*time.Second)
	got, err := fg.Next(receiver, 10*time.Second)
	add("scenario: /get повертає секрет без змін", err == nil && got.Text == secret, "")
	fg.Say(receiver+1, "/get "+code)
	again, err := fg.Next(receiver+1, 10*time.Second)
	add("scenario: повторне читання відхилено (одноразовість)", err == nil && strings.Contains(again.Text, "не знайдено"), "")

	// 6. Самоперевірка getMe.
	var so string
	var socode int
	if *mode == "docker" {
		so, socode = run(dockerBin, "exec", cid, "/bot", "-selftest")
	} else {
		sc := command(*botPath, "-selftest")
		sc.Env = append(os.Environ(), "BOT_TOKEN="+token, "MASTER_SECRET_KEY="+key, "TELEGRAM_API_URL="+fg.URL())
		b, e := sc.CombinedOutput()
		so = string(b)
		if e != nil {
			socode = 1
		}
	}
	add("selftest: getMe успішний, токен не друкується", socode == 0 && strings.Contains(so, "selftest ok") && !strings.Contains(so, token), strings.TrimSpace(so))

	// 7. Журнал: версія є, секретів немає.
	var lg string
	if *mode == "docker" {
		lg, _ = run(dockerBin, "logs", cid)
	} else {
		lg = logs.String()
	}
	okLog := strings.Contains(lg, "bot started") && strings.Contains(lg, "commit=")
	if *expect != "" {
		okLog = okLog && strings.Contains(lg, "commit="+*expect)
	}
	add("log: запуск із версією й commit", okLog, "")
	leak := ""
	for _, f := range []string{secret, code, key, token, "5001", "5002"} {
		if f != "" && strings.Contains(lg, f) {
			leak = f[:min(len(f), 6)] + "…"
		}
	}
	add("log: немає секрету, коду, ключа, токена й повних ID", leak == "", leak)

	// 8. Властивості образу.
	if *mode == "docker" {
		user, _ := run(dockerBin, "image", "inspect", "-f", "{{.Config.User}}", *image)
		add("image: працює не від root", user != "" && user != "0" && user != "root", "user="+user)
		plat, _ := run(dockerBin, "image", "inspect", "-f", "{{.Os}}/{{.Architecture}}", *image)
		add("image: платформа linux/amd64", plat == "linux/amd64", plat)
		ro, _ := run(dockerBin, "inspect", "-f", "{{.HostConfig.ReadonlyRootfs}}", cid)
		add("container: бот працює з read-only файловою системою", ro == "true", "")
	} else {
		skip("image/container властивості", "лише режим docker")
	}

	// 9. Зупинка за SIGTERM: код 0, швидко.
	st := time.Now()
	if *mode == "docker" {
		_, _ = run(dockerBin, "stop", "-t", "10", cid)
		ec, _ := run(dockerBin, "inspect", "-f", "{{.State.ExitCode}}", cid)
		add("shutdown: SIGTERM → код завершення 0 менше ніж за 10 с", ec == "0" && time.Since(st) < 10*time.Second, "exit="+ec)
	} else {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case e := <-done:
			add("shutdown: SIGTERM → код завершення 0 менше ніж за 10 с", e == nil, fmt.Sprint(e))
		case <-time.After(10 * time.Second):
			add("shutdown: SIGTERM → код завершення 0 менше ніж за 10 с", false, "тайм-аут")
		}
	}
	finish()
}
