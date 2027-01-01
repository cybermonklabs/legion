//go:build testhooks

// results_ci_record_gaps_test.go holds the readers of Dispatch's CI record to what they do beside a
// check's answer: a gap of the record leaves unread only the names it touches; a head the record
// holds no row of reads unread in the results routes and in the check states settler; a suite fact
// that lands after its run, as a delivery or as a repair answer, marks the check states owed at its
// head; a record written before Dispatch stores a pull request at its head serves once the head row
// is stored; the settler asks for no listing of a head; and the merge bot gate reads the record
// through the reader and the selection the routes read it through.
package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func requireCIRecordGaps(t *testing.T, database *store.Store, repo, sha string, want ...cievents.Gap) {
	t.Helper()
	head, err := cievents.Read(t.Context(), database.Pool, repo, sha)
	if err != nil {
		t.Fatalf("read the CI record of %s at %s: %v", repo, sha, err)
	}
	if !head.Known || !slices.Equal(head.Missing, want) {
		t.Fatalf("the CI record of %s at %.7s holds a row %t with the gaps %+v; want a row with the gaps %+v",
			repo, sha, head.Known, head.Missing, want)
	}
}

// TestOnlyTheNamesAGapTouchesReadUnread: a gap of Dispatch's CI record touches the names of its
// suite and the names the head does not hold, and no other name. Two issues of acme/widgets are each
// at the head of an open pull request. At #70's head the record holds a passing unit-tests run of
// GitHub Actions suite 701, whole, and an in-progress deploy-preview run of another App (57789) in
// suite 750, which never completes: the record's one gap is suite 750's suite_running. At #71's head
// it holds a passing unit-tests run of suite 711, whole, and a passing lint run of GitHub Actions
// suite 720, whose completion counts two runs: the record's one gap is suite 720's suite_short. In
// both results routes c1 (ci_check unit-tests) passes at each head from its run, and at #71's head c2
// (ci_check integration), a name the head does not hold, reads unread for read_failed, its detail
// naming suite 720 short of its runs. Once suite 720's second run lands, c2 reads absent, so the
// unread was the short suite's. GitHub is asked for no CI. Mutants: a gap read as covering the whole
// head (c1 unread at both heads; fails); a short suite's gap left out of the selection (c2 absent
// while suite 720 is short; fails).
func TestOnlyTheNamesAGapTouchesReadUnread(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	unitTests := apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="unit-tests"`)
	integration := apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="integration"`)
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	stuck := testserver.IssueInRepository(t, handler, "RESNG", repo, "A run of another App that never ends").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+stuck, "verification.md", unitTests)
	short := apitest.IssueOfProject(t, handler, "RESNG", "A suite short of its runs", unitTests+"\n"+integration)
	stuckHead, shortHead := apitest.CiRecordSHA(70), apitest.CiRecordSHA(71)
	apitest.WriteHead(t, database, repo, 70, stuckHead, "open", stuck)
	apitest.WriteHead(t, database, repo, 71, shortHead, "open", short)

	apitest.DeliverCIRuns(t, rig, repo, stuckHead, []map[string]any{apitest.CompletedRun(701, "unit-tests", "success")})
	another := apitest.PendingRun(751, "deploy-preview", "in_progress")
	another["app"], another["check_suite"] = map[string]any{"id": 57789, "slug": "another-app"}, map[string]any{"id": 750}
	deliverCIRunsAlone(t, rig, repo, stuckHead, []map[string]any{another})
	requireCIRecordGaps(t, database, repo, stuckHead, cievents.Gap{SuiteID: 750, Reason: cievents.GapSuiteRunning})

	apitest.DeliverCIRuns(t, rig, repo, shortHead, []map[string]any{apitest.CompletedRun(711, "unit-tests", "success")})
	rig.ActionsRun(repo, shortHead, "lint", 721, 720, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	rig.W().Suite(cieventstest.Suite{Repo: repo, SHA: shortHead, ID: 720, Count: 2, RunID: 7720,
		Path: ".github/workflows/lint.yaml", StartedAt: apitest.CiTime(t, apitest.CiAttemptStartedAt)})
	requireCIRecordGaps(t, database, repo, shortHead, cievents.Gap{SuiteID: 720, Reason: cievents.GapSuiteShort})

	passes := func(t *testing.T, route testserver.CiReadsRoute, check displaymodel.CheckBlock, head string, run int64) {
		t.Helper()
		apitest.AssertCI(t, check, "unit-tests", model.CIStatePass, "success", apitest.CiVerdictLineOf("c1", "unit-tests", "pass", head))
		if len(check.Results) != 1 || check.Results[0].ID != fmt.Sprintf("ci-run:%d", run) {
			t.Fatalf("%s: c1 at %.7s holds %+v, want the one result derived from unit-tests' run %d", route.Name, head, check.Results, run)
		}
	}
	for _, route := range testserver.CiReadsRoutes {
		passes(t, route, route.Checks(t, handler, stuck)["c1"], stuckHead, 701)
		checks := route.Checks(t, handler, short)
		passes(t, route, checks["c1"], shortHead, 711)
		assertReadFailed(t, checks["c2"], "integration",
			ciRecordLacks(shortHead, repo, 71, "integration")+"check suite 720 counts more runs of its newest attempt than the record holds")
	}

	rig.ActionsRun(repo, shortHead, "lint-race", 722, 720, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	requireCIRecordGaps(t, database, repo, shortHead)
	for _, route := range testserver.CiReadsRoutes {
		checks := route.Checks(t, handler, short)
		passes(t, route, checks["c1"], shortHead, 711)
		apitest.AssertCI(t, checks["c2"], "integration", model.CIStateNoResult, checkkit.CiCaseAbsentForTest, apitest.CiUnconcludedLineOf("c2", "integration", checkkit.CiCaseAbsentForTest))
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the reads of two heads with a gap each")
}

// TestAHeadWithNoEvidenceReadsUnreadInBothCallers: #70 of the rig's repository is open at H1,
// attributed to ACME-1, whose k3 names job acme-unit, and Dispatch's CI record holds no row of H1: no
// delivery, repair or backfill answer of its CI has reached Dispatch. Both results routes read k3
// unread for read_failed, its detail saying the record holds no row of #70's head, with no result
// and a pass that stands unknown; and the settler publishes k3 at H1 unknown for read_failed, with
// the CI case read_failed. Once the record holds a row of H1 (a whole run of another job), the same
// reads answer k3 absent and the settler publishes it no for no_result with the CI case absent, so
// the unread was the missing row's. Mutant: a head with no row read as a head with no runs (k3
// absent in the routes and no for absent in the settler at once; fails).
func TestAHeadWithNoEvidenceReadsUnreadInBothCallers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	if head, err := cievents.Read(t.Context(), rig.Database.Pool, apitest.CiJobRepository, apitest.EachHeadH1); err != nil || head.Known {
		t.Fatalf("the CI record of H1 reads a row %t (%v); want no row of the head", head.Known, err)
	}

	noRow := ciRecordLacks(apitest.EachHeadH1, apitest.CiJobRepository, 70, apitest.CheckStatesJob) + "the record holds no row of the head"
	for _, route := range testserver.CiReadsRoutes {
		k3 := route.Checks(t, rig.Handler, rig.Issue)["k3"]
		assertReadFailed(t, k3, apitest.CheckStatesJob, noRow)
		if k3.PassStands.Answer != model.PassStandsUnknown {
			t.Fatalf("%s: k3's pass_stands is %+v at a head with no row, want unknown", route.Name, k3.PassStands)
		}
	}
	events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
	apitest.WantEvents(t, "k3 at a head the record holds no row of", events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	if events[0].Payload.CICase != checkkit.CiCaseReadFailedForTest {
		t.Fatalf("k3 at a head with no row has ci_case %q, want %s", events[0].Payload.CICase, checkkit.CiCaseReadFailedForTest)
	}

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, "lint", 701, "completed", "success", apitest.CiRunCompletedAt)
	requireCIRecordGaps(t, rig.Database, apitest.CiJobRepository, apitest.EachHeadH1)
	for _, route := range testserver.CiReadsRoutes {
		apitest.AssertCI(t, route.Checks(t, rig.Handler, rig.Issue)["k3"], apitest.CheckStatesJob, model.CIStateNoResult, checkkit.CiCaseAbsentForTest,
			apitest.CiUnconcludedLineOf("k3", apitest.CheckStatesJob, checkkit.CiCaseAbsentForTest))
	}
	apitest.WantEvents(t, "k3 once the record holds a row of H1", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1),
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	if row, _ := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k3"); row.CiCase != checkkit.CiCaseAbsentForTest {
		t.Fatalf("k3 at H1 has ci_case %q once the record holds a row of the head, want %s", row.CiCase, checkkit.CiCaseAbsentForTest)
	}
}

const ciLateEpoch = int64(1766300000000000)

var ciLateSeq atomic.Uint64

func ciLateRepository(repo string) map[string]any {
	_, name, _ := strings.Cut(repo, "/")
	return map[string]any{"id": 7003, "full_name": repo, "name": name, "default_branch": "main"}
}

func ciLateDelivery(t *testing.T, repo, event, action string, body map[string]any) contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s delivery: %v", event, err)
	}
	owner, name, _ := strings.Cut(repo, "/")
	item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{
		Event: event, Delivery: fmt.Sprintf("ci-late-%s-%d", event, ciLateSeq.Add(1)), Body: body,
	}, raw)
	item.Topic = contracts.GithubCICopySubject(owner, name, event, action)
	return item
}

func ciLateWorkflowRun(t *testing.T, repo, sha string, suite, runID int64) contracts.Envelope {
	t.Helper()
	started := apitest.CiTime(t, apitest.CiAttemptStartedAt)
	return ciLateDelivery(t, repo, contracts.GithubWorkflowRun, "completed", map[string]any{
		"action": "completed", "repository": ciLateRepository(repo),
		"workflow_run": map[string]any{
			"id": runID, "run_attempt": 1, "check_suite_id": suite, "head_sha": sha, "head_branch": "feature",
			"path": apitest.CiWorkflowPath, "event": "pull_request", "status": "completed", "conclusion": "success",
			"run_started_at": started.Format(time.RFC3339), "updated_at": started.Add(10 * time.Minute).Format(time.RFC3339),
		},
	})
}

func ciLateSuite(t *testing.T, sha string, id int64) map[string]any {
	t.Helper()
	return map[string]any{
		"id": id, "head_sha": sha, "head_branch": "feature", "status": "completed", "conclusion": "success",
		"latest_check_runs_count": 1, "pull_requests": []any{},
		"app":        map[string]any{"id": cieventstest.GitHubActionsApp, "slug": cieventstest.GitHubActionsAppSlug},
		"created_at": apitest.CiAttemptStartedAt,
		"updated_at": apitest.CiTime(t, apitest.CiAttemptStartedAt).Add(12 * time.Minute).Format(time.RFC3339),
	}
}

func ciLateSuiteDelivery(t *testing.T, repo, sha string, id int64) contracts.Envelope {
	t.Helper()
	return ciLateDelivery(t, repo, contracts.GithubCheckSuite, "completed", map[string]any{
		"action": "completed", "check_suite": ciLateSuite(t, sha, id), "repository": ciLateRepository(repo),
	})
}

func ciLateSuiteRepair(t *testing.T, repo, sha string, id int64) contracts.Envelope {
	t.Helper()
	body := ciLateSuite(t, sha, id)
	body["repository"] = ciLateRepository(repo)
	answer, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the answer of check suite %d: %v", id, err)
	}
	return contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckSuite, Repo: repo, ObjectID: id, Need: "2", HeadSHA: sha, Reason: contracts.RepairOverdue,
		Boundary: ciLateSeq.Load(), BoundaryEpoch: ciLateEpoch, ReadAt: time.Now().UTC().Truncate(time.Second),
		Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: answer,
	})
}

// TestALateSuiteFactMarksTheStatesOwed: #70 of the rig's repository is open at H1, attributed to
// ACME-1, whose k3 names job acme-unit. Dispatch's CI record holds acme-unit's success in GitHub
// Actions suite 9001 and attempt 1 of the suite's workflow run, and no completion of the suite: the
// record's one gap is suite 9001's suite_missing, and the settle publishes k3 at H1 unknown for
// read_failed and leaves no mark. The suite's completion then lands alone in a CI-lane batch applied
// as the intake applies one (cievents.ApplyBatch, then cievents.MarkOwed in the batch's transaction):
// once as GitHub's check_suite delivery, which stores a delivery row (the suite's last_delivery_at
// set, its read_at null), and once as the repair's answer of a read of the suite on the repository's
// repair subject, which stores a read-answer row (read_at set, last_delivery_at null). Each batch
// leaves one due check_states_owed mark of ACME-1, and the settle that follows publishes k3 at H1
// yes, from ci, with the CI case success. Mutant: MarkOwed not called for a suite fact (no mark after
// the batch, and k3 stays unknown; fails).
func TestALateSuiteFactMarksTheStatesOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		fact      func(t *testing.T, repo, sha string, id int64) contracts.Envelope
		delivered bool
	}{
		{"a delivery row", ciLateSuiteDelivery, true},
		{"a repair-answer row", ciLateSuiteRepair, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 9001, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
			apitest.ApplyCIEnvelopes(t, rig.Database.Pool, ciLateEpoch, &ciLateSeq, ciLateWorkflowRun(t, apitest.CiJobRepository, apitest.EachHeadH1, 9001, 79001))
			requireCIRecordGaps(t, rig.Database, apitest.CiJobRepository, apitest.EachHeadH1, cievents.Gap{SuiteID: 9001, Reason: cievents.GapSuiteMissing})
			apitest.WantEvents(t, "k3 while suite 9001's completion is missing", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1),
				apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
			if left := dueMarks(t, rig.Database); left != 0 {
				t.Fatalf("%d marks are due before the suite's completion lands, want none", left)
			}

			apitest.ApplyCIEnvelopes(t, rig.Database.Pool, ciLateEpoch, &ciLateSeq, row.fact(t, apitest.CiJobRepository, apitest.EachHeadH1, 9001))
			var delivered, read bool
			if err := rig.Database.Pool.QueryRow(t.Context(),
				`select last_delivery_at is not null, read_at is not null from ci_check_suites where check_suite_id = 9001`).
				Scan(&delivered, &read); err != nil {
				t.Fatalf("read suite 9001's row: %v", err)
			}
			if delivered != row.delivered || read == row.delivered {
				t.Fatalf("suite 9001's row holds a delivery %t and a read %t; want a delivery %t and a read %t",
					delivered, read, row.delivered, !row.delivered)
			}
			requireCIRecordGaps(t, rig.Database, apitest.CiJobRepository, apitest.EachHeadH1)
			if marks := dueMarksHeld(t, rig.Database, rig.Issue); marks != 1 {
				t.Fatalf("the batch of suite 9001's completion left %d due marks of %s, want 1", marks, rig.Issue)
			}
			wantCISuccess(t, "the settle after suite 9001's completion", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
		})
	}
}

// TestARunStoredBeforeItsPullRequestServesOnceTheHeadExists: Dispatch's CI record holds acme-unit's
// success at H1 of the rig's repository, whole, before Dispatch stores any pull request at H1: the
// batch marks no issue, and both results routes read ACME-1's k3 no_result for no_head, with no
// result. Once #70 is stored open at H1, attributed to ACME-1, through the writer every pull request
// event goes through (delivery.UpsertPullRequestHead), both routes read k3 passed from run 901 at H1,
// and the settler publishes k3 at H1 yes, from ci, with the CI case success. The routes' server asks
// its GitHub for no CI, and the settler's server asks its GitHub nothing. Mutant: the record read
// keyed by the pull request rather than by repository and commit (no row of #70 at H1; k3 unread in
// the routes and unknown in the settler; fails).
func TestARunStoredBeforeItsPullRequestServesOnceTheHeadExists(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CiJobRepository: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Store = rig.Database
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, apitest.CiJobRepository)
	testserver.SettleOwed(t, rig)

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	requireCIRecordGaps(t, rig.Database, apitest.CiJobRepository, apitest.EachHeadH1)
	if marks := dueMarks(t, rig.Database); marks != 0 {
		t.Fatalf("the batch at H1, where Dispatch stores no pull request, left %d due marks, want none", marks)
	}
	for _, route := range testserver.CiReadsRoutes {
		k3 := route.Checks(t, handler, rig.Issue)["k3"]
		if k3.CI == nil || k3.CI.State != model.CIStateNoResult || k3.CI.Case != checkkit.CiCaseNoHeadForTest || len(k3.Results) != 0 {
			t.Fatalf("%s: before #70 is stored k3 reads ci %+v with results %+v, want no_result for %s and no result",
				route.Name, k3.CI, k3.Results, checkkit.CiCaseNoHeadForTest)
		}
	}

	pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, time.Now().UTC())
	for _, route := range testserver.CiReadsRoutes {
		k3 := route.Checks(t, handler, rig.Issue)["k3"]
		if k3.CI == nil || k3.CI.State != model.CIStatePass || k3.CI.Case != "success" || len(k3.Results) != 1 ||
			k3.Results[0].ID != "ci-run:901" || k3.Results[0].CommitSHA != apitest.EachHeadH1 || k3.Results[0].Verdict != "pass" ||
			k3.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("%s: once #70 is stored at H1 k3 reads ci %+v with results %+v and pass_stands %+v, want run 901's pass at H1",
				route.Name, k3.CI, k3.Results, k3.PassStands)
		}
	}
	wantCISuccess(t, "the settle once #70 is stored at H1", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)
	apitest.RequireNoCIReadOfGitHub(t, github, "the results reads before and after #70 is stored")
	if logged := rig.Github.Logged(); len(logged) != 0 {
		t.Fatalf("the settler asked GitHub %v, want nothing", logged)
	}
}

// TestTheSettlerSetsNoListingRequest: #70 of the rig's repository is open at H1, whose record holds
// acme-unit's success in GitHub Actions suite 9001 and nothing else of the suite: a gap that touches
// k3's name, so the record of H1 is not whole. A settler whose server's GitHub keeps each request
// with the kind of CI read it is (githubtest.Counter, its client probed so the counter is known to
// see it) settles ACME-1 and publishes k3 at H1 unknown for read_failed. The settle sends GitHub no
// check-run, check-suite, status, rollup or workflow-run request.
func TestTheSettlerSetsNoListingRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CiJobRepository: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Store = rig.Database
	_, _, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, apitest.CiJobRepository)
	settler := rig.SettlerOf(t, (*api.ServerDepsForTest(served)), "check states counted", core.CheckStatesHooksForTest{})

	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, 9001, "completed", "success", apitest.CiRunStartedAt, apitest.CiRunCompletedAt)
	requireCIRecordGaps(t, rig.Database, apitest.CiJobRepository, apitest.EachHeadH1, cievents.Gap{SuiteID: 9001, Reason: cievents.GapSuiteRunning})
	apitest.WantEvents(t, "k3 at a head whose record is not whole", apitest.EventsOfCheck(testserver.SettleOwedBy(t, rig.Database, settler), "k3", apitest.EachHeadH1),
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "unknown", Reason: "read_failed"})
	apitest.RequireNoCIReadOfGitHub(t, github, "the settle of a head whose record is not whole")
}

// TestTheMergeBotGateReadsTheOneSelection: the merge bot's read at a head (GateReader.ResultsAt)
// reads Dispatch's CI record through the reader the results routes read it through (Deps.CIEvidence,
// here a reader that counts each read of a head) and decides each check by the same selection. The
// server lists the approval check's run, Legion verification of App 5341240, as a run Dispatch writes
// (testServerOptions.dispatchChecks), and the CI checks map gives that name that App. At #70's head
// the record holds go-checks' success, whole; lint's success in suite 82, which has not completed;
// and the approval check's success, whole. The issue's assignee accepted #70 at that head, so only
// the checks keep the pull request out. The gate's read and each route's read go through the
// counting reader, and the gate answers the results read with c2 and c3 failing: c1 (go-checks)
// passes from run 81, as in the routes; c2 (lint), which the gap touches, reads record_undecided,
// with a pass that stands unknown for that reason and the routes' detail, where the routes read it
// read_failed; c3 (Legion verification) reads absent with the routes' detail, which says a run
// Dispatch writes proves no check; and the merge bot leaves the pull request out for its issue's
// results. Controls on the same record: a gate whose Dispatch checks list no run passes c3 from run
// 83; once suite 82 completes, c2 passes, the listing gate fails c3 alone, and the other reads the
// issue's results passed and the bot finds the pull request ready. GitHub is asked for no CI.
// Mutants: the gate reading the record past Deps.CIEvidence (the counting reader sees no read of the
// gate's; fails) or another record (c1 does not pass; fails); the gate taking a run Dispatch writes
// as evidence (c3 passes on the listing gate; fails).
func TestTheMergeBotGateReadsTheOneSelection(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Store, options.CiRecord = storetest.Open(t), apitest.NewCIRecordRig(t)
	evidence := &countedEvidence{inner: cievents.StoreReader{Queryer: options.Store.Pool}, reads: map[string]int{}}
	options.CiEvidence, options.DispatchChecks = evidence, cievents.DispatchChecks{Approval: ciApprovalCheck}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, repo)
	issue := testserver.IssueInRepository(t, handler, "GATE", repo, "The gate's one selection").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="go-checks"`)+"\n"+
			apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="lint"`)+"\n"+
			apitest.CiCheckBlock("c3", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+ciApprovalCheck.Name+`"`))
	apitest.StoreCIChecksMap(t, database, repo, apitest.CiMapCommit, nil, map[string]int64{ciApprovalCheck.Name: ciApprovalCheck.AppID}, nil)
	apitest.WriteHead(t, database, repo, 70, apitest.HeadCommit, "open", issue)
	apitest.DeliverCIRuns(t, options.CiRecord, repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, "go-checks", "success")})
	deliverCIRunsAlone(t, options.CiRecord, repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(82, "lint", "success")})
	approval := apitest.CompletedRun(83, ciApprovalCheck.Name, "success")
	approval["app"] = map[string]any{"id": ciApprovalCheck.AppID, "slug": "legion-verification"}
	apitest.DeliverCIRuns(t, options.CiRecord, repo, apitest.HeadCommit, []map[string]any{approval})
	requireCIRecordGaps(t, database, repo, apitest.HeadCommit, cievents.Gap{SuiteID: 82, Reason: cievents.GapSuiteRunning})

	r := gateRig{handler: handler, served: served, gate: delivery.NewGateReader((*api.ServerDepsForTest(served)), nil),
		github: &ciEachHeadGitHub{record: options.CiRecord, counter: github}, issue: issue, repo: repo}
	recordAssigneeGateAcceptance(t, r, apitest.HeadCommit)
	readsOf := func() int {
		evidence.mu.Lock()
		defer evidence.mu.Unlock()
		return evidence.reads[repo+"@"+apitest.HeadCommit]
	}
	failing := func(t *testing.T, g gateRig, what string, want ...string) {
		t.Helper()
		got, err := g.gate.ResultsAt(t.Context(), g.issue, apitest.HeadCommit, g.repo, g.base, 70)
		if err != nil || !got.Read || !slices.Equal(slices.Sorted(slices.Values(got.Failing)), want) {
			t.Fatalf("%s: the gate answers %+v (%v); want the results read, failing %v", what, got, err, want)
		}
	}

	before := readsOf()
	failing(t, r, "the gate that lists the approval check's run", "c2", "c3")
	if readsOf() == before {
		t.Fatal("the gate's read at #70's head read no record through Deps.CIEvidence")
	}
	gated := map[string]displaymodel.CheckBlock{}
	for _, id := range []string{"c1", "c2", "c3"} {
		gated[id] = r.gateCheckAt(t, apitest.HeadCommit, id)
	}
	if ci := gated["c1"].CI; ci == nil || ci.State != model.CIStatePass || ci.Case != "success" ||
		len(gated["c1"].Results) != 1 || gated["c1"].Results[0].ID != "ci-run:81" {
		t.Fatalf("the gate reads c1 %+v with results %+v, want run 81's pass", ci, gated["c1"].Results)
	}
	if c2 := gated["c2"]; c2.CI == nil || c2.CI.State != model.CIStateUnread || c2.CI.Case != checkkit.CiCaseRecordUndecidedForTest ||
		!strings.Contains(c2.CI.Detail, "check suite 82 has not completed") ||
		c2.PassStands.Answer != model.PassStandsUnknown || c2.PassStands.Reason != checkkit.PassStandsReasonRecordUndecidedForTest {
		t.Fatalf("the gate reads c2 %+v with pass_stands %+v, want unread for %s naming suite 82, and a pass that stands unknown for it",
			c2.CI, c2.PassStands, checkkit.CiCaseRecordUndecidedForTest)
	}
	if ci := gated["c3"].CI; ci == nil || ci.State != model.CIStateNoResult || ci.Case != checkkit.CiCaseAbsentForTest ||
		!strings.HasSuffix(ci.Detail, "a run Dispatch writes proves no check.") {
		t.Fatalf("the gate reads c3 %+v, want absent, its detail saying a run Dispatch writes proves no check", ci)
	}
	for _, route := range testserver.CiReadsRoutes {
		before := readsOf()
		checks := route.Checks(t, handler, issue)
		if readsOf() == before {
			t.Fatalf("%s: the read read no record through Deps.CIEvidence", route.Name)
		}
		if c1 := checks["c1"]; c1.CI == nil || c1.CI.State != model.CIStatePass || c1.CI.Case != "success" ||
			len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:81" {
			t.Fatalf("%s: c1 reads %+v with results %+v, want run 81's pass, as at the gate", route.Name, c1.CI, c1.Results)
		}
		if c2 := checks["c2"].CI; c2 == nil || c2.State != model.CIStateUnread || c2.Case != checkkit.CiCaseReadFailedForTest || c2.Detail != gated["c2"].CI.Detail {
			t.Fatalf("%s: c2 reads %+v, want unread for %s with the gate's detail %q", route.Name, c2, checkkit.CiCaseReadFailedForTest, gated["c2"].CI.Detail)
		}
		if c3 := checks["c3"].CI; c3 == nil || c3.State != model.CIStateNoResult || c3.Case != checkkit.CiCaseAbsentForTest || c3.Detail != gated["c3"].CI.Detail {
			t.Fatalf("%s: c3 reads %+v, want absent with the gate's detail %q", route.Name, c3, gated["c3"].CI.Detail)
		}
	}
	recordAssigneeGateAcceptanceOf(t, r, 70, apitest.HeadCommit)
	if _, readiness := r.readinessAt(t, apitest.HeadCommit, 70); readiness.Ready || readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
		t.Fatalf("the bot reads %+v, want the pull request left out for its issue's results", readiness)
	}

	deps := (*api.ServerDepsForTest(served))
	deps.DispatchChecks = cievents.DispatchChecks{}
	listless := r
	listless.gate = delivery.NewGateReader(deps, nil)
	failing(t, listless, "the gate that lists no run", "c2")
	if c3 := listless.gateCheckAt(t, apitest.HeadCommit, "c3"); c3.CI == nil || c3.CI.State != model.CIStatePass ||
		len(c3.Results) != 1 || c3.Results[0].ID != "ci-run:83" {
		t.Fatalf("the gate that lists no run reads c3 %+v with results %+v, want run 83's pass", c3.CI, c3.Results)
	}

	apitest.DeliverCIRuns(t, options.CiRecord, repo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(82, "lint", "success")})
	requireCIRecordGaps(t, database, repo, apitest.HeadCommit)
	failing(t, r, "the gate that lists the approval check's run, once suite 82 completed", "c3")
	if results, readiness := listless.readinessAt(t, apitest.HeadCommit, 70); !readiness.Ready || !results.Read || len(results.Failing) != 0 {
		t.Fatalf("once suite 82 completed the gate that lists no run answers %+v and the bot reads %+v; want the pull request ready",
			results, readiness)
	}
	r.github.requireNoCIRead(t, "the gate's and the routes' reads at #70's head")
}
