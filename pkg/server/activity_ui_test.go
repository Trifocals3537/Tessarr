package server

import (
	"strings"
	"testing"
)

func TestRecentLogSnapshot(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"", ""},
		{"first\nsecond\n", "first\nsecond\n"},
		{strings.Repeat("x", recentLogBytes+20) + "\nlast\n", "last\n"},
		{strings.Repeat("x", recentLogBytes+1), strings.Repeat("x", recentLogBytes)},
	} {
		got, err := recentLog(strings.NewReader(tc.input+"appended later"), int64(len(tc.input)))
		if err != nil || string(got) != tc.want || len(got) > recentLogBytes {
			t.Fatalf("snapshot for %d bytes returned %d bytes, err: %v", len(tc.input), len(got), err)
		}
	}
}
