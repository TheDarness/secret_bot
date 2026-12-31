// Package health реалізує готовність бота без HTTP-порту: бот періодично записує файл стану,
// а `bot -healthcheck` (HEALTHCHECK у Docker) перевіряє його свіжість.
// Готовність означає, що останній запит до Telegram (getUpdates) успішний не раніше ніж maxAge тому,
// тобто працює саме залежність, а не лише наявність процесу.
package health

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	DefaultFile   = "/tmp/secretbot.health"
	DefaultMaxAge = 90 * time.Second
)

// Tracker запам'ятовує момент останнього успішного звернення до Telegram.
type Tracker struct{ last atomic.Int64 }

func (t *Tracker) MarkOK() { t.last.Store(time.Now().UnixNano()) }
func (t *Tracker) LastOK() time.Time {
	n := t.last.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// write атомарно замінює файл стану (запис у тимчасовий файл і rename).
func write(path, content string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".health-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// RunWriter періодично пише стан до завершення ctx. Вміст: «ok <unix-мс> commit=<commit>» або «unhealthy <unix-мс>».
func RunWriter(ctx context.Context, path string, t *Tracker, maxAge, every time.Duration, commit string, now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	tick := func() {
		ts := now()
		content := fmt.Sprintf("unhealthy %d\n", ts.UnixMilli())
		if last := t.LastOK(); !last.IsZero() && ts.Sub(last) <= maxAge {
			content = fmt.Sprintf("ok %d commit=%s\n", ts.UnixMilli(), commit)
		}
		_ = write(path, content) // збій запису проявиться як застарілий файл у Check
	}
	tick()
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			tick()
		}
	}
}

var (
	ErrNoFile    = errors.New("health file not found")
	ErrUnhealthy = errors.New("bot reports unhealthy state")
	ErrStale     = errors.New("health file is stale")
	ErrMalformed = errors.New("health file is malformed")
)

// Check читає файл стану й повертає nil лише для свіжого запису «ok».
func Check(path string, maxAge time.Duration, now func() time.Time) error {
	if now == nil {
		now = time.Now
	}
	b, err := os.ReadFile(path) // #nosec G304 -- шлях із конфігурації оператора (HEALTH_FILE), не користувацький ввід
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNoFile, err)
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return ErrMalformed
	}
	var ms int64
	if _, err := fmt.Sscanf(f[1], "%d", &ms); err != nil {
		return ErrMalformed
	}
	if f[0] != "ok" {
		return ErrUnhealthy
	}
	if now().Sub(time.UnixMilli(ms)) > maxAge {
		return ErrStale
	}
	return nil
}
