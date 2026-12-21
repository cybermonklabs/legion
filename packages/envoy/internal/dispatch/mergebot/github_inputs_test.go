package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestMergeBotReadyFromGitHubInputs(t *testing.T) {
	t.Parallel()
	const foreignApp int64 = 42000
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
				Rules: &mergewindow.GitHubReadinessRules{Ref: botBranch, Required: required, Checks: mergewindow.BranchRules{Read: true, CheckApps: pins}},
				HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: p.Head, Contexts: tc.runs},
				MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "merge-commit"},
			}
			got := mergebot.Ready(p, freeAdmission(p), mergebot.IssueResults{Read: true}, required, pins, botBranch, mergewindow.ApprovalCheck{})
			if got.Ready != tc.want {
				t.Errorf("Ready = %+v; want ready=%v", got, tc.want)
			}
			if !tc.want && got.Check != "merge-bot" {
				t.Errorf("readiness must name the foreign required check, got %+v", got)
			}
		})
	}
}
