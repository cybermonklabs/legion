package tests3

import (
	"strings"
	"testing"
)

// replaceOnce answers text, which is file's, with old replaced by replacement, and fails t unless
// old occurs in it exactly once: a planted fault whose text the file no longer holds, or holds
// twice, would test something other than what it names.
func replaceOnce(t *testing.T, file, text, old, replacement string) string {
	t.Helper()
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("the text to replace occurs %d times in %s, not once: %q", n, file, old)
	}
	return strings.Replace(text, old, replacement, 1)
}
