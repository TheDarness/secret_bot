package domain

import (
	"strings"
	"testing"
)

// Клас еквівалентності «формат коду»: довжина рівно 20 і лише [0-9a-zA-Z].
func TestIsValidCodeFormat(t *testing.T) {
	valid := "aB9xK2mP4qRtZZZZZZZZ"
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"valid", valid, true},
		{"all digits", strings.Repeat("7", CodeLen), true},
		{"empty", "", false},
		{"19 chars", valid[:19], false},
		{"21 chars", valid + "a", false},
		{"dash inside", valid[:10] + "-" + valid[11:], false},
		{"space inside", valid[:10] + " " + valid[11:], false},
		{"cyrillic 20 runes (40 bytes)", strings.Repeat("я", 20), false},
		{"cyrillic but 20 bytes", strings.Repeat("я", 10), false},
		{"angle bracket", valid[:19] + "<", false},
	}
	for _, c := range cases {
		if got := IsValidCodeFormat(c.in); got != c.want {
			t.Errorf("%s: IsValidCodeFormat(%q) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
}

// Очікуване значення виведено з вимоги: 12 символів давали 71.45 біт, тепер
// код довший; константи мають узгоджуватися між собою.
func TestCodeConstantsConsistent(t *testing.T) {
	if CodeLen != CodeTagLen+CodeRandomLen {
		t.Fatal("CodeLen must equal tag + random part")
	}
	if len(Base62Alphabet) != 62 {
		t.Fatalf("alphabet has %d symbols", len(Base62Alphabet))
	}
}
