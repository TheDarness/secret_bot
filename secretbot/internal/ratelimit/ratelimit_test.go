package ratelimit

import (
	"testing"
	"time"
)

type clk struct{ t time.Time }

func (c *clk) Now() time.Time      { return c.t }
func (c *clk) Add(d time.Duration) { c.t = c.t.Add(d) }
func newLim() (*Limiter, *clk) {
	c := &clk{t: time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)}
	return NewWithConfig(5, 60*time.Second, 10*time.Minute, c.Now), c
}

// NFR-03: 5 помилок за хвилину → блокування на 10 хв; 6-й запит відхиляється гейтом.
func TestBlocksAfterFiveFailures(t *testing.T) {
	l, c := newLim()
	for i := 1; i <= 4; i++ {
		if l.RecordFailure(1) {
			t.Fatalf("blocked too early at %d", i)
		}
		if l.IsBlocked(1) {
			t.Fatalf("gate closed too early at %d", i)
		}
		c.Add(time.Second)
	}
	if !l.RecordFailure(1) {
		t.Fatal("5th failure must block")
	}
	if !l.IsBlocked(1) {
		t.Fatal("6th request must be rejected by gate")
	}
	c.Add(9*time.Minute + 59*time.Second)
	if !l.IsBlocked(1) {
		t.Fatal("still blocked before 10 minutes")
	}
	c.Add(2 * time.Second)
	if l.IsBlocked(1) {
		t.Fatal("block must expire after 10 minutes")
	}
	if l.RecordFailure(1) {
		t.Fatal("counter must start from zero after unblock")
	}
}

func TestInactivityResetsCounter(t *testing.T) {
	l, c := newLim()
	for i := 0; i < 4; i++ {
		l.RecordFailure(1)
	}
	c.Add(60 * time.Second) // тиша 60 с
	if l.RecordFailure(1) {
		t.Fatal("counter must reset after 60s of inactivity")
	}
}

func TestUsersAreIndependent(t *testing.T) {
	l, _ := newLim()
	for i := 0; i < 5; i++ {
		l.RecordFailure(1)
	}
	if !l.IsBlocked(1) || l.IsBlocked(2) {
		t.Fatal("blocking must be per user id")
	}
}

func TestFailuresDuringBlockDoNotExtendIt(t *testing.T) {
	l, c := newLim()
	for i := 0; i < 5; i++ {
		l.RecordFailure(1)
	}
	c.Add(5 * time.Minute)
	l.RecordFailure(1)
	c.Add(5*time.Minute + time.Second)
	if l.IsBlocked(1) {
		t.Fatal("block must end 10 minutes after the 5th failure")
	}
}

func TestCleanup(t *testing.T) {
	l, c := newLim()
	l.RecordFailure(1)
	for i := 0; i < 5; i++ {
		l.RecordFailure(2)
	}
	c.Add(61 * time.Second)
	if n := l.Cleanup(); n != 1 { // користувач 1 застарів, 2 ще заблокований
		t.Fatalf("cleanup removed %d, want 1", n)
	}
	c.Add(10 * time.Minute)
	if n := l.Cleanup(); n != 1 {
		t.Fatalf("cleanup removed %d, want 1", n)
	}
}
