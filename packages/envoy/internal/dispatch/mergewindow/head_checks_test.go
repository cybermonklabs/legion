package mergewindow_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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

// A required check the rules pin to no App passes by its commit status only where its name is not
// one that Dispatch's or Legion's own processes post (spec R32, R11e). For legion-verdict, required
// and unpinned: a status alone passes nothing; a passing run beside a failing status passes; and a
// status at the test merge does not take the check from the head's run, whether it passes or fails
// there. Controls: an ordinary unpinned check passes by a passing status alone, fails by a failing
// one, and a status of it at the test merge still decides it over the head.
// Fails where the admission reads a status of legion-verdict as a result or a reason to read the
// test merge.
func TestAStatusOfASelfPostedCheckIsNoResultOfIt(t *testing.T) {
	t.Parallel()
	const verdictApp = 5341241
	verdict, lint := checknames.LegionVerdictCheck, "lint"
	run := func(name, conclusion string) mergewindow.GitHubCheckEvidence {
		return mergewindow.GitHubCheckEvidence{Name: name, Run: 5, App: verdictApp, State: "COMPLETED", Conclusion: conclusion}
	}
	status := func(name, state string) mergewindow.GitHubCheckEvidence {
		return mergewindow.GitHubCheckEvidence{Name: name, State: state}
	}
	for _, row := range []struct {
		name        string
		check       string
		head, merge []mergewindow.GitHubCheckEvidence
		ready       bool
	}{
		{"a_verdict_status_alone", verdict, []mergewindow.GitHubCheckEvidence{status(verdict, "SUCCESS")}, nil, false},
		{"a_passing_verdict_run_beside_a_failing_status", verdict,
			[]mergewindow.GitHubCheckEvidence{run(verdict, "SUCCESS"), status(verdict, "FAILURE")}, nil, true},
		{"a_failing_verdict_status_at_the_test_merge", verdict,
			[]mergewindow.GitHubCheckEvidence{run(verdict, "SUCCESS")}, []mergewindow.GitHubCheckEvidence{status(verdict, "FAILURE")}, true},
		{"a_passing_verdict_status_at_the_test_merge", verdict,
			[]mergewindow.GitHubCheckEvidence{run(verdict, "FAILURE")}, []mergewindow.GitHubCheckEvidence{status(verdict, "SUCCESS")}, false},
		{"an_ordinary_status_alone", lint, []mergewindow.GitHubCheckEvidence{status(lint, "SUCCESS")}, nil, true},
		{"an_ordinary_failing_status", lint, []mergewindow.GitHubCheckEvidence{status(lint, "FAILURE")}, nil, false},
		{"an_ordinary_failing_status_at_the_test_merge", lint,
			[]mergewindow.GitHubCheckEvidence{run(lint, "SUCCESS")}, []mergewindow.GitHubCheckEvidence{status(lint, "FAILURE")}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := pull(1, issueAt("ACME", 1))
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, row.check)
			o.Rules.Checks.Version = mergewindowtest.RulesVersion(*o.Rules)
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, row.head...)
			o.MergeChecks.Contexts = row.merge
			got := mergewindow.GitHubAdmission(p, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if got.Ready != row.ready || !row.ready && (got.Failed != row.check || !strings.Contains(got.Reason, "the required check "+row.check)) {
				t.Fatalf("the admission answers %+v, want ready=%t, else %s failed", got, row.ready, row.check)
			}
		})
	}
}
