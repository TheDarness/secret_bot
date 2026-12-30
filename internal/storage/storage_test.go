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

// ---- ЛР №11: квоти ----

func TestPutEnforcesPerSenderQuotaAndCountersAreConsistent(t *testing.T) {
	clk := newClock()
	r := NewWithLimits(clk.Now, 3, 0)
	for i, h := range []string{"a", "b", "c"} {
		if err := r.Put(h, domain.Record{SenderID: 1, ExpiresAt: clk.Now().Add(time.Hour)}); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	if err := r.Put("d", domain.Record{SenderID: 1}); err != domain.ErrQuotaExceeded {
		t.Fatalf("4th put by one sender must fail with quota, got %v", err)
	}
	if err := r.Put("e", domain.Record{SenderID: 2}); err != nil {
		t.Fatalf("other sender must be unaffected: %v", err)
	}
	if r.ActiveCount(1) != 3 || r.ActiveCount(2) != 1 {
		t.Fatalf("counters %d/%d", r.ActiveCount(1), r.ActiveCount(2))
	}
	_, _ = r.GetAndDelete("a")
	if r.ActiveCount(1) != 2 {
		t.Fatal("GetAndDelete must release the slot")
	}
	if _, err := r.Revoke("b", 1); err != nil || r.ActiveCount(1) != 1 {
		t.Fatal("Revoke must release the slot")
	}
	_ = r.Put("f", domain.Record{SenderID: 1, ExpiresAt: clk.Now().Add(-time.Second)})
	r.CleanExpired()
	if r.ActiveCount(1) != 1 { // c лишився, f прострочений і стертий
		t.Fatalf("CleanExpired must release the slot, count=%d", r.ActiveCount(1))
	}
	if err := r.Put("c", domain.Record{SenderID: 9}); err != domain.ErrCodeCollision {
		t.Fatalf("collision must win over quota checks: %v", err)
	}
}

func TestPutEnforcesTotalCapacity(t *testing.T) {
	r := NewWithLimits(time.Now, 0, 2)
	_ = r.Put("a", domain.Record{SenderID: 1})
	_ = r.Put("b", domain.Record{SenderID: 2})
	if err := r.Put("c", domain.Record{SenderID: 3}); err != domain.ErrStorageFull {
		t.Fatalf("want ErrStorageFull, got %v", err)
	}
	_, _ = r.GetAndDelete("a")
	if err := r.Put("c", domain.Record{SenderID: 3}); err != nil {
		t.Fatalf("capacity must be released: %v", err)
	}
}

// Гонка: 100 паралельних Put від одного відправника при квоті 20 — рівно 20 успіхів.
func TestConcurrentPutNeverExceedsQuota(t *testing.T) {
	r := NewWithLimits(time.Now, 20, 0)
	var wg sync.WaitGroup
	var ok int32
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if r.Put(string(rune('A'+i%26))+time.Duration(i).String(), domain.Record{SenderID: 1}) == nil {
				atomic.AddInt32(&ok, 1)
			}
		}(i)
	}
	wg.Wait()
	if ok != 20 || r.ActiveCount(1) != 20 {
		t.Fatalf("stored %d, counter %d, want exactly 20", ok, r.ActiveCount(1))
	}
}
