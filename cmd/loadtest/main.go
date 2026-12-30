// Command loadtest — обмежений навантажувальний експеримент (ЛР №10, NFR-05).
//
// Режими:
//
//	service — створення та читання секрету безпосередньо через SecretService
//	          (NFR-05: операція в пам'яті ≤ 50 мс при 50 паралельних горутинах);
//	bot     — повний шлях через справжній процес бота та локальний тестовий
//	          транспорт fakegram (Telegram не використовується).
//
// Ціль завжди локальна. Кожен запуск перевіряє правильність результатів і
// кінцевий стан, пише JSON-підсумок і за потреби CSV із сирими вимірами.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"secretbot/internal/crypto"
	"secretbot/internal/domain"
	"secretbot/internal/fakegram"
	"secretbot/internal/ratelimit"
	"secretbot/internal/service"
	"secretbot/internal/storage"
)

type Stat struct {
	Count  int     `json:"count"`
	P50ms  float64 `json:"p50_ms"`
	P95ms  float64 `json:"p95_ms"`
	P99ms  float64 `json:"p99_ms"`
	MaxMs  float64 `json:"max_ms"`
	MeanMs float64 `json:"mean_ms"`
}

type Result struct {
	Label         string          `json:"label"`
	Mode          string          `json:"mode"`
	Revision      string          `json:"revision"`
	GoVersion     string          `json:"go_version"`
	OS            string          `json:"os_arch"`
	NumCPU        int             `json:"num_cpu"`
	GOMAXPROCS    int             `json:"gomaxprocs"`
	Workers       int             `json:"workers"`
	PayloadRunes  int             `json:"payload_runes"`
	DurationSec   float64         `json:"duration_sec"`
	Operations    map[string]Stat `json:"operations"`
	Iterations    int64           `json:"iterations"`
	Throughput    float64         `json:"iterations_per_sec"`
	Errors        int64           `json:"errors"`
	VerifyFailed  int64           `json:"verify_failures"`
	FinalStateBad int64           `json:"final_state_violations"`
	HeapAllocMiB  float64         `json:"generator_heap_alloc_mib"`
	BotRSSMiB     float64         `json:"bot_rss_mib"`
	BotPeakRSSMiB float64         `json:"bot_peak_rss_mib"`
	CriterionOp   string          `json:"criterion_operation"`
	CriterionMs   float64         `json:"criterion_p95_ms"`
	Passed        bool            `json:"criterion_passed"`
	Note          string          `json:"note"`
}

type sample struct {
	op string
	d  time.Duration
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1 // nearest-rank
	if idx < 0 {
		idx = 0
	}
	return sorted[idx]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func summarize(samples []sample) map[string]Stat {
	by := map[string][]time.Duration{}
	for _, s := range samples {
		by[s.op] = append(by[s.op], s.d)
	}
	out := map[string]Stat{}
	for op, ds := range by {
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		var sum time.Duration
		for _, d := range ds {
			sum += d
		}
		out[op] = Stat{Count: len(ds), P50ms: ms(percentile(ds, .50)), P95ms: ms(percentile(ds, .95)),
			P99ms: ms(percentile(ds, .99)), MaxMs: ms(ds[len(ds)-1]), MeanMs: ms(sum / time.Duration(len(ds)))}
	}
	return out
}

func payload(w, i, runes int) []byte {
	head := fmt.Sprintf("load-%d-%d-", w, i)
	n := runes - len([]rune(head))
	if n < 0 {
		n = 0
	}
	return []byte(head + strings.Repeat("я", n))
}

// ---------------- режим service ----------------

func runService(workers int, dur time.Duration, runes int, res *Result) []sample {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	eng, _ := crypto.NewEngine(key)
	repo := storage.New()
	svc := service.New(eng, repo, ratelimit.New(), time.Now)

	var errs, bad, iters int64
	var mu sync.Mutex
	var all []sample
	var codes []string
	deadline := time.Now().Add(dur)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			uid := int64(10_000 + w)
			reader := int64(900_000 + w)
			var local []sample
			var lcodes []string
			for i := 0; time.Now().Before(deadline); i++ {
				if err := svc.StartNew(uid); err != nil {
					atomic.AddInt64(&errs, 1)
					continue
				}
				if err := svc.SelectTTL(uid, time.Hour); err != nil {
					atomic.AddInt64(&errs, 1)
					continue
				}
				want := payload(w, i, runes)
				in := append([]byte(nil), want...)
				t0 := time.Now()
				c, err := svc.CreateSecret(uid, uid, in)
				local = append(local, sample{"create", time.Since(t0)})
				if err != nil {
					atomic.AddInt64(&errs, 1)
					continue
				}
				t0 = time.Now()
				r, err := svc.Reveal(reader, c.Code)
				local = append(local, sample{"reveal", time.Since(t0)})
				if err != nil {
					atomic.AddInt64(&errs, 1)
					continue
				}
				if !bytes.Equal(r.Plaintext, want) { // правильність результату
					atomic.AddInt64(&bad, 1)
				}
				atomic.AddInt64(&iters, 1)
				if len(lcodes) < 20 {
					lcodes = append(lcodes, c.Code)
				}
			}
			mu.Lock()
			all = append(all, local...)
			codes = append(codes, lcodes...)
			mu.Unlock()
		}(w)
	}
	wg.Wait()

	// Кінцевий стан: прочитані секрети більше не читаються, сховище порожнє.
	var violations int64
	for i, c := range codes {
		if _, err := svc.Reveal(int64(2_000_000+i), c); err == nil {
			violations++
		}
	}
	if repo.Len() != 0 {
		violations++
	}
	res.Iterations, res.Errors, res.VerifyFailed, res.FinalStateBad = iters, errs, bad, violations
	return all
}

// ---------------- режим bot ----------------

func rssMiB(pid int) (cur, peak float64) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return -1, -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "VmRSS:" || f[0] == "VmHWM:") {
			kb, _ := strconv.ParseFloat(f[1], 64)
			if f[0] == "VmRSS:" {
				cur = kb / 1024
			} else {
				peak = kb / 1024
			}
		}
	}
	return
}

func runBot(botPath string, workers int, dur time.Duration, runes int, res *Result) []sample {
	if abs, err := filepath.Abs(botPath); err == nil { // процес стартує в тимчасовому каталозі
		botPath = abs
	}
	const token = "222222:LOAD_FAKE_TOKEN"
	fg := fakegram.New(token)
	defer fg.Close()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	dir, _ := os.MkdirTemp("", "secretbot-load-*")
	defer os.RemoveAll(dir)
	cmd := exec.Command(botPath)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "BOT_TOKEN="+token, "MASTER_SECRET_KEY="+hex.EncodeToString(key), "TELEGRAM_API_URL="+fg.URL())
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "cannot start bot:", err)
		os.Exit(2)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	if err := fg.WaitReady(15 * time.Second); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	const wait = 10 * time.Second
	var errs, bad, iters int64
	var mu sync.Mutex
	var all []sample
	var codes []string
	var peakCur float64
	stop := make(chan struct{})
	go func() { // семплер пам'яті процесу бота
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				c, p := rssMiB(cmd.Process.Pid)
				mu.Lock()
				if c > res.BotRSSMiB {
					res.BotRSSMiB = c
				}
				if p > peakCur {
					peakCur = p
				}
				mu.Unlock()
			}
		}
	}()

	deadline := time.Now().Add(dur)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			sender := int64(100_000 + 2*w)
			recv := sender + 1
			var local []sample
			var lcodes []string
			fail := func() { atomic.AddInt64(&errs, 1) }
			for i := 0; time.Now().Before(deadline); i++ {
				t0 := time.Now()
				fg.Say(sender, "/new")
				m, err := fg.Next(sender, wait)
				if err != nil || !m.HasKeyboard {
					fail()
					continue
				}
				local = append(local, sample{"new_dialog", m.At.Sub(t0)})
				fg.Press(sender, "ttl:3600")
				if _, err := fg.Next(sender, wait); err != nil {
					fail()
					continue
				}
				want := string(payload(w, i, runes))
				t0 = time.Now()
				fg.Say(sender, want)
				m, err = fg.Next(sender, wait)
				if err != nil || !strings.Contains(m.Text, "<code>") {
					fail()
					continue
				}
				local = append(local, sample{"create", m.At.Sub(t0)})
				code := m.Text[strings.Index(m.Text, "<code>")+6 : strings.Index(m.Text, "</code>")]

				t0 = time.Now()
				fg.Say(recv, "/get "+code)
				if _, err := fg.Next(recv, wait); err != nil { // попередження
					fail()
					continue
				}
				m, err = fg.Next(recv, wait) // сам секрет
				if err != nil {
					fail()
					continue
				}
				local = append(local, sample{"reveal", m.At.Sub(t0)})
				if m.Text != want {
					atomic.AddInt64(&bad, 1)
				}
				if _, err := fg.Next(sender, wait); err != nil { // сповіщення відправнику
					fail()
					continue
				}
				atomic.AddInt64(&iters, 1)
				if len(lcodes) < 5 {
					lcodes = append(lcodes, code)
				}
			}
			mu.Lock()
			all = append(all, local...)
			codes = append(codes, lcodes...)
			mu.Unlock()
		}(w)
	}
	wg.Wait()
	close(stop)

	// Кінцевий стан: повторне читання кожним НОВИМ користувачем має відмовляти.
	var violations int64
	for i, c := range codes {
		u := int64(5_000_000 + i)
		fg.Say(u, "/get "+c)
		m, err := fg.Next(u, wait)
		if err != nil || !strings.Contains(m.Text, "не знайдено") {
			violations++
		}
	}
	mu.Lock()
	res.BotPeakRSSMiB = peakCur
	mu.Unlock()
	res.Iterations, res.Errors, res.VerifyFailed, res.FinalStateBad = iters, errs, bad, violations
	if fg.Dropped() > 0 {
		res.Errors += int64(fg.Dropped())
	}
	return all
}

func main() {
	mode := flag.String("mode", "service", "service | bot")
	workers := flag.Int("workers", 50, "кількість паралельних віртуальних користувачів")
	dur := flag.Duration("duration", 10*time.Second, "тривалість основного виміру")
	runes := flag.Int("payload-runes", 4096, "довжина секрету в символах")
	botPath := flag.String("bot", "", "шлях до зібраного бінарника бота (режим bot)")
	label := flag.String("label", "run", "мітка запуску")
	rev := flag.String("rev", "unknown", "ревізія коду (git commit)")
	out := flag.String("out", "", "файл JSON-підсумку")
	raw := flag.String("raw", "", "CSV із сирими вимірами")
	critOp := flag.String("criterion-op", "create,reveal", "операції, для яких перевіряється p95")
	critMs := flag.Float64("max-p95-ms", 50, "поріг p95, мс (визначається ДО запуску)")
	flag.Parse()

	if *workers < 1 || *workers > 200 || *dur > 5*time.Minute || *runes < 1 || *runes > domain.MaxSecretRunes {
		fmt.Fprintln(os.Stderr, "параметри поза дозволеними межами стенду (workers<=200, duration<=5m, payload<=4096)")
		os.Exit(2)
	}

	res := &Result{Label: *label, Mode: *mode, Revision: *rev, GoVersion: runtime.Version(),
		OS: runtime.GOOS + "/" + runtime.GOARCH, NumCPU: runtime.NumCPU(), GOMAXPROCS: runtime.GOMAXPROCS(0),
		Workers: *workers, PayloadRunes: *runes, CriterionOp: *critOp, CriterionMs: *critMs,
		Note: "Генератор і застосунок працюють на одній машині й ділять її ресурси."}

	start := time.Now()
	var samples []sample
	switch *mode {
	case "service":
		samples = runService(*workers, *dur, *runes, res)
	case "bot":
		if *botPath == "" {
			fmt.Fprintln(os.Stderr, "режим bot потребує -bot <шлях до бінарника>")
			os.Exit(2)
		}
		samples = runBot(*botPath, *workers, *dur, *runes, res)
	default:
		fmt.Fprintln(os.Stderr, "невідомий режим")
		os.Exit(2)
	}
	res.DurationSec = time.Since(start).Seconds()
	res.Operations = summarize(samples)
	res.Throughput = float64(res.Iterations) / dur.Seconds()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	res.HeapAllocMiB = float64(ms.HeapAlloc) / (1 << 20)

	res.Passed = res.Errors == 0 && res.VerifyFailed == 0 && res.FinalStateBad == 0 && res.Iterations > 0
	for _, op := range strings.Split(*critOp, ",") {
		st, ok := res.Operations[strings.TrimSpace(op)]
		if !ok || st.P95ms > *critMs {
			res.Passed = false
		}
	}

	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
	if *out != "" {
		if err := os.WriteFile(*out, b, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "не вдалося записати підсумок:", err)
			os.Exit(2)
		}
	}
	if *raw != "" {
		f, err := os.Create(*raw)
		if err == nil {
			w := csv.NewWriter(f)
			_ = w.Write([]string{"op", "latency_ns"})
			for _, s := range samples {
				_ = w.Write([]string{s.op, strconv.FormatInt(s.d.Nanoseconds(), 10)})
			}
			w.Flush()
			werr := w.Error()
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				fmt.Fprintln(os.Stderr, "не вдалося записати сирі виміри:", werr)
				os.Exit(2)
			}
		}
	}
	if !res.Passed {
		fmt.Fprintln(os.Stderr, "КРИТЕРІЙ НЕ ВИКОНАНО")
		os.Exit(1)
	}
}
