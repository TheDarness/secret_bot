package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestCheckCases(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return base }
	cases := []struct {
		name    string
		content string
		want    error
	}{
		{"fresh ok", "ok " + itoa(base.Add(-10*time.Second).UnixMilli()) + " commit=abc\n", nil},
		{"exactly at limit", "ok " + itoa(base.Add(-90*time.Second).UnixMilli()) + "\n", nil},
		{"stale", "ok " + itoa(base.Add(-91*time.Second).UnixMilli()) + "\n", ErrStale},
		{"unhealthy", "unhealthy " + itoa(base.UnixMilli()) + "\n", ErrUnhealthy},
		{"empty", "", ErrMalformed},
		{"garbage", "hello world\n", ErrMalformed},
		{"no timestamp", "ok\n", ErrMalformed},
	}
	for _, c := range cases {
		p := filepath.Join(dir, c.name)
		_ = os.WriteFile(p, []byte(c.content), 0o600)
		if err := Check(p, 90*time.Second, now); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v want %v", c.name, err, c.want)
		}
	}
	if err := Check(filepath.Join(dir, "missing"), time.Minute, now); !errors.Is(err, ErrNoFile) {
		t.Errorf("missing file: %v", err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Файл стану відображає саме залежність: поки не було успішного запиту — unhealthy,
// після MarkOK — ok, після спливу maxAge без нових успіхів — знову unhealthy (реальний час, короткі інтервали).
func TestWriterReflectsDependencyState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h")
	var tr Tracker
	const maxAge = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunWriter(ctx, path, &tr, maxAge, 10*time.Millisecond, "abc", nil); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor := func(want error) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		var err error
		for time.Now().Before(deadline) {
			err = Check(path, maxAge, nil)
			if (want == nil && err == nil) || (want != nil && errors.Is(err, want)) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("state did not become %v, last: %v", want, err)
	}
	waitFor(ErrUnhealthy) // жодного успіху ще не було
	tr.MarkOK()
	waitFor(nil)          // залежність відповіла
	waitFor(ErrUnhealthy) // успіхів більше немає — через maxAge стан погіршується
}

func TestWriteIsAtomicAndPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("права 0600 не відображаються у Windows; перевіряється на Linux (CI і хост)")
	}
	path := filepath.Join(t.TempDir(), "h")
	if err := write(path, "ok 1\n"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v err %v", st.Mode(), err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %d entries", len(entries))
	}
}
