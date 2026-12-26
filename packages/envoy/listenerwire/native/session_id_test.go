package native

import (
	"strings"
	"testing"
)

func TestSessionIDValidatorsMatchTheirGeneratedPattern(t *testing.T) {
	for _, row := range []struct {
		name     string
		maxBytes int
		valid    func(string) bool
	}{
		{"native", NativeSessionIDMaxBytes, ValidNativeSessionID},
		{"legacy", LegacySessionIDMaxBytes, ValidLegacySessionID},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := func(sid string) {
				t.Helper()
				want := len(sid) <= row.maxBytes && sessionIDPattern.MatchString(sid)
				if got := row.valid(sid); got != want {
					t.Fatalf("%s validator(%q), %d bytes = %t, want %t", row.name, sid, len(sid), got, want)
				}
			}
			check("")
			check("-/_=ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
			check(strings.Repeat("a", row.maxBytes-1))
			check(strings.Repeat("a", row.maxBytes))
			check(strings.Repeat("a", row.maxBytes+1))
			sid := []byte(strings.Repeat("a", row.maxBytes))
			for value := range 256 {
				check(string([]byte{byte(value)}))
				for _, at := range []int{0, len(sid) / 2, len(sid) - 1} {
					sid[at] = byte(value)
					check(string(sid))
					sid[at] = 'a'
				}
			}
			for _, text := range []string{"é", "中", "😀", "\uFFFD", "\xc0\xaf", "\xed\xa0\x80", "\xf4\x90\x80\x80", "\xe2\x82"} {
				check(text + "a")
				check("a" + text + "a")
				check("a" + text)
			}
		})
	}
}
