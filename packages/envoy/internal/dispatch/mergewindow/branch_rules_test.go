package mergewindow_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func liveMainRules() mergewindow.GitHubReadinessRules {
	return mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok", "new-check"},
		Reviews: mergewindow.ReviewRules{Approvals: 2, CodeOwners: true},
		Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {15368}, "new-check": {15368}},
			MergeMethods: []string{"squash"}, Version: "v2"}}
}

// A decision judges each pull request whose GitHub facts were read under the rules it reads now,
// and holds unread each one read under other rules: GitHub's review decision and the runs a read
// kept answer the rules read with them. Rules of the same Version are the same rules. Rules of
// another Version are other rules even where what they require of checks and reviews compares
// equal: the Version counts each rule's parameters, such as the team a review rule requires, which
// that comparison cannot see. So facts read with no Version (by a release before the rules had
// one) are other rules too, where what they require of checks and reviews is what the rules read
// now require: that comparison cannot see a swap of the reviewer team either. A stack layer's rules
// come from its trunk, rules of another branch are not compared, no observation changes, and the
// snapshot the caller holds does not change.
//
// Fails where the window admits a pull request by facts read under other rules (an approval under
// a rule of one approval taken for two, or under a rule of another reviewer team, with or without
// a Version), where a stack layer escapes the check, where the read marks a pull request read under
// the same rules or another branch's rules, or where it changes an observation.
func TestAPullRequestReadUnderOtherRulesOfItsBranchIsUnread(t *testing.T) {
	t.Parallel()
	live := liveMainRules()
	layer := pull(2, issueAt("ACME", 2), func(p *mergewindow.PullRequest) {
		p.BaseRef = "b1"
		p.Stack = &mergewindow.StackPlace{Number: 1, Trunk: "main"}
		p.GitHubReadiness.BaseRef, p.GitHubReadiness.Rules.Ref = "b1", "main"
	})
	release := pull(3, issueAt("ACME", 3), func(p *mergewindow.PullRequest) {
		p.BaseRef = "release"
		p.GitHubReadiness.BaseRef, p.GitHubReadiness.Rules.Ref = "release", "release"
	})
	otherTeam := pull(4, issueAt("ACME", 4), func(p *mergewindow.PullRequest) {
		read := live
		read.Required = []string{"new-check", "ci-ok"}
		read.Checks.Version = "v1"
		p.GitHubReadiness.Rules = &read
	})
	unversioned := pull(5, issueAt("ACME", 5), func(p *mergewindow.PullRequest) {
		read := live
		read.Checks.Version = ""
		p.GitHubReadiness.Rules = &read
	})
	current := pull(6, issueAt("ACME", 6), func(p *mergewindow.PullRequest) {
		read := live
		p.GitHubReadiness.Rules = &read
	})
	s := window(pull(1, issueAt("ACME", 1)), layer, release, otherTeam, unversioned, current)
	got := s.WithBranchRules(live, nil)
	if !reflect.DeepEqual(got.Rules, live.Checks) || !slices.Equal(got.RequiredChecks, live.Required) || got.Unread != "" {
		t.Fatalf("the snapshot's rules = %+v, required %v, unread %q; want the read %+v and %v", got.Rules, got.RequiredChecks, got.Unread, live.Checks, live.Required)
	}
	for i, p := range got.PullRequests {
		if p.GitHubReadiness != s.PullRequests[i].GitHubReadiness {
			t.Fatalf("the read replaced #%d's observation", p.Number)
		}
		stale := p.Number == 1 || p.Number == 2 || p.Number == 4 || p.Number == 5
		if slices.Contains(p.Unread, mergewindow.UnreadReviewRules) != stale {
			t.Fatalf("#%d's unread facts are %v; want its rules unread: %t", p.Number, p.Unread, stale)
		}
		if cause := p.UnreadCauses[mergewindow.UnreadReviewRules]; stale && !strings.Contains(cause, "other rules") {
			t.Fatalf("#%d's rules are unread for %q, want the rules its facts were read under", p.Number, cause)
		}
	}
	if o := got.PullRequests[0].GitHubReadiness; !slices.Equal(o.Rules.Required, []string{"ci-ok"}) || o.Rules.Reviews.Approvals != 1 || o.HeadChecks == nil {
		t.Fatalf("the read changed #1's observation: %+v", o)
	}
	heads := mergewindow.Evaluate(got, answer(got)).Heads
	for _, n := range []int{1, 4, 5} {
		if _, v := verdictOf(t, heads, n); v.Kind != mergewindow.NotJudged || !slices.Contains(v.Unread, fmt.Sprintf("the effective rules for #%d", n)) {
			t.Fatalf("#%d's verdict is %+v, want Not judged for its effective rules", n, v)
		}
	}
	if _, v := verdictOf(t, heads, 6); slices.Contains(v.Unread, "the effective rules for #6") {
		t.Fatalf("#6's verdict is %+v, want its effective rules read", v)
	}
	if p := s.PullRequests[0]; slices.Contains(p.Unread, mergewindow.UnreadReviewRules) || p.UnreadCauses != nil {
		t.Fatalf("the read changed the caller's snapshot: unread %v, causes %v", p.Unread, p.UnreadCauses)
	}
}

// A read of the rules that fails, or answers the rules of another branch, leaves the snapshot with
// no rules and unread, so the window judges no pull request: an unread rule is unknown, not a pass.
//
// Fails where a failed read keeps the rules of an earlier read or judges pull requests without them.
func TestAFailedRulesReadJudgesNoPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		rules mergewindow.GitHubReadinessRules
		err   error
	}{
		{"the read fails", mergewindow.GitHubReadinessRules{}, errors.New("GitHub answered 502")},
		{"the read answers another branch", func() mergewindow.GitHubReadinessRules { r := liveMainRules(); r.Ref = "release"; return r }(), nil},
		{"the read answers no rules", mergewindow.GitHubReadinessRules{Ref: "main"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := window(pull(1, issueAt("ACME", 1)))
			s.Rules = mergewindow.BranchRules{Read: true, Version: "v1"}
			got := s.WithBranchRules(row.rules, row.err)
			if got.Rules.Read || got.Rules.Version != "" || got.Unread != mergewindow.UnreadBranchRules("main") {
				t.Fatalf("after the read the snapshot holds rules %+v and unread %q; want no rules and %q", got.Rules, got.Unread, mergewindow.UnreadBranchRules("main"))
			}
			judged := 0
			for _, h := range mergewindow.Evaluate(got, answer(got)).Heads {
				for _, p := range h.PullRequests {
					if p.Kind != mergewindow.NotJudged {
						judged++
					}
				}
			}
			if judged != 0 {
				t.Fatalf("with the rules unread the window judged %d pull requests, want none", judged)
			}
		})
	}
}
