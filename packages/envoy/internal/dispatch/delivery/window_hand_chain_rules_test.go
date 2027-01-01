package delivery

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestAChainMadeByHandIsReadUnderItsTrunksRules reads the readiness of a pull request based on the
// head branch of another open pull request, a layer of a chain made by hand that the merge bot
// makes a GitHub stack before it merges it, under the trunk's rules, as a layer of a GitHub stack
// is; a pull request based on any other branch is read under that branch's rules.
func TestAChainMadeByHandIsReadUnderItsTrunksRules(t *testing.T) {
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, head := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 1, HeadRef: "lower", HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "open"},
		{Repo: "acme/widgets", Number: 2, HeadRef: "upper", HeadSHA: strings.Repeat("b", 40), BaseRef: "lower", State: "open"},
		{Repo: "acme/widgets", Number: 3, HeadRef: "gone", HeadSHA: strings.Repeat("c", 40), BaseRef: "main", State: "closed"},
	} {
		if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := r.readinessRepo(ctx, repo, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	approved := json.RawMessage(`"APPROVED"`)
	for _, row := range []struct {
		name      string
		pull      windowGitHubPull
		ref       string
		candidate bool
	}{
		{"on the trunk", windowGitHubPull{Number: 1, State: "OPEN", BaseRef: "main"}, "main", true},
		{"on another open pull request's head branch", windowGitHubPull{Number: 2, State: "OPEN", BaseRef: "lower"}, "main", true},
		{"on a closed pull request's head branch", windowGitHubPull{Number: 4, State: "OPEN", BaseRef: "gone"}, "gone", false},
		{"on a branch no pull request heads", windowGitHubPull{Number: 5, State: "OPEN", BaseRef: "release"}, "release", false},
		{"in a GitHub stack", windowGitHubPull{Number: 6, State: "OPEN", BaseRef: "upper", Stack: &windowStack{Number: 9, BaseRef: "main"}}, "main", true},
		{"whose stack is not read", windowGitHubPull{Number: 7, State: "OPEN", BaseRef: "lower", StackUnread: true}, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.pull.ReviewDecision = approved
			if ref := scope.rulesRef(row.pull); ref != row.ref {
				t.Fatalf("#%d is read under the rules of %q, want %q (chain heads %v)", row.pull.Number, ref, row.ref, scope.chainHeads)
			}
			if candidate := scope.candidate(row.pull); candidate != row.candidate {
				t.Fatalf("#%d is a candidate for a full read: %t, want %t", row.pull.Number, candidate, row.candidate)
			}
		})
	}
}
