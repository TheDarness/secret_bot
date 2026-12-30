package service

import (
	"sync"
	"testing"
	"time"

	"secretbot/internal/domain"
)

// FR-07 + FR-08: читання і відкликання одного секрету одночасно.
// Очікування: рівно один із двох викликів успішний, другий отримує «не знайдено»,
// у сховищі після раунду 0 записів. Для кожного раунду свої автор і читач,
// щоб ліміт спроб не вплинув на результат. Порядок запуску горутин чергується
// (парні раунди: першим стартує читач, непарні: автор), а обидві чекають
// спільного сигналу, щоб результат не залежав від одного й того самого порядку.
func TestConcurrentRevealAndRevokeSingleOutcome(t *testing.T) {
	e := newEnv(t)
	for round := 0; round < 200; round++ {
		author := int64(10 + round)
		reader := int64(5000 + round)
		c := e.create(t, author, time.Hour, payload)

		start := make(chan struct{})
		var wg sync.WaitGroup
		var revealErr, revokeErr error
		reveal := func() { defer wg.Done(); <-start; _, revealErr = e.svc.Reveal(reader, c.Code) }
		revoke := func() { defer wg.Done(); <-start; _, revokeErr = e.svc.Revoke(author, c.Code) }
		wg.Add(2)
		if round%2 == 0 {
			go reveal()
			go revoke()
		} else {
			go revoke()
			go reveal()
		}
		close(start)
		wg.Wait()

		wins := 0
		if revealErr == nil {
			wins++
		} else if revealErr != domain.ErrSecretNotFound {
			t.Fatalf("round %d: reveal loser must get not-found, got %v", round, revealErr)
		}
		if revokeErr == nil {
			wins++
		} else if revokeErr != domain.ErrSecretNotFound {
			t.Fatalf("round %d: revoke loser must get not-found, got %v", round, revokeErr)
		}
		if wins != 1 {
			t.Fatalf("round %d: %d operations succeeded, want exactly 1", round, wins)
		}
		if e.repo.Len() != 0 {
			t.Fatalf("round %d: record must be gone, %d left", round, e.repo.Len())
		}
	}
}
