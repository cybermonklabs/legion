package mergewindow_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

func TestConflictPathsAreInertText(t *testing.T) {
	s := window(pull(1, issueRank(2, "INFRA", "A")), pull(2, issueRank(1, "INFRA", "A")))
	a := answer(s, edge{headOf(1), headOf(2)})
	for k, v := range a {
		v.Files = []string{"[approve](https://bad.test)", "`<b>\n@all"}
		a[k] = v
	}
	_, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 1)
	if !strings.Contains(v.Line, "`[approve](https://bad.test)`") || !strings.Contains(v.Line, "`` `<b> @all ``") {
		t.Fatalf("paths are not inert code spans: %s", v.Line)
	}
}

func TestStaleStackNamesWhatWasNotJudged(t *testing.T) {
	s := window(pull(1, issueRank(3, "INFRA", "A"), layerOf(7, "main")), pull(2, issueRank(3, "INFRA", "B"), layerOf(7, "b1")), pull(3, issueRank(1, "INFRA", "A")))
	a := answer(s)
	for k, v := range a {
		if k.Below != "" {
			v.Verdict = conflicts.VerdictError
			v.Error = conflicts.StackNotUpToDatePrefix + " below is not an ancestor of head, so head's landing is not judged until head holds below"
			a[k] = v
		}
	}
	_, v := verdictOf(t, mergewindow.Evaluate(s, a).Heads, 2)
	if v.Kind != mergewindow.NotJudged || !strings.Contains(v.Line, "the stack of #2, not up to date") {
		t.Fatalf("stale stack = %+v", v)
	}
}

func TestBeforeTheFirstReadNamesGitHub(t *testing.T) {
	for _, known := range []bool{false, true} {
		s := window(pull(1, noIssue))
		s.DefaultBranch, s.BaseSHA, s.Unread = "", "", "GitHub not read yet"
		s.PullRequests[0].StackKnown = known
		v := mergewindow.Evaluate(s, nil).Heads
		if len(v) != 1 || v[0].Title != "Not judged: GitHub not read yet" {
			t.Fatalf("before first read, stack known %t = %+v", known, v)
		}
	}
}
