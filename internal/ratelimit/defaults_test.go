package ratelimit

import (
	"testing"
	"time"
)

// Конструктор New() — саме він використовується в застосунку; перевіряємо константи вимоги NFR-03.
func TestDefaultLimiterMatchesNFR03(t *testing.T) {
	l := New()
	for i := 1; i <= 4; i++ {
		if l.RecordFailure(42) {
			t.Fatalf("blocked too early at failure %d", i)
		}
	}
	if !l.RecordFailure(42) {
		t.Fatal("5th failure must block with default configuration")
	}
	if !l.IsBlocked(42) {
		t.Fatal("6th request must be rejected")
	}
	if l.IsBlocked(43) {
		t.Fatal("other user must not be affected")
	}
}

// Після спливу блокування наступна помилка починає лічильник з нуля,
// навіть якщо перед нею не було перевірки IsBlocked (NFR-03: бан рівно 10 хв).
func TestFailureRightAfterBlockExpiryStartsFresh(t *testing.T) {
	l, c := newLim()
	for i := 0; i < 5; i++ {
		l.RecordFailure(1)
	}
	c.Add(10*time.Minute + time.Second)
	if l.RecordFailure(1) {
		t.Fatal("first failure after the ban must not block again")
	}
	if l.IsBlocked(1) {
		t.Fatal("user must be unblocked")
	}
}
