package logsafe

import "testing"

func TestMaskUserID(t *testing.T) {
	cases := map[int64]string{123456789: "123***", 1001: "100***", 12: "***", 0: "***", 1234: "123***"}
	for in, want := range cases {
		if got := MaskUserID(in); got != want {
			t.Errorf("MaskUserID(%d)=%q want %q", in, got, want)
		}
	}
}
