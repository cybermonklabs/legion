package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestMergeBotReadyFromGitHubInputs(t *testing.T) {
	t.Parallel()
	const foreignApp int64 = 42000
	for _, tc := range mergewindowtest.GitHubInputCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(1, 1)
			mergewindowtest.SetGitHubInputs(&p, botBaseSHA)
			tc.Change(&p)
			got := mergebot.Ready(p, freeAdmission(p), mergebot.IssueResults{Read: true}, botBranch, botBaseSHA)
			if got.Ready != tc.Ready {
				t.Fatalf("Ready = %+v; want ready=%v", got, tc.Ready)
			}
			if tc.Failed == "ci-ok" && got.Reason != mergebot.LeftOutCIOKNotPassed {
				t.Errorf("readiness must name ci-ok, got %+v", got)
			}
		})
	}
	for _, tc := range []struct {
		name string
		pins []int64
		runs []mergewindow.GitHubCheckEvidence
		want bool
	}{
		{
			name: "own_check_missing",
			pins: []int64{mergebot.MergeBotApp},
			want: true,
		},
		{
			name: "own_name_wrong_app",
			pins: []int64{foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name: "all_pins_must_pass",
			pins: []int64{mergebot.MergeBotApp, foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name: "other_pin_passing_beside_missing_own",
			pins: []int64{mergebot.MergeBotApp, foreignApp},
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "SUCCESS"}},
			want: true,
		},
		{
			name: "foreign_same_name_unpinned",
			runs: []mergewindow.GitHubCheckEvidence{{Name: "merge-bot", App: foreignApp, Run: 25, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(1, 1)
			required := []string{"merge-bot"}
			pins := map[string][]int64{"merge-bot": tc.pins}
			p.GitHubReadiness = &mergewindow.GitHubReadiness{
				Head: p.Head, Base: botBaseSHA, BaseRef: botBranch, Review: "APPROVED", Conflict: "MERGEABLE",
				Rules:       &mergewindow.GitHubReadinessRules{Ref: botBranch, Required: required, Checks: mergewindow.BranchRules{Read: true, CheckApps: pins}},
				HeadChecks:  &mergewindow.GitHubReadinessChecks{Commit: p.Head, Contexts: tc.runs},
				MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "merge-commit"},
			}
			got := mergebot.Ready(p, freeAdmission(p), mergebot.IssueResults{Read: true}, botBranch, botBaseSHA)
			if got.Ready != tc.want {
				t.Errorf("Ready = %+v; want ready=%v", got, tc.want)
			}
			if !tc.want && got.Check != "merge-bot" {
				t.Errorf("readiness must name the foreign required check, got %+v", got)
			}
		})
	}
	for _, tc := range []struct {
		name, state, conclusion string
	}{
		{name: "pr_title_pending_after_stage", state: "IN_PROGRESS"},
		{name: "pr_title_failed_after_stage", state: "COMPLETED", conclusion: "FAILURE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			p := &r.readiness.Snapshot.PullRequests[0]
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, "pr-title")
			o.Rules.Checks.CheckApps["pr-title"] = []int64{15368}
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: "pr-title", Run: 2, App: 15368, State: tc.state, Conclusion: tc.conclusion,
			})
			r.step(t)
			if len(g.merges()) != 0 || g.check(p.Head) == "success" || !strings.Contains(landingFailure(t, r), "pr-title") {
				t.Fatalf("landing on same-head title regression: merges=%v, check=%q, failure=%q",
					g.merges(), g.check(p.Head), landingFailure(t, r))
			}
		})
	}
}

func TestLandingWaitsForGitHubInputsOnTheBaseItsFirstMergeMade(t *testing.T) {
	r, g := newLandingRig(t)
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.check("head-2") == "success" {
		t.Fatalf("landing used the old base for the second unit: merges=%v, check=%q", got, g.check("head-2"))
	}
	if failure := landingFailure(t, r); failure != "" {
		t.Fatalf("a stale read must wait, not reject the landing: %s", failure)
	}
	s := &r.readiness.Snapshot
	s.BaseSHA = g.main
	for i := range s.PullRequests {
		mergewindowtest.SetGitHubInputs(&s.PullRequests[i], s.BaseSHA)
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
		t.Fatalf("a fresh read did not allow the next unit: merges=%v", got)
	}
}
