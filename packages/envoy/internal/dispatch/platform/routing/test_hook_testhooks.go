//go:build testhooks

package routing

import "strings"

// TestHookMark marks the route of a test hook, which a server serves only with its test-hooks flag:
// at its /api/v1 path, and under /api/v2/_test at the same path without its _test segment.
type TestHookMark bool

// Marked reports whether the route is a test hook's.
func (mark TestHookMark) Marked() bool { return bool(mark) }

func (mark TestHookMark) servedAt(path string, version int) (string, bool) {
	if !mark || version != 2 {
		return "", false
	}
	return TestHookV2Pattern("/api/v1" + path), true
}

// TestHookV2Pattern is the pattern at which /api/v2 serves the test hook that /api/v1 serves at
// pattern.
func TestHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}
