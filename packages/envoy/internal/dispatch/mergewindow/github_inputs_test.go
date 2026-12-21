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
	for _, tc := range []struct {
		name string
		cap  int
		high mergewindow.VerdictKind
	}{
		{"queued_retained", 1, mergewindow.WaitsForCap},
		{"last_place", 2, mergewindow.Free},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p1 := pull(1, issueAt("ACME", 99), queued)
			p2 := pull(2, issueAt("ACME", 1))
			p3 := pull(3, issueAt("ACME", 2))
			for _, p := range []*mergewindow.PullRequest{&p1, &p2, &p3} {
				mergewindowtest.SetGitHubInputs(p, "base")
				o := p.GitHubReadiness
				o.Rules.Required = append(o.Rules.Required, mergewindow.CheckRunName)
				o.Rules.Checks.CheckApps[mergewindow.CheckRunName] = []int64{ownApp}
				o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
					Name: mergewindow.CheckRunName, Run: 2, App: ownApp, State: "COMPLETED", Conclusion: "FAILURE",
				})
			}
			p1.GitHubReadiness.Review = "CHANGES_REQUESTED"
			s := capped(tc.cap, inQueue(1), p1, p2, p3)
			s.Producer = mergewindow.AdmissionProducer{App: ownApp}
			e := evaluate(s)
			want := map[int]mergewindow.VerdictKind{1: mergewindow.Free, 2: tc.high, 3: mergewindow.WaitsForCap}
			for _, a := range e.Admissions {
				if expected, ok := want[a.Number]; !ok || a.Kind != expected {
					t.Errorf("#%d admission = %s, want %s", a.Number, a.Kind, expected)
				}
				delete(want, a.Number)
			}
			if len(want) > 0 {
				t.Fatalf("missing admissions: %v", want)
			}
		})
	}
}
