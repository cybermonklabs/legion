package mergewindow_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func liveMainRules() mergewindow.GitHubReadinessRules {
	return mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok", "new-check"},
		Reviews: mergewindow.ReviewRules{Approvals: 2, CodeOwners: true},
		Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {15368}, "new-check": {15368}},
			MergeMethods: []string{"squash"}, Version: "v2"}}
}

// The rules a decision reads are the rules of the snapshot and of each pull request's observation
// whose rules came from the same branch, a stack layer's from its trunk among them: each keeps the
// checks it read and when it read them. An observation of another branch's rules keeps them, and
// the snapshot the caller holds does not change.
//
// Fails where the window admits a pull request by the rules its observation read before the
// change, where a stack layer keeps its old rules, or where the read changes another branch's.
func TestTheRulesADecisionReadsAreTheRulesOfEachObservationOfTheirBranch(t *testing.T) {
	t.Parallel()
	layer := pull(2, issueAt("ACME", 2), func(p *mergewindow.PullRequest) {
		p.BaseRef = "b1"
		p.Stack = &mergewindow.StackPlace{Number: 1, Trunk: "main"}
		p.GitHubReadiness.BaseRef, p.GitHubReadiness.Rules.Ref = "b1", "main"
	})
	release := pull(3, issueAt("ACME", 3), func(p *mergewindow.PullRequest) {
		p.BaseRef = "release"
		p.GitHubReadiness.BaseRef, p.GitHubReadiness.Rules.Ref = "release", "release"
	})
	s := window(pull(1, issueAt("ACME", 1)), layer, release)
	readAt := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for _, p := range s.PullRequests {
		p.GitHubReadiness.Rules.ReadAt = readAt
	}
	live := liveMainRules()
	got := s.WithBranchRules(live, nil)
	if !reflect.DeepEqual(got.Rules, live.Checks) || !slices.Equal(got.RequiredChecks, live.Required) || got.Unread != "" {
		t.Fatalf("the snapshot's rules = %+v, required %v, unread %q; want the read %+v and %v", got.Rules, got.RequiredChecks, got.Unread, live.Checks, live.Required)
	}
	for _, p := range got.PullRequests {
		o := p.GitHubReadiness
		if p.Number == 3 {
			if o.Rules.Ref != "release" || o.Rules.Checks.Version != "" || slices.Contains(o.Rules.Required, "new-check") {
				t.Fatalf("the read of main changed #3's rules of release: %+v", o.Rules)
			}
			continue
		}
		if !slices.Equal(o.Rules.Required, live.Required) || !reflect.DeepEqual(o.Rules.Checks, live.Checks) || o.Rules.Reviews != live.Reviews {
			t.Fatalf("#%d's observation keeps the rules %+v, want the read %+v", p.Number, o.Rules, live)
		}
		if !o.Rules.ReadAt.Equal(readAt) || o.HeadChecks == nil || len(o.HeadChecks.Contexts) == 0 {
			t.Fatalf("#%d's observation lost when it read its rules (%s) or the checks it read (%+v)", p.Number, o.Rules.ReadAt, o.HeadChecks)
		}
	}
	if o := s.PullRequests[0].GitHubReadiness; o.Rules.Checks.Version != "" || slices.Contains(o.Rules.Required, "new-check") {
		t.Fatalf("the read changed the caller's snapshot: %+v", o.Rules)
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
