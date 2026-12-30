package storage

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"secretbot/internal/domain"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)} }

func TestPutGetAndDeleteIsOneShot(t *testing.T) {
	r := New()
	if err := r.Put("h1", domain.Record{Blob: []byte("x"), SenderID: 1}); err != nil {
		t.Fatal(err)
	}
	rec, err := r.GetAndDelete("h1")
	if err != nil || string(rec.Blob) != "x" {
		t.Fatalf("first read: %v", err)
	}
	if _, err := r.GetAndDelete("h1"); err != domain.ErrSecretNotFound {
		t.Fatal("second read must fail")
	}
	if r.Len() != 0 {
		t.Fatal("record must be physically removed")
	}
}

func TestPutRejectsCollision(t *testing.T) {
	r := New()
	_ = r.Put("h", domain.Record{SenderID: 1})
	if err := r.Put("h", domain.Record{SenderID: 2}); err != domain.ErrCodeCollision {
		t.Fatalf("want collision, got %v", err)
	}
	rec, _ := r.GetAndDelete("h")
	if rec.SenderID != 1 {
		t.Fatal("original secret must not be overwritten")
	}
}

// FR-07: конкурентне читання — рівно один переможець (запускати з -race).
func TestConcurrentGetAndDeleteSingleWinner(t *testing.T) {
	for round := 0; round < 50; round++ {
		r := New()
		_ = r.Put("h", domain.Record{Blob: []byte("payload")})
		var wins int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 100; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := r.GetAndDelete("h"); err == nil {
					atomic.AddInt32(&wins, 1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if wins != 1 {
			t.Fatalf("round %d: %d goroutines read the secret, want exactly 1", round, wins)
		}
	}
}

func TestRevokeAuthorization(t *testing.T) {
	r := New()
	_ = r.Put("h", domain.Record{SenderID: 10, ChatID: 10, CodeMessageID: 5})
	if _, err := r.Revoke("h", 99); err != domain.ErrUnauthorizedRevoke {
		t.Fatalf("stranger must be refused: %v", err)
	}
	if r.Len() != 1 {
		t.Fatal("refused revoke must not delete")
	}
	rec, err := r.Revoke("h", 10)
	if err != nil || rec.CodeMessageID != 5 || rec.Blob != nil {
		t.Fatalf("author revoke: %v %+v", err, rec)
	}
	if _, err := r.Revoke("h", 10); err != domain.ErrSecretNotFound {
		t.Fatal("double revoke must fail")
	}
}

func TestSetCodeMessage(t *testing.T) {
	r := New()
	_ = r.Put("h", domain.Record{})
	if !r.SetCodeMessage("h", 42) {
		t.Fatal("must attach")
	}
	rec, _ := r.GetAndDelete("h")
	if rec.CodeMessageID != 42 {
		t.Fatal("message id lost")
	}
	if r.SetCodeMessage("h", 1) {
		t.Fatal("must report false after secret is gone")
	}
}

// FR-09: часовий зсув замість реального очікування.
func TestCleanExpiredWithTimeShift(t *testing.T) {
	clk := newClock()
	r := NewWithClock(clk.Now)
	now := clk.Now()
	_ = r.Put("short", domain.Record{ExpiresAt: now.Add(5 * time.Minute), Blob: []byte("a")})
	_ = r.Put("long", domain.Record{ExpiresAt: now.Add(24 * time.Hour), Blob: []byte("b")})

	if n := r.CleanExpired(); n != 0 || r.Len() != 2 {
		t.Fatal("nothing should expire yet")
	}
	clk.Add(5 * time.Minute) // expires_at <= now
	if n := r.CleanExpired(); n != 1 || r.Len() != 1 {
		t.Fatalf("short record must be physically removed, n=%d len=%d", n, r.Len())
	}
	if _, err := r.GetAndDelete("short"); err != domain.ErrSecretNotFound {
		t.Fatal("expired record must be gone from map")
	}
	clk.Add(24 * time.Hour)
	r.CleanExpired()
	if r.Len() != 0 {
		t.Fatal("all records must be gone")
	}
}

func TestCleanerWorkerRuns(t *testing.T) {
	clk := newClock()
	r := NewWithClock(clk.Now)
	_ = r.Put("h", domain.Record{ExpiresAt: clk.Now().Add(time.Minute)})
	clk.Add(2 * time.Minute)

	ctx, cancel := context.WithCancel(context.Background())
	ticks := make(chan struct{}, 10)
	done := make(chan struct{})
	go func() { r.RunCleaner(ctx, 10*time.Millisecond, func() { ticks <- struct{}{} }); close(done) }()

	select {
	case <-ticks:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not tick")
	}
	if r.Len() != 0 {
		t.Fatal("worker did not remove expired record")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop on ctx cancel")
	}
}

func BenchmarkPutGetAndDelete(b *testing.B) {
	r := New()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			i++
			h := string(rune(i)) + time.Now().String()
			_ = r.Put(h, domain.Record{Blob: make([]byte, 64)})
			_, _ = r.GetAndDelete(h)
		}
	})
}
