//go:build testhooks

package checks_test

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ciOKHead(index int) string {
	return fmt.Sprintf("c0%038x", index)
}

func ciOKRunStarted(id int64, name, conclusion string, started time.Time) map[string]any {
	run := apitest.CompletedRun(id, name, conclusion)
	run["started_at"] = started.Format(time.RFC3339)
	run["completed_at"] = started.Add(10 * time.Minute).Format(time.RFC3339)
	return run
}

func ciOKServed(t *testing.T) (*api.ServerForTest, *store.Store, *ciEachHeadGitHub, string) {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, served := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := testserver.IssueInRepository(t, handler, "CIOK", "acme/widgets", "A check CI proves after ci-ok's evidence ends")
	return served, database, github, issue.Key
}

func ciOKCheckOf(issue, ciCheck string) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{BlockID: "c1", IssueKey: issue, ArtifactID: "verification", Text: "The server builds at the head.",
		When: docs.CheckWhenBeforeMerge, NegativeControl: "Break the build.", CICheck: ciCheck, Version: 1, Results: []displaymodel.CheckResult{}}
}

func ciOKDerived(t *testing.T, served *api.ServerForTest, issue string, check displaymodel.CheckBlock) displaymodel.CheckBlock {
	t.Helper()
	checks := []displaymodel.CheckBlock{check}
	reader := api.NewComparisonReaderForTest(served, checkkit.NoCommitNamedForTest, false, map[string]core.RepositoryAnswerForTest{})
	checkkit.ComparisonReaderLearnForTest(reader, t.Context(), checks)
	if _, err := api.ServerDeriveCIResultsForTest(served, t.Context(), reader, issue, checks, nil); err != nil {
		t.Fatalf("derive the CI results of %s: %v", issue, err)
	}
	if checks[0].CI == nil {
		t.Fatalf("the read derived no ci member for %s's check naming %q", issue, check.CICheck)
	}
	return checks[0]
}

func ciOKWants(t *testing.T, what string, derived displaymodel.CheckBlock, head, state, ciCase, verdict string, runID int64) {
	t.Helper()
	ci := derived.CI
	if ci.State != state || ci.Case != ciCase || ci.Commit != head {
		t.Fatalf("%s: ci is %s for %q at %s (%s), want %s for %q at %s", what, ci.State, ci.Case, ci.Commit, ci.Detail, state, ciCase, head)
	}
	switch {
	case verdict == "" && len(derived.Results) != 0:
		t.Fatalf("%s: the read derived %+v, want no result", what, derived.Results)
	case verdict != "" && (len(derived.Results) != 1 || derived.Results[0].Verdict != verdict || derived.Results[0].CommitSHA != head ||
		derived.Results[0].ID != core.CiResultIDPrefixForTest+strconv.FormatInt(runID, 10)):
		t.Fatalf("%s: the read derived %+v, want one result of %s at %s from run %d", what, derived.Results, verdict, head, runID)
	}
}

func TestACIOKRunFromTheEvidenceEndOnDerivesNoResult(t *testing.T) {
	t.Parallel()
	served, database, github, issue := ciOKServed(t)
	end := contracts.CIOKEvidenceEnd
	noStart := ciOKRunStarted(108, "ci-ok", "success", end.Add(-time.Hour))
	delete(noStart, "started_at")
	for index, row := range []struct {
		name                   string
		ciCheck                string
		runs                   []map[string]any
		state, ciCase, verdict string
		runID                  int64
	}{
		{name: "a ci-ok success that started an hour after the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(101, "ci-ok", "success", end.Add(time.Hour))},
			state: model.CIStateNoResult, ciCase: checkkit.CiCaseAbsentForTest},
		{name: "a ci-ok success that started at the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(102, "ci-ok", "success", end)},
			state: model.CIStateNoResult, ciCase: checkkit.CiCaseAbsentForTest},
		{name: "a ci-ok failure that started after the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(103, "ci-ok", "failure", end.Add(time.Minute))},
			state: model.CIStateNoResult, ciCase: checkkit.CiCaseAbsentForTest},
		{name: "a run of another name of ci-ok's after the end", ciCheck: "ci-ok (run 7 tests this head)",
			runs:  []map[string]any{ciOKRunStarted(104, "ci-ok (run 7 tests this head)", "success", end.Add(time.Hour))},
			state: model.CIStateNoResult, ciCase: checkkit.CiCaseAbsentForTest},
		{name: "a ci-ok success GitHub gives no start", ciCheck: "ci-ok", runs: []map[string]any{noStart},
			state: model.CIStateNoResult, ciCase: checkkit.CiCaseAbsentForTest},
		{name: "a ci-ok success that started a second before the end and completed after it", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(105, "ci-ok", "success", end.Add(-time.Second))},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 105},
		{name: "a ci-ok failure that started before the end", ciCheck: "ci-ok",
			runs:  []map[string]any{ciOKRunStarted(106, "ci-ok", "failure", end.Add(-time.Hour))},
			state: model.CIStateFail, ciCase: "failure", verdict: model.CIStateFail, runID: 106},
		{name: "a pass from before the end beside a later plain run", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(110, "ci-ok", "success", end.Add(-time.Hour)),
				ciOKRunStarted(111, "ci-ok", "success", end.Add(time.Hour)),
			},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 110},
		{name: "the later plain run listed first", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(113, "ci-ok", "failure", end.Add(time.Hour)),
				ciOKRunStarted(112, "ci-ok", "success", end.Add(-time.Hour)),
			},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 112},
		{name: "a fail from before the end beside a later pass", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(114, "ci-ok", "failure", end.Add(-time.Hour)),
				ciOKRunStarted(115, "ci-ok", "success", end.Add(time.Hour)),
			},
			state: model.CIStateFail, ciCase: "failure", verdict: model.CIStateFail, runID: 114},
		{name: "the newer of two runs from before the end", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(116, "ci-ok", "failure", end.Add(-2*time.Hour)),
				ciOKRunStarted(117, "ci-ok", "success", end.Add(-time.Hour)),
				ciOKRunStarted(118, "ci-ok", "failure", end.Add(time.Hour)),
			},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 117},
		{name: "two runs after the end", ciCheck: "ci-ok",
			runs: []map[string]any{
				ciOKRunStarted(119, "ci-ok", "success", end.Add(time.Hour)),
				ciOKRunStarted(120, "ci-ok", "success", end.Add(2*time.Hour)),
			},
			state: model.CIStateNoResult, ciCase: checkkit.CiCaseAbsentForTest},
		{name: "another job's success after the end", ciCheck: "go-checks",
			runs:  []map[string]any{ciOKRunStarted(107, "go-checks", "success", end.Add(time.Hour))},
			state: model.CIStatePass, ciCase: "success", verdict: model.CIStatePass, runID: 107},
	} {
		head := ciOKHead(index)
		apitest.WriteHead(t, database, "acme/widgets", 70, head, "open", issue)
		github.Deliver(t, "acme/widgets", head, row.runs...)
		ciOKWants(t, row.name, ciOKDerived(t, served, issue, ciOKCheckOf(issue, row.ciCheck)), head, row.state, row.ciCase, row.verdict, row.runID)
	}
}
