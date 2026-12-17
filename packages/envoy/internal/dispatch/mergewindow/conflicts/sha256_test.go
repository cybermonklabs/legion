package conflicts

import (
	"strings"
	"testing"
)

// TestTheWorkerReadsSHA1CommitsAlone: the worker's clones are SHA-1 repositories, which cannot
// fetch a SHA-256 repository's commit, so it takes a 40-digit commit and refuses a 64-digit one,
// naming the field and why, before any clone or fetch; any other length and upper case it refuses
// too. ReadsCommit answers the same, for a caller that takes either form.
func TestTheWorkerReadsSHA1CommitsAlone(t *testing.T) {
	t.Parallel()
	for sha, want := range map[string]bool{
		strings.Repeat("ab", 20): true,
		strings.Repeat("c7", 32): false,
		strings.Repeat("a", 63):  false,
		strings.Repeat("AB", 20): false,
	} {
		got, err := parseCommit("base", sha)
		if want && (err != nil || got != sha) {
			t.Errorf("parseCommit(%q) = %q, %v; want it taken", sha, got, err)
		}
		if !want && (err == nil || !strings.Contains(err.Error(), "base") || !strings.Contains(err.Error(), "SHA-1")) {
			t.Errorf("parseCommit(%q) = %q, %v; want a refusal naming base and the SHA-1 clones", sha, got, err)
		}
		if ReadsCommit(sha) != want {
			t.Errorf("ReadsCommit(%q) = %v, want %v", sha, !want, want)
		}
	}
}
