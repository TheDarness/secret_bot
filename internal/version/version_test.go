package version

import (
	"strings"
	"testing"
)

func TestInfoUsesInjectedValues(t *testing.T) {
	oldV, oldC, oldB := Version, Commit, BuildTime
	defer func() { Version, Commit, BuildTime = oldV, oldC, oldB }()
	Version, Commit, BuildTime = "1.2.3", "abc1234def", "2026-12-01T10:00:00Z"
	d := Info()
	if d.Version != "1.2.3" || d.Commit != "abc1234def" || d.BuildTime != "2026-12-01T10:00:00Z" {
		t.Fatalf("injected values lost: %+v", d)
	}
	s := d.String()
	for _, want := range []string{"version=1.2.3", "commit=abc1234def", "built=2026-12-01T10:00:00Z", "platform="} {
		if !strings.Contains(s, want) {
			t.Errorf("%q missing in %q", want, s)
		}
	}
}

func TestInfoNeverEmpty(t *testing.T) {
	d := Info()
	if d.Version == "" || d.Commit == "" || d.GoVersion == "" || d.Platform == "" {
		t.Fatalf("empty field: %+v", d)
	}
}
