// Package ratelimit — захист від перебору кодів за Telegram User ID.
package ratelimit

import (
	"sync"
	"time"

	"secretbot/internal/domain"
)

type state struct {
	fails        int
	lastFail     time.Time
	blockedUntil time.Time
}

type Limiter struct {
	mu       sync.Mutex
	m        map[int64]*state
	now      func() time.Time
	maxFails int
	window   time.Duration
	block    time.Duration
}

func New() *Limiter {
	return NewWithConfig(domain.MaxFailedAttempts, domain.AttemptWindow, domain.BlockDuration, time.Now)
}

func NewWithConfig(maxFails int, window, block time.Duration, now func() time.Time) *Limiter {
	return &Limiter{m: make(map[int64]*state), now: now, maxFails: maxFails, window: window, block: block}
}

// IsBlocked — гейт: true, якщо ID зараз заблокований.
func (l *Limiter) IsBlocked(id int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.m[id]
	if !ok {
		return false
	}
	now := l.now()
	if now.Before(s.blockedUntil) {
		return true
	}
	if !s.blockedUntil.IsZero() { // блокування спливло
		delete(l.m, id)
	}
	return false
}

// RecordFailure фіксує невдалу спробу; повертає true, якщо ID щойно заблоковано.
func (l *Limiter) RecordFailure(id int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	s, ok := l.m[id]
	if !ok {
		s = &state{}
		l.m[id] = s
	}
	if now.Before(s.blockedUntil) {
		return true // під час блокування лічильники не оновлюються
	}
	if !s.blockedUntil.IsZero() {
		*s = state{}
	}
	// Inactivity reset: 60 с без нових помилок — лічильник скидається.
	if s.fails > 0 && now.Sub(s.lastFail) >= l.window {
		s.fails = 0
	}
	s.fails++
	s.lastFail = now
	if s.fails >= l.maxFails {
		s.blockedUntil = now.Add(l.block)
		return true
	}
	return false
}

// Cleanup прибирає застарілі записи, щоб мапа не росла безмежно.
func (l *Limiter) Cleanup() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	n := 0
	for id, s := range l.m {
		if now.Before(s.blockedUntil) {
			continue
		}
		if !s.blockedUntil.IsZero() || now.Sub(s.lastFail) >= l.window {
			delete(l.m, id)
			n++
		}
	}
	return n
}
