package service

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"secretbot/internal/crypto"
	"secretbot/internal/domain"
)

// FR-02: expires_at = now + TTL для кожного фіксованого варіанта (очікування обчислено вручну).
func TestFR02_ExpiresAtForFixedTTLs(t *testing.T) {
	cases := []struct {
		name string
		ttl  time.Duration
		want time.Duration
	}{
		{"5 хвилин", 5 * time.Minute, 300 * time.Second},
		{"1 година", time.Hour, 3600 * time.Second},
		{"24 години", 24 * time.Hour, 86400 * time.Second},
	}
	for _, c := range cases {
		e := newEnv(t)
		created := e.create(t, 1, c.ttl, "x")
		if got := created.ExpiresAt.Sub(e.clk.Now()); got != c.want {
			t.Errorf("%s: expires_at-now = %v, want %v", c.name, got, c.want)
		}
	}
}

// Границі custom TTL (клас еквівалентності + межі 1 хв / 24 год).
func TestCustomTTLBoundaries(t *testing.T) {
	ok := []time.Duration{time.Minute, time.Minute + time.Second, 24*time.Hour - time.Second, 24 * time.Hour}
	bad := []time.Duration{0, time.Minute - time.Second, 24*time.Hour + time.Second, -time.Minute}
	for _, d := range ok {
		e := newEnv(t)
		mustStart(t, e.svc, 1)
		if err := e.svc.SelectTTL(1, d); err != nil {
			t.Errorf("ttl %v must be accepted: %v", d, err)
		}
	}
	for _, d := range bad {
		e := newEnv(t)
		mustStart(t, e.svc, 1)
		if err := e.svc.SelectTTL(1, d); err != domain.ErrInvalidTTL {
			t.Errorf("ttl %v must be rejected, got %v", d, err)
		}
	}
}

// NFR-07: у вимозі явно названо 4001 символ як перевірочне значення, а межа — 4096.
func TestNFR07_FourThousandAndOne(t *testing.T) {
	e := newEnv(t)
	for _, n := range []int{4001, 4095, 4096} {
		mustStart(t, e.svc, 1)
		_ = e.svc.SelectTTL(1, time.Hour)
		if _, err := e.svc.CreateSecret(1, 1, []byte(strings.Repeat("щ", n))); err != nil {
			t.Errorf("%d символів мають прийматися: %v", n, err)
		}
	}
	mustStart(t, e.svc, 1)
	_ = e.svc.SelectTTL(1, time.Hour)
	if _, err := e.svc.CreateSecret(1, 1, []byte(strings.Repeat("щ", 4097))); err != domain.ErrTextTooLong {
		t.Errorf("4097 символів мають відхилятися: %v", err)
	}
}

// Одиниця довжини — символи, а не байти: 4096 «🔐» = 16384 байти, і це дозволено.
// Очікуваний розмір блоку обчислено незалежно: nonce 12 + 16384 + tag 16 = 16412 байт ≈ 16.4 КБ (NFR-08).
func TestNFR08_MaxRecordSizeAndMemoryFor10kRecords(t *testing.T) {
	e := newEnv(t)
	const records = 10000
	const wantBlob = 12 + 4096*4 + 16 // 16412

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	codes := make([]string, 0, records)
	for i := 0; i < records; i++ {
		uid := int64(i + 1)
		mustStart(t, e.svc, uid)
		_ = e.svc.SelectTTL(uid, time.Hour)
		c, err := e.svc.CreateSecret(uid, uid, []byte(strings.Repeat("🔐", 4096)))
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		codes = append(codes, c.Code)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)

	var used uint64
	if after.HeapAlloc > before.HeapAlloc {
		used = after.HeapAlloc - before.HeapAlloc
	}
	t.Logf("10 000 max-size records: heap delta = %.1f MiB", float64(used)/(1<<20))
	if used > 200_000_000 { // 200 МБ за вимогою NFR-08 (десяткові, суворіше за MiB)
		t.Fatalf("memory for %d records = %d bytes, limit 200 MB", records, used)
	}
	if e.repo.Len() != records {
		t.Fatalf("stored %d, want %d", e.repo.Len(), records)
	}

	// Розмір одного блоку: перечитуємо перший запис і порівнюємо з очікуваним.
	rec, err := e.repo.GetAndDelete(crypto.HashCode(codes[0]))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Blob) != wantBlob {
		t.Fatalf("blob size = %d, want %d", len(rec.Blob), wantBlob)
	}
}
