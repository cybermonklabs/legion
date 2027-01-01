//go:build testhooks

package checks_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	ciSkippedTasksJob   = "test-tasks-root-and-lint"
	ciSkippedTasksPass  = 149628693495
	ciSkippedTasksLater = 149633837049
)

const (
	ciSkippedShareJob   = "dispatch-ui / dispatch-ui-share"
	ciSkippedSharePass  = 150523306409
	ciSkippedShareLater = 150523338205
	ciSkippedLintJob    = "lint / lint"
	ciSkippedLintFail   = 150523305360
	ciDispatchedFile    = ".github/workflows/ci.yaml"
)

func skippedRunRuns(t *testing.T) []map[string]any {
	t.Helper()
	return checkRunsFixture(t, "check-runs-skipped-run.jsonl", 146)
}

func skippedRunWorkflows(t *testing.T) []apitest.CiWorkflowRun {
	t.Helper()
	return workflowRunsFixture(t, "workflow-runs-skipped-run.jsonl", 5)
}

func skippedUIRuns(t *testing.T) []map[string]any {
	t.Helper()
	return checkRunsFixture(t, "check-runs-dispatched-pass.jsonl", 239)
}

func skippedUIWorkflows(t *testing.T) []apitest.CiWorkflowRun {
	t.Helper()
	return workflowRunsFixture(t, "workflow-runs-dispatched-pass.jsonl", 5)
}

func ciFixtureRun(t *testing.T, runs []map[string]any, id int64) map[string]any {
	t.Helper()
	for _, run := range runs {
		if apitest.CiRunIDOf(run) == id {
			return run
		}
	}
	t.Fatalf("the fixture holds no check run %d", id)
	return nil
}

type skippedRow struct {
	name      string
	check     string
	runs      []map[string]any
	workflows []apitest.CiWorkflowRun
	run       map[string]any
	state     string
	ciCase    string
}

func readSkippedRows(t *testing.T, project string, workflows map[string]string, rows []skippedRow) {
	t.Helper()
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	testserver.IssueInRepository(t, handler, project, "acme/widgets", "Skipped runs")
	if workflows != nil {
		apitest.StoreCIChecksMapWith(t, database, "acme/widgets", apitest.CiMapCommit, nil, nil, nil, workflows)
	}
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := apitest.IssueOfProject(t, handler, project, row.name, row.check)
			head := fmt.Sprintf("%040x", index+1)
			apitest.WriteHead(t, database, "acme/widgets", 100+index, head, "open", key)
			apitest.DeliverCIRuns(t, rig, "acme/widgets", head, row.runs, row.workflows...)

			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1")
			if row.run == nil {
				if check.CI == nil || check.CI.State != row.state || check.CI.Case != row.ciCase || check.CI.Result != "" {
					t.Fatalf("c1's ci = %+v, want %s for %s and no result", check.CI, row.state, row.ciCase)
				}
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Fatalf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				assertFixtureDerived(t, check, row.state, head, row.run)
			}
			apitest.RequireNoCIReadOfGitHub(t, github, "the read of "+row.name)
		})
	}
}

func assertFixtureDerived(t *testing.T, check displaymodel.CheckBlock, verdict, sha string, run map[string]any) {
	t.Helper()
	id := apitest.CiRunIDOf(run)
	name, _ := run["name"].(string)
	conclusion, _ := run["conclusion"].(string)
	url, _ := run["html_url"].(string)
	completed, _ := run["completed_at"].(string)
	want := fmt.Sprintf("ci-run:%d", id)
	if check.CI == nil || check.CI.State != verdict || check.CI.Case != conclusion || check.CI.Result != want || check.CI.Commit != sha {
		t.Fatalf("c1's ci = %+v, want %s for %s at %s from the result %s", check.CI, verdict, conclusion, sha, want)
	}
	if len(check.Results) != 1 {
		t.Fatalf("c1 holds %+v, want the one result %s", check.Results, want)
	}
	result := check.Results[0]
	completedAt, err := time.Parse(time.RFC3339, completed)
	if err != nil {
		t.Fatalf("the fixture's run %s completed at %q: %v", want, completed, err)
	}
	if result.ID != want || result.Run != name || result.Verdict != verdict || result.CommitSHA != sha ||
		result.Actor.Kind != checkkit.CiResultActorKindForTest || result.Actor.ID != "github-actions" || !result.CreatedAt.Equal(completedAt) {
		t.Fatalf("c1's derived result = %+v, want %s, %s's %s at %s by github-actions, completed %s", result, want, name, verdict, sha, completed)
	}
	if observed := "conclusion: " + conclusion + "\n" + url; result.Observed != observed {
		t.Fatalf("c1's derived result observed %q, want %q", result.Observed, observed)
	}
	wantStands := model.PassStandsNo
	if verdict == model.CIStatePass {
		wantStands = model.PassStandsYes
	}
	if check.PassStands.Answer != wantStands {
		t.Fatalf("c1 pass_stands = %+v, want %s", check.PassStands, wantStands)
	}
}

func skippedCheck(job string) string {
	return apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+job+`"`)
}

// TestASkippedRunNeverReplacesARunOfItsName: at 6a8e1cf1 of acme/bench, test-tasks-root-and-lint
// passes from run 149628693495 of the pull request's run beside the later skipped 149633837049 of
// a hand-dispatched one. A run that has not completed beside a later skipped run reads
// not_completed, and a pass delivered before a later skipped run passes as the fixture's pass does.
func TestASkippedRunNeverReplacesARunOfItsName(t *testing.T) {
	t.Parallel()
	tasks := skippedRunRuns(t)
	pass := apitest.CompletedRun(45, apitest.CiCheckRun, "success")
	readSkippedRows(t, "RESKN", nil, []skippedRow{
		{name: "a pass beside a later skipped run of another workflow", check: skippedCheck(ciSkippedTasksJob), runs: tasks,
			workflows: skippedRunWorkflows(t), run: ciFixtureRun(t, tasks, ciSkippedTasksPass), state: model.CIStatePass},
		{name: "a run not completed beside a later skipped run", check: skippedCheck(apitest.CiCheckRun),
			runs:  []map[string]any{apitest.PendingRun(43, apitest.CiCheckRun, "in_progress"), apitest.CompletedRun(44, apitest.CiCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: checkkit.CiCaseNotCompletedForTest},
		{name: "a pass delivered before a later skipped run", check: skippedCheck(apitest.CiCheckRun),
			runs: []map[string]any{pass, apitest.CompletedRun(46, apitest.CiCheckRun, "skipped")},
			run:  pass, state: model.CIStatePass},
	})
	if run := ciFixtureRun(t, tasks, ciSkippedTasksLater); run["conclusion"] != "skipped" || ciSkippedTasksLater < ciSkippedTasksPass {
		t.Errorf("the fixture's run %d concluded %v, want a skipped run newer than the pass %d", ciSkippedTasksLater, run["conclusion"], ciSkippedTasksPass)
	}
}

// TestAHandDispatchedRunDecidesOnlyThroughAWorkflowsEntry: at c2e092aa of cybermonklabs/legion, the
// passes of dispatch-ui / dispatch-ui-share and the fail of lint / lint are runs of a
// workflow_dispatch suite of ci.yaml, which GitHub does not count for the pull request, and the
// pull request's later run of ci.yaml skipped both jobs: with no `workflows` entry, each check has
// no result, for the skipped run, though the record holds the dispatched pass. Once the CI checks
// map names ci.yaml for both names, every run of that file counts, the skipped ones count for
// nothing, and the dispatched runs decide: dispatch-ui / dispatch-ui-share passes and lint / lint
// fails. Each row reads a server of its own: the rows hold the one fixture's runs, and Dispatch's
// CI record keys a check run by its id, as GitHub gives a run one head, so two heads of one record
// cannot both hold them.
func TestAHandDispatchedRunDecidesOnlyThroughAWorkflowsEntry(t *testing.T) {
	t.Parallel()
	ui, workflows := skippedUIRuns(t), skippedUIWorkflows(t)
	mapped := map[string]string{ciSkippedShareJob: ciDispatchedFile, ciSkippedLintJob: ciDispatchedFile}
	for _, row := range []struct {
		workflows map[string]string
		row       skippedRow
	}{
		{nil, skippedRow{name: "a hand-dispatched pass beside the pull request's skipped run", check: skippedCheck(ciSkippedShareJob), runs: ui,
			workflows: workflows, state: model.CIStateNoResult, ciCase: "skipped"}},
		{nil, skippedRow{name: "a hand-dispatched fail beside the pull request's skipped run", check: skippedCheck(ciSkippedLintJob), runs: ui,
			workflows: workflows, state: model.CIStateNoResult, ciCase: "skipped"}},
		{mapped, skippedRow{name: "the named workflow's dispatched pass", check: skippedCheck(ciSkippedShareJob), runs: ui,
			workflows: workflows, run: ciFixtureRun(t, ui, ciSkippedSharePass), state: model.CIStatePass}},
		{mapped, skippedRow{name: "the named workflow's dispatched fail", check: skippedCheck(ciSkippedLintJob), runs: ui,
			workflows: workflows, run: ciFixtureRun(t, ui, ciSkippedLintFail), state: model.CIStateFail}},
	} {
		readSkippedRows(t, "RESKD", row.workflows, []skippedRow{row.row})
	}
	if run := ciFixtureRun(t, ui, ciSkippedShareLater); run["conclusion"] != "skipped" || ciSkippedShareLater < ciSkippedSharePass {
		t.Errorf("the fixture's run %d concluded %v, want a skipped run newer than the pass %d", ciSkippedShareLater, run["conclusion"], ciSkippedSharePass)
	}
}

// TestEverySkippedRunGivesNoResult: where every run of the check's name at the head skipped, the
// check has no result, for the case skipped, whichever of them is delivered first.
func TestEverySkippedRunGivesNoResult(t *testing.T) {
	t.Parallel()
	readSkippedRows(t, "RESKA", nil, []skippedRow{
		{name: "two skipped runs", check: skippedCheck(apitest.CiCheckRun),
			runs:  []map[string]any{apitest.CompletedRun(51, apitest.CiCheckRun, "skipped"), apitest.CompletedRun(52, apitest.CiCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: "skipped"},
		{name: "two skipped runs delivered newest first", check: skippedCheck(apitest.CiCheckRun),
			runs:  []map[string]any{apitest.CompletedRun(54, apitest.CiCheckRun, "skipped"), apitest.CompletedRun(53, apitest.CiCheckRun, "skipped")},
			state: model.CIStateNoResult, ciCase: "skipped"},
	})
}

// TestAMappedNameTakesItsRunByTheSkippedRule: a check whose old name the CI checks map gives the
// fixtures' names in its place takes each mapped name's run by the same rules. Mapped to
// test-tasks-root-and-lint, it passes from run 149628693495 beside the later skipped run. Mapped to
// dispatch-ui / dispatch-ui-share and lint / lint, it has no result while their only runs that count
// are skipped, and once the map names ci.yaml for both, it fails through the one result made of the
// dispatched pass and fail.
func TestAMappedNameTakesItsRunByTheSkippedRule(t *testing.T) {
	t.Parallel()
	const uiOldJob = "ui / ui"
	for _, config := range []struct {
		name      string
		workflows map[string]string
		ui        struct{ verdict, ciCase, result string }
	}{
		{name: "no workflows entry", ui: struct{ verdict, ciCase, result string }{model.CIStateNoResult, "skipped", ""}},
		{name: "ci.yaml named for both", workflows: map[string]string{ciSkippedShareJob: ciDispatchedFile, ciSkippedLintJob: ciDispatchedFile},
			ui: struct{ verdict, ciCase, result string }{model.CIStateFail, "failure", fmt.Sprintf("ci-run:%d+%d", ciSkippedSharePass, ciSkippedLintFail)}},
	} {
		t.Run(config.name, func(t *testing.T) {
			t.Parallel()
			handler, database, rig, _ := testserver.ResultsGitHubCI(t)
			testserver.IssueInRepository(t, handler, "RESKM", "acme/widgets", "A mapped name's skipped run")
			apitest.StoreCIChecksMapWith(t, database, "acme/widgets", apitest.CiMapCommit, nil, nil, map[string][]string{
				ciMapOldJob: {ciSkippedTasksJob},
				uiOldJob:    {ciSkippedShareJob, ciSkippedLintJob},
			}, config.workflows)
			for index, row := range []struct {
				name                    string
				oldJob                  string
				runs                    []map[string]any
				workflows               []apitest.CiWorkflowRun
				verdict, ciCase, result string
			}{
				{"one mapped name", ciMapOldJob, skippedRunRuns(t), skippedRunWorkflows(t), model.CIStatePass, "success", fmt.Sprintf("ci-run:%d", ciSkippedTasksPass)},
				{"two mapped names", uiOldJob, skippedUIRuns(t), skippedUIWorkflows(t), config.ui.verdict, config.ui.ciCase, config.ui.result},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					key := apitest.IssueOfProject(t, handler, "RESKM", row.name, skippedCheck(row.oldJob))
					head := fmt.Sprintf("%040x", index+1)
					apitest.WriteHead(t, database, "acme/widgets", 100+index, head, "open", key)
					apitest.DeliverCIRuns(t, rig, "acme/widgets", head, row.runs, row.workflows...)

					check := apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1")
					if check.CI == nil || check.CI.Run != row.oldJob || check.CI.State != row.verdict || check.CI.Case != row.ciCase || check.CI.Result != row.result {
						t.Fatalf("c1's ci = %+v, want %s for %s through the result %q", check.CI, row.verdict, row.ciCase, row.result)
					}
					if row.result == "" {
						if len(check.Results) != 0 {
							t.Fatalf("c1 holds %+v, want no result", check.Results)
						}
						return
					}
					if len(check.Results) != 1 || check.Results[0].ID != row.result || check.Results[0].Verdict != row.verdict {
						t.Fatalf("c1 holds %+v, want the one result %s", check.Results, row.result)
					}
				})
			}
		})
	}
}
