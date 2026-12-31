//go:build testhooks

package checks_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestGateResultsCarryTheCICase(t *testing.T) {
	t.Parallel()
	const actions, other = "15368", "5341240"
	for _, row := range []struct {
		name    string
		runs    []cirecord.Check
		waits   bool
		reduced string
	}{
		{name: "in_progress_not_completed", runs: []cirecord.Check{{Name: "go-checks", CheckRunID: 11, AppID: actions, Status: "in_progress"}},
			waits: true, reduced: "running"},
		{name: "completed_without_conclusion_not_completed", runs: []cirecord.Check{{Name: "go-checks", CheckRunID: 11, AppID: actions, Status: "completed"}},
			waits: true, reduced: "unconcluded"},
		{name: "failed_is_not_waiting", runs: []cirecord.Check{{Name: "go-checks", CheckRunID: 11, AppID: actions, Status: "completed", Conclusion: "failure"}},
			reduced: "failed"},
		{name: "failure_beside_unfinished_is_not_waiting", runs: []cirecord.Check{
			{Name: "go-checks", CheckRunID: 11, AppID: other, Status: "completed", Conclusion: "failure"},
			{Name: "go-checks", CheckRunID: 12, AppID: actions, Status: "queued"}},
			reduced: "failed beside running"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gate, issue, h := newCICaseGateRig(t)
			head := h.Origin.SHA("p11")
			record := cievents.Head{Suites: []cievents.Suite{{ID: 1, AppID: 15368, AppSlug: "github-actions",
				Workflow: &cievents.Workflow{Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: 1,
					Attempts: []cievents.Attempt{{Number: 1}}}}}}
			for _, run := range row.runs {
				app, err := strconv.ParseInt(run.AppID, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				record.Runs = append(record.Runs, cievidence.CheckRun{Name: run.Name, ID: int64(run.CheckRunID), AppID: app, CheckSuiteID: 1,
					Status: cievidence.RunStatus(run.Status), Conclusion: cievidence.Conclusion(run.Conclusion)})
			}
			h.CI.Replace(head, record)
			h.SettleAsRecorded(70, head)
			snapshot, err := delivery.NewAttributor().LoadEveryWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
			if err != nil {
				t.Fatalf("load the window's snapshot: %v", err)
			}
			i := slices.IndexFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 70 })
			if i < 0 {
				t.Fatalf("the window's snapshot holds no #70: %+v", snapshot.PullRequests)
			}
			pull := snapshot.PullRequests[i]
			failed := slices.Contains(pull.FailedChecks, "go-checks")
			running := slices.ContainsFunc(pull.CheckRuns, func(run mergewindow.CheckRun) bool { return run.Name == "go-checks" && run.Running })
			unconcluded := slices.ContainsFunc(pull.CheckRuns, func(run mergewindow.CheckRun) bool {
				return run.Name == "go-checks" && !run.Running && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassNotCompleted
			})
			if want := map[string][3]bool{"running": {false, true, false}, "unconcluded": {false, false, true}, "failed": {true, false, false},
				"failed beside running": {true, true, false}}[row.reduced]; [3]bool{failed, running, unconcluded} != want {
				t.Fatalf("the snapshot carries go-checks failed %t, running %t, unconcluded %t (%+v); want it %s", failed, running, unconcluded, pull.CheckRuns, row.reduced)
			}
			ctx := mergebot.WithWindowCheckFailures(t.Context(), mergewindowtest.Repo, pull.ChecksHead, pull.FailedChecks)
			results, err := gate.ResultsAt(ctx, issue, head, mergewindowtest.Repo, h.Origin.SHA("main"), 70)
			if err != nil || !results.Read || !slices.Equal(results.Failing, []string{"c1"}) {
				t.Fatalf("the gate answers %+v (%v); want the results read, c1 failing", results, err)
			}
			var waiting, waitingRuns []string
			if row.waits {
				waiting, waitingRuns = []string{"c1"}, []string{"go-checks"}
			}
			if !slices.Equal(results.NotCompleted, waiting) || !slices.Equal(results.NotCompletedRuns, waitingRuns) {
				t.Fatalf("the gate hands over c1's ci case not_completed for %v, waiting for %v; want %v, waiting for %v",
					results.NotCompleted, results.NotCompletedRuns, waiting, waitingRuns)
			}
			if row.reduced == "failed beside running" {
				for _, other := range []struct{ repo, head string }{
					{"acme/other", head},
					{mergewindowtest.Repo, h.Origin.SHA("main")},
				} {
					ctx := mergebot.WithWindowCheckFailures(t.Context(), other.repo, other.head, pull.FailedChecks)
					got, err := gate.ResultsAt(ctx, issue, head, mergewindowtest.Repo, h.Origin.SHA("main"), 70)
					if err != nil || !slices.Equal(got.NotCompleted, []string{"c1"}) || !slices.Equal(got.NotCompletedRuns, []string{"go-checks"}) {
						t.Fatalf("an unrelated check snapshot at %s %s changed the gate result: %+v (%v)", other.repo, other.head, got, err)
					}
				}
			}
		})
	}
}

func newCICaseGateRig(t *testing.T) (*apiMoveDelivery.GateReader, string, *mergewindowtest.Harness) {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, served := resultsGitHubOfHeads(t, map[string]bool{mergewindowtest.Repo: true}, github)
	issue := testserver.IssueInRepository(t, handler, "GATE", mergewindowtest.Repo, "The gate's ci case at a head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	h := mergewindowtest.NewHarness(t, database)
	head := h.Origin.SHA("p11")
	h.Open(70, issue.Key, head, "b70", "main")
	apitest.WriteHead(t, database, mergewindowtest.Repo, 70, head, "open", issue.Key)
	deps := (*api.ServerDepsForTest(served))
	deps.GitHub = h.GitHubClient()
	deps.CIEvidence = h.CI
	return apiMoveDelivery.NewGateReader(deps, h.Evaluator.Worker), issue.Key, h
}
