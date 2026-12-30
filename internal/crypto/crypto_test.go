package crypto

import (
	"bytes"
	"strings"
	"testing"

	"secretbot/internal/domain"
)

var testKey = bytes.Repeat([]byte{0x42}, 32)

const payload = "Integration Test Payload UTF-8: Тестовий секрет №123 🔐"

func newEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := NewEngine(testKey)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	e := newEngine(t)
	blob, err := e.Encrypt([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte(payload)) || bytes.Contains(blob, []byte("Тестовий")) {
		t.Fatal("ciphertext contains plaintext")
	}
	if want := 12 + len(payload) + 16; len(blob) != want {
		t.Fatalf("blob size = %d, want nonce(12)+pt+tag(16) = %d", len(blob), want)
	}
	pt, err := e.Decrypt(blob)
	if err != nil || string(pt) != payload {
		t.Fatalf("roundtrip failed: %v %q", err, pt)
	}
}

func TestNonceUniquePerRecord(t *testing.T) {
	e := newEngine(t)
	seen := map[string]bool{}
	for i := 0; i < 5000; i++ {
		b, _ := e.Encrypt([]byte("x"))
		n := string(b[:12])
		if seen[n] {
			t.Fatal("nonce repeated")
		}
		seen[n] = true
	}
}

func TestTamperedCiphertextDetected(t *testing.T) {
	e := newEngine(t)
	blob, _ := e.Encrypt([]byte(payload))
	for _, pos := range []int{0, 12, len(blob) - 1} { // nonce, тіло, тег
		bad := append([]byte(nil), blob...)
		bad[pos] ^= 0x01
		if _, err := e.Decrypt(bad); err != domain.ErrDecrypt {
			t.Fatalf("tamper at %d not detected: %v", pos, err)
		}
	}
	if _, err := e.Decrypt([]byte("short")); err != domain.ErrDecrypt {
		t.Fatal("short blob must fail")
	}
}

func TestDecryptWithWrongKeyFails(t *testing.T) {
	blob, _ := newEngine(t).Encrypt([]byte(payload))
	other, _ := NewEngine(bytes.Repeat([]byte{0x43}, 32))
	if _, err := other.Decrypt(blob); err != domain.ErrDecrypt {
		t.Fatal("decrypt without master key must fail")
	}
}

func TestInvalidKeyLength(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33, 64} {
		if _, err := NewEngine(make([]byte, n)); err == nil {
			t.Fatalf("key of %d bytes must be rejected", n)
		}
	}
}

func TestCodeFormatAndEntropy(t *testing.T) {
	e := newEngine(t)
	code, err := e.GenerateCode(1001)
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != domain.CodeLen || !domain.IsValidCodeFormat(code) {
		t.Fatalf("bad code %q", code)
	}
	// NFR-01: ентропія випадкової частини строго більша за 64 біти.
	if bits := EntropyBits(domain.CodeRandomLen); bits <= domain.MinEntropyBits {
		t.Fatalf("entropy %.2f bits, need > %d", bits, domain.MinEntropyBits)
	}
	t.Logf("entropy of random part: %.2f bits", EntropyBits(domain.CodeRandomLen))
}

func TestCodesUniqueAndUniformAlphabet(t *testing.T) {
	e := newEngine(t)
	seen := map[string]bool{}
	counts := map[byte]int{}
	for i := 0; i < 20000; i++ {
		c, _ := e.GenerateCode(7)
		if seen[c] {
			t.Fatal("duplicate code generated")
		}
		seen[c] = true
		for j := domain.CodeTagLen; j < len(c); j++ {
			counts[c[j]]++
		}
	}
	if len(counts) != 62 {
		t.Fatalf("only %d of 62 alphabet symbols used", len(counts))
	}
	exp := float64(20000*domain.CodeRandomLen) / 62
	for ch, n := range counts {
		if float64(n) < exp*0.9 || float64(n) > exp*1.1 {
			t.Fatalf("symbol %q is biased: %d vs expected %.0f", ch, n, exp)
		}
	}
}

func TestCodeBoundToSender(t *testing.T) {
	e := newEngine(t)
	a1, _ := e.GenerateCode(111)
	a2, _ := e.GenerateCode(111)
	b, _ := e.GenerateCode(222)
	if a1[:domain.CodeTagLen] != a2[:domain.CodeTagLen] {
		t.Fatal("same sender must get same tag")
	}
	if a1[:domain.CodeTagLen] == b[:domain.CodeTagLen] {
		t.Fatal("different senders must get different tags")
	}
	if strings.Contains(a1, "111") {
		t.Fatal("code must not expose sender id")
	}
	// Інший майстер-ключ => інший тег (ID не відновлюється з коду без ключа).
	e2, _ := NewEngine(bytes.Repeat([]byte{0x01}, 32))
	if e2.SenderTag(111) == e.SenderTag(111) {
		t.Fatal("tag must depend on master key")
	}
}

func TestHashCode(t *testing.T) {
	h := HashCode("aB9xK2mP4qRtZZZZZZZZ")
	if len(h) != 64 || h != HashCode("aB9xK2mP4qRtZZZZZZZZ") || h == HashCode("aB9xK2mP4qRtZZZZZZZY") {
		t.Fatal("bad hash")
	}
	// SHA-256("abc") — відомий тестовий вектор.
	if got := HashCode("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sha256 mismatch: %s", got)
	}
}

func TestWipe(t *testing.T) {
	b := []byte("secret")
	Wipe(b)
	if !bytes.Equal(b, make([]byte, 6)) {
		t.Fatal("not wiped")
	}
}

func TestParseKeyHex(t *testing.T) {
	if _, err := ParseKeyHex(strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "zz", strings.Repeat("ab", 31), strings.Repeat("ab", 33)} {
		if _, err := ParseKeyHex(bad); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
}
