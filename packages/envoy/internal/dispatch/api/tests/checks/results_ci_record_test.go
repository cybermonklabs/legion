//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func workflowRunsFixture(t *testing.T, name string, count int) []apitest.CiWorkflowRun {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../testdata", name))
	if err != nil {
		t.Fatalf("read the workflow runs of %s: %v", name, err)
	}
	var runs []apitest.CiWorkflowRun
	for line := range bytes.Lines(data) {
		var run struct {
			ID           int64  `json:"id"`
			CheckSuiteID int64  `json:"check_suite_id"`
			Path         string `json:"path"`
			Event        string `json:"event"`
			RunAttempt   int    `json:"run_attempt"`
			RunStartedAt string `json:"run_started_at"`
		}
		if err := json.Unmarshal(line, &run); err != nil {
			t.Fatalf("decode the workflow run %q of %s: %v", line, name, err)
		}
		runs = append(runs, apitest.CiWorkflowRun{Suite: run.CheckSuiteID, Path: run.Path, Event: run.Event, RunID: run.ID,
			Attempt: run.RunAttempt, StartedAt: run.RunStartedAt})
	}
	if len(runs) != count {
		t.Fatalf("testdata/%s holds %d workflow runs, want the %d GitHub listed", name, len(runs), count)
	}
	return runs
}

func deliverCIRunsAlone(t *testing.T, rig *apitest.CiRecordRig, repo, sha string, runs []map[string]any) {
	t.Helper()
	rig.W().RunObjects(repo, sha, runs...)
}

func ciRecordLacks(head, repo string, number int, name string) string {
	return fmt.Sprintf("Dispatch's CI record of %s, the head of %s#%d does not hold every fact of the runs named %s: ", head, repo, number, name)
}

func assertReadFailed(t *testing.T, check displaymodel.CheckBlock, run string, words ...string) {
	t.Helper()
	apitest.AssertCI(t, check, run, model.CIStateUnread, checkkit.CiCaseReadFailedForTest, apitest.CiUnconcludedLineOf(check.BlockID, run, checkkit.CiCaseReadFailedForTest))
	for _, word := range words {
		if !strings.Contains(check.CI.Detail, word) {
			t.Errorf("check %s's detail %q does not name %q", check.BlockID, check.CI.Detail, word)
		}
	}
	if len(check.Results) != 0 || check.PassStands.Answer == model.PassStandsYes {
		t.Errorf("check %s holds %+v and pass_stands %+v, want no result and no pass", check.BlockID, check.Results, check.PassStands)
	}
}

// TestAHeadWhoseRecordLacksANeededSuiteReadsUnread: a check whose name a gap of Dispatch's CI
// record touches reads unread for read_failed, never a pass, and its detail names the head and the
// gap. At an open pull request's current head, a record that holds go-test's run and nothing of
// its suite says that suite has not completed; once the suite's workflow run and completion reach
// the record, the check passes from the run. A head the record holds no row of says the record
// holds none, at an open pull request's current head and at a merged pull request's final head
// alike, for go-test and for lint: missing evidence reads unread, never absent and never a pass.
// Mutants: SelectionInput leaving the record's gaps out (the first head passes from run 41 before
// its suite completed; fails); a head with no row read as a known head with no runs (each name
// absent; fails).
func TestAHeadWhoseRecordLacksANeededSuiteReadsUnread(t *testing.T) {
	t.Parallel()
	handler, database, record, _ := testserver.ResultsGitHubCI(t)
	testserver.IssueInRepository(t, handler, "RESRL", "acme/widgets", "A record that lacks a suite")
	pass := func() map[string]any { return apitest.CompletedRun(41, apitest.CiCheckRun, "success") }
	open := func(t *testing.T, index int) (string, string, int) {
		key := apitest.IssueOfProject(t, handler, "RESRL", fmt.Sprintf("open head %d", index), apitest.CiCheckBlock("c1", apitest.CiCheckKept))
		head := fmt.Sprintf("%040x", index)
		apitest.WriteHead(t, database, "acme/widgets", 100+index, head, "open", key)
		return key, head, 100 + index
	}
	t.Run("a record that lacks the suite's facts", func(t *testing.T) {
		t.Parallel()
		key, head, number := open(t, 1)
		deliverCIRunsAlone(t, record, "acme/widgets", head, []map[string]any{pass()})
		assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1"), apitest.CiCheckRun,
			ciRecordLacks(head, "acme/widgets", number, apitest.CiCheckRun)+"check suite 41 has not completed")

		apitest.DeliverCIRuns(t, record, "acme/widgets", head, []map[string]any{pass()})
		assertDerived(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1"), 41, apitest.CiCheckRun, "success", model.CIStatePass, head)
	})
	t.Run("a head the record holds no row of", func(t *testing.T) {
		t.Parallel()
		key, head, number := open(t, 2)
		assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1"), apitest.CiCheckRun,
			ciRecordLacks(head, "acme/widgets", number, apitest.CiCheckRun)+"the record holds no row of the head")
	})
	t.Run("a merged head the record holds no row of", func(t *testing.T) {
		t.Parallel()
		key := apitest.IssueOfProject(t, handler, "RESRL", "merged head", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
			apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="lint"`))
		head := fmt.Sprintf("%040x", 4)
		apitest.WriteHead(t, database, "acme/widgets", 104, head, "merged", key)

		read := apitest.ReadResults(t, handler, key)
		assertReadFailed(t, apitest.CheckOf(t, read, "c1"), apitest.CiCheckRun,
			ciRecordLacks(head, "acme/widgets", 104, apitest.CiCheckRun)+"the record holds no row of the head")
		assertReadFailed(t, apitest.CheckOf(t, read, "c2"), "lint",
			ciRecordLacks(head, "acme/widgets", 104, "lint")+"the record holds no row of the head")
	})
}

type ciOneAnswerRow struct {
	name          string
	repo          string
	job           string
	runs          []map[string]any
	workflows     []apitest.CiWorkflowRun
	alone         bool
	state, ciCase string
	result        string
}

func ciOneAnswerRows(t *testing.T) []ciOneAnswerRow {
	t.Helper()
	twoWorkflows := checkRunsFixture(t, "check-runs-two-workflows.jsonl", 155)
	twoWorkflowRuns := append(workflowRunsFixture(t, "workflow-runs-two-workflows.jsonl", 3),
		workflowRunsFixture(t, "workflow-run-attempts-rerun.jsonl", 2)...)
	partial := checkRunsFixture(t, "check-runs-partial-rerun.jsonl", 314)
	return []ciOneAnswerRow{
		{name: "LINUX-3358 with no workflows entry", repo: "acme/widgets", job: "unit-tests-2 / test", runs: twoWorkflows, workflows: twoWorkflowRuns,
			state: model.CIStatePass, ciCase: "success", result: "ci-run:149587544943"},
		{name: "LINUX-3358 with run-required-jobs.yaml named", repo: "acme/entries", job: "unit-tests-2 / test", runs: twoWorkflows, workflows: twoWorkflowRuns,
			state: model.CIStatePass, ciCase: "success", result: "ci-run:149586833002"},
		{name: "BET-2252", repo: "acme/widgets", job: ciSkippedTasksJob, runs: skippedRunRuns(t), workflows: skippedRunWorkflows(t),
			state: model.CIStatePass, ciCase: "success", result: fmt.Sprintf("ci-run:%d", ciSkippedTasksPass)},
		{name: "INFRA-6274 with no workflows entry", repo: "acme/widgets", job: ciSkippedShareJob, runs: skippedUIRuns(t), workflows: skippedUIWorkflows(t),
			state: model.CIStateNoResult, ciCase: "skipped"},
		{name: "INFRA-6274 with ci.yaml named", repo: "acme/entries", job: ciSkippedShareJob, runs: skippedUIRuns(t), workflows: skippedUIWorkflows(t),
			state: model.CIStatePass, ciCase: "success", result: fmt.Sprintf("ci-run:%d", ciSkippedSharePass)},
		{name: "the re-run of workflow run 48668129440", repo: "acme/widgets", job: "select", runs: twoWorkflows, workflows: twoWorkflowRuns,
			state: model.CIStatePass, ciCase: "success", result: "ci-run:149598942422"},
		{name: "the partial re-run of suite 124668340223", repo: "acme/widgets", job: "superfans-scanners / test", runs: partial,
			workflows: workflowRunsFixture(t, "workflow-run-attempts-partial-rerun.jsonl", 2),
			state:     model.CIStatePass, ciCase: "success", result: "ci-run:140785496313"},
		{name: "a record that holds no suite's facts", repo: "acme/widgets", job: "unit-tests-2 / test", runs: twoWorkflows, alone: true,
			state: model.CIStateUnread, ciCase: checkkit.CiCaseReadFailedForTest},
	}
}

func storeOneAnswerMap(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.StoreCIChecksMapWith(t, database, "acme/entries", apitest.CiMapCommit, nil, nil, nil, map[string]string{
		"unit-tests-2 / test": ".github/workflows/run-required-jobs.yaml",
		ciSkippedShareJob:     ciDispatchedFile,
	})
}

func requireOneAnswer(t *testing.T, row ciOneAnswerRow, check displaymodel.CheckBlock, answers map[string]checkkit.CheckStateCIForTest, err error) {
	t.Helper()
	if check.CI == nil || check.CI.State != row.state || check.CI.Case != row.ciCase || check.CI.Result != row.result {
		t.Fatalf("the results read answers c1's ci %+v, want %s for %s from %q", check.CI, row.state, row.ciCase, row.result)
	}
	if err != nil {
		t.Fatalf("the settler's read of %s: %v", row.repo, err)
	}
	settled, held := answers["c1"]
	if !held || checkkit.CheckStateCICiForTest(&settled) == nil {
		t.Fatalf("the settler answers %+v, want c1's ci", answers)
	}
	result := ""
	if checkkit.CheckStateCIResultForTest(&settled) != nil {
		result = checkkit.CheckStateCIResultForTest(&settled).ID
	}
	if checkkit.CheckStateCICiForTest(&settled).State != check.CI.State || checkkit.CheckStateCICiForTest(&settled).Case != check.CI.Case || checkkit.CheckStateCICiForTest(&settled).Result != check.CI.Result || result != check.CI.Result {
		t.Fatalf("the settler answers c1's ci %+v with the result %q, want the results read's %s for %s from %q",
			*checkkit.CheckStateCICiForTest(&settled), result, check.CI.State, check.CI.Case, check.CI.Result)
	}
}

func ciSettlerBlockOf(t *testing.T, database *store.Store, repo string, check displaymodel.CheckBlock) (displaymodel.CheckBlock, cichecks.Map) {
	t.Helper()
	maps, err := cichecks.ReadHeads(t.Context(), database.Pool, []string{repo})
	if err != nil {
		t.Fatalf("read the CI checks map of %s: %v", repo, err)
	}
	check.Results, check.CI, check.PassStands = nil, nil, displaymodel.CheckPassStands{}
	return check, maps[repo]
}

// TestTheResultsReadAndTheSettlerGiveOneAnswer: one selection decides each check CI proves for the
// results read and for the check-state settler (checkStatesCIAt), each reading Dispatch's CI record
// of the head in the server's database (cievents.StoreReader), so at a head whose record holds the
// runs and the facts of their suites, as the CI-lane intake writes them from GitHub's deliveries,
// the two answer alike: the check's state, its case and the result its runs derive. The heads are
// the captured cases, each the open head of a pull request of its own on a server of its own: the
// record keys a run by its id, and several cases share their runs. LINUX-3358 (unit-tests-2 / test
// of testdata/check-runs-two-workflows.jsonl) passes from the pull request's run 149587544943, and
// from run 149586833002 of the hand-dispatched run-required-jobs.yaml once the repository's CI checks
// map names that workflow for the name. BET-2252 passes from run 149628693495 beside the later
// skipped run of a hand-dispatched workflow. INFRA-6274 has no result, the pull request's run having
// skipped the job, and passes from the dispatched run 150523306409 once the map names ci.yaml. The
// re-run of workflow run 48668129440, whose two attempts the record holds, passes select from
// 149598942422, and the partial re-run of suite 124668340223 passes superfans-scanners / test from
// 140785496313, beside its copy 140792091038. A head whose record holds the runs and nothing of
// their suites reads unread for read_failed in both.
func TestTheResultsReadAndTheSettlerGiveOneAnswer(t *testing.T) {
	t.Parallel()
	repos := map[string]bool{"acme/widgets": true, "acme/entries": true}
	for index, row := range ciOneAnswerRows(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			serving := testserver.ResultsGitHubOptions(t, repos, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" })
			record := apitest.NewCIRecordRig(t)
			serving.CiRecord = record
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, serving)
			project := "RESOA"
			if row.repo == "acme/entries" {
				project = "RESOE"
				storeOneAnswerMap(t, database)
			}
			issue := testserver.IssueInRepository(t, handler, project, row.repo, row.name)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+row.job+`"`))
			head, number := fmt.Sprintf("%040x", index+1), 100+index
			apitest.WriteHead(t, database, row.repo, number, head, "open", issue.Key)
			if row.alone {
				deliverCIRunsAlone(t, record, row.repo, head, row.runs)
			} else {
				apitest.DeliverCIRuns(t, record, row.repo, head, row.runs, row.workflows...)
			}

			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
			block, ciMap := ciSettlerBlockOf(t, database, row.repo, check)
			answers, err := apidelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: database.Pool}, cievents.DispatchChecks{},
				*checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: row.repo, Sha: head, Checks: []displaymodel.CheckBlock{block},
					PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number})}, CiMap: ciMap}))
			requireOneAnswer(t, row, check, answers, err)
		})
	}
}
