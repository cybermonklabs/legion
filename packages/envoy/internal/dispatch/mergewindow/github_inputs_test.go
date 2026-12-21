package mergewindow_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestWindowReadyFromGitHubInputs(t *testing.T) {
	t.Parallel()
	const ownApp, foreignApp int64 = 7, 42
	for _, tc := range mergewindowtest.GitHubInputCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			p := pull(1, issueAt("INFRA", 10))
			s := window(p)
			mergewindowtest.SetGitHubInputs(&p, s.BaseSHA)
			tc.Change(&p)
			got := mergewindow.WindowReadiness(p, s.BaseSHA, mergewindow.AdmissionProducer{App: ownApp})
			if got.Ready != tc.Ready || got.Failed != tc.Failed {
				t.Fatalf("Ready = %+v; want ready=%v, failed=%q", got, tc.Ready, tc.Failed)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		check    string
		pins     []int64
		observed []mergewindow.GitHubCheckEvidence
		want     bool
	}{
		{
			name:  "own_check_missing",
			check: "merge-window", pins: []int64{ownApp}, want: true,
		},
		{
			name:  "own_check_failed",
			check: "Legion merge order", pins: []int64{ownApp}, want: true,
			observed: []mergewindow.GitHubCheckEvidence{{Name: "Legion merge order", App: ownApp, Run: 40, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name:  "own_name_wrong_app",
			check: "merge-window", pins: []int64{ownApp, foreignApp},
			observed: []mergewindow.GitHubCheckEvidence{{Name: "merge-window", App: foreignApp, Run: 41, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := pull(1, issueAt("INFRA", 10))
			s := window(p)
			s.RequiredChecks = []string{tc.check}
			s.Rules = mergewindow.BranchRules{Read: true, MergeQueue: true, CheckApps: map[string][]int64{tc.check: tc.pins}}
			p.GitHubReadiness = &mergewindow.GitHubReadiness{
				Head: p.Head, Base: s.BaseSHA, BaseRef: p.BaseRef, Review: "APPROVED", Conflict: "MERGEABLE",
				Rules:       &mergewindow.GitHubReadinessRules{Ref: p.BaseRef, Required: s.RequiredChecks, Checks: s.Rules},
				HeadChecks:  &mergewindow.GitHubReadinessChecks{Commit: p.Head, Contexts: tc.observed},
				MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "merge-commit"},
			}
			got := mergewindow.WindowReadiness(p, s.BaseSHA, mergewindow.AdmissionProducer{App: ownApp})
			if got.Ready != tc.want {
				t.Errorf("Ready = %+v; want ready=%v", got, tc.want)
			}
			if !tc.want && got.Failed != tc.check {
				t.Errorf("readiness must name the foreign required check, got %+v", got)
			}
		})
	}
}
