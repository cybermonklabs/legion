package mergewindow_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestObservedRequiredCheckUsesTheLatestResultOfEachProducer(t *testing.T) {
	t.Parallel()
	const app, foreign = mergewindowtest.RequiredCheckApp, 42
	run := func(id, app int64, conclusion string) mergewindow.GitHubCheckEvidence {
		return mergewindow.GitHubCheckEvidence{Name: "ci-ok", Run: id, App: app, State: "COMPLETED", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name string
		pins []int64
		runs []mergewindow.GitHubCheckEvidence
		want bool
	}{
		{"latest run of the pinned App", []int64{app}, []mergewindow.GitHubCheckEvidence{run(20, app, "SUCCESS"), run(10, app, "FAILURE")}, true},
		{"foreign success cannot cover a pinned failure", []int64{app}, []mergewindow.GitHubCheckEvidence{run(20, foreign, "SUCCESS"), run(10, app, "FAILURE")}, false},
		{"neutral required check run", []int64{app}, []mergewindow.GitHubCheckEvidence{run(10, app, "NEUTRAL")}, true},
		{"skipped required check run", []int64{app}, []mergewindow.GitHubCheckEvidence{run(10, app, "SKIPPED")}, true},
		{"a failing status beside a passing App", nil, []mergewindow.GitHubCheckEvidence{run(10, app, "SUCCESS"), {Name: "ci-ok", State: "FAILURE"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pull(1, issueAt("ACME", 1))
			o := p.GitHubReadiness
			o.Rules.Checks.CheckApps["ci-ok"] = tc.pins
			o.HeadChecks.Contexts = tc.runs
			got := mergewindow.GitHubAdmission(p, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if got.Ready != tc.want || !tc.want && got.Failed != "ci-ok" {
				t.Fatalf("GitHub observations produced %+v, want ready=%t", got, tc.want)
			}
		})
	}
}
