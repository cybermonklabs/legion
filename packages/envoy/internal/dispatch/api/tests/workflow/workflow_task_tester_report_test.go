//go:build testhooks

package workflow_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAnExplicitPostMergeWorkersReportAndCheckPermitOneVerifiedClose(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, "")
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	close.ApproveVerification(t, ownCheckAfterMerge)
	merge := apitest.MergeCommit
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	f.SetPlan(t, map[string]any{"id": "input", "role": "implementer", "merges": true},
		map[string]any{"id": "verify", "role": "design", "needs": []string{"input"}})
	attempt := f.Take(t, "verify", f.Team)
	worker := f.Worker(t, "session-explicit-post-merge-worker")
	binding := f.ConfirmRevision(t, attempt, worker, merge)
	facts := report.Facts{Summary: "Verified the protected delivery", Commit: merge, Verdict: "pass"}
	receipt := f.ReportFor(t, attempt, binding, worker, facts)
	row := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if !receipt.ForLaunch(f.Issue.Key, attempt, 1, worker.Token) || row.Report == nil || row.Report.ID != receipt.ID ||
		!row.PassStands || row.Report.Commit != merge || row.LatestLaunch() == nil || row.LatestLaunch().Placement == nil ||
		row.LatestLaunch().Placement.Revision != merge {
		t.Fatalf("the explicit worker's report did not stand at its bound merge: %+v", row)
	}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
	serveVerificationCommit(f, merge, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
	})
	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the explicit worker's result at its merge",
		f.Call(t, http.MethodPost, "/results", worker, apitest.ResultBody("k1", "pass", merge, nil)), http.StatusCreated)).Result
	if result.ID == "" || result.Session != worker.Token || result.CommitSHA != merge {
		t.Fatalf("the check result lost the explicit worker or merge: %+v", result)
	}
	requireVerifiedCloseOnce(t, close)
}

func TestCustomTesterWaitsForTheCheckAtItsBoundRevisionNotCI(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "probe", "type": "testing"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-probe")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	ci := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof, ci)

	facts := report.Facts{Summary: "Functional evidence from the probe", Commit: apitest.LifecycleNextHead}
	apitest.WantStatus(t, "refuse a report on a different revision", f.Submit(t, attempt, binding, worker, facts), http.StatusConflict)
	facts.Commit = ""
	first := f.ReportFor(t, attempt, binding, worker, facts)
	f.RequireStoredDecision(t, first.ID, "waiting")
	if before := f.Workflow(t); apitest.TaskSlotIn(t, before, "next").Ready || len(before.FailureRounds) != 0 {
		t.Fatalf("a missing independent check changed readiness or opened a round: %+v", before)
	}

	yes := proof
	(*apidelivery.CheckStateAtStateForTest(&yes)), (*apidelivery.CheckStateAtReasonForTest(&yes)) = "yes", ""
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, proof, ci), taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, yes, ci))
	f.RequireStoredDecision(t, first.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, yes, ci), taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, yes, ci))
	f.RequireStoredDecision(t, first.ID, "pass")
	if after := f.Workflow(t); !apitest.TaskSlotIn(t, after, "next").Ready || !apitest.TaskAttemptIn(t, after, attempt).PassStands {
		t.Fatalf("the check pass did not advance the task: %+v", after)
	}
	if replay := f.ReportFor(t, attempt, binding, worker, facts); replay.ID != first.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay lost the first receipt or author evidence: first %+v, replay %+v", first, replay)
	}
}

func TestTaskTesterReportRequiresAnApplicableCheckSet(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	pass := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	const otherPull = 71
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, otherPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, otherPull, pass))
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Tested the bound pull request", Verdict: "pass", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, pass))
	f.RequireStoredDecision(t, receipt.ID, "pass")
}

func TestStandaloneTesterUsesOrdinaryChecksBesideAPullAtTheSameRevision(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	apitest.SeedExec(t, f.Database, "give the unrelated pull its own check scope", `
		update pull_request_heads set head_ref = 'pull-only'
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("ordinary", apitest.CiCheckOrdinary, "Exercise the exact standalone revision.")+"\n"+
			apitest.CheckStatesBlock("pull-proof", apitest.CiCheckOrdinary+` branches="pull-only"`, "Exercise the unrelated pull."))
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-standalone-tester")
	binding := f.ConfirmRevision(t, attempt, worker, apitest.TaskWorkflowHead)

	callers, err := f.Database.Pool.Leases()
	if err != nil {
		t.Fatalf("open settlement lease pool: %v", err)
	}
	leases, err := callers.For("standalone testing settlement")
	if err != nil {
		t.Fatalf("reserve settlement lease: %v", err)
	}
	settler := apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(f.Served)), leases,
		testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	published := testserver.SettleOwedBy(t, f.Database, settler)
	if !slices.ContainsFunc(published, func(event apitest.CheckStatesEvent) bool {
		p := event.Payload
		return p.Repo == apitest.SettlementRepo && p.Head == apitest.TaskWorkflowHead &&
			event.Check() == "pull-proof" && event.State() == "no" && p.Reason == "no_result" &&
			slices.Equal(p.PullRequests, []int{apitest.SettlementPull})
	}) {
		t.Fatalf("the fixture's pull did not publish its own branch-scoped check at the shared revision: %+v", published)
	}
	view := f.Workflow(t)
	if !slices.ContainsFunc(view.Checks, func(set report.TaskCheckSet) bool {
		return set.Repository == apitest.SettlementRepo && set.Head == apitest.TaskWorkflowHead && set.Current &&
			slices.ContainsFunc(set.Checks, func(check report.TaskCheck) bool {
				return check.ID == "ordinary" && check.State == "no" && check.Reason == "no_result" && check.Cursor > 0
			})
	}) {
		t.Fatalf("the confirmed standalone revision has no published ordinary check waiting for a result: %+v", view.Checks)
	}
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Checked the standalone revision", Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	f.RequireStoredDecision(t, receipt.ID, "waiting")

	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "post an ordinary pass",
		apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue.Key+"/results",
			apitest.ResultBody("ordinary", "pass", apitest.TaskWorkflowHead, nil), "alice"),
		http.StatusCreated))
	events := testserver.SettleOwedBy(t, f.Database, settler)
	if result.Result.ID == "" || !slices.ContainsFunc(events, func(event apitest.CheckStatesEvent) bool {
		p := event.Payload
		return p.Repo == apitest.SettlementRepo && p.Head == apitest.TaskWorkflowHead &&
			p.Check != nil && *p.Check == "ordinary" && slices.Equal(p.Results, []string{result.Result.ID})
	}) {
		t.Fatalf("the exact ordinary result %s was not published at the standalone revision: %+v", result.Result.ID, events)
	}
	f.RequireStoredDecision(t, receipt.ID, "pass")
}

func TestTaskTesterUsesTheRevisionOfItsNeededJoin(t *testing.T) {
	t.Parallel()
	const headA = "1111111111111111111111111111111111111111"
	const headB = "2222222222222222222222222222222222222222"
	const headJ = "3333333333333333333333333333333333333333"
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "merges": false, "needs": []string{"a", "b"}},
		map[string]any{"id": "test", "role": "tester", "needs": []string{"join"}, "attests": []string{"a", "b"}})
	verification := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the two inputs at the joined revision."))
	reportWork := func(task, head string) report.Receipt {
		t.Helper()
		attempt := f.Take(t, task, f.Team)
		worker := f.Worker(t, "session-"+task)
		binding := f.ConfirmRevision(t, attempt, worker, head)
		return f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Commit: head, Body: "{}"})
	}
	a := reportWork("a", headA)
	b := reportWork("b", headB)
	join := reportWork("join", headJ)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmRevision(t, attempt, worker, headJ)
	view := f.Workflow(t)
	joined := apitest.TaskAttemptIn(t, view, join.Run)
	if len(joined.Inputs) != 2 || !slices.Contains(joined.Inputs, workflowstore.AttemptInput{Attempt: a.Run}) ||
		!slices.Contains(joined.Inputs, workflowstore.AttemptInput{Attempt: b.Run}) {
		t.Fatalf("join did not take the two divergent inputs: %+v", joined.Inputs)
	}
	bound := apitest.TaskAttemptIn(t, view, attempt)
	wantInputs := []workflowstore.AttemptInput{{Attempt: a.Run, Attests: true}, {Attempt: b.Run, Attests: true}, {Attempt: join.Run}}
	if len(bound.Inputs) != len(wantInputs) || slices.ContainsFunc(wantInputs, func(input workflowstore.AttemptInput) bool {
		return !slices.Contains(bound.Inputs, input)
	}) {
		t.Fatalf("tester inputs = %+v, want %+v", bound.Inputs, wantInputs)
	}
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil || launch.Placement.Repository != apitest.SettlementRepo ||
		launch.Placement.PullRequest != 0 || launch.Placement.Revision != headJ {
		t.Fatalf("tester was not bound to the joined revision without a pull: %+v", bound)
	}

	seedStandaloneTesterCheck(t, f.TaskWorkflowRig, verification.ID, apitest.SettlementRepo, headA, 1, "no", "fail")
	seedStandaloneTesterCheck(t, f.TaskWorkflowRig, verification.ID, apitest.SettlementRepo, headB, 2, "no", "fail")
	seedStandaloneTesterCheck(t, f.TaskWorkflowRig, verification.ID, apitest.SettlementRepo, headJ, 3, "yes", "")
	apitest.SeedExec(t, f.Database, "publish the check serial of the joined pass", `
		insert into check_state_serials (issue_key, serial, verification_serial) values ($1, 3, 3)
		on conflict (issue_key) do update set serial = excluded.serial, verification_serial = excluded.verification_serial`, f.Issue.Key)

	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Checked the joined work", Commit: headJ, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "pass")
	got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	wantIndependent := []string{apitest.TaskAttemptIn(t, view, a.Run).TaskKey, apitest.TaskAttemptIn(t, view, b.Run).TaskKey}
	if got.Report == nil || got.Report.ID != receipt.ID || !got.Report.ForLaunch(f.Issue.Key, attempt, 1, worker.Token) ||
		!got.PassStands || got.TestedCommit != headJ || got.CheckSerial != 3 || len(got.Independent) != len(wantIndependent) ||
		slices.ContainsFunc(wantIndependent, func(key string) bool { return !slices.Contains(got.Independent, key) }) {
		t.Fatalf("the signed pass did not stand on %s for exactly %v: %+v", headJ, wantIndependent, got)
	}
}

func TestTaskTesterUsesTheBranchCheckOfItsNeededJoin(t *testing.T) {
	t.Parallel()
	const (
		headA    = "1111111111111111111111111111111111111111"
		headB    = "2222222222222222222222222222222222222222"
		headJ    = "3333333333333333333333333333333333333333"
		joinPull = apitest.SettlementPull + 2
	)
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "merges": false, "needs": []string{"a", "b"}},
		map[string]any{"id": "test", "role": "tester", "needs": []string{"join"}, "attests": []string{"a", "b"}})
	verification := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("ordinary", apitest.CiCheckOrdinary, "Check any revision.")+"\n"+
			apitest.CheckStatesBlock("joined-proof", apitest.CiCheckOrdinary+` branches="legion/work"`, "Check the joined pull."))
	a := publishTaskWork(t, f, f.Worker(t, "session-a"), "a", apitest.SettlementPull, headA)
	b := publishTaskWork(t, f, f.Worker(t, "session-b"), "b", apitest.SettlementPull+1, headB)
	join := publishTaskWork(t, f, f.Worker(t, "session-join"), "join", joinPull, headJ)
	if join.PullRequest == nil || join.PullRequest.Repository != apitest.SettlementRepo || join.PullRequest.Number != joinPull {
		t.Fatalf("the joined report did not name pull %d: %+v", joinPull, join)
	}
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-test")
	binding := f.ConfirmRevision(t, attempt, worker, headJ)
	bound := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	wantInputs := []workflowstore.AttemptInput{{Attempt: a.Run, Attests: true}, {Attempt: b.Run, Attests: true}, {Attempt: join.Run}}
	if len(bound.Inputs) != len(wantInputs) || slices.ContainsFunc(wantInputs, func(input workflowstore.AttemptInput) bool {
		return !slices.Contains(bound.Inputs, input)
	}) {
		t.Fatalf("tester inputs = %+v, want %+v", bound.Inputs, wantInputs)
	}
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil || launch.Placement.PullRequest != 0 ||
		launch.Placement.Repository != apitest.SettlementRepo || launch.Placement.Revision != headJ {
		t.Fatalf("tester was not confirmed at the joined revision without its own pull: %+v", bound)
	}

	recordResult := func(check, verdict string) displaymodel.CheckResult {
		t.Helper()
		return apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record "+check,
			apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue.Key+"/results",
				apitest.ResultBody(check, verdict, headJ, nil), "alice"), http.StatusCreated)).Result
	}
	recordResult("ordinary", "pass")
	failure := recordResult("joined-proof", "fail")
	version := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, f.Issue.Key), "joined-proof").Version
	if failure.ID == "" || version <= 0 || failure.CheckVersion != version {
		t.Fatalf("joined result = %+v, want its recorded check version %d", failure, version)
	}
	callers, err := f.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("joined pull testing settlement")
	if err != nil {
		t.Fatal(err)
	}
	settler := apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(f.Served)), leases,
		testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	events := apitest.EventsOfCheck(testserver.SettleOwedBy(t, f.Database, settler), "joined-proof", headJ)
	if len(events) != 1 {
		t.Fatalf("published %+v, want one failure at the joined head", events)
	}
	event := events[0]
	published := event.Payload
	if event.State() != "no" || published.Reason != "fail" || published.Repo != apitest.SettlementRepo ||
		published.CheckArtifactID == nil || *published.CheckArtifactID != verification.ID ||
		published.CheckVersion == nil || *published.CheckVersion != version || published.Serial <= 0 ||
		!slices.Equal(published.PullRequests, []int{joinPull}) || !slices.Equal(published.Results, []string{failure.ID}) {
		t.Fatalf("joined check publication = %+v, want pull %d, result %s, and check version %d", published, joinPull, failure.ID, version)
	}
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Checked the joined pull", Commit: headJ, FailedTasks: []string{"a"}, Body: "{}",
	})
	requireTesterDecision(t, f, receipt.ID, "fail", published.Serial)
	got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if got.PassStands || got.TestedCommit != headJ || got.CheckSerial != published.Serial {
		t.Fatalf("tester = %+v, want the joined pull failure at %s and serial %d", got, headJ, published.Serial)
	}
	next := f.TaskWorkflowRig.TakeReturned(t, "a", "", a, []string{receipt.ID})
	after := f.Workflow(t)
	replacement := apitest.TaskAttemptIn(t, after, next)
	if replacement.Previous != a.Run || !slices.Equal(replacement.Findings, []string{receipt.ID}) ||
		taskAttemptCount(after, "a") != 2 || apitest.TaskSlotIn(t, after, "b").Attempt != b.Run || taskAttemptCount(after, "b") != 1 {
		t.Fatalf("joined tester's finding did not return only a: replacement %+v, b %+v", replacement, apitest.TaskSlotIn(t, after, "b"))
	}
}

func TestTaskTesterKeepsItsAttestedPullBesideAForeignNeededJoin(t *testing.T) {
	t.Parallel()
	const (
		head        = apitest.TaskWorkflowHead
		foreign     = "upstream/other"
		foreignPull = apitest.SettlementPull + 1
	)
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "merges": false, "needs": []string{"work"}},
		map[string]any{"id": "test", "role": "tester", "needs": []string{"join"}, "attests": []string{"work"}})
	produced := publishTaskWork(t, f, f.Worker(t, "session-local-work"), "work", apitest.SettlementPull, head)
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-foreign-join")
	joined := f.ReportFor(t, join, f.ConfirmRevision(t, join, joiner, head), joiner,
		report.Facts{Summary: "Joined the work at the same revision", Commit: head, Body: "{}"})
	apitest.WriteHead(t, f.Database, foreign, foreignPull, head, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, foreign, foreignPull)
	apitest.SeedExec(t, f.Database, "record the join's pull in its own repository", `
		update workflow_run_reports r set result_pull_request = jsonb_build_object('repository', p.repo, 'number', p.number),
			pull_repository_id = p.pull_repository_id, pull_request_id = p.pull_request_id, pull_identity_checked = true
		from pull_request_heads p where r.id = $1 and p.repo = $2 and p.number = $3`, joined.ID, foreign, foreignPull)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-local-tester")
	binding := f.ConfirmRevision(t, attempt, worker, head)
	view := f.Workflow(t)
	bound := apitest.TaskAttemptIn(t, view, attempt)
	keptJoin := apitest.TaskAttemptIn(t, view, join)
	if keptJoin.Report == nil || keptJoin.Report.PullRequest == nil || keptJoin.Report.PullRequest.Repository != foreign ||
		len(bound.Inputs) != 2 || !slices.Contains(bound.Inputs, workflowstore.AttemptInput{Attempt: join}) ||
		!slices.Contains(bound.Inputs, workflowstore.AttemptInput{Attempt: produced.Run, Attests: true}) {
		t.Fatalf("tester did not take the local producer and the foreign join: inputs %+v, join %+v", bound.Inputs, keptJoin)
	}
	pass := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	publishTesterHeads(t, f, taskTesterHead(head, apitest.SettlementPull, pass))
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Checked the attested pull", Commit: head, Verdict: "pass", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "pass")
}

func TestTaskTesterChecksOpenWorkBesideADeliveredInput(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"a", "b"}})
	const openPull = apitest.SettlementPull + 1
	producer := f.Worker(t, "session-producer")
	a := publishTaskWork(t, f, producer, "a", apitest.SettlementPull, apitest.TaskWorkflowHead)
	b := publishTaskWork(t, f, producer, "b", openPull, apitest.LifecycleNextHead)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull,
		apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("e", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	view := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, view, a.Run).Delivered || apitest.TaskAttemptIn(t, view, b.Run).Delivered {
		t.Fatal("expected a delivered and b open before taking the tester")
	}
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmRevision(t, attempt, worker, apitest.LifecycleNextHead)
	bound := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if len(bound.Inputs) != 2 || !slices.Contains(bound.Inputs, workflowstore.AttemptInput{Attempt: a.Run, Attests: true}) ||
		!slices.Contains(bound.Inputs, workflowstore.AttemptInput{Attempt: b.Run, Attests: true}) {
		t.Fatalf("tester inputs = %+v, want the exact attempts for a and b", bound.Inputs)
	}
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.PullRequest != 0 || launch.Placement.Revision != apitest.LifecycleNextHead {
		t.Fatalf("tester was not bound by revision to b: %+v", bound)
	}
	publishTesterHeads(t, f, taskTesterHead(apitest.LifecycleNextHead, openPull,
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})))
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Checked the open work", Commit: apitest.LifecycleNextHead, Verdict: "pass", Body: "{}",
	})
	f.RequireStoredDecision(t, receipt.ID, "pass")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !got.PassStands || got.TestedCommit != apitest.LifecycleNextHead {
		t.Fatalf("the tester's pass did not stand at the revision of b: %+v", got)
	}
}

func TestTaskTesterSettlesAtItsConfirmedInputAfterDelivery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		checkout string
		withJoin bool
		bBefore  bool
		aAfter   bool
		want     report.TaskDecision
	}{
		{name: "one input delivers during a joined checkout", checkout: "join", withJoin: true, aAfter: true, want: report.TaskPass},
		{name: "the last open input delivers during its checkout", checkout: "a", bBefore: true, aAfter: true, want: report.TaskPass},
		{name: "the checkout misses an open input", checkout: "a", want: report.TaskWaiting},
		{name: "no saved input has the checked out revision", checkout: "unrelated", bBefore: true, aAfter: true, want: report.TaskWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tester := map[string]any{"id": "test", "role": "tester", "attests": []string{"a", "b"}}
			tasks := []map[string]any{
				{"id": "a", "role": "implementer", "merges": false},
				{"id": "b", "role": "implementer", "merges": false},
			}
			if tc.withJoin {
				tasks = append(tasks, map[string]any{"id": "join", "role": "joiner", "merges": false, "needs": []string{"a", "b"}})
				tester["needs"] = []string{"join"}
			}
			f := testserver.NewTaskSettlementFixture(t, append(tasks, tester)...)
			const headJ = "3333333333333333333333333333333333333333"
			const unrelated = "4444444444444444444444444444444444444444"
			type work struct {
				pull    int
				receipt report.Receipt
			}
			producer := f.Worker(t, "session-producer")
			a := work{apitest.SettlementPull, publishTaskWork(t, f, producer, "a", apitest.SettlementPull, apitest.TaskWorkflowHead)}
			b := work{apitest.SettlementPull + 1, publishTaskWork(t, f, producer, "b", apitest.SettlementPull+1, apitest.LifecycleNextHead)}
			if a.receipt.Run > b.receipt.Run {
				a, b = b, a
			}
			deliver := func(input work, merge string) {
				t.Helper()
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, input.pull, input.receipt.Commit, f.Issue.Key, "main", merge)
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, input.pull)
			}
			var joined report.Receipt
			if tc.withJoin {
				joiner := f.Worker(t, "session-joiner")
				attempt := f.Take(t, "join", f.Team)
				binding := f.ConfirmRevision(t, attempt, joiner, headJ)
				joined = f.ReportFor(t, attempt, binding, joiner, report.Facts{Summary: "Joined both inputs", Commit: headJ, Body: "{}"})
				inputs := apitest.TaskAttemptIn(t, f.Workflow(t), joined.Run).Inputs
				if !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: a.receipt.Run}, {Attempt: b.receipt.Run}}) {
					t.Fatalf("join inputs = %+v, want the exact recorded attempts for both producers", inputs)
				}
			}
			if tc.bBefore {
				deliver(b, strings.Repeat("e", 40))
			}
			before := f.Workflow(t)
			if apitest.TaskAttemptIn(t, before, a.receipt.Run).Delivered ||
				apitest.TaskAttemptIn(t, before, b.receipt.Run).Delivered != tc.bBefore {
				t.Fatal("the inputs' delivery states differ from the checkout setup")
			}
			head := map[string]string{"join": headJ, "a": a.receipt.Commit, "unrelated": unrelated}[tc.checkout]
			attempt := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmRevision(t, attempt, worker, head)
			if tc.aAfter {
				deliver(a, strings.Repeat("f", 40))
			}
			after := f.Workflow(t)
			if apitest.TaskAttemptIn(t, after, a.receipt.Run).Delivered != tc.aAfter ||
				apitest.TaskAttemptIn(t, after, b.receipt.Run).Delivered != tc.bBefore {
				t.Fatal("the inputs' delivery states differ from the report setup")
			}
			bound := apitest.TaskAttemptIn(t, after, attempt)
			wantInputs := []workflowstore.AttemptInput{{Attempt: a.receipt.Run, Attests: true}, {Attempt: b.receipt.Run, Attests: true}}
			if tc.withJoin {
				wantInputs = append(wantInputs, workflowstore.AttemptInput{Attempt: joined.Run})
			}
			if len(bound.Inputs) != len(wantInputs) || slices.ContainsFunc(wantInputs, func(input workflowstore.AttemptInput) bool {
				return !slices.Contains(bound.Inputs, input)
			}) {
				t.Fatalf("tester changed its saved inputs: got %+v, want %+v", bound.Inputs, wantInputs)
			}
			if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
				launch.Placement.PullRequest != 0 || launch.Placement.Revision != head {
				t.Fatalf("tester lost its confirmed revision %s: %+v", head, bound)
			}
			if tc.checkout == "a" {
				publishTesterHeads(t, f, taskTesterHead(head, a.pull,
					*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})))
			} else {
				verification := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the checked out revision."))
				seedStandaloneTesterCheck(t, f.TaskWorkflowRig, verification.ID, apitest.SettlementRepo, head, 3, "yes", "")
				apitest.SeedExec(t, f.Database, "publish the check serial of the pass",
					`insert into check_state_serials (issue_key, serial, verification_serial) values ($1, 3, 3)
					on conflict (issue_key) do update set serial = excluded.serial, verification_serial = excluded.verification_serial`, f.Issue.Key)
			}
			receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Checked the confirmed revision", Commit: head, Verdict: "pass", Body: "{}"})
			got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if got.Report == nil || got.Report.ID != receipt.ID || got.Decision != tc.want ||
				got.PassStands != (tc.want == report.TaskPass) || got.TestedCommit != head {
				t.Fatalf("receipt %s at %s has decision %q and standing pass %t, want %q: %+v", receipt.ID, head, got.Decision, got.PassStands, tc.want, got)
			}
			if tc.want == report.TaskPass {
				f.RequireStoredDecision(t, receipt.ID, "pass")
			}
		})
	}
}

func TestTaskTesterSettlesForkWorkWithAnUpstreamPull(t *testing.T) {
	t.Parallel()
	const upstream = "upstream/widgets"
	for _, tc := range []struct {
		name       string
		repository string
		delivered  bool
	}{
		{name: "open fork work", repository: apitest.SettlementRepo},
		{name: "delivered work checked in the upstream repository", repository: upstream, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t,
				map[string]any{"id": "work", "role": "implementer"},
				map[string]any{"id": "test", "role": "tester", "repository": tc.repository, "attests": []string{"work"}})
			const upstreamPull = apitest.SettlementPull + 1
			const head = apitest.TaskWorkflowHead
			f.ServeTaskPullIdentity(upstream, upstreamPull)
			apitest.WriteHead(t, f.Database, upstream, upstreamPull, head, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, upstream, upstreamPull)
			apitest.SeedExec(t, f.Database, "record the upstream pull read through the worker's fork",
				`update pull_request_heads set read_via = $3, head_ref = 'checked', attribution_complete = true where repo = $1 and number = $2`,
				upstream, upstreamPull, apitest.SettlementRepo)
			work := f.Take(t, "work", f.Team)
			producer := f.Worker(t, "session-fork-producer")
			produced := f.ReportFor(t, work, f.ConfirmRevision(t, work, producer, head), producer,
				report.Facts{Summary: "Produced the work in the fork", Commit: head, Body: "{}"})
			apitest.SeedExec(t, f.Database, "record the saved source report with its upstream pull",
				`update workflow_run_reports r set result_pull_request = jsonb_build_object('repository', p.repo, 'number', p.number),
					pull_repository_id = p.pull_repository_id, pull_request_id = p.pull_request_id, pull_identity_checked = true
				from pull_request_heads p where r.id = $1 and p.repo = $2 and p.number = $3`, produced.ID, upstream, upstreamPull)
			if tc.delivered {
				apitest.SeedExec(t, f.Database, "record the upstream default branch",
					`insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())
					 on conflict (repo) do nothing`, upstream)
				apitest.WriteKnownMergeOnBase(t, f.Database, upstream, upstreamPull, head, f.Issue.Key, "main", strings.Repeat("e", 40))
				apitest.VerifyFixturePullRepository(t, f.Database, upstream, upstreamPull)
			}
			source := apitest.TaskAttemptIn(t, f.Workflow(t), work)
			if launch := source.LatestLaunch(); launch == nil || launch.Placement == nil || launch.Placement.Repository != apitest.SettlementRepo ||
				source.Report == nil || source.Report.Commit != head || source.Report.PullRequest == nil ||
				source.Report.PullRequest.Repository != upstream || source.Report.PullRequest.Number != upstreamPull {
				t.Fatalf("source placement = %+v, report = %+v, want a fork report for %s#%d at %s",
					launch, source.Report, upstream, upstreamPull, head)
			}
			if source.Delivered != tc.delivered {
				t.Fatalf("source delivered = %t, want %t", source.Delivered, tc.delivered)
			}
			test := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-fork-tester")
			binding := uuid.NewString()
			apitest.WantStatus(t, "confirm a revision-only checkout in the selected repository",
				f.Call(t, http.MethodPut, "/runs/"+test+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
					TeamRun: f.Team, Session: worker.Token, BindingID: binding, AgentKey: worker.Token,
					Repository: tc.repository, Revision: head, ReadinessRevision: f.LaunchRevision(t, test),
				}), http.StatusOK)
			bound := apitest.TaskAttemptIn(t, f.Workflow(t), test)
			if !slices.Equal(bound.Inputs, []workflowstore.AttemptInput{{Attempt: work, Attests: true}}) {
				t.Fatalf("tester inputs = %+v, want the saved fork attempt", bound.Inputs)
			}
			if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
				launch.Placement.Repository != tc.repository || launch.Placement.PullRequest != 0 || launch.Placement.Revision != head {
				t.Fatalf("tester was not bound to %s at %s without its own pull: %+v", tc.repository, head, bound)
			}
			set := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{
				Repo: apitest.SettlementRepo, Head: head, VerificationVersion: 1, PullRequests: []int{upstreamPull}, Checks: []string{"proof"},
				PullChecks: []workflowstore.PullCheckScope{{Repository: upstream, Number: upstreamPull, Branch: "checked", Checks: []string{"proof"}}},
				States:     []apidelivery.CheckStateAtForTest{*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})},
			})
			publishTesterHeads(t, f, set)
			receipt := f.ReportFor(t, test, binding, worker, report.Facts{Summary: "Checked the upstream pull", Commit: head, Verdict: "pass", Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, "pass")
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), test); !got.PassStands || got.TestedCommit != head {
				t.Fatalf("the upstream pull's check did not settle the signed report at %s: %+v", head, got)
			}
		})
	}
}

func TestTaskTesterWithoutPullUsesTheAttestedProducersChecks(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	const sibling = apitest.SettlementPull + 1
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, sibling, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "give the two pulls different check scopes", `
		update pull_request_heads set head_ref = case when number = $3 then 'original' else 'sibling' end
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key, apitest.SettlementPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, sibling)
	document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("original-proof", apitest.CiCheckOrdinary+` branches="original"`, "Exercise the original work.")+"\n"+
			apitest.CheckStatesBlock("sibling-proof", apitest.CiCheckOrdinary+` branches="sibling"`, "Exercise the sibling work."))
	work := f.Take(t, "work", f.Team)
	producer := f.Worker(t, "session-attested-producer")
	originalReceipt := f.ReportFor(t, work, f.ConfirmAt(t, work, producer, apitest.TaskWorkflowHead), producer, report.Facts{
		Summary: "Produced the original work", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	test := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-revision-only-tester")
	binding := f.ConfirmRevision(t, test, worker, apitest.TaskWorkflowHead)
	bound := apitest.TaskAttemptIn(t, f.Workflow(t), test)
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.PullRequest != 0 || launch.Placement.Revision != apitest.TaskWorkflowHead ||
		len(bound.Inputs) != 1 || bound.Inputs[0] != (workflowstore.AttemptInput{Attempt: work, Attests: true}) {
		t.Fatalf("tester was not bound to the original work by revision and input: %+v", bound)
	}

	publish := func(original, other apidelivery.CheckStateAtForTest, includeOriginal bool) {
		t.Helper()
		set := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: apitest.TaskWorkflowHead, VerificationVersion: 1,
			PullRequests: []int{sibling}, Checks: []string{"sibling-proof"}, States: []apidelivery.CheckStateAtForTest{other},
			PullChecks: []workflowstore.PullCheckScope{
				{Repository: apitest.SettlementRepo, Number: sibling, Branch: "sibling", Checks: []string{"sibling-proof"}},
			}})
		if includeOriginal {
			(*apidelivery.HeadStatesPullRequestsForTest(&set)) = append((*apidelivery.HeadStatesPullRequestsForTest(&set)), apitest.SettlementPull)
			(*apidelivery.HeadStatesChecksForTest(&set)) = append((*apidelivery.HeadStatesChecksForTest(&set)), "original-proof")
			(*apidelivery.HeadStatesStatesForTest(&set)) = append((*apidelivery.HeadStatesStatesForTest(&set)), original)
			(*apidelivery.HeadStatesPullChecksForTest(&set)) = append((*apidelivery.HeadStatesPullChecksForTest(&set)), workflowstore.PullCheckScope{
				Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: "original", Checks: []string{"original-proof"},
			})
		}
		if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
			*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{Artifact: &document.ID, PullScopeOwed: f.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	original := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "original-proof", Version: 1, State: "no", Reason: "no_result"})
	other := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "sibling-proof", Version: 1, State: "no", Reason: "fail"})
	publish(original, other, false)
	// A tester of a pull's merge names the head it tested, as a launched tester's report does.
	receipt := f.ReportFor(t, test, binding, worker, report.Facts{Summary: "Reported the bound test", Verdict: "pass", Body: "{}", Commit: apitest.TaskWorkflowHead})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	publish(original, other, true)
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	if view := f.Workflow(t); len(view.FailureRounds) != 0 || apitest.TaskSlotIn(t, view, "work").Attempt != work {
		t.Fatalf("the sibling's failure returned the original work: %+v", view)
	}

	(*apidelivery.CheckStateAtStateForTest(&original)), (*apidelivery.CheckStateAtReasonForTest(&original)) = "yes", ""
	publish(original, other, true)
	f.RequireStoredDecision(t, receipt.ID, "pass")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), test); got.Report == nil || got.Report.ID != receipt.ID ||
		!got.Report.ForLaunch(f.Issue.Key, test, 1, worker.Token) || !got.PassStands {
		t.Fatalf("the original check did not settle the bound tester's receipt: %+v", got)
	}

	(*apidelivery.CheckStateAtStateForTest(&original)), (*apidelivery.CheckStateAtReasonForTest(&original)) = "no", "fail"
	(*apidelivery.CheckStateAtStateForTest(&other)), (*apidelivery.CheckStateAtReasonForTest(&other)) = "yes", ""
	publish(original, other, true)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	pending := f.Workflow(t)
	if apitest.TaskSlotIn(t, pending, "work").Attempt != work || len(pending.FailureRounds) != 1 {
		t.Fatalf("Dispatch must retain the original work and one settled round before the daemon returns it: %+v", pending)
	}
	round := pending.FailureRounds[0]
	if !slices.Equal(round.Failed, []string{work}) || !slices.Equal(round.Members, []string{test}) ||
		!slices.Equal(round.Reports, []string{receipt.ID}) {
		t.Fatalf("the tester round did not retain its exact producer and report: %+v", round)
	}
	key, retry := f.TaskWorkflowRig.ReadTaskRetry(t, "work", "", originalReceipt, []string{receipt.ID})
	path := "/tasks/" + url.PathEscape(key) + "/take"
	apitest.RequireRefused(t, f.Call(t, http.MethodPost, path, f.Daemon, retry),
		http.StatusBadRequest, "RUN_REPORT_INPUT", "return=true")
	path += "?return=true"
	granted := apitest.WantStatus(t, "return the attested producer from the settled round",
		f.Call(t, http.MethodPost, path, f.Daemon, retry), http.StatusOK)
	replayed := f.Call(t, http.MethodPost, path, f.Daemon, retry)
	if replayed.Code != granted.Code || replayed.Body.String() != granted.Body.String() {
		t.Fatalf("the retry did not replay the original return grant: %d %s", replayed.Code, replayed.Body)
	}
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "work").Attempt
	returned := apitest.TaskAttemptIn(t, after, next)
	if next == work || returned.Previous != work || !slices.Equal(returned.Findings, []string{receipt.ID}) ||
		len(after.FailureRounds) != 0 || apitest.TaskSlotIn(t, after, "test").Attempt != test {
		t.Fatalf("the original check did not return exactly the attested attempt %s: %+v", work, after)
	}
	var rounds int
	var failed, members []string
	var finished bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) over (), failed::text[], members::text[], finished_at is not null
		from workflow_task_failure_rounds where issue_key = $1`, f.Issue.Key).Scan(&rounds, &failed, &members, &finished); err != nil ||
		rounds != 1 || !finished || !slices.Equal(failed, []string{work}) || !slices.Equal(members, []string{test}) {
		t.Fatalf("the issue holds %d failure rounds, the first failing %v with members %v (finished=%t); want one finished round failing exactly %s, with the tester %s: %v",
			rounds, failed, members, finished, work, test, err)
	}
}

func TestHistoricalTesterWithoutATestedHeadKeepsNoOtherHeadsPass(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"})
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the architect for an inconclusive report", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-headless-tester")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the issue workspace without inventing a tested head", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon,
		map[string]any{"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "readiness_revision": f.LaunchRevision(t, attempt)}), http.StatusOK)
	var head string
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(placement->>'revision', '')
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt).Scan(&head); err != nil || head != "" {
		t.Fatalf("the launch has tested head %q, want none (%v)", head, err)
	}
	apitest.WantStatus(t, "retire the headless launch", f.Call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1", f.Daemon, nil), http.StatusOK)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})))
	before := f.Workflow(t)
	facts := report.Facts{Summary: "The finished launch supplied no tested revision", Verdict: "pass", Body: "{}"}
	first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the report without borrowing the unrelated head", f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if first.ID == "" || first.Status != report.Historical {
		t.Fatalf("headless report receipt = %+v, want history", first)
	}
	replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the headless report", f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	after := f.Workflow(t)
	if !reflect.DeepEqual(replay, first) || !reflect.DeepEqual(after.Attempts, before.Attempts) ||
		len(after.Defects) != 0 || len(after.FailureRounds) != 0 {
		t.Fatalf("the headless report changed standing work: first %+v, replay %+v, before %+v, after %+v", first, replay, before, after)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, first.ID) {
		t.Fatalf("headless report notices = %+v, want one notice to %s identifying receipt %s", notices, owner.Token, first.ID)
	}
}

// R7: a tester's report that waits on a check of a pull request that closes without a merge does
// not stay in testing for ever: the report ends and the architect is told once. The test does not
// run again on the same closed work, and if the pull request reopens its checks decide the report.
// Control: keep the report waiting, and nothing changes.
func TestTaskTesterReportEndsWhenItsPullClosesWithoutAMerge(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	pending := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, pending)
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran the checks", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "closed", f.Issue.Key)
	// The publisher reads no check set for a closed pull request, so the head's set is dropped.
	for range 2 {
		if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0, *apidelivery.NewCheckStatesComputedForTest(
			apidelivery.CheckStatesComputedFieldsForTest{Artifact: &f.Issue.Document, PullScopeOwed: f.ScopeMarks(t)})); err != nil {
			t.Fatal(err)
		}
	}
	after := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, after, attempt); got.Decision == report.TaskWaiting || got.PassStands || apitest.TaskSlotIn(t, after, "test").Ready {
		t.Fatalf("after its pull request closed unmerged the report decided %q (pass stands %t, slot ready %t), want it ended and the task not ready on the same inputs",
			got.Decision, got.PassStands, apitest.TaskSlotIn(t, after, "test").Ready)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, receipt.ID) {
		t.Fatalf("notices = %+v, want one notice to %s naming receipt %s", notices, owner.Token, receipt.ID)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 2}))
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !got.PassStands {
		t.Fatalf("after the pull request reopened with its check passed the report decided %q, want its pass to stand", got.Decision)
	}
	if notices := taskNoticeDeliveries(t, f); len(notices) != 1 {
		t.Fatalf("notices after the reopen = %+v, want still the one notice", notices)
	}
}

func TestBoundTesterReceiptSettlesAfterSameHeadReopen(t *testing.T) {
	t.Parallel()
	t.Run("same_head", func(t *testing.T) {
		testBoundTesterAfterOpen(t, apitest.TaskWorkflowHead, true, "")
	})
	t.Run("different_head", func(t *testing.T) {
		testBoundTesterAfterOpen(t, apitest.LifecycleNextHead, true, "")
	})
	t.Run("unknown_stale_reason", func(t *testing.T) {
		testBoundTesterAfterOpen(t, apitest.TaskWorkflowHead, false, "")
	})
	t.Run("close_stored_before_the_upgrade", func(t *testing.T) {
		testBoundTesterAfterOpen(t, apitest.TaskWorkflowHead, true, "closed_after_report")
	})
	t.Run("delayed_close_stored_before_the_upgrade", func(t *testing.T) {
		testBoundTesterAfterOpen(t, apitest.TaskWorkflowHead, true, "closed_before_report")
	})
}

func testBoundTesterAfterOpen(t *testing.T, reopenedHead string, closes bool, plainSerial string) {
	t.Helper()
	const repo, pull, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	repositoryID, pullID := apitest.TestPullIDs(repo, pull)
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t, map[string]any{"id": "test", "role": "tester", "repository": repo, "pull_request": pull})
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-bound-tester")
	response, binding := f.LaunchAt(t, attempt, tester, head)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the bound tester launch", response, http.StatusOK))
	if place := confirmed.Placement; place == nil || place.Repository != repo || place.PullRequest != pull ||
		place.RepositoryID != repositoryID || place.PullID != pullID || place.Revision != head {
		t.Fatalf("tester placement = %+v, want the exact pull %s#%d at %s", place, repo, pull, head)
	}
	pending := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, head, nil, pending)
	pendingSerial := issueCheckSerial(t, f)
	facts := report.Facts{Summary: "Ran the bound pull request's checks", Commit: head, Body: "{}"}
	receipt := f.ReportFor(t, attempt, binding, tester, facts)
	requireTesterDecision(t, f, receipt.ID, "waiting", pendingSerial)

	writePull := func(head, state string, reopened bool) {
		t.Helper()
		at := time.Now()
		if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events,
			apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: repo, Number: pull, HeadSHA: head, HeadRef: "legion/work", BaseRef: "main",
				State: state, IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				FromEvent: true, Reopened: reopened, EventAt: &at, CheckedAt: &at, VerifiedHeadRepository: repo,
			})); err != nil {
			t.Fatal(err)
		}
	}
	storedSerial := pendingSerial
	if closes {
		writePull(head, "closed", false)
		publishTesterHeads(t, f)
		storedSerial = -(pendingSerial + 1)
		if plainSerial != "" {
			requireTesterDecision(t, f, receipt.ID, "stale", storedSerial)
			apitest.SeedExec(t, f.Database, "store the close as an older Dispatch writes it, with the plain check serial",
				`update workflow_run_reports set check_serial = $2 where id = $1`, receipt.ID, pendingSerial)
			storedSerial = pendingSerial
		}
		if plainSerial == "closed_before_report" {
			apitest.SeedExec(t, f.Database, "GitHub closed the pull before Dispatch received the report and delivered the close later",
				`update pull_request_heads set closed_at = (select received_at from workflow_run_reports where id = $3) - interval '1 minute'
				where repo = $1 and number = $2`, repo, pull, receipt.ID)
		}
	} else {
		apitest.SeedExec(t, f.Database, "store a legacy stale receipt with no recorded close",
			`update workflow_run_reports set task_decision = 'stale' where id = $1`, receipt.ID)
	}
	requireTesterDecision(t, f, receipt.ID, "stale", storedSerial)
	closed := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, closed, attempt); got.CheckSerial != pendingSerial {
		t.Fatalf("the stale receipt displayed serial %d, want its original serial %d", got.CheckSerial, pendingSerial)
	}
	closeSerial := issueCheckSerial(t, f)

	if closes {
		writePull(reopenedHead, "open", true)
	}
	reopened := f.Workflow(t)
	if observed := reopened.Pull(repo, pull); observed == nil || observed.State != "open" || observed.Head != reopenedHead ||
		observed.RepositoryID != repositoryID || observed.PullID != pullID {
		t.Fatalf("open pull = %+v, want the original pull %s#%d at %s", observed, repo, pull, reopenedHead)
	}
	if replay := f.ReportFor(t, attempt, binding, tester, facts); !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("replaying the original launch returned %+v, want %+v", replay, receipt)
	}

	if !closes || reopenedHead != head {
		if slot := apitest.TaskSlotIn(t, reopened, "test"); slot.Attempt != attempt || slot.Ready || !slot.ReleaseRequired {
			t.Fatalf("the stale assignment should require release: %+v", slot)
		}
		if !closes {
			f.PublishAt(t, head, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1}))
			requireTesterDecision(t, f, receipt.ID, "stale", pendingSerial)
		}
		return
	}

	passed := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	f.PublishAt(t, head, nil, passed)
	passSerial := issueCheckSerial(t, f)
	if passSerial <= closeSerial {
		t.Fatalf("reopened check published at serial %d, want one after the close at %d", passSerial, closeSerial)
	}
	requireTesterDecision(t, f, receipt.ID, "pass", passSerial)
	for _, view := range []workflowstore.TaskWorkflow{closed, reopened} {
		if slot := apitest.TaskSlotIn(t, view, "test"); slot.Attempt != attempt || slot.Ready || slot.ReleaseRequired {
			t.Fatalf("before the later pass, the original assignment should be held without a release: %+v", slot)
		}
	}
	after := f.Workflow(t)
	got := apitest.TaskAttemptIn(t, after, attempt)
	if taskAttemptCount(after, "test") != 1 || len(got.Launches) != 1 || !got.PassStands ||
		got.TestedCommit != head || got.Report == nil || got.Report.ID != receipt.ID ||
		!got.Report.ForLaunch(f.Issue.Key, attempt, 1, tester.Token) {
		t.Fatalf("the later check did not settle the original tester launch's receipt: %+v", got)
	}
}

// R34: the report of a retired launch is history only. A failure at a merged input records no
// defect, the same as a failure at an unmerged one.
func TestTaskTesterHistoricalReportTakesOnlyItsBoundRevisionOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		state, reason, ci     string
		merged, tell, missing bool
	}{
		{name: "pass", state: "yes", merged: true},
		{name: "merged failure", state: "no", reason: "fail", merged: true},
		{name: "CI-only failure does not become a tester defect", state: "no", reason: "fail", ci: "failure", merged: true},
		{name: "unmerged failure", state: "no", reason: "fail"},
		{name: "CI still running does not make a tester report indecisive", state: "no", reason: "no_result", ci: "not_completed", merged: true},
		{name: "missing independent result", state: "no", reason: "no_result", merged: true, tell: true},
		{name: "one missing result alongside an independent failure", state: "no", reason: "fail", merged: true, tell: true, missing: true},
		{name: "missing check set", merged: true, tell: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
				map[string]any{"id": "late", "role": "tester", "attests": []string{"join"}},
				map[string]any{"id": "current", "role": "tester"})
			owner := f.Worker(t, "session-architect")
			apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			producer := f.Take(t, "join", f.Team)
			f.ReportJoin(t, producer, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			late := f.Take(t, "late", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmRevision(t, late, worker, apitest.TaskWorkflowHead)
			apitest.WantStatus(t, "retire the tester's report launch", f.Call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.Daemon, nil), http.StatusOK)

			if tc.merged {
				testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
			} else {
				apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
			}
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), producer).Delivered; got != tc.merged {
				t.Fatalf("fixture delivery is %t, want %t", got, tc.merged)
			}
			otherHead := taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1}))
			heads := []apidelivery.HeadStatesForTest{otherHead}
			if tc.state != "" {
				tested := taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull,
					*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: tc.state, Reason: tc.reason, CiCase: tc.ci, Version: 1}))
				if tc.missing {
					(*apidelivery.HeadStatesChecksForTest(&tested)) = append((*apidelivery.HeadStatesChecksForTest(&tested)), "another-proof")
				}
				heads = append(heads, tested)
			}
			publishTesterHeads(t, f, heads...)
			current := f.Take(t, "current", f.Team)
			before := f.Workflow(t)
			facts := report.Facts{Summary: "Evidence delivered after retirement", Verdict: "pass", Body: "{}"}
			if tc.name == "pass" {
				facts.Commit = apitest.TaskWorkflowHead
				facts.Verdict, facts.FailedTasks = "fail", []string{"join"}
			}
			first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the bound late tester evidence", f.Submit(t, late, binding, worker, facts), http.StatusOK))
			if first.ID == "" || first.Status != report.Historical || !first.ForLaunch(f.Issue.Key, late, 1, worker.Token) || !first.Facts.SameAs(facts) {
				t.Fatalf("historical receipt lost the report facts: %+v", first)
			}
			check := func(compareReadiness bool) {
				t.Helper()
				after := f.Workflow(t)
				if !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.FailureRounds, before.FailureRounds) ||
					compareReadiness && !reflect.DeepEqual(after.Tasks, before.Tasks) {
					t.Fatalf("history changed task %s or failure rounds: before %+v, after %+v", current, before, after)
				}
				if len(after.Defects) != 0 {
					t.Fatalf("history receipt %s added defects %+v, want none on %s", first.ID, after.Defects, producer)
				}
				notices := taskNoticeDeliveries(t, f)
				if tc.tell {
					if len(notices) != 1 || notices[0].Target != "session:"+owner.Token ||
						!strings.Contains(notices[0].Body, first.ID) || !strings.Contains(notices[0].Body, apitest.TaskWorkflowHead) {
						t.Fatalf("inconclusive history owed %+v, want one owner message identifying %s at %s", notices, first.ID, apitest.TaskWorkflowHead)
					}
				} else if len(notices) != 0 {
					t.Fatalf("conclusive history owed an unexpected owner message: %+v", notices)
				}
			}
			check(true)
			replayed := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "resend historical evidence", f.Submit(t, late, binding, worker, facts), http.StatusOK))
			if !reflect.DeepEqual(first, replayed) {
				t.Fatalf("historical resend changed the first receipt: %+v, want %+v", replayed, first)
			}
			read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reload the exact historical receipt", f.Call(t, http.MethodGet, "/runs/"+late+"/reports/"+first.ID, worker, nil), http.StatusOK))
			if !reflect.DeepEqual(first, read) {
				t.Fatalf("historical reload changed the first receipt: %+v, want %+v", read, first)
			}
			publishTesterHeads(t, f, otherHead, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
			check(false)
		})
	}
}

func TestTaskTesterHistoricalReportDoesNotSettleAnotherReportAtTheSameHead(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "late", "role": "tester"}, map[string]any{"id": "current", "role": "tester"})
	late := f.Take(t, "late", f.Team)
	current := f.Take(t, "current", f.Team)
	worker := f.Worker(t, "session-tester")
	lateBinding := f.ConfirmAt(t, late, worker, apitest.TaskWorkflowHead)
	currentBinding := f.ConfirmAt(t, current, worker, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "retire the late launch", f.Call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.Daemon, nil), http.StatusOK)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Test evidence", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	standing := f.ReportFor(t, current, currentBinding, worker, facts)
	f.RequireStoredDecision(t, standing.ID, "waiting")
	tag, err := f.Database.Pool.Exec(t.Context(), `update check_states set state = 'yes', reason = ''
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'proof' and event_seq > 0`,
		f.Issue.Key, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the exact stored check state before settlement: %s, %v", tag, err)
	}
	result := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "take the late report on the same head",
		f.Submit(t, late, lateBinding, worker, facts), http.StatusOK))
	if result.Status != report.Historical || result.ID == "" || result.ID == standing.ID {
		t.Fatalf("got %+v, want a separate historical receipt beside %s", result, standing.ID)
	}
	f.RequireStoredDecision(t, standing.ID, "waiting")
	(*apidelivery.CheckStateAtStateForTest(&proof)), (*apidelivery.CheckStateAtReasonForTest(&proof)), (*apidelivery.CheckStateAtRolesForTest(&proof)) = "yes", "", []string{"tester"}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.RequireStoredDecision(t, standing.ID, "pass")
}

func TestTaskTesterMergedFailureSurvivesReload(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	architect := registerTaskArchitect(t, f)
	producer := f.Take(t, "join", f.Team)
	f.ReportJoin(t, producer, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "The tester's own findings", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	receipt := f.ReportFor(t, attempt, binding, worker, facts)
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
	(*apidelivery.CheckStateAtReasonForTest(&proof)) = "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	replay := f.ReportFor(t, attempt, binding, worker, facts)
	if replay.ID != receipt.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay = %+v, want original tester evidence %+v", replay, receipt)
	}
	after := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, after, attempt).PassStands || !apitest.TaskAttemptIn(t, after, producer).Delivered ||
		len(after.Defects) != 1 || after.Defects[0] != (workflowstore.TaskDefect{Attempt: producer, Receipt: receipt.ID}) ||
		len(after.FailureRounds) != 0 || apitest.TaskSlotIn(t, after, "join").Attempt != producer {
		t.Fatalf("failure on merged work did not leave one defect and the original standing attempts: %+v", after)
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{{Attempt: producer, Receipt: receipt.ID}: {"`join`"}})
}

func TestTaskTesterImportedSerialLessVerdictKeepsItsDisposition(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Settler: apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
	worker := f.Worker(t, "session-imported-tester")
	importID, planID, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	facts := report.Facts{Summary: "A test that completed before cutover", Verdict: "pass", Commit: apitest.TaskWorkflowHead}
	old := report.Receipt{ID: uuid.NewString(), Issue: f.Issue.Key, Run: attempt, Launch: 1,
		Session: worker.Token, Status: report.Applied, Facts: facts}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "test", "role": "tester"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "test", "team_run": uuid.NewString(), "current": true,
			"report": old, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: "default/test", Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead}}}}},
	}
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, body), importID, planID, 1)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1}))
	requireImportedTaskReportReplay(t, f.TaskWorkflowRig, binding, worker, old)
	current := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if !current.PassStands || current.CheckSerial != 0 || current.Report == nil || current.Report.ID != old.ID {
		t.Fatalf("imported tester's serial-less decision was replaced: original %+v, attempt %+v", old, current)
	}
}

// An earlier daemon's tester failed work that had already merged: the check at the tested commit
// failed, and the workflow import decides that report from it. The import records one defect of the
// merged work and tells the issue architect once. It also declares a wait on a person.
func TestTaskTesterFailureDecidedByImportTellsTheArchitect(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Settler: apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
	apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	const merge = "dddddddddddddddddddddddddddddddddddddddd"
	f.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull)
	mergeTaskPull(t, f, apitest.SettlementPull, apitest.TaskWorkflowHead, merge)
	architect := registerTaskArchitect(t, f)
	implementer, tester := f.Worker(t, "session-imported-implementer"), f.Worker(t, "session-imported-tester")
	importID, planID, team, work, test := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	placement := func(task string) report.Placement {
		return report.Placement{Workspace: "issue", PlaceKey: "default/" + task, Repository: apitest.SettlementRepo,
			Revision: apitest.TaskWorkflowHead, PullRequest: apitest.SettlementPull, RepositoryID: repositoryID, PullID: pullID}
	}
	failure := report.Receipt{ID: uuid.NewString(), Issue: f.Issue.Key, Run: test, Launch: 1, Session: tester.Token, Status: report.Accepted,
		Facts: report.Facts{Summary: "The merged work fails its tests", Verdict: "fail", Commit: apitest.TaskWorkflowHead, FailedTasks: []string{"work"}}}
	asker := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, apitest.TourSession)
	ask := apitest.DecodeBody[displaymodel.AskCreatedV2](t, apitest.WantStatus(t, "ask a person before the import", rig.Call(t, http.MethodPost, "/asks", asker, map[string]any{
		"question": "Which version ships?", "actor": map[string]string{"kind": "session", "id": apitest.TourSession},
	}), http.StatusCreated))
	body := map[string]any{
		"import_id": importID,
		"person_wait": map[string]any{"id": uuid.NewString(), "ask_id": ask.ID,
			"ask_revision": testserver.ReadPeopleSnapshot(t, rig.RouteTour, rig.Issue, asker).People.Asks[0].Revision},
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "work", "role": "implementer", "merges": false}, {"id": "test", "role": "tester", "attests": []string{"work"}}}},
		"attempts": []map[string]any{
			{"id": work, "task": "work", "team_run": team, "current": true, "decision": "pass",
				"report": report.Receipt{ID: uuid.NewString(), Issue: f.Issue.Key, Run: work, Launch: 1, Session: implementer.Token, Status: report.Applied,
					Facts: report.Facts{Summary: "Built", Commit: apitest.TaskWorkflowHead,
						PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}}},
				"launches": []map[string]any{{"number": 1, "session": implementer.Token, "binding_id": uuid.NewString(), "placement": placement("work")}}},
			{"id": test, "task": "test", "team_run": team, "current": true, "report": failure,
				"inputs":   []map[string]any{{"attempt": work, "attests": true}},
				"launches": []map[string]any{{"number": 1, "session": tester.Token, "binding_id": uuid.NewString(), "placement": placement("test")}}},
		},
	}
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull,
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	tally, end := apitest.TallyEvents(t, api.ServerDepsForTest(rig.Served).Events, rig.Database)
	defer end()
	want := map[string]int64{"workflow.wait.declared": 1, report.TaskChangedEvent: 1, model.CommentCreated.Type(): 1}
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, body), importID, planID, 3)
	tally.Require(t, "after the import", want)
	after := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, after, work).Delivered || !slices.Equal(after.Defects, []report.TaskDefect{{Attempt: work, Receipt: failure.ID}}) {
		t.Fatalf("the imported failure of merged work recorded defects %+v, want one naming attempt %s and report %s: %+v",
			after.Defects, work, failure.ID, after.Attempts)
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{{Attempt: work, Receipt: failure.ID}: {"`work`", merge}})
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, body), importID, planID, 0)
	tally.Require(t, "after the same import again", want)
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{{Attempt: work, Receipt: failure.ID}: {"`work`", merge}})
}

// A tester's pass, decided by the checks at the tested revision, stands when the work merges. A
// failed result of that check published afterwards at the same revision turns the pass into a
// failure of the merged work: Dispatch records one defect of it and tells the issue architect
// directly, once, also when the result is published again.
func TestTaskTesterPassFailedByALaterCheckAfterTheMergeTellsTheArchitect(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	architect := registerTaskArchitect(t, f)
	work := publishTaskWork(t, f, f.Worker(t, "session-implementer"), "work", apitest.SettlementPull, apitest.TaskWorkflowHead).Run
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := confirmTaskAt(t, f, test, tester, apitest.SettlementPull, apitest.TaskWorkflowHead)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	receipt := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Tests pass", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "pass")
	const merge = "dddddddddddddddddddddddddddddddddddddddd"
	mergeTaskPull(t, f, apitest.SettlementPull, apitest.TaskWorkflowHead, merge)
	if before := f.Workflow(t); !apitest.TaskAttemptIn(t, before, work).Delivered || !apitest.TaskAttemptIn(t, before, test).PassStands ||
		len(before.Defects) != 0 {
		t.Fatalf("UNKNOWN: setup wants the work delivered, the tester's pass standing and no defect: %+v", before)
	}
	(*apidelivery.CheckStateAtStateForTest(&proof)), (*apidelivery.CheckStateAtReasonForTest(&proof)) = "no", "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	after := f.Workflow(t)
	if !slices.Equal(after.Defects, []report.TaskDefect{{Attempt: work, Receipt: receipt.ID}}) || len(after.FailureRounds) != 0 ||
		apitest.TaskSlotIn(t, after, "work").Attempt != work {
		t.Fatalf("the later failed check recorded defects %+v and rounds %+v, want one defect of merged work %s: %+v",
			after.Defects, after.FailureRounds, work, after.Tasks)
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{{Attempt: work, Receipt: receipt.ID}: {"`work`", merge}})
}

func TestTaskTesterReportReturnsOnlyItsNamedInputAfterFailure(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "pull_request": apitest.SettlementPull})
	producer := f.Worker(t, "session-implementer")
	left := f.Take(t, "left", f.Team)
	leftReceipt := f.ReportFor(t, left, f.ConfirmAt(t, left, producer, apitest.TaskWorkflowHead), producer,
		report.Facts{Summary: "Left input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	right := f.Take(t, "right", f.Team)
	f.ReportFor(t, right, f.ConfirmAt(t, right, producer, apitest.TaskWorkflowHead), producer,
		report.Facts{Summary: "Right input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Named evidence for the left input", Commit: apitest.TaskWorkflowHead, Verdict: "pass",
		FailedTasks: []string{"left"}, Body: "{}"}
	first := f.ReportFor(t, attempt, binding, tester, facts)
	f.RequireStoredDecision(t, first.ID, "waiting")
	if before := f.Workflow(t); apitest.TaskSlotIn(t, before, "left").Attempt != left || apitest.TaskSlotIn(t, before, "right").Attempt != right {
		t.Fatalf("a pending test returned named work: %+v", before.Tasks)
	}
	(*apidelivery.CheckStateAtReasonForTest(&proof)) = "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.RequireStoredDecision(t, first.ID, "fail")
	if held := f.Workflow(t); apitest.TaskSlotIn(t, held, "left").Attempt != left ||
		apitest.TaskSlotIn(t, held, "right").Attempt != right || len(held.FailureRounds) != 1 ||
		!slices.Equal(held.FailureRounds[0].Failed, []string{left}) {
		t.Fatalf("the settled test must record only the named input and leave both attempts held: %+v", held)
	}
	returned := f.TaskWorkflowRig.TakeReturned(t, "left", "", leftReceipt, []string{first.ID})
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "left").Attempt
	if next != returned || next == left || apitest.TaskAttemptIn(t, after, next).Previous != left || apitest.TaskSlotIn(t, after, "right").Attempt != right || len(after.Defects) != 0 {
		t.Fatalf("failure did not reopen only the named input %s: %+v", left, after)
	}
	if replacement := apitest.TaskAttemptIn(t, after, next); !slices.Equal(replacement.Findings, []string{first.ID}) {
		t.Fatalf("the returned input must have the exact settled test receipt %s: %+v", first.ID, replacement)
	}
	if replay := f.ReportFor(t, attempt, binding, tester, facts); replay.ID != first.ID ||
		apitest.TaskSlotIn(t, f.Workflow(t), "left").Attempt != next {
		t.Fatalf("resend created another transition for %s: first %s, replay %+v", next, first.ID, replay)
	}
}

// R24: a test of several inputs whose report names no failed task fails the input whose own pull
// request holds the failed check, also when the checks fail after the report. Control: require
// failed_tasks at every failure of several targets, and the report stays undecided.
func TestTaskTesterFailureReturnsTheInputWhosePullHoldsTheFailedCheck(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "merges": false, "needs": []string{"left", "right"}},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"join"}})
	const leftPull, rightPull = apitest.SettlementPull, apitest.SettlementPull + 1
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, rightPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "give each input's pull its own branch", `
		update pull_request_heads set head_ref = case when number = $3 then 'left' else 'right' end
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key, leftPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, leftPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, rightPull)
	document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("left-proof", apitest.CiCheckOrdinary+` branches="left"`, "Exercise the left work.")+"\n"+
			apitest.CheckStatesBlock("right-proof", apitest.CiCheckOrdinary+` branches="right"`, "Exercise the right work."))
	producer := f.Worker(t, "session-implementer")
	inputs := map[string]report.Receipt{}
	for task, pull := range map[string]int{"left": leftPull, "right": rightPull} {
		input := f.Take(t, task, f.Team)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the "+task+" input on its own pull request", f.Call(t, http.MethodPut, "/runs/"+input+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": producer.Token, "binding_id": binding, "agent_key": producer.Token,
			"repository": apitest.SettlementRepo, "pull_request": pull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, input),
		}), http.StatusOK)
		inputs[task] = f.ReportFor(t, input, binding, producer, report.Facts{Summary: "Produced the " + task + " work", Commit: apitest.TaskWorkflowHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull}})
	}
	joined := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-joiner")
	f.ReportFor(t, joined, f.ConfirmRevision(t, joined, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "Joined both inputs", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmRevision(t, test, tester, apitest.TaskWorkflowHead)
	publish := func(left, right apidelivery.CheckStateAtForTest) {
		t.Helper()
		set := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: apitest.TaskWorkflowHead, VerificationVersion: 1,
			PullRequests: []int{leftPull, rightPull}, Checks: []string{"left-proof", "right-proof"}, States: []apidelivery.CheckStateAtForTest{left, right},
			PullChecks: []workflowstore.PullCheckScope{
				{Repository: apitest.SettlementRepo, Number: leftPull, Branch: "left", Checks: []string{"left-proof"}},
				{Repository: apitest.SettlementRepo, Number: rightPull, Branch: "right", Checks: []string{"right-proof"}},
			}})
		if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
			*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{Artifact: &document.ID, PullScopeOwed: f.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	left := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "left-proof", Version: 1, State: "no", Reason: "no_result"})
	right := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "right-proof", Version: 1, State: "yes"})
	publish(left, right)
	receipt := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Ran both inputs", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	(*apidelivery.CheckStateAtReasonForTest(&left)) = "fail"
	publish(left, right)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	(*apidelivery.CheckStateAtStateForTest(&left)), (*apidelivery.CheckStateAtReasonForTest(&left)) = "yes", ""
	(*apidelivery.CheckStateAtStateForTest(&right)), (*apidelivery.CheckStateAtReasonForTest(&right)) = "no", "fail"
	publish(left, right)
	republished := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read republished checks and the held round",
		f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
	if !slices.ContainsFunc(republished.Checks, func(set report.TaskCheckSet) bool {
		return set.Repository == apitest.SettlementRepo && set.Head == apitest.TaskWorkflowHead && set.Current &&
			slices.ContainsFunc(set.Checks, func(check report.TaskCheck) bool {
				return check.ID == "left-proof" && check.State == "yes" && check.Cursor > 0
			}) && slices.ContainsFunc(set.Checks, func(check report.TaskCheck) bool {
			return check.ID == "right-proof" && check.State == "no" && check.Reason == "fail" && check.Cursor > 0
		})
	}) {
		t.Fatalf("the checks did not switch which input failed at the same head: %+v", republished.Checks)
	}
	f.RequireStoredDecision(t, receipt.ID, "fail")
	if state := apitest.TaskAttemptIn(t, republished, test).RoundState; state == nil || !slices.Equal(state.Failed, []string{inputs["left"].Run}) {
		t.Fatalf("the recorded tester failure no longer names only the left input: %+v", state)
	}
	returned := f.TaskWorkflowRig.TakeReturned(t, "left", "", inputs["left"], []string{receipt.ID})
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "left").Attempt
	again := apitest.TaskAttemptIn(t, after, next)
	if next != returned || next == inputs["left"].Run || again.Previous != inputs["left"].Run ||
		apitest.TaskSlotIn(t, after, "right").Attempt != inputs["right"].Run || !slices.Equal(again.Findings, []string{receipt.ID}) {
		t.Fatalf("the left check's failure did not return only the left input %s with finding %s: %+v", inputs["left"].Run, receipt.ID, after)
	}
}

// R24: inputs that share one pull request share its checks, so a failed check there fails each of
// them, and the report needs no failed_tasks. Control: trace a failure only to a pull request of
// exactly one input, and the report is refused for want of failed_tasks.
func TestTaskTesterFailureOnASharedPullFailsEachInputOnIt(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "pull_request": apitest.SettlementPull})
	producer := f.Worker(t, "session-implementer")
	inputs := map[string]report.Receipt{}
	for _, task := range []string{"left", "right"} {
		input := f.Take(t, task, f.Team)
		inputs[task] = f.ReportFor(t, input, f.ConfirmAt(t, input, producer, apitest.TaskWorkflowHead), producer,
			report.Facts{Summary: "Input " + task, Commit: apitest.TaskWorkflowHead, Body: "{}"})
	}
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
		Check: "proof", State: "no", Reason: "fail", Version: 1}))
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Ran the shared pull request", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "fail")
	requireInputsReturned(t, f, inputs, receipt.ID)
}

// R24: when the checks of a test of several inputs cannot show which input a failure belongs to,
// Dispatch refuses a report that names no failed task while the checks fail, or while they wait
// if the report states a failure, and asks for failed_tasks. Any other report sent while the
// checks wait is accepted. A later failure that the checks do not trace returns no task, since
// nothing shows which input failed: the task stays in testing with no standing pass, and the
// architect is told once, with the failed check's name, however often the check fails. Control:
// refuse the waiting report, fail every input on the untraced failure, or tell the architect at
// each failure, and the test fails.
func TestTaskTesterReportWithUntracedChecksMustNameItsFailedTasks(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "pull_request": apitest.SettlementPull})
	producer := f.Worker(t, "session-implementer")
	inputs := map[string]string{}
	for task, pull := range map[string]int{"left": apitest.SettlementPull + 1, "right": apitest.SettlementPull + 2} {
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, pull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
		apitest.SeedExec(t, f.Database, "give the "+task+" pull request its own branch",
			`update pull_request_heads set head_ref = $4 where repo = $1 and issue_key = $2 and number = $3`, apitest.SettlementRepo, f.Issue.Key, pull, task)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull)
		input := f.Take(t, task, f.Team)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the "+task+" input on its own pull request", f.Call(t, http.MethodPut, "/runs/"+input+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": producer.Token, "binding_id": binding, "agent_key": producer.Token,
			"repository": apitest.SettlementRepo, "pull_request": pull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, input),
		}), http.StatusOK)
		f.ReportFor(t, input, binding, producer, report.Facts{Summary: "Produced the " + task + " work", Commit: apitest.TaskWorkflowHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull}})
		inputs[task] = input
	}
	architect := registerTaskArchitect(t, f)
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	proof := func(state, reason string) apidelivery.CheckStateAtForTest {
		return *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: state, Reason: reason, Version: 1})
	}
	facts := report.Facts{Summary: "Ran the test's own pull request", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("no", "fail"))
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, tester, facts),
		http.StatusBadRequest, "RUN_REPORT_INPUT", "failed_tasks")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("no", "no_result"))
	stated := facts
	stated.Verdict = "fail"
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, tester, stated),
		http.StatusBadRequest, "RUN_REPORT_INPUT", "failed_tasks")
	receipt := f.ReportFor(t, attempt, binding, tester, facts)
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	requireUntracedFailureWaits := func(stage string) {
		t.Helper()
		after := f.Workflow(t)
		a := apitest.TaskAttemptIn(t, after, attempt)
		if apitest.TaskSlotIn(t, after, "test").Attempt != attempt || !a.Current || a.Decision == report.TaskFail || a.PassStands {
			t.Fatalf("%s: the untraced failure decided the test: %+v, want it in testing with no standing pass", stage, a)
		}
		for task, input := range inputs {
			if apitest.TaskSlotIn(t, after, task).Attempt != input {
				t.Fatalf("%s: the untraced failure returned the %s input %s: %+v", stage, task, input, after.Tasks)
			}
		}
		var told []taskNoticeDelivery
		for _, notice := range taskNoticeDeliveries(t, f) {
			if strings.Contains(notice.Body, receipt.ID) {
				told = append(told, notice)
			}
		}
		if len(told) != 1 || told[0].Target != "session:"+architect.Token || !strings.Contains(told[0].Body, "`proof`") || !strings.Contains(told[0].Body, attempt) {
			t.Fatalf("%s: the messages about report %s are %+v, want one to the architect naming attempt %s and the failed check proof", stage, receipt.ID, told, attempt)
		}
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("no", "fail"))
	requireUntracedFailureWaits("the waiting report's check failed")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("yes", ""))
	f.RequireStoredDecision(t, receipt.ID, "pass")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof("no", "fail"))
	requireUntracedFailureWaits("the passed report's check failed")
}

func requireInputsReturned(t *testing.T, f testserver.TaskSettlementFixture, inputs map[string]report.Receipt, finding string) {
	t.Helper()
	held := f.Workflow(t)
	for task, original := range inputs {
		if apitest.TaskSlotIn(t, held, task).Attempt != original.Run {
			t.Fatalf("the failure changed %s before the daemon returned it: %+v", task, held.Tasks)
		}
		returned := f.TaskWorkflowRig.TakeReturned(t, task, "", original, []string{finding})
		after := f.Workflow(t)
		if next := apitest.TaskSlotIn(t, after, task).Attempt; next != returned || next == original.Run ||
			apitest.TaskAttemptIn(t, after, next).Previous != original.Run {
			t.Fatalf("the failure did not return the %s input %s: %+v", task, original.Run, after.Tasks)
		}
	}
}

// R7 and v-testing-no-single-verdict: the recorded checks decide a tester's report whatever verdict it
// states, and the answer to a report that states one tells the tester that Dispatch did not use it.
// Control: obey a tester's fail without reading the checks, and the fail against passing checks fails
// the task; drop the sentence from the answer, and the tester is not told.
func TestTaskTesterVerdictDoesNotDecideAgainstTheChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verdict, state, reason, want string
	}{
		{name: "fail against passing checks", verdict: "fail", state: "yes", want: "pass"},
		{name: "pass against failing checks", verdict: "pass", state: "no", reason: "fail", want: "fail"},
		{name: "no verdict", state: "yes", want: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"},
				map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
			attempt := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
				Check: "proof", State: tc.state, Reason: tc.reason, Version: 1}))
			facts := report.Facts{Summary: "Ran the checks", Verdict: tc.verdict, Body: "{}"}
			first := apitest.WantStatus(t, "record the tester's report", f.Submit(t, attempt, binding, worker, facts), http.StatusOK)
			receipt := apitest.DecodeBody[report.Receipt](t, first)
			f.RequireStoredDecision(t, receipt.ID, tc.want)
			after := f.Workflow(t)
			if ready := apitest.TaskSlotIn(t, after, "next").Ready; ready != (tc.want == "pass") {
				t.Fatalf("the dependent is ready=%t after a %s decision: %+v", ready, tc.want, after.Tasks)
			}
			if tc.want == "fail" {
				f.TaskWorkflowRig.TakeReturned(t, "test", "", receipt, []string{receipt.ID})
				after = f.Workflow(t)
			}
			if returned := apitest.TaskSlotIn(t, after, "test").Attempt != attempt; returned != (tc.want == "fail") {
				t.Fatalf("the tester's task returned=%t after a %s decision: %+v", returned, tc.want, after.Tasks)
			}
			want := ""
			if tc.verdict != "" {
				want = "Dispatch did not use your verdict; the recorded checks decide."
			}
			replay := apitest.WantStatus(t, "send the same report again", f.Submit(t, attempt, binding, worker, facts), http.StatusOK)
			read := apitest.WantStatus(t, "read the receipt", f.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+receipt.ID, worker, nil), http.StatusOK)
			for _, answer := range []*httptest.ResponseRecorder{first, replay, read} {
				if got, _ := apitest.DecodeBody[map[string]any](t, answer)["notice"].(string); got != want {
					t.Fatalf("the answer %s tells the tester %q, want %q", answer.Body, got, want)
				}
			}
		})
	}
}

// R7 and v-testing-all-applicable: a report that omits the commit is judged at the head of the task's own
// pull request when the tester reports completion, and a later push does not move it; a report that
// names the authorized commit stays at that commit. Control: judge an omitted commit at the launch
// revision, or at the head after a later push, and the decision follows the wrong head's checks.
func TestTaskTesterReportIsJudgedAtTheCommitItNamesOrThePullHeadAtCompletion(t *testing.T) {
	t.Parallel()
	const later = apitest.NewHeadCommit
	for _, tc := range []struct {
		name, commit, want, tested string
	}{
		{name: "omitted commit", want: "pass", tested: apitest.LifecycleNextHead},
		{name: "authorized launch commit", commit: apitest.TaskWorkflowHead, want: "fail", tested: apitest.TaskWorkflowHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"},
				map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
			attempt := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			pass := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
			fail := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
			publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, fail),
				taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, pass))
			receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran the checks", Commit: tc.commit, Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, tc.want)
			if got := testerAttemptView(t, f, attempt).TestedCommit; got != tc.tested {
				t.Fatalf("the attempt shows tested commit %q, want %q", got, tc.tested)
			}

			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, later, "open", f.Issue.Key)
			publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, fail),
				taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull, pass),
				taskTesterHead(later, apitest.SettlementPull, fail))
			f.RequireStoredDecision(t, receipt.ID, tc.want)
			if ready := apitest.TaskSlotIn(t, f.Workflow(t), "next").Ready; ready != (tc.want == "pass") {
				t.Fatalf("after a later push the dependent is ready=%t, want the %s decision kept", ready, tc.want)
			}
		})
	}
}

// R7: a tester's pass that names no commit stands on the commit Dispatch tested, so the merge of
// that work can count it. Control: require the commit named in the report, and the pass of a
// separately merged input's test never stands.
func TestTaskTesterPassWithoutACommitStandsOnTheTestedCommit(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	source := f.Take(t, "join", f.Team)
	f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "yes", Version: 1}))
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Ran the checks", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "pass")
	if a := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !a.PassStands || a.TestedCommit != apitest.TaskWorkflowHead {
		t.Fatalf("the pass of a report without a commit does not stand on the tested commit: %+v", a)
	}
}

func TestStaleTesterReceiptCannotPassAfterPullReassignment(t *testing.T) {
	t.Parallel()
	const repo, pull, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t)
	task := func(number int) map[string]any {
		return map[string]any{"id": "test", "role": "tester", "repository": repo, "pull_request": number}
	}
	f.SetPlan(t, task(pull))
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-reassigned-tester")
	binding := f.ConfirmAt(t, attempt, worker, head)
	passing := func(version int) apidelivery.CheckStateAtForTest {
		return *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: version})
	}
	f.PublishAt(t, head, nil, passing(1))
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran the first pull's checks", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "pass")
	apitest.SeedExec(t, f.Database, "retain the stale tester receipt after an ordinary push",
		`update workflow_run_reports set task_decision = 'stale' where issue_key = $1 and id = $2`, f.Issue.Key, receipt.ID)
	f.ServeTaskPullIdentity(repo, pull+1)
	apitest.WriteHead(t, f.Database, repo, pull+1, apitest.LifecycleNextHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, repo, pull+1)
	apitest.WantStatus(t, "assign the held task to the second pull", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon,
		map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{task(pull + 1)}}), http.StatusOK)
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "test"); slot.Attempt != attempt {
		t.Fatalf("reassignment must keep the held attempt for this case: %+v", slot)
	}
	f.PublishAt(t, head, nil, passing(2))
	f.RequireStoredDecision(t, receipt.ID, "stale")
	if old := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); old.Report == nil || old.Report.ID != receipt.ID ||
		old.Report.Commit != "" || old.TestedCommit != head || old.PassStands {
		t.Fatalf("the old pull's pass republished after reassignment: %+v", old)
	}
}

// R7 and v-testing-all-applicable: while an applicable check has no decisive state the task stays in
// testing, even though other checks failed; once the states decide, the failure names every applicable
// non-CI check that did not pass at the tested commit, and no other check. Control: fail at the first
// failed check, or name only it, or include the passing or CI check.
func TestTaskTesterFailureNamesEveryApplicableCheckThatDidNotPass(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	states := []apidelivery.CheckStateAtForTest{
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "a-proof", State: "no", Reason: "fail", Version: 1}),
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "b-proof", State: "yes", Version: 1}),
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "c-proof", State: "no", Reason: "fail", Version: 1}),
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "d-proof", State: "no", Reason: "no_result", Version: 1}),
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1}),
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, states...)
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran the checks", Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	(*apidelivery.CheckStateAtStateForTest(&states[3])), (*apidelivery.CheckStateAtReasonForTest(&states[3])) = "yes", ""
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, states...)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	if got := testerAttemptView(t, f, attempt).ChecksNotPassed; !slices.Equal(got, []string{"a-proof", "c-proof"}) {
		t.Fatalf("the failure names checks %v, want a-proof and c-proof", got)
	}
}

// R24 and v-testing-all-applicable: Dispatch refuses a failed_tasks entry that names no attested input,
// also while the checks have not decided, and a positional return. Control: validate the names only at a
// failure, and a report accepted while the checks wait names a task outside the attestation.
func TestTaskTesterReportRefusesAFailedTaskOutsideItsAttestation(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "other", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left"}, "needs": []string{"other"}})
	producer := f.Worker(t, "session-implementer")
	for _, task := range []string{"left", "other"} {
		input := f.Take(t, task, f.Team)
		f.ReportFor(t, input, f.ConfirmAt(t, input, producer, apitest.TaskWorkflowHead), producer,
			report.Facts{Summary: "Input " + task, Commit: apitest.TaskWorkflowHead, Body: "{}"})
	}
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
		Check: "proof", State: "no", Reason: "no_result", Version: 1}))
	returnTo := 1
	for _, facts := range []report.Facts{
		{Summary: "Names a task it does not attest", FailedTasks: []string{"other"}, Body: "{}"},
		{Summary: "Fails a task it does not attest", Verdict: "fail", FailedTasks: []string{"other"}, Body: "{}"},
		{Summary: "Returns by position", Verdict: "fail", ReturnTo: &returnTo, Body: "{}"},
	} {
		apitest.RequireRefused(t, f.Submit(t, attempt, binding, tester, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
	}
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Report != nil {
		t.Fatalf("a refused report left receipt %+v", got.Report)
	}
}

type testerAttempt struct {
	ID              string   `json:"id"`
	TestedCommit    string   `json:"tested_commit"`
	ChecksNotPassed []string `json:"checks_not_passed"`
}

func testerAttemptView(t *testing.T, f testserver.TaskSettlementFixture, attempt string) testerAttempt {
	t.Helper()
	view := apitest.DecodeBody[struct {
		Attempts []testerAttempt `json:"attempts"`
	}](t, apitest.WantStatus(t, "read the task workflow", f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	for _, a := range view.Attempts {
		if a.ID == attempt {
			return a
		}
	}
	t.Fatalf("the workflow holds no attempt %s", attempt)
	return testerAttempt{}
}

// The check fails at the tested commit, and one failed tester report names merged inputs a and b and
// unmerged input c and gives no commit. Dispatch records one defect for each merged input, whose own
// protected merge stays on main, and returns c alone to its implementer.
func TestTaskTesterFailureOfMergedAndUnmergedInputsReturnsOnlyTheUnmerged(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	// The tester is bound to c's pull request, whose head repository Dispatch reads before the plan binds it.
	f.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull+2)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull+2, strings.Repeat("c", 40), "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull+2)
	f.SetPlan(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": false},
		map[string]any{"id": "c", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"a", "b", "c"}, "pull_request": apitest.SettlementPull + 2})
	apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	architect := registerTaskArchitect(t, f)
	type input struct {
		task, head, merge string
		pull              int
	}
	inputs := []input{
		{"a", apitest.TaskWorkflowHead, strings.Repeat("a", 40), apitest.SettlementPull},
		{"b", apitest.LifecycleNextHead, strings.Repeat("e", 40), apitest.SettlementPull + 1},
		{"c", strings.Repeat("c", 40), "", apitest.SettlementPull + 2},
	}
	implementer := f.Worker(t, "session-implementer")
	attempts := make(map[string]string, len(inputs))
	var unmergedReceipt report.Receipt
	for _, in := range inputs {
		original := publishTaskWork(t, f, implementer, in.task, in.pull, in.head)
		attempts[in.task] = original.Run
		if in.merge == "" {
			unmergedReceipt = original
		}
	}
	for _, in := range inputs[:2] {
		apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, in.pull, in.head, f.Issue.Key, "main", in.merge)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, in.pull)
	}
	before := f.Workflow(t)
	for _, in := range inputs {
		if got := apitest.TaskAttemptIn(t, before, attempts[in.task]).Delivered; got != (in.merge != "") {
			t.Fatalf("UNKNOWN: setup left %s delivered %t, want %t", in.task, got, in.merge != "")
		}
	}
	unmerged := inputs[2]
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := confirmTaskAt(t, f, attempt, tester, unmerged.pull, unmerged.head)
	publishTesterHeads(t, f, taskTesterHead(unmerged.head, unmerged.pull,
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	receipt := f.ReportFor(t, attempt, binding, tester,
		report.Facts{Summary: "Tests fail on all three inputs", Verdict: "fail", FailedTasks: []string{"a", "b", "c"}, Body: "{}"})
	if decision := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Decision; decision != report.TaskFail {
		t.Fatalf("the tester's failure against unmerged c is decided %q, want fail", decision)
	}

	after := f.Workflow(t)
	wantDefects := []report.TaskDefect{{Attempt: attempts["a"], Receipt: receipt.ID}, {Attempt: attempts["b"], Receipt: receipt.ID}}
	slices.SortFunc(wantDefects, func(x, y report.TaskDefect) int { return strings.Compare(x.Attempt, y.Attempt) })
	if !slices.Equal(after.Defects, wantDefects) {
		t.Fatalf("the failure recorded defects %+v, want exactly one for a and one for b: %+v", after.Defects, wantDefects)
	}
	for _, in := range inputs[:2] {
		pull := slices.IndexFunc(after.PullRequests, func(p workflowstore.TaskPull) bool { return p.Number == in.pull })
		if pull < 0 || after.PullRequests[pull].Merge != in.merge || !apitest.TaskAttemptIn(t, after, attempts[in.task]).Delivered ||
			apitest.TaskSlotIn(t, after, in.task).Attempt != attempts[in.task] {
			t.Fatalf("merged input %s must keep its delivery at merge %s and its attempt %s: %+v", in.task, in.merge, attempts[in.task], after)
		}
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{
		{Attempt: attempts["a"], Receipt: receipt.ID}: {"`a`", inputs[0].merge},
		{Attempt: attempts["b"], Receipt: receipt.ID}: {"`b`", inputs[1].merge},
	})
	returned := f.TaskWorkflowRig.TakeReturned(t, "c", architect.Token, unmergedReceipt, []string{receipt.ID})
	after = f.Workflow(t)
	again := apitest.TaskAttemptIn(t, after, returned)
	if apitest.TaskSlotIn(t, after, "c").Attempt != returned || returned == attempts["c"] ||
		again.Previous != attempts["c"] || again.Definition.Role != "implementer" || len(after.FailureRounds) != 0 {
		t.Fatalf("c did not return to its implementer as the one new attempt after %s: %+v", attempts["c"], after)
	}
	for _, slot := range after.Tasks {
		if slot.ID != "c" && slot.Attempt != "" && apitest.TaskAttemptIn(t, after, slot.Attempt).Previous != "" {
			t.Fatalf("the failure also returned %s: %+v", slot.ID, slot)
		}
	}
}

// K has no merge task and merges outside the plan, on its protected base. F's tester then fails: the
// check fails at F's tested commit, and the report names only K. Dispatch keeps the failed report as
// one defect of K and tells the architect; K does not return, the tester's pass of F stands, and F's
// own merge task completes its protected merge.
func TestTaskTesterFailureOfAnOutsideMergeLeavesItAndTheTestedWorkMerges(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t,
		map[string]any{"id": "k", "role": "implementer", "merges": false},
		map[string]any{"id": "f", "role": "implementer", "merges": true},
		map[string]any{"id": "f-test", "role": "tester", "attests": []string{"k", "f"}, "pull_request": apitest.SettlementPull})
	apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	architect := registerTaskArchitect(t, f)
	implementer := f.Worker(t, "session-implementer")
	const kPull, kMerge, fMerge = apitest.SettlementPull + 1, "dddddddddddddddddddddddddddddddddddddddd", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	k := publishTaskWork(t, f, implementer, "k", kPull, apitest.LifecycleNextHead).Run
	mergeTaskPull(t, f, kPull, apitest.LifecycleNextHead, kMerge)
	work := publishTaskWork(t, f, implementer, "f", apitest.SettlementPull, apitest.TaskWorkflowHead).Run
	if before := f.Workflow(t); !apitest.TaskAttemptIn(t, before, k).Delivered || apitest.TaskAttemptIn(t, before, work).Delivered {
		t.Fatalf("UNKNOWN: setup wants K delivered by its outside merge and F open: %+v", before.Attempts)
	}

	test := f.Take(t, "f-test", f.Team)
	tester := f.Worker(t, "session-tester")
	failure := report.Facts{Summary: "K's integrated work fails F's tests", Verdict: "fail", Commit: apitest.TaskWorkflowHead,
		FailedTasks: []string{"k"}, Body: "{}"}
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull,
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	receipt := f.ReportFor(t, test, confirmTaskAt(t, f, test, tester, apitest.SettlementPull, apitest.TaskWorkflowHead), tester, failure)
	after := f.Workflow(t)
	if !slices.Equal(after.Defects, []report.TaskDefect{{Attempt: k, Receipt: receipt.ID}}) {
		t.Fatalf("the failure against integrated K recorded defects %+v, want one naming K and report %s", after.Defects, receipt.ID)
	}
	if slot := apitest.TaskSlotIn(t, after, "k"); slot.Attempt != k || slot.Ready || len(after.FailureRounds) != 0 {
		t.Fatalf("integrated K returned after the failure: slot %+v, rounds %+v", slot, after.FailureRounds)
	}
	if kept := apitest.TaskAttemptIn(t, after, test); kept.Report == nil || kept.Report.ID != receipt.ID || !kept.Report.Facts.SameAs(failure) || !kept.PassStands {
		t.Fatalf("Dispatch did not keep F's failed report with its pass of F standing: %+v", kept)
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{{Attempt: k, Receipt: receipt.ID}: {"`k`", kMerge}})

	slots := generatedRoleSlots(after, "k", "f", "f-test")
	index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
	if index < 0 || !slots[index].Ready || *slots[index].Serves != apitest.TaskSlotIn(t, after, "f").Key {
		t.Fatalf("F's merge task is not ready after the failure against integrated K: %+v", slots)
	}
	merger := testserver.TakeGeneratedRolesTask(t, f, slots[index])
	worker := f.Worker(t, "session-merger")
	binding := f.ConfirmAt(t, merger, worker, apitest.TaskWorkflowHead)
	mergeTaskPull(t, f, apitest.SettlementPull, apitest.TaskWorkflowHead, fMerge)
	merged := f.ReportFor(t, merger, binding, worker, report.Facts{Summary: "GitHub merged F.", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, MergeCommit: fMerge}})
	final := f.Workflow(t)
	if kept := apitest.TaskAttemptIn(t, final, merger); !apitest.TaskAttemptIn(t, final, work).Delivered || kept.Report == nil ||
		kept.Report.ID != merged.ID || !kept.PassStands {
		t.Fatalf("F's merge task did not complete its protected merge: merger %+v, workflow %+v", kept, final)
	}
	if !apitest.TaskAttemptIn(t, final, k).Delivered || apitest.TaskSlotIn(t, final, "k").Attempt != k ||
		!slices.Equal(final.Defects, after.Defects) {
		t.Fatalf("F's merge changed K's kept delivery or its defect: K %+v, defects %+v, want %+v",
			apitest.TaskAttemptIn(t, final, k), final.Defects, after.Defects)
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{{Attempt: k, Receipt: receipt.ID}: {"`k`", kMerge}})
}

func publishTaskWork(t *testing.T, f testserver.TaskSettlementFixture, worker testserver.TourCaller, task string, pull int, head string) report.Receipt {
	t.Helper()
	f.ServeTaskPullIdentity(apitest.SettlementRepo, pull)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, pull, head, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull)
	apitest.SeedExec(t, f.Database, "the pull's complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, pull)
	attempt := f.Take(t, task, f.Team)
	return f.ReportFor(t, attempt, confirmTaskAt(t, f, attempt, worker, pull, head), worker, report.Facts{
		Summary: "Work published", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull},
	})
}

func confirmTaskAt(t *testing.T, f testserver.TaskSettlementFixture, attempt string, worker testserver.TourCaller, pull int, head string) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm at the pull request", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
		"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": apitest.SettlementRepo, "pull_request": pull, "revision": head, "readiness_revision": f.LaunchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

func mergeTaskPull(t *testing.T, f testserver.TaskSettlementFixture, pull int, head, merge string) {
	t.Helper()
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: pull, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
		BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "merged", MergeCommitSHA: merge, MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: apitest.SettlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull)
}

func registerTaskArchitect(t *testing.T, f testserver.TaskSettlementFixture) testserver.TourCaller {
	t.Helper()
	architect := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	return architect
}

func requireArchitectDefectNotices(t *testing.T, f testserver.TaskSettlementFixture, architect testserver.TourCaller, want map[report.TaskDefect][]string) {
	t.Helper()
	var told []taskNoticeDelivery
	for _, notice := range taskNoticeDeliveries(t, f) {
		if notice.Target == "session:"+architect.Token && slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(defect report.TaskDefect) bool {
			return strings.Contains(notice.Body, defect.Receipt)
		}) {
			told = append(told, notice)
		}
	}
	if len(told) != len(want) {
		t.Fatalf("the architect holds defect messages %+v, want one for each of %v", told, want)
	}
	for defect, parts := range want {
		matched := slices.IndexFunc(told, func(n taskNoticeDelivery) bool {
			return !slices.ContainsFunc(append([]string{defect.Attempt, defect.Receipt}, parts...), func(part string) bool {
				return !strings.Contains(n.Body, part)
			})
		})
		if matched < 0 {
			t.Fatalf("no architect message names defect %+v with %v: %+v", defect, parts, told)
		}
		told = slices.Delete(told, matched, matched+1)
	}
}

func taskTesterHead(head string, pull int, states ...apidelivery.CheckStateAtForTest) apidelivery.HeadStatesForTest {
	set := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: head, PullRequests: []int{pull}, States: states})
	for _, state := range states {
		(*apidelivery.HeadStatesChecksForTest(&set)) = append((*apidelivery.HeadStatesChecksForTest(&set)), (*apidelivery.CheckStateAtCheckForTest(&state)))
	}
	return set
}

func publishTesterHeads(t *testing.T, f testserver.TaskSettlementFixture, heads ...apidelivery.HeadStatesForTest) {
	t.Helper()
	if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
		*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{Artifact: &f.Issue.Document, PullScopeOwed: f.ScopeMarks(t), Heads: heads})); err != nil {
		t.Fatal(err)
	}
}
