//go:build testhooks

package checks_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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

// TestAHeadThatGitHubCouldNotBeReadForReadsUnread: the read's guard holds over the selection. At an
// open pull request's head whose listener record holds a pass of go-test and of each name the CI
// checks map gives the check's old name in its place, with the facts of their suites, a read whose
// listing of the head's check runs GitHub refuses reads each check unread for github_unreadable,
// the mapped one too, with no derived result and no pass that stands: the selection is not given
// the record's runs in GitHub's place. Once GitHub answers, both pass from GitHub's runs.
func TestAHeadThatGitHubCouldNotBeReadForReadsUnread(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "RESGU", "acme/widgets", "GitHub unread")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
		apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+ciMapOldJob+`"`))
	storeCIJobMap(t, database, ciMapUnit, ciMapRace)
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	fake.Set(apitest.HeadCommit, apitest.CompletedRun(21, apitest.CiCheckRun, "success"), apitest.CompletedRun(22, ciMapUnit, "success"), apitest.CompletedRun(23, ciMapRace, "success"))
	fake.Deliver(t, 7, apitest.HeadCommit)

	fake.FailWith(http.StatusInternalServerError)
	read := apitest.ReadResults(t, handler, issue.Key)
	assertUnread(t, apitest.CheckOf(t, read, "c1"), "status 500")
	mapped := apitest.CheckOf(t, read, "c2")
	apitest.AssertCI(t, mapped, ciMapOldJob, model.CIStateUnread, checkkit.CiCaseUnreadableForTest, apitest.CiUnconcludedLineOf("c2", ciMapOldJob, checkkit.CiCaseUnreadableForTest))
	if len(mapped.Results) != 0 || mapped.PassStands.Answer != model.PassStandsUnknown {
		t.Fatalf("c2 holds %+v and pass_stands %+v, want no result and pass_stands unknown", mapped.Results, mapped.PassStands)
	}

	fake.FailWith(0)
	read = apitest.ReadResults(t, handler, issue.Key)
	assertDerived(t, apitest.CheckOf(t, read, "c1"), 21, apitest.CiCheckRun, "success", model.CIStatePass, apitest.HeadCommit)
	if mapped := apitest.CheckOf(t, read, "c2"); mapped.CI == nil || mapped.CI.State != model.CIStatePass || mapped.CI.Result != "ci-run:22+23" {
		t.Fatalf("once GitHub answers, c2's ci = %+v, want a pass through ci-run:22+23", mapped.CI)
	}
}

func TestGitHubUnreadDetailKeepsItsRuneBound(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "RESRB", "acme/widgets", "Bounded GitHub read failure")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	fake.FailWithBody(http.StatusInternalServerError, `{"message":"`+strings.Repeat("界", checkkit.CiUnreadDetailRunesForTest)+`"}`)

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	assertUnread(t, check, "status 500", strings.Repeat("界", 32))
	if detail := check.CI.Detail; !utf8.ValidString(detail) || utf8.RuneCountInString(detail) != checkkit.CiUnreadDetailRunesForTest {
		t.Fatalf("GitHub read failure has %d runes and valid UTF-8 %t, want %d valid runes",
			utf8.RuneCountInString(detail), utf8.ValidString(detail), checkkit.CiUnreadDetailRunesForTest)
	}
}

// TestALegacyHeadWhoseRecordLacksANeededSuiteReadsUnread: a check whose rule needs a GitHub Actions
// suite's facts that the listener's record lacks reads unread for read_failed, never a pass. At an
// open pull request's current head, every GitHub Actions suite of the check's name is needed: a
// record that holds the run of go-test but no workflow_run of its suite names that suite, a head
// with no record says the bucket holds none, and an overflowed record says so; once the suite's
// workflow_run is folded into the record, the check passes. At a merged pull request's final head
// with no record, go-test's one run decides with no facts, while lint, whose runs stand in two
// suites, needs both suites' facts and reads unread.
func TestALegacyHeadWhoseRecordLacksANeededSuiteReadsUnread(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	testserver.IssueInRepository(t, handler, "RESRL", "acme/widgets", "A record that lacks a suite")
	pass := func() map[string]any { return apitest.CompletedRun(41, apitest.CiCheckRun, "success") }
	open := func(t *testing.T, index int) (string, string, int) {
		key := apitest.IssueOfProject(t, handler, "RESRL", fmt.Sprintf("open head %d", index), apitest.CiCheckBlock("c1", apitest.CiCheckKept))
		head := fmt.Sprintf("%040x", index)
		apitest.WriteHead(t, database, "acme/widgets", 100+index, head, "open", key)
		fake.Set(head, pass())
		return key, head, 100 + index
	}
	t.Run("a record that lacks the suite's workflow run", func(t *testing.T) {
		t.Parallel()
		key, head, number := open(t, 1)
		apitest.RecordListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{pass()})
		assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1"), apitest.CiCheckRun, "41")

		apitest.FoldListenerCIWorkflowRun(t, fake.Record, "acme/widgets", number, head, apitest.CiWorkflowRun{Suite: 41, Path: apitest.CiWorkflowPath,
			Event: "pull_request", RunID: 41, Attempt: 1, StartedAt: apitest.CiSuiteStartedAt})
		assertDerived(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1"), 41, apitest.CiCheckRun, "success", model.CIStatePass, head)
	})
	t.Run("a head with no record", func(t *testing.T) {
		t.Parallel()
		key, head, number := open(t, 2)
		assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1"), apitest.CiCheckRun,
			fmt.Sprintf("holds no record of acme/widgets #%d at %s", number, head))
	})
	t.Run("an overflowed record", func(t *testing.T) {
		t.Parallel()
		key, head, number := open(t, 3)
		fake.Record.Overflow("acme", "widgets", number, head)
		assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1"), apitest.CiCheckRun, "overflowed")
	})
	t.Run("a merged head with no record", func(t *testing.T) {
		t.Parallel()
		key := apitest.IssueOfProject(t, handler, "RESRL", "merged head", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
			apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="lint"`))
		head := fmt.Sprintf("%040x", 4)
		apitest.WriteHead(t, database, "acme/widgets", 104, head, "merged", key)
		fake.Set(head, pass(), apitest.CompletedRun(52, "lint", "success"), apitest.CompletedRun(53, "lint", "success"))

		read := apitest.ReadResults(t, handler, key)
		assertDerived(t, apitest.CheckOf(t, read, "c1"), 41, apitest.CiCheckRun, "success", model.CIStatePass, head)
		assertReadFailed(t, apitest.CheckOf(t, read, "c2"), "lint", "52", "53",
			fmt.Sprintf("holds no record of acme/widgets #104 at %s", head))
	})
}

// TestTheResultsReadAsksAWholeReadForARunTheRecordNeverGot: at an open pull request's current
// head where GitHub lists a GitHub Actions run of the check's name whose suite holds no run in the
// listener's record, as for a pull request opened after its head's push runs ran, a writer's read
// asks the CI reconcile for a whole read of that head (pull_request_heads.ci_read_whole_sha), and
// the check reads unread meanwhile; so does a head with no record. The merge gate's read at a head
// lists no check run, so it asks none. A read-only caller's read asks none, while a writer's read
// of the same head does. A head whose record holds a run of every listed suite asks none, though
// one suite's facts are missing (the settler asks for those), and neither does a merged pull
// request's final head nor a head whose record overflowed. A head of a SHA-256 repository, 64
// hex digits, is asked for as a 40-digit one is. A parent's pull request learned through the fork
// (pull_request_heads.read_via) is asked for on the parent's own row, the one the CI reconcile
// reads.
func TestTheResultsReadAsksAWholeReadForARunTheRecordNeverGot(t *testing.T) {
	t.Parallel()
	fake := apitest.NewCheckRunsFake()
	fake.Record = apitest.NewListenerCIRig(t)
	serving := testserver.ResultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(fake.Serve))
	serving.StagedCI, serving.CiRecords = true, fake.Record.Reader
	rig := testserver.NewBrokerTokenRigOn(t, serving)
	testserver.IssueInRepository(t, rig.Handler, "RESWR", "acme/widgets", "A run the record never got")
	caller := testserver.NewBrokerCaller(t)
	const readOnly = "a-token-that-only-reads"
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(caller.Jkt))
	held := func() map[string]any { return apitest.CompletedRun(31, apitest.CiCheckRun, "success") }
	unheld := func() map[string]any { return apitest.CompletedRun(32, apitest.CiCheckRun, "success") }
	for index, row := range []struct {
		name     string
		state    string
		head     string
		recorded func(t *testing.T, head string, number int)
		read     func(t *testing.T, key, head string, number int)
		asks     bool
		parent   string
	}{
		{name: "a writer's read beside a suite the record never got", state: "open",
			recorded: func(t *testing.T, head string, number int) {
				apitest.DeliverListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{held()})
			},
			read: func(t *testing.T, key, _ string, _ int) {
				assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, key), "c1"), apitest.CiCheckRun, "32")
			}, asks: true},
		{name: "a writer's read at a SHA-256 head beside a suite the record never got", state: "open", head: sha256Head,
			recorded: func(t *testing.T, head string, number int) {
				apitest.DeliverListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{held()})
			},
			read: func(t *testing.T, key, _ string, _ int) {
				assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, key), "c1"), apitest.CiCheckRun, "32")
			}, asks: true},
		{name: "a writer's read of a head with no record", state: "open", asks: true},
		{name: "a writer's read of a parent's pull request learned through the fork", state: "open", parent: "acme/upstream",
			recorded: func(t *testing.T, head string, number int) {
				apitest.DeliverListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{held()})
			}, asks: true},
		{name: "the merge gate's read at a head", state: "open",
			recorded: func(t *testing.T, head string, number int) {
				apitest.DeliverListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{held()})
			},
			read: func(t *testing.T, key, head string, number int) {
				if _, err := apiMoveDelivery.NewGateReader((*api.ServerDepsForTest(rig.Served)), nil).ResultsAt(t.Context(), key, head, "acme/widgets", "main", number); err != nil {
					t.Fatalf("the gate's answer of %s at %s: %v", key, head, err)
				}
			}},
		{name: "a read-only caller's read", state: "open",
			recorded: func(t *testing.T, head string, number int) {
				apitest.DeliverListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{held()})
			},
			read: func(t *testing.T, key, head string, number int) {
				response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/issues/"+key+"/results", readOnly, nil))
				if response.Code != http.StatusOK {
					t.Fatalf("the read-only read of %s: status=%d body=%s", key, response.Code, response.Body.String())
				}
				assertReadFailed(t, apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "c1"), apitest.CiCheckRun, "32")
				if asked := apitest.CiReadWholeSHA(t, rig.Database, "acme/widgets", number); asked != "" {
					t.Fatalf("the read-only read asked a whole read of %s, want none", asked)
				}
				apitest.ReadResults(t, rig.Handler, key)
			}, asks: true},
		{name: "a record that holds a run of each suite", state: "open",
			recorded: func(t *testing.T, head string, number int) {
				apitest.DeliverListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{held()})
				apitest.RecordListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{unheld()})
			},
			read: func(t *testing.T, key, _ string, _ int) {
				assertReadFailed(t, apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, key), "c1"), apitest.CiCheckRun, "32")
			}},
		{name: "a merged pull request's final head", state: "merged",
			recorded: func(t *testing.T, head string, number int) {
				apitest.DeliverListenerCIRuns(t, fake.Record, "acme/widgets", number, head, []map[string]any{held()})
			}},
		{name: "an overflowed record", state: "open",
			recorded: func(t *testing.T, head string, number int) { fake.Record.Overflow("acme", "widgets", number, head) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := apitest.IssueOfProject(t, rig.Handler, "RESWR", row.name, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			head, number := fmt.Sprintf("%040x", index+1), 100+index
			if row.head != "" {
				head = row.head
			}
			repo := cmp.Or(row.parent, "acme/widgets")
			apitest.WriteHead(t, rig.Database, repo, number, head, row.state, key)
			if row.parent != "" {
				if _, err := rig.Database.Pool.Exec(t.Context(), `update pull_request_heads set read_via = 'acme/widgets' where repo = $1 and number = $2`, repo, number); err != nil {
					t.Fatal(err)
				}
			}
			fake.Set(head, held(), unheld())
			if row.recorded != nil {
				row.recorded(t, head, number)
			}
			if row.read != nil {
				row.read(t, key, head, number)
			} else {
				apitest.ReadResults(t, rig.Handler, key)
			}
			want := ""
			if row.asks {
				want = head
			}
			if asked := apitest.CiReadWholeSHA(t, rig.Database, repo, number); asked != want {
				t.Fatalf("%s#%d asks a whole read of %q, want %q", repo, number, asked, want)
			}
		})
	}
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
			answers, err := apiMoveDelivery.CheckStatesCIAtForTest(t.Context(), cievents.StoreReader{Queryer: database.Pool}, cievents.DispatchChecks{},
				*checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: row.repo, Sha: head, Checks: []displaymodel.CheckBlock{block},
					PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number})}, CiMap: ciMap}))
			requireOneAnswer(t, row, check, answers, err)
		})
	}
}

// TestTheResultsReadAndTheSettlerGiveOneAnswerInLegacyMode: the results read, which lists each
// head's check runs from GitHub and reads the facts of their suites from the listener's record,
// and the settler, which reads the runs and the facts from that record (checkStatesListenerCIAt),
// answer alike at the captured cases of TestTheResultsReadAndTheSettlerGiveOneAnswer, where the
// record holds the runs GitHub lists with the facts their workflow_run deliveries gave: the
// check's state, its case and the result its runs derive, each the case's own. A head whose record
// holds the runs and no workflow run of their suites reads unread for read_failed in both.
func TestTheResultsReadAndTheSettlerGiveOneAnswerInLegacyMode(t *testing.T) {
	t.Parallel()
	github := newLegacyEachHeadGitHub()
	handler, database, _ := resultsLegacyOfHeads(t, map[string]bool{"acme/widgets": true, "acme/entries": true}, github)
	writer := github.record.Writer()
	testserver.IssueInRepository(t, handler, "RESOA", "acme/widgets", "One answer")
	testserver.IssueInRepository(t, handler, "RESOE", "acme/entries", "One answer under workflows entries")
	storeOneAnswerMap(t, database)
	for index, row := range ciOneAnswerRows(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			project := "RESOA"
			if row.repo == "acme/entries" {
				project = "RESOE"
			}
			key := apitest.IssueOfProject(t, handler, project, row.name, apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+row.job+`"`))
			head, number := fmt.Sprintf("%040x", index+1), 100+index
			apitest.WriteHead(t, database, row.repo, number, head, "open", key)
			github.Set(row.repo, head, row.runs...)
			if _, err := writer.RecordRuns(testnats.Context(t), apitest.ListenerCIObservations(row.repo, number, head, row.runs)); err != nil {
				t.Fatalf("record %s#%d's check runs: %v", row.repo, number, err)
			}
			if !row.alone {
				apitest.DeliverListenerCISuites(t, github.record, row.repo, number, head, row.runs, row.workflows...)
			}

			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1")
			block, ciMap := ciSettlerBlockOf(t, database, row.repo, check)
			answers, _, _, err := apiMoveDelivery.CheckStatesListenerCIAtForTest(t.Context(), github.record.Reader, *checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: row.repo, Sha: head,
				Checks: []displaymodel.CheckBlock{block}, PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: number})}, CiMap: ciMap}))
			requireOneAnswer(t, row, check, answers, err)
		})
	}
}

// The listener holds a check run whose name passes the envelope's bound under the name's key
// (contracts.CheckNameKey), and the settler's and the gate's selection (ciSelectRecorded) find it
// by the whole name, asked as a check's own name and through the map alike.
func TestALongCheckRunNameIsReadUnderItsRecordKey(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("l", 3000)
	started := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	recorded := checkkit.CiRecordedHeadForTest{Found: true, RunsWhole: true,
		Runs: []cichecks.Run{{ID: 41, Name: contracts.CheckNameKey(long), AppID: cichecks.GitHubActionsAppID, SuiteID: 7,
			Status: "completed", Conclusion: "success", StartedAt: started, CompletedAt: started.Add(time.Minute)}},
		Suites: map[int64]cichecks.Suite{7: {State: cichecks.SuiteKnown, Path: ".github/workflows/ci.yaml", Event: "pull_request",
			WorkflowRunID: 70, Attempts: []cichecks.Attempt{{Number: 1, StartedAt: started}}}},
	}
	head := delivery.NewestHead{Repo: "acme/widgets", Number: 7, HeadSHA: strings.Repeat("a", 40)}
	for _, row := range []struct {
		name  string
		ciMap cichecks.Map
		asked string
	}{
		{"asked by its whole name", cichecks.Map{}, long},
		{"asked through the map", cichecks.Map{Checks: map[string][]string{"short / test": {long}}}, "short / test"},
	} {
		answers, byID := checkkit.CiSelectRecordedForTest(recorded, row.ciMap, []string{row.asked}, true, head)
		answer := answers[row.asked]
		if answer.Case != "" || answer.Conclusion != "success" || len(answer.Runs) != 1 || answer.Runs[0].ID != 41 || byID[41] == nil {
			t.Errorf("%s: the selection answered case %q, conclusion %q, runs %v, want run 41's success", row.name, answer.Case, answer.Conclusion, answer.Runs)
		}
	}
}

// The issue's pull requests at a head keep each open row, one for each row repository and number,
// whichever order the rows come in: a parent's pull request that the read learned through a fork
// (PullRepo) and the fork's own pull request of the same number at one commit are two rows, so the
// open one stays open at the head, with the row repository a whole-read request names.
func TestThePullRequestsAtAHeadKeepTheOpenRowOfANumberTwoRepositoriesShare(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("c", 40)
	head := delivery.NewestHead{Repo: "acme/widgets", Number: 7, HeadSHA: sha}
	parent := delivery.AttributedHead{Repo: "acme/widgets", PullRepo: "acme/upstream", Number: 7, HeadSHA: sha}
	fork := delivery.AttributedHead{Repo: "acme/widgets", Number: 7, HeadSHA: sha, Open: true}
	for _, rows := range [][]delivery.AttributedHead{{parent, fork}, {fork, parent}} {
		pulls := checkkit.CiPullsAtForTest(head, rows)
		if !slices.Equal(checkkit.CiPullsNumbersForTest(&pulls), []int{7}) || len(checkkit.CiPullsOpenForTest(&pulls)) != 1 || checkkit.CiPullsOpenForTest(&pulls)[0].RowRepo() != "acme/widgets" {
			t.Fatalf("the pull requests at the head of rows %s then %s are numbers %v and open %+v; want #7 open on acme/widgets's row",
				rows[0].RowRepo(), rows[1].RowRepo(), checkkit.CiPullsNumbersForTest(&pulls), checkkit.CiPullsOpenForTest(&pulls))
		}
	}
}
