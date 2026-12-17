package mergebot

import (
	"strings"
	"testing"
)

// TestAMergeGroupOfASHA256RepositoryNamesItsNewestMember: GitHub names a merge group's ref after
// its newest member and the commit of main it was cut from, which is 64 hex digits in a SHA-256
// repository; the ref reads its member's number as it does at 40 digits, and a cut commit of any
// other length names no merge group. It fails at main, which reads 40 digits alone.
func TestAMergeGroupOfASHA256RepositoryNamesItsNewestMember(t *testing.T) {
	t.Parallel()
	for ref, want := range map[string]string{
		"refs/heads/gh-readonly-queue/main/pr-81-" + strings.Repeat("c7", 32): "81",
		"refs/heads/gh-readonly-queue/main/pr-81-" + strings.Repeat("ab", 20): "81",
		"refs/heads/gh-readonly-queue/main/pr-81-" + strings.Repeat("a", 63):  "",
	} {
		got := ""
		if match := mergeGroupRef.FindStringSubmatch(ref); match != nil {
			got = match[1]
		}
		if got != want {
			t.Errorf("the merge group ref %q names member %q, want %q", ref, got, want)
		}
	}
}
