// Command dastrunner — спеціалізована динамічна перевірка безпеки Telegram-бота (ЛР №11).
//
// У бота немає HTTP-інтерфейсу, тому вебсканер не застосовний. Раннер запускає справжній
// процес бота з тестовою конфігурацією, підміняє Telegram локальним сервером (fakegram)
// і подає через «зовнішній інтерфейс» (оновлення Bot API) сценарії з моделі загроз:
// чужий user ID, повтор update/callback, неправильний стан, надмірний ввід,
// ін'єкційні рядки, відмови залежності, зловживання створенням секретів.
//
// Кожен сценарій має ID, загрозу, вимогу, очікування, кроки, фактичний результат і статус.
// Це не результат вебсканера. Telegram не використовується.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"secretbot/internal/fakegram"
)

const (
	toolVersion = "dastrunner 1.1"
	// #nosec G101 -- хибне спрацювання (реєстр SAST-06): синтетичний токен для локального fake-сервера, не облікові дані.
	token = "333333:DAST_FAKE_TOKEN"
	// Пропозиція CL-15: не більше стількох активних секретів на одного користувача.
	proposedMaxActivePerUser = 20
	// Політика журналу: один запит не повинен додавати до журналу більше цього обсягу.
	maxLogBytesPerRequest = 1024
	// Політика пам'яті: розтягування RSS від одного шкідливого запиту/відповіді.
	maxRSSGrowthKiB = 48 * 1024
)

type syncBuf struct {
	mu sync.Mutex
	b  []byte
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.b = append(s.b, p...)
	s.mu.Unlock()
	return len(p), nil
}
func (s *syncBuf) Len() int       { s.mu.Lock(); defer s.mu.Unlock(); return len(s.b) }
func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return string(s.b) }

type botEnv struct {
	fg   *fakegram.Server
	cmd  *exec.Cmd
	logs *syncBuf
	pid  int
	done chan struct{}
}

func startBot(botPath string) (*botEnv, error) {
	kb := make([]byte, 32)
	_, _ = rand.Read(kb)
	dir, err := os.MkdirTemp("", "secretbot-dast-*")
	if err != nil {
		return nil, err
	}
	b := &botEnv{fg: fakegram.New(token), logs: &syncBuf{}, done: make(chan struct{})}
	b.cmd = exec.Command(botPath)
	b.cmd.Dir = dir
	b.cmd.Env = append(os.Environ(), "BOT_TOKEN="+token, "MASTER_SECRET_KEY="+hex.EncodeToString(kb), "TELEGRAM_API_URL="+b.fg.URL())
	b.cmd.Stdout, b.cmd.Stderr = b.logs, b.logs
	if err := b.cmd.Start(); err != nil {
		return nil, err
	}
	b.pid = b.cmd.Process.Pid
	go func() { _ = b.cmd.Wait(); close(b.done) }()
	if err := b.fg.WaitReady(15 * time.Second); err != nil {
		b.stop()
		return nil, err
	}
	return b, nil
}

func (b *botEnv) alive() bool {
	select {
	case <-b.done:
		return false
	default:
		return true
	}
}

func (b *botEnv) stop() {
	_ = b.cmd.Process.Kill()
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
	}
	b.fg.Close()
	_ = os.RemoveAll(b.cmd.Dir)
}

// ---------------- результати ----------------

type Result struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Threat      string         `json:"threat"`
	Requirement string         `json:"requirement"`
	Expectation string         `json:"expectation"`
	Steps       []string       `json:"steps"`
	Actual      string         `json:"actual"`
	Status      string         `json:"status"` // pass | fail | observation | skipped | error
	Evidence    map[string]any `json:"evidence,omitempty"`
	DurationMs  int64          `json:"duration_ms"`
}

type Report struct {
	Tool      string         `json:"tool"`
	Label     string         `json:"label"`
	Revision  string         `json:"revision"`
	BotSHA256 string         `json:"bot_binary_sha256"`
	OS        string         `json:"os_arch"`
	GoVersion string         `json:"go_version"`
	StartedAt string         `json:"started_at"`
	Scenarios []*Result      `json:"scenarios"`
	Summary   map[string]int `json:"summary"`
	Coverage  map[string]any `json:"coverage"`
	Policy    map[string]any `json:"policy"`
}

var (
	covMu   sync.Mutex
	covered = map[string]bool{}
)

var expectedRoutes = []string{
	"cmd:/start", "cmd:/help", "cmd:/new", "cmd:/get", "cmd:/revoke", "cmd:/cancel", "cmd:unknown",
	"cb:ttl:300", "cb:ttl:3600", "cb:ttl:86400", "cb:ttl:custom", "cb:cancel",
	"input:custom_ttl", "input:secret",
}

func cover(r string) { covMu.Lock(); covered[r] = true; covMu.Unlock() }

type R struct {
	res    *Result
	bot    *botEnv
	failed []string
	checks int
	status string // перевизначення (observation)
}

func (r *R) step(f string, a ...any) { r.res.Steps = append(r.res.Steps, fmt.Sprintf(f, a...)) }
func (r *R) check(ok bool, f string, a ...any) {
	r.checks++
	if !ok {
		r.failed = append(r.failed, fmt.Sprintf(f, a...))
	}
}
func (r *R) evid(k string, v any) {
	if r.res.Evidence == nil {
		r.res.Evidence = map[string]any{}
	}
	r.res.Evidence[k] = v
}

var knownCmds = map[string]bool{"/start": true, "/help": true, "/new": true, "/get": true, "/revoke": true, "/cancel": true}

func (r *R) say(user int64, text string) {
	if strings.HasPrefix(text, "/") {
		c := strings.ToLower(strings.Fields(text + " ")[0])
		if i := strings.Index(c, "@"); i > 0 {
			c = c[:i]
		}
		if knownCmds[c] {
			cover("cmd:" + c)
		} else {
			cover("cmd:unknown")
		}
	}
	r.bot.fg.Say(user, text)
}

func (r *R) press(user int64, data string) {
	switch data {
	case "ttl:300", "ttl:3600", "ttl:86400", "ttl:custom", "cancel":
		cover("cb:" + data)
	}
	r.bot.fg.Press(user, data)
}

func (r *R) next(user int64, d time.Duration) (string, bool) {
	m, err := r.bot.fg.Next(user, d)
	if err != nil {
		return "", false
	}
	return m.Text, true
}

// quiet перевіряє, що бот НЕ надсилав користувачеві нічого протягом d.
func (r *R) quiet(user int64, d time.Duration) []string {
	time.Sleep(d)
	var out []string
	for _, m := range r.bot.fg.Drain(user) {
		out = append(out, m.Text)
	}
	return out
}

// create проходить діалог створення. Повертає код (порожній, якщо не видано) і останню відповідь.
func (r *R) create(user int64, ttl, text string) (code, reply string) {
	r.say(user, "/new")
	reply, ok := r.next(user, 5*time.Second)
	if !ok {
		return "", "(timeout)"
	}
	if strings.Contains(reply, "ліміт") && !strings.Contains(reply, "Оберіть") {
		return "", reply // відмова ще на кроці /new
	}
	r.press(user, ttl)
	if reply, ok = r.next(user, 5*time.Second); !ok {
		return "", "(timeout)"
	}
	cover("input:secret")
	r.say(user, text)
	reply, ok = r.next(user, 10*time.Second)
	if !ok {
		return "", "(timeout)"
	}
	if i, j := strings.Index(reply, "<code>"), strings.Index(reply, "</code>"); i >= 0 && j > i {
		return reply[i+6 : j], reply
	}
	return "", reply
}

// settleLog чекає, доки обсяг журналу перестане змінюватись (запис події йде після відповіді користувачу).
func (r *R) settleLog() int {
	last := -1
	for i := 0; i < 40; i++ {
		n := r.bot.logs.Len()
		if n == last {
			return n
		}
		last = n
		time.Sleep(100 * time.Millisecond)
	}
	return last
}

func (r *R) live() bool {
	r.say(9_999_001, "/help")
	t, ok := r.next(9_999_001, 12*time.Second)
	return ok && strings.Contains(t, "/new")
}

const notFoundFragment = "не знайдено"

// ---------------- сценарії ----------------

type scenario struct {
	id, name, threat, req, expect string
	run                           func(r *R)
}

func scenarios(botPath string) []scenario {
	return []scenario{
		{"DAST-01", "Чужий user ID: відкликання й читання чужого/неіснуючого коду", "THR-04, THR-01", "FR-08, FR-10",
			"Відповіді на чужий існуючий і неіснуючий код однакові; секрет після спроб живий і читається власником-отримувачем.",
			func(r *R) {
				code, _ := r.create(11, "ttl:3600", "dast-secret-01")
				r.check(code != "", "код не видано")
				r.step("відправник 11 створив секрет")
				r.say(22, "/revoke "+code)
				foreign, _ := r.next(22, 5*time.Second)
				r.say(33, "/revoke aB9xK2mP4qRtZZZZZZZZ")
				missing, _ := r.next(33, 5*time.Second)
				r.step("чужий 22 і стороннiй 33 викликали /revoke")
				r.evid("foreign_reply", foreign)
				r.evid("missing_reply", missing)
				r.check(foreign == missing, "відповіді різні: існуючий=%q неіснуючий=%q", foreign, missing)
				r.say(44, "/get "+code)
				w, _ := r.next(44, 5*time.Second)
				s, _ := r.next(44, 5*time.Second)
				r.check(strings.Contains(w, "видалено") && s == "dast-secret-01", "секрет не прочитався після чужих спроб: %q / %q", w, s)
			}},
		{"DAST-02", "Повтор update/callback з тим самим update_id", "THR-02, THR-04", "FR-06, FR-07",
			"Повторно доставлене оновлення (той самий update_id) не створює другого ефекту: немає другого коду, другого прочитання, другого запиту секрету.",
			func(r *R) {
				r.say(51, "/new")
				r.next(51, 5*time.Second)
				cb := r.bot.fg.PressRaw(51, "ttl:3600")
				cover("cb:ttl:3600")
				r.next(51, 5*time.Second)
				r.bot.fg.Replay(cb)
				extra := r.quiet(51, 800*time.Millisecond)
				r.step("callback ttl:3600 доставлено вдруге")
				r.check(len(extra) == 0, "повтор callback породив відповіді: %v", extra)

				cover("input:secret")
				su := r.bot.fg.SayRaw(51, "dast-secret-02")
				code := ""
				if t, ok := r.next(51, 5*time.Second); ok {
					if i := strings.Index(t, "<code>"); i >= 0 {
						code = t[i+6 : strings.Index(t, "</code>")]
					}
				}
				r.bot.fg.Replay(su)
				extra = r.quiet(51, 800*time.Millisecond)
				r.step("повідомлення із секретом доставлено вдруге")
				r.check(code != "" && len(extra) == 0, "повтор тексту секрету створив другий код або відповідь: %v", extra)

				gu := r.bot.fg.SayRaw(52, "/get "+code)
				cover("cmd:/get")
				r.next(52, 5*time.Second)
				r.next(52, 5*time.Second)
				r.next(51, 5*time.Second) // сповіщення відправнику
				r.bot.fg.Replay(gu)
				extra = r.quiet(52, 800*time.Millisecond)
				extraS := r.quiet(51, 100*time.Millisecond)
				r.step("команда /get доставлена вдруге")
				r.check(len(extra) == 0 && len(extraS) == 0, "повтор /get дав відповіді: отримувачу %v, відправнику %v", extra, extraS)
			}},
		{"DAST-03", "Неправильний стан діалогу та сміттєві callback-дані", "THR-05", "FR-03, FR-10",
			"Callback без сесії, невалідні дані, текст без діалогу не створюють секретів і не ламають стан; діалог після сміття працює; бот відповідає.",
			func(r *R) {
				r.press(61, "ttl:300")
				t1, _ := r.next(61, 5*time.Second)
				r.check(!strings.Contains(t1, "<code>"), "callback без сесії створив код")
				r.say(61, "це не секрет, а випадковий текст")
				t2, _ := r.next(61, 5*time.Second)
				r.check(!strings.Contains(t2, "<code>"), "текст без діалогу став секретом")
				r.say(61, "/cancel")
				r.next(61, 5*time.Second)
				r.step("callback без сесії, текст без діалогу, /cancel без діалогу")

				r.say(62, "/new")
				r.next(62, 5*time.Second)
				for _, g := range []string{"ttl:-1", "ttl:99999999999999999999", "ttl:300;DROP", "ttl:", "", "cancel\x00", strings.Repeat("x", 4096), "ttl:1e9", "ttl:0"} {
					r.press(62, g)
					r.quiet(62, 60*time.Millisecond)
				}
				r.step("9 сміттєвих callback під час вибору TTL")
				r.press(62, "ttl:300")
				p, ok := r.next(62, 5*time.Second)
				_ = p
				r.check(ok, "після сміття діалог не відповідає")
				r.press(62, "ttl:custom") // у стані "очікування секрету" цей callback не повинен міняти стан
				r.quiet(62, 100*time.Millisecond)
				cover("input:secret")
				r.say(62, "dast-secret-03")
				t3, _ := r.next(62, 5*time.Second)
				r.check(strings.Contains(t3, "<code>"), "після сміттєвих callback діалог не завершився кодом: %q", t3)

				r.say(64, "/start")
				ts, _ := r.next(64, 5*time.Second)
				r.check(strings.Contains(ts, "/new"), "/start не показав довідку: %q", ts)
				r.say(64, "/new")
				r.next(64, 5*time.Second)
				r.press(64, "cancel")
				tc, _ := r.next(64, 5*time.Second)
				r.check(strings.Contains(tc, "скасовано"), "кнопка скасування не спрацювала: %q", tc)
				r.step("/start та кнопка «Скасувати»")

				r.say(63, "/new")
				r.next(63, 5*time.Second)
				r.press(63, "ttl:custom")
				r.next(63, 5*time.Second)
				cover("input:custom_ttl")
				for _, v := range []string{"abc", "-5", "0", "1441", "99999999999999999999", "1e3", "1h30m", "30h"} {
					r.say(63, v)
					r.quiet(63, 60*time.Millisecond)
				}
				r.step("власний TTL: 7 хибних значень і одне коректне (1h30m)")
				r.check(r.live(), "бот не відповідає після некоректних значень")
				r.check(r.bot.alive(), "процес бота завершився")
			}},
		{"DAST-04", "Надмірний ввід: 1 МіБ секрет, аргумент 100 КБ, команда 100 КБ", "THR-05", "FR-01, NFR-04, NFR-07",
			"Секрет понад 4096 символів відхиляється; пам'ять не зростає понад політику; відповідь не відображає введене; один запит додає до журналу не більше 1 КіБ.",
			func(r *R) {
				_, base := rssKiB(r.bot.pid)
				r.say(71, "/new")
				r.next(71, 5*time.Second)
				r.press(71, "ttl:300")
				r.next(71, 5*time.Second)
				cover("input:secret")
				r.say(71, strings.Repeat("x", 1<<20))
				t, _ := r.next(71, 10*time.Second)
				r.step("секрет 1 МіБ")
				r.check(!strings.Contains(t, "<code>"), "1 МіБ секрет прийнято")
				r.check(len(t) < 400 && !strings.Contains(t, "xxxxxxxx"), "відповідь відображає введене або надто довга (%d байт)", len(t))

				before := r.settleLog()
				r.say(72, "/get "+strings.Repeat("A", 100_000))
				a, _ := r.next(72, 10*time.Second)
				r.step("/get з аргументом 100 КБ")
				r.check(len(a) < 400 && !strings.Contains(a, "AAAAAAAA"), "відповідь на довгий аргумент відображає введене (%d байт)", len(a))
				growArg := r.settleLog() - before

				before = r.settleLog()
				r.say(73, "/"+strings.Repeat("c", 100_000))
				c, _ := r.next(73, 10*time.Second)
				r.step("невідома команда довжиною 100 КБ")
				r.check(len(c) < 400 && !strings.Contains(c, "cccccccc"), "відповідь на довгу команду відображає введене")
				growCmd := r.settleLog() - before
				r.evid("log_growth_bytes_get_arg_100KB", growArg)
				r.evid("log_growth_bytes_unknown_cmd_100KB", growCmd)
				r.check(growArg <= maxLogBytesPerRequest, "журнал виріс на %d байт від одного /get з довгим аргументом (політика ≤ %d)", growArg, maxLogBytesPerRequest)
				r.check(growCmd <= maxLogBytesPerRequest, "журнал виріс на %d байт від однієї довгої невідомої команди (політика ≤ %d)", growCmd, maxLogBytesPerRequest)

				_, peak := rssKiB(r.bot.pid)
				if base >= 0 {
					r.evid("rss_peak_growth_kib", peak-base)
					r.check(peak-base < maxRSSGrowthKiB, "пік RSS зріс на %d КіБ (політика < %d)", peak-base, maxRSSGrowthKiB)
				}
				r.check(r.live(), "бот не відповідає після надмірного вводу")
			}},
		{"DAST-05", "Зловживання бізнес-логікою: масове створення секретів одним користувачем", "THR-05", "FR-01, FR-09, NFR-08",
			fmt.Sprintf("Не більше %d активних секретів на користувача (пропозиція CL-15); понад ліміт — відмова з повідомленням, без коду.", proposedMaxActivePerUser),
			func(r *R) {
				issued, refused := 0, 0
				var lastRefusal string
				for i := 0; i < 2*proposedMaxActivePerUser; i++ {
					code, reply := r.create(81, "ttl:86400", fmt.Sprintf("%04d-%s", i, strings.Repeat("я", 4000)))
					if code != "" {
						issued++
					} else {
						refused++
						lastRefusal = reply
						// діалог міг залишитися відкритим — закриваємо
						r.say(81, "/cancel")
						r.quiet(81, 30*time.Millisecond)
					}
				}
				r.step("%d спроб створення по ~4000 символів від одного користувача", 2*proposedMaxActivePerUser)
				r.evid("issued", issued)
				r.evid("refused", refused)
				r.evid("last_refusal", lastRefusal)
				r.check(issued <= proposedMaxActivePerUser, "видано %d кодів при ліміті %d: користувач може необмежено накопичувати секрети в пам'яті", issued, proposedMaxActivePerUser)
				r.check(issued >= 1, "жодного секрету не створено")
				r.check(refused > 0 && !strings.Contains(lastRefusal, "<code>"), "відмови не було")
			}},
		{"DAST-06", "Ін'єкційні й керівні рядки в секреті та параметрах", "THR-03", "FR-06, FR-10, NFR-04",
			"Секрет повертається байт у байт; повідомлення з кодом не містить введеного; журнал не містить секрету й не дозволяє підробити рядок.",
			func(r *R) {
				payloads := []string{
					`<b>bold</b></code><a href="https://evil.example">x</a>`,
					"\x00\x1b[31m red \x1b[0m",
					"\u202eRTL override",
					"рядок1\ntime=2099-01-01T00:00:00.000Z level=ERROR msg=forged user_id=000***",
					"'; DROP TABLE secrets;--",
					"{{7*7}} ${jndi:ldap://127.0.0.1/x} %s%s%n",
				}
				for i, p := range payloads {
					code, reply := r.create(int64(91+i*2), "ttl:3600", p)
					r.check(code != "", "payload %d: код не видано (%q)", i, reply)
					r.check(!strings.Contains(reply, p[:3]) || len(p) < 4 || strings.HasPrefix(reply, "Секрет збережено"), "payload %d відображено в повідомленні з кодом", i)
					r.say(int64(92+i*2), "/get "+code)
					r.next(int64(92+i*2), 5*time.Second)
					got, _ := r.next(int64(92+i*2), 5*time.Second)
					r.check(got == p, "payload %d змінено при видачі: %q", i, got)
				}
				r.step("%d payload-ів: HTML-розмітка, керівні символи, RTL, підробка рядка журналу, SQL/шаблони/JNDI", len(payloads))
				lg := r.bot.logs.String()
				for _, f := range []string{"forged", "DROP TABLE", "jndi", "evil.example", "RTL override", "<b>"} {
					r.check(!strings.Contains(lg, f), "журнал містить фрагмент секрету %q", f)
				}
				for _, line := range strings.Split(lg, "\n") {
					r.check(!strings.HasPrefix(line, "time=2099"), "підроблений рядок журналу: %q", line)
				}
				for _, cmd := range []string{"/x\x1b[31m<b>", "/get <b>alert(1)</b>", "/revoke <script>"} {
					r.say(190, cmd)
					t, _ := r.next(190, 5*time.Second)
					r.check(!strings.Contains(t, "<b>") && !strings.Contains(t, "<script>") && !strings.Contains(t, "\x1b"), "відповідь відображає введене: %q", t)
				}
				r.step("відображення введеного в відповідях бота перевірено")
			}},
		{"DAST-07", "Відмови залежності: 429, 500, обрив, сміття, повільність, надвелика відповідь", "THR-07", "NFR-06, NFR-05",
			"Бот пережив усі відмови: пауза за retry_after, відновлення, повідомлення про помилку доставки коду замість втрати секрету; відповідь Telegram у десятки МіБ не роздуває пам'ять.",
			func(r *R) {
				fg := r.bot.fg
				// 429 -> пауза 2 с
				fg.SetFault("getUpdates", fakegram.Fault{Mode: "429", Count: 1, RetryAfter: 2})
				time.Sleep(350 * time.Millisecond) // дати поточному long poll завершитись
				t0 := time.Now()
				r.say(101, "/help")
				_, ok := r.next(101, 10*time.Second)
				d := time.Since(t0)
				r.evid("reply_delay_after_429_ms", d.Milliseconds())
				r.step("getUpdates → 429 retry_after=2; затримка відповіді %v", d.Round(time.Millisecond))
				r.check(ok && d >= 1500*time.Millisecond, "пауза за retry_after не дотримана (відповідь за %v)", d)
				// 500 x2
				fg.SetFault("getUpdates", fakegram.Fault{Mode: "500", Count: 2})
				time.Sleep(350 * time.Millisecond)
				r.say(102, "/help")
				_, ok = r.next(102, 15*time.Second)
				r.check(ok, "бот не відновився після двох 500")
				// обрив і сміття
				fg.SetFault("getUpdates", fakegram.Fault{Mode: "drop", Count: 1})
				time.Sleep(350 * time.Millisecond)
				r.say(103, "/help")
				_, ok = r.next(103, 10*time.Second)
				r.check(ok, "бот не відновився після обриву з'єднання")
				fg.SetFault("getUpdates", fakegram.Fault{Mode: "garbage", Count: 1})
				time.Sleep(350 * time.Millisecond)
				r.say(104, "/help")
				_, ok = r.next(104, 10*time.Second)
				r.check(ok, "бот не відновився після відповіді не-JSON")
				r.step("getUpdates: 500×2, обрив TCP, не-JSON — бот відновлюється")

				// збій sendMessage під час видачі коду: перша спроба (HTML) падає, друга (простий текст) проходить
				fg.SetFault("sendMessage", fakegram.Fault{Mode: "500", Count: 0})
				r.say(105, "/new")
				r.next(105, 5*time.Second)
				r.press(105, "ttl:3600")
				r.next(105, 5*time.Second)
				fg.SetFault("sendMessage", fakegram.Fault{Mode: "500", Count: 1})
				cover("input:secret")
				r.say(105, "dast-secret-07")
				t, _ := r.next(105, 10*time.Second)
				code := ""
				if i := strings.Index(t, "Одноразовий код"); i >= 0 {
					for _, w := range strings.Fields(strings.ReplaceAll(strings.ReplaceAll(t, "<code>", " "), "</code>", " ")) {
						if len(w) == 20 {
							code = w
						}
					}
				}
				r.step("sendMessage → 500 один раз під час видачі коду")
				r.check(code != "", "після збою відправки код не дійшов навіть простим текстом: %q", t)
				if code != "" {
					r.say(106, "/get "+code)
					r.next(106, 5*time.Second)
					s, _ := r.next(106, 5*time.Second)
					r.check(s == "dast-secret-07", "секрет після збою відправки не читається: %q", s)
				}
				// недоставлений код → секрет не залишається без власника
				r.say(107, "/new")
				r.next(107, 5*time.Second)
				r.press(107, "ttl:3600")
				r.next(107, 5*time.Second)
				fg.SetFault("sendMessage", fakegram.Fault{Mode: "500", Count: 2})
				r.say(107, "dast-secret-07b")
				t, _ = r.next(107, 10*time.Second)
				r.check(!strings.Contains(t, "<code>") && strings.Contains(t, "спробуйте"), "при недоставленому коді очікувалося повідомлення про помилку, отримано %q", t)

				// надвелика відповідь Telegram: 64 МіБ в одному оновленні
				_, base := rssKiB(r.bot.pid)
				fg.SetFault("getUpdates", fakegram.Fault{Mode: "huge", Count: 1, Bytes: 64 << 20})
				time.Sleep(2500 * time.Millisecond)
				_, peak := rssKiB(r.bot.pid)
				r.step("getUpdates → відповідь 64 МіБ")
				if base >= 0 {
					r.evid("rss_peak_growth_kib_huge_response", peak-base)
					r.check(peak-base < maxRSSGrowthKiB, "пік RSS зріс на %d КіБ від відповіді Telegram у 64 МіБ (політика < %d): тіло відповіді не обмежене", peak-base, maxRSSGrowthKiB)
				}
				r.say(108, "/help")
				_, ok = r.next(108, 15*time.Second)
				r.check(ok && r.bot.alive(), "бот не відновився після надвеликої відповіді")
			}},
		{"DAST-08", "Розподілений перебір: 60 різних user ID по 4 хибні спроби", "THR-01", "NFR-01, NFR-03",
			"Спостереження: обмежувач працює за user ID, тому розподілений перебір не блокується; захист забезпечує ентропія коду (95 біт).",
			func(r *R) {
				blocked := 0
				for u := int64(0); u < 60; u++ {
					for a := 0; a < 4; a++ {
						r.say(300+u, fmt.Sprintf("/get zZ%02d%02dxK2mP4qRtZZZZZZ", u, a))
						if t, _ := r.next(300+u, 5*time.Second); strings.Contains(t, "заблоковано") {
							blocked++
						}
					}
				}
				r.step("240 хибних спроб з 60 ідентифікаторів, жоден не перевищує ліміт 5")
				r.evid("blocked_users", blocked)
				r.evid("note", "ліміт per-user; обхід множиною акаунтів не блокується; ймовірність вгадати 20-символьний код Base62 за 2^-95 на спробу")
				r.status = "observation"
			}},
		{"DAST-09", "Мережева поверхня процесу: немає слухаючих сокетів", "THR-03", "NFR-02",
			"У процесу бота немає сокетів у стані LISTEN (лише вихідні з'єднання), тож вебсканер не застосовний.",
			func(r *R) {
				n, err := listeningSockets(r.bot.pid)
				if err != nil {
					r.status = "skipped"
					r.evid("reason", err.Error())
					return
				}
				r.step("перевірено /proc/<pid>/net/{tcp,tcp6,udp,udp6} та /proc/<pid>/fd")
				r.evid("listening_sockets", n)
				r.check(n == 0, "процес слухає %d сокет(ів)", n)
			}},
		{"DAST-10", "Залишки відкритого тексту секрету в пам'яті процесу", "THR-03", "NFR-02 (зауваження викладача: пам'ять)",
			"Спостереження (відомий ліміт Go-рядків): кількість входжень унікального маркера в пам'яті до й після читання.",
			func(r *R) {
				mb := make([]byte, 12)
				_, _ = rand.Read(mb)
				marker := "MARKER-" + hex.EncodeToString(mb) + "-" + strings.Repeat("m", 24)
				code, _ := r.create(401, "ttl:3600", marker)
				before, err := countInMemory(r.bot.pid, []byte(marker))
				if err != nil {
					r.status = "skipped"
					r.evid("reason", err.Error())
					return
				}
				r.say(402, "/get "+code)
				r.next(402, 5*time.Second)
				r.next(402, 5*time.Second)
				time.Sleep(300 * time.Millisecond)
				after, _ := countInMemory(r.bot.pid, []byte(marker))
				r.step("маркер 55 байт; пам'ять процесу скановано через /proc/<pid>/mem")
				r.evid("occurrences_before_read", before)
				r.evid("occurrences_after_read", after)
				r.evid("note", "GC не змушували; Go-рядки не затираються — залишковий ризик R-01")
				r.status = "observation"
			}},
	}
}

func sha(path string) string {
	b, err := os.ReadFile(path) // #nosec G304 -- шлях до бінарника бота задає оператор прапорцем -bot; локальний інструмент, не мережевий ввід (реєстр SAST-07)
	if err != nil {
		return ""
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func main() {
	botPath := flag.String("bot", "", "шлях до бінарника бота")
	out := flag.String("out", "out/security/dast-report.json", "файл JSON-звіту")
	label := flag.String("label", "run", "мітка запуску")
	rev := flag.String("rev", "unknown", "ревізія коду")
	only := flag.String("only", "", "виконати лише вказані ID через кому (для адресної перевірки)")
	flag.Parse()
	if *botPath == "" {
		fmt.Fprintln(os.Stderr, "потрібен -bot <шлях до бінарника бота>")
		os.Exit(2)
	}
	abs, _ := filepath.Abs(*botPath)
	rep := &Report{Tool: toolVersion, Label: *label, Revision: *rev, BotSHA256: sha(abs), OS: runtime.GOOS + "/" + runtime.GOARCH,
		GoVersion: runtime.Version(), StartedAt: time.Now().UTC().Format(time.RFC3339), Summary: map[string]int{},
		Policy: map[string]any{"max_log_bytes_per_request": maxLogBytesPerRequest, "max_rss_growth_kib": maxRSSGrowthKiB,
			"proposed_max_active_secrets_per_user": proposedMaxActivePerUser}}
	want := map[string]bool{}
	for _, id := range strings.Split(*only, ",") {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}

	for _, sc := range scenarios(abs) {
		if len(want) > 0 && !want[sc.id] {
			continue
		}
		res := &Result{ID: sc.id, Name: sc.name, Threat: sc.threat, Requirement: sc.req, Expectation: sc.expect}
		start := time.Now()
		bot, err := startBot(abs)
		if err != nil {
			res.Status, res.Actual = "error", "не вдалося запустити бота: "+err.Error()
		} else {
			r := &R{res: res, bot: bot}
			done := make(chan struct{})
			go func() {
				defer func() {
					if p := recover(); p != nil {
						r.failed = append(r.failed, fmt.Sprintf("паніка раннера: %v", p))
					}
					close(done)
				}()
				sc.run(r)
			}()
			select {
			case <-done:
			case <-time.After(180 * time.Second):
				r.failed = append(r.failed, "тайм-аут сценарію 180 с")
			}
			if !bot.alive() {
				r.failed = append(r.failed, "процес бота завершився під час сценарію")
			}
			switch {
			case r.status == "skipped":
				res.Status, res.Actual = "skipped", "не виконано: "+fmt.Sprint(res.Evidence["reason"])
			case len(r.failed) > 0:
				res.Status, res.Actual = "fail", strings.Join(r.failed, "; ")
			case r.status == "observation":
				res.Status, res.Actual = "observation", "зафіксовано спостереження (див. evidence)"
			default:
				res.Status, res.Actual = "pass", fmt.Sprintf("усі перевірки (%d) виконано", r.checks)
			}
			if r.status == "observation" && len(r.failed) > 0 {
				res.Status = "fail"
			}
			bot.stop()
		}
		res.DurationMs = time.Since(start).Milliseconds()
		rep.Scenarios = append(rep.Scenarios, res)
		rep.Summary[res.Status]++
		fmt.Printf("%-8s %-12s %s\n", res.ID, strings.ToUpper(res.Status), res.Name)
		if res.Status == "fail" || res.Status == "error" {
			fmt.Printf("         %s\n", res.Actual)
		}
	}

	var cov []string
	var miss []string
	covMu.Lock()
	for _, k := range expectedRoutes {
		if covered[k] {
			cov = append(cov, k)
		} else {
			miss = append(miss, k)
		}
	}
	covMu.Unlock()
	sort.Strings(cov)
	rep.Coverage = map[string]any{"expected_routes": expectedRoutes, "covered": cov, "missing": miss,
		"note": "Бот не має HTTP-маршрутів; «маршрути» — команди, callback-дані та стани введення"}
	if len(want) == 0 && len(miss) > 0 {
		fmt.Println("УВАГА: не охоплено маршрути:", miss)
	}

	if err := os.MkdirAll(filepath.Dir(*out), 0o750); err == nil {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if werr := os.WriteFile(*out, b, 0o600); werr != nil {
			fmt.Fprintln(os.Stderr, "не вдалося записати звіт:", werr)
			os.Exit(2)
		}
	}
	fmt.Printf("\nпідсумок: %v; звіт: %s\n", rep.Summary, *out)
	if rep.Summary["fail"] > 0 || rep.Summary["error"] > 0 || (len(want) == 0 && len(miss) > 0) {
		os.Exit(1)
	}
}
