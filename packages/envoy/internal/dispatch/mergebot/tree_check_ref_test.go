package mergebot

import (
	"fmt"
	"strings"
	"testing"
)

// TestMergeGroupRefReadsThePullRequestOfAGroupRefOfEitherFormat holds the read of the last
// member's number from a merge group's ref, which bindTreeCheck binds the group's members by:
// GitHub ends the ref with the full id of the commit the group builds on, 40 digits in a SHA-1
// repository and 64 in a SHA-256 one, and a ref that ends in neither length names no group.
func TestMergeGroupRefReadsThePullRequestOfAGroupRefOfEitherFormat(t *testing.T) {
	t.Parallel()
	const prefix = "refs/heads/gh-readonly-queue/main/pr-8338-"
	for _, row := range []struct {
		digits int
		want   string
	}{
		{40, "8338"},
		{64, "8338"},
		{39, ""},
		{41, ""},
		{63, ""},
		{65, ""},
	} {
		t.Run(fmt.Sprintf("%d digits", row.digits), func(t *testing.T) {
			ref := prefix + strings.Repeat("f", row.digits)
			got := ""
			if match := mergeGroupRef.FindStringSubmatch(ref); match != nil {
				got = match[1]
			}
			if got != row.want {
				t.Fatalf("the pull request mergeGroupRef reads from %q = %q, want %q", ref, got, row.want)
			}
		})
	}
}
