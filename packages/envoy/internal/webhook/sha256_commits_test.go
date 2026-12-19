package webhook

import (
	"strings"
	"testing"
)

// TestAPushThatDeletedItsBranchNamesNoHeadInEitherForm: the `after` of a push that deleted its
// branch is GitHub's zero commit, 40 zeros in a SHA-1 repository and 64 in a SHA-256 one, and the
// delivery's log line names no head for either; a SHA-256 repository's commit is named whole. It
// fails at main, which blanks only the 40-digit zero commit.
func TestAPushThatDeletedItsBranchNamesNoHeadInEitherForm(t *testing.T) {
	t.Parallel()
	for after, want := range map[string]string{
		strings.Repeat("0", 40):  "",
		strings.Repeat("0", 64):  "",
		strings.Repeat("c7", 32): strings.Repeat("c7", 32),
	} {
		if head, _ := githubDeliveryContext("push", &githubIdentity{After: githubIdentityValue(after)}); head != want {
			t.Errorf("a push with after %q names the head %q, want %q", after, head, want)
		}
	}
}
