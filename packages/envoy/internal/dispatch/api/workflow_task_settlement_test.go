package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const settlementRepo = "acme/widgets"
const settlementPull = 70

type taskSettlementFixture struct {
	taskWorkflowRig
	settler *checkStatesSettler
	team    string
}

// newTaskSettlementFixture holds settlementRepo for the rig's issue (holdSettlementRepository)
// before it selects tasks and stores the pull's open head.
func newTaskSettlementFixture(t *testing.T, tasks ...map[string]any) taskSettlementFixture {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	rig.holdSettlementRepository(t)
	if len(tasks) != 0 {
		rig.setPlan(t, tasks...)
	}
	writeHead(t, rig.database, settlementRepo, settlementPull, taskWorkflowHead, "open", rig.issue.Key)
	return taskSettlementFixture{rig, newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{}), uuid.NewString()}
}

// holdSettlementRepository serves GitHub's reads of settlementRepo and of its pull settlementPull
// with the fixtures' ids (serveTaskPullIdentity) and then writes settlementRepo as the issue's
// project's default repository, so the project records GitHub's id of the repository the issue
// resolves to, as production does at project setup (recordProjectRepository): only then is a pull
// of it credited to the issue (attributionHeld) and a report naming it read with its ids.
func (rig taskWorkflowRig) holdSettlementRepository(t *testing.T) {
	t.Helper()
	rig.serveTaskPullIdentity(settlementRepo, settlementPull)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), settlementRepo)
}

func (f taskSettlementFixture) recordCurrentPullProof(t *testing.T, revision string) {
	t.Helper()
	seedExec(t, f.database, "record the pull's verified repository at its exact head", `
		update pull_request_heads set attribution_complete = true,
			verified_head_repository = repo, verified_repository_head_sha = head_sha,
			verified_repository_event_at = event_at
		where repo = $1 and number = $2 and issue_key = $3 and head_sha = $4`,
		settlementRepo, settlementPull, f.issue.Key, revision)
	head, err := workflowstore.ReadTaskPullHead(t.Context(), f.database.Pool, settlementRepo, settlementPull)
	if err != nil || head.Head != revision || head.InRepository == nil || !*head.InRepository ||
		!head.AttributionComplete || !head.Identified() {
		t.Fatalf("the fixture did not record the identified same-repository pull at %s: %+v (%v)", revision, head, err)
	}
}

func (f taskSettlementFixture) confirmAt(t *testing.T, attempt string, worker tourCaller, head string) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm the task's exact pull request and revision", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": settlementRepo, "pull_request": settlementPull, "revision": head, "readiness_revision": f.launchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

func (f taskSettlementFixture) publishAt(t *testing.T, head string, basis *string, states ...checkStateAt) []model.Event {
	t.Helper()
	set := headStates{repo: settlementRepo, head: head, pullRequests: []int{settlementPull}, states: states}
	for _, state := range states {
		set.checks = append(set.checks, state.check)
	}
	ctx := t.Context()
	var before int
	if err := f.database.Pool.QueryRow(ctx, `select last_seq from issues where key = $1`, f.issue.Key).Scan(&before); err != nil {
		t.Fatal(err)
	}
	settled, err := f.settler.publish(ctx, f.issue.Key, nil, 0, checkStatesComputed{
		artifact: &f.issue.Document, basisOwed: basis, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set},
	})
	if err != nil {
		t.Fatal(err)
	}
	if settled.parts != 1 {
		t.Fatalf("task settlement committed %d parts, want one transaction", settled.parts)
	}
	rows, err := f.database.Pool.Query(ctx, `
		select id, issue_key, type from events
		where issue_key = $1 and seq > $2 and actor->>'kind' = 'system'
			and (actor->>'id' = $3 or (actor->>'id' = 'dispatch-task-workflow' and type = 'message.created'))
		order by seq`, f.issue.Key, before, model.CheckStatesActor.ID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var event model.Event
		err := row.Scan(&event.ID, &event.IssueKey, &event.Type)
		return event, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != settled.events {
		t.Fatalf("task settlement published %d events but stored %d after sequence %d: %+v", settled.events, len(events), before, events)
	}
	return events
}

func (f taskSettlementFixture) scopeMarks(t *testing.T) []string {
	t.Helper()
	var marks []string
	if err := f.database.Pool.QueryRow(t.Context(), `select array(
		select generation::text from check_state_pull_scope_owed where issue_key = $1)`, f.issue.Key).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return marks
}

func (f taskSettlementFixture) workflow(t *testing.T) workflowstore.TaskWorkflow {
	t.Helper()
	return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the task workflow after settlement", f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
}

func (f taskSettlementFixture) workflowWithPlan(t *testing.T) (workflowstore.TaskWorkflow, string) {
	t.Helper()
	response := wantStatus(t, "read the selected plan and task workflow", f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)
	wire := decodeBody[report.IssueWorkflowSnapshot](t, response)
	if wire.Plan == nil || wire.Plan.ID == "" {
		t.Fatalf("the workflow response names no selected plan: %s", response.Body)
	}
	return decodeBody[workflowstore.TaskWorkflow](t, response), wire.Plan.ID
}

func (f taskSettlementFixture) reportFor(t *testing.T, attempt, binding string, worker tourCaller, facts report.Facts) report.Receipt {
	t.Helper()
	result := decodeBody[report.Receipt](t, wantStatus(t, "record the bound attempt's report", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if result.ID == "" || result.Run != attempt || result.Status != report.Accepted {
		t.Fatalf("report receipt %+v, want an accepted receipt for %s", result, attempt)
	}
	return result
}

func (f taskSettlementFixture) requireStoredDecision(t *testing.T, receipt, want string) {
	t.Helper()
	var decision string
	var serial int64
	if err := f.database.Pool.QueryRow(t.Context(), `select task_decision, check_serial from workflow_run_reports where issue_key = $1 and id = $2`,
		f.issue.Key, receipt).Scan(&decision, &serial); err != nil || decision != want || serial <= 0 {
		t.Fatalf("receipt %s has stored decision %q at cursor %d, want %q at a positive cursor: %v", receipt, decision, serial, want, err)
	}
}

func TestGeneratedMergerWaitsForItsOwnChecksNotAnotherPulls(t *testing.T) {
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	const other = settlementPull + 1
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	writeHead(t, f.database, settlementRepo, other, taskWorkflowHead, "open", f.issue.Key)
	seedExec(t, f.database, "record each pull's branch and attribution", `
		update pull_request_heads set attribution_complete = true, head_ref = case when number = $3 then 'plain' else 'checked' end
		where repo = $1 and issue_key = $2`, settlementRepo, f.issue.Key, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, other)
	document := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
		checkStatesBlock("build", ciCheckOrdinary+` ci_check="build" branches="checked"`, "Build the protected change.")+"\n"+
			checkStatesBlock("proof", ciCheckOrdinary+` branches="checked"`, "Exercise the protected change."))

	implementer := f.worker(t, "session-scoped-implementer")
	work := f.take(t, "work", f.team)
	f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the intended change", Commit: taskWorkflowHead, Body: "{}"})
	tester := f.worker(t, "session-scoped-tester")
	test := f.take(t, "test", f.team)
	binding := f.confirmAt(t, test, tester, taskWorkflowHead)
	requireMerger := func(label string, ready bool) {
		t.Helper()
		view := f.workflow(t)
		merge := false
		for _, slot := range view.Tasks {
			merge = merge || slot.Role == "merger" && slot.Ready
		}
		if merge != ready {
			t.Fatalf("%s: merger ready = %t, want %t: %+v", label, merge, ready, view.Tasks)
		}
	}
	publish := func(checked int, state, reason, ci string, manualFailure ...bool) {
		t.Helper()
		proof := checkStateAt{check: "proof", version: 1, state: "yes"}
		if len(manualFailure) != 0 && manualFailure[0] {
			proof.state, proof.reason = "no", "fail"
		}
		set := headStates{repo: settlementRepo, head: taskWorkflowHead, verificationVersion: 1,
			pullRequests: []int{settlementPull, other}, checks: []string{"build", "proof"},
			states: []checkStateAt{{check: "build", version: 1, state: state, reason: reason, ciCase: ci}, proof}}
		for _, number := range set.pullRequests {
			scope := workflowstore.PullCheckScope{Repository: settlementRepo, Number: number, Branch: "plain", Checks: []string{}}
			if number == checked {
				scope.Branch, scope.Checks = "checked", []string{"build", "proof"}
			}
			set.pullChecks = append(set.pullChecks, scope)
		}
		if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
			checkStatesComputed{artifact: &document.ID, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set}}); err != nil {
			t.Fatal(err)
		}
	}
	publish(other, "no", "no_result", "not_completed")
	pass := f.reportFor(t, test, binding, tester, report.Facts{
		Summary: "The tested behavior works", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}",
	})
	requireMerger("a different pull owes the check", true)
	publish(other, "no", "fail", "failure")
	unrelated := f.workflow(t)
	if len(unrelated.CIFailures) != 0 || taskSlotIn(t, unrelated, "work").Attempt != work {
		t.Fatalf("a failed check on pull %d started repair of pull %d: %+v", other, settlementPull, unrelated.CIFailures)
	}
	requireMerger("a failed check belongs to a different pull", true)
	publish(other, "no", "fail", "failure", true)
	view := f.workflow(t)
	if got := taskAttemptIn(t, view, test); !got.PassStands || got.Report == nil || got.Report.ID != pass.ID ||
		len(view.FailureRounds) != 0 {
		t.Fatalf("a manual failure on pull %d replaced the passing tester report for pull %d: %+v", other, settlementPull, view)
	}
	requireMerger("the manual failure belongs to a different pull", true)
	seedExec(t, f.database, "switch the pull branches without changing their head", `
		update pull_request_heads set head_ref = case when number = $3 then 'checked' else 'plain' end
		where repo = $1 and issue_key = $2`, settlementRepo, f.issue.Key, settlementPull)
	requireMerger("the same head now has a different applicability branch", false)
	publish(settlementPull, "no", "no_result", "not_completed")
	requireMerger("the required check is pending on this pull", false)
	if got := taskAttemptIn(t, f.workflow(t), test); !got.PassStands || got.Report == nil || got.Report.ID != pass.ID {
		t.Fatalf("the pending job changed the tester's authored pass: %+v", got)
	}
	publish(settlementPull, "no", "fail", "failure")
	requireMerger("the required check failed on this pull", false)
	architect := f.registerCIRetryArchitect(t)
	failed := f.workflow(t)
	if len(failed.CIFailures) != 0 || len(failed.CIObservations) != 1 || failed.CIObservations[0].Attempt != work ||
		failed.CIObservations[0].Failure.Number != settlementPull || taskSlotIn(t, failed, "work").Attempt != work {
		t.Fatalf("the failure must observe the exact subject without granting a repair: %+v", failed)
	}
	fix := f.takeObservedCIFix(t, failed, "work", work, taskWorkflowHead, architect).Fix
	f.reportFor(t, fix, f.confirmAt(t, fix, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Requested a rerun without changing the revision", Commit: taskWorkflowHead, Body: "{}"})
	requireMerger("finishing the fix does not pass the failed check", false)
	publish(settlementPull, "yes", "", "success")
	requireMerger("the current exact check passed", true)
}

func TestTaskTesterKeepsOnlyThePassOfItsProtectedDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"exact delivery", "changed head", "changed branch", "different input", "replaced checks", "revoked tester", "unrelated merge", "unprotected merge",
		"after prune/changed head", "after prune/different input", "after prune/replaced checks", "after prune/revoked tester", "after prune/replaced launch",
		"after prune/attestation becomes a need", "after prune/a recorded defect loses its attestation"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			buildTask := map[string]any{"id": "build", "role": "implementer", "merges": true}
			testerTask := map[string]any{"id": "test", "role": "tester", "attests": []string{"build"}}
			var f taskSettlementFixture
			var amendPlan func()
			defectCase := tc == "after prune/a recorded defect loses its attestation"
			if tc == "after prune/attestation becomes a need" || defectCase {
				f = newTaskSettlementFixture(t)
				amendPlan = f.selectSettlementAttestationPlan(t, buildTask, testerTask)
			} else {
				f = newTaskSettlementFixture(t, buildTask, testerTask,
					map[string]any{"id": "other", "role": "implementer", "merges": false})
			}
			ctx := t.Context()
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
			seedExec(t, f.database, "record the protected branch for both merge controls", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40))
			seedExec(t, f.database, "attribute the tested pull to this issue", `
				update pull_request_heads set attribution_complete = true, head_ref = 'legion/' || issue_key
				where repo = $1 and number = $2 and issue_key = $3`,
				settlementRepo, settlementPull, f.issue.Key)
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
			take := func(task string) string {
				t.Helper()
				if amendPlan == nil {
					return f.take(t, task, f.team)
				}
				slot := taskSlotIn(t, f.workflow(t), task)
				grant := decodeBody[taskTakeResult](t, wantStatus(t, "take "+task+" by its selected block key",
					takeTaskApprovalFixture(t, f.taskWorkflowRig, task, slot.Key, f.team), http.StatusOK))
				if grant.Attempt == "" || grant.TeamRun != f.team {
					t.Fatalf("take %s did not grant the fixture team an attempt: %+v", task, grant)
				}
				return grant.Attempt
			}
			source := take("build")
			author := f.worker(t, "session-tested-work")
			f.reportFor(t, source, f.confirmAt(t, source, author, taskWorkflowHead), author, report.Facts{
				Summary: "The build is ready", Commit: taskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
			})
			test := take("test")
			tester := f.worker(t, "session-exact-tester")
			binding := f.confirmAt(t, test, tester, taskWorkflowHead)
			branch := "legion/" + f.issue.Key
			if tc == "exact delivery" || tc == "changed branch" {
				document := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
					checkStatesBlock("proof", ciCheckOrdinary+` branches="`+branch+`"`, "Exercise the tested change."))
				set := headStates{repo: settlementRepo, head: taskWorkflowHead, verificationVersion: 1,
					pullRequests: []int{settlementPull}, checks: []string{"proof"},
					states: []checkStateAt{{check: "proof", version: 1, state: "yes"}},
					pullChecks: []workflowstore.PullCheckScope{
						{Repository: settlementRepo, Number: settlementPull, Branch: branch, Checks: []string{"proof"}},
					}}
				if _, err := f.settler.publish(ctx, f.issue.Key, nil, 0,
					checkStatesComputed{artifact: &document.ID, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set}}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.publishAt(t, taskWorkflowHead, nil)
			}
			receipt := f.reportFor(t, test, binding, tester, report.Facts{
				Summary: "I tested the original head", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}",
			})
			waiting := f.workflow(t)
			standing := taskAttemptIn(t, waiting, test)
			if !standing.PassStands || standing.Decision != "pass" || standing.CheckSerial != 1 ||
				!slices.Equal(standing.Inputs, []workflowstore.AttemptInput{{Attempt: source, Attests: true}}) ||
				len(standing.Independent) != 1 {
				t.Fatalf("before finalization the exact independent tester did not stand at check serial 1: %+v", standing)
			}
			if slot := taskSlotIn(t, waiting, "build"); slot.DeliveryReady == nil || *slot.DeliveryReady {
				t.Fatalf("the independent pass must not settle the required merge: %+v", slot)
			}

			finalize := func(number int, head, base, state string) {
				t.Helper()
				now := time.Now()
				merge := ""
				var mergedAt *time.Time
				if state == "merged" {
					merge, mergedAt = strings.Repeat("c", 40), &now
				}
				if err := delivery.UpsertPullRequestHead(ctx, f.database.Pool, f.served.deps.Events, withTestPullIDs(delivery.PullRequestHead{
					Repo: settlementRepo, Number: number, HeadSHA: head, HeadRef: branch,
					BaseRef: base, IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true,
					State: state, MergeCommitSHA: merge, MergedAt: mergedAt, EventAt: &now, CheckedAt: &now,
					VerifiedHeadRepository: settlementRepo,
				})); err != nil {
					t.Fatal(err)
				}
			}
			changeInput := func() {
				t.Helper()
				other := f.take(t, "other", f.team)
				f.reportFor(t, other, f.confirm(t, other, f.team, author), author,
					report.Facts{Summary: "Other work", Commit: taskWorkflowHead, Body: "{}"})
				seedExec(t, f.database, "replace the tester's recorded input for the fault control", `
					update workflow_task_attempt_inputs set input_attempt = $3 where issue_key = $1 and attempt = $2`,
					f.issue.Key, test, other)
			}
			replaceChecks := func() {
				t.Helper()
				f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "new-check", state: "no", reason: "no_result", version: 1})
			}
			revokeTester := func() {
				t.Helper()
				seedExec(t, f.database, "revoke the launch that reported the pass", `
					update workflow_run_launches set retired = true where issue_key = $1 and run_id = $2 and launch = 1`,
					f.issue.Key, test)
			}
			afterPrune := strings.HasPrefix(tc, "after prune/")
			head, base, state := taskWorkflowHead, "main", "merged"
			switch tc {
			case "changed head":
				head = lifecycleNextHead
			case "changed branch":
				branch = "renamed"
			case "different input":
				changeInput()
			case "replaced checks":
				replaceChecks()
			case "revoked tester":
				revokeTester()
			case "unrelated merge":
				state = "closed"
				finalize(settlementPull+1, taskWorkflowHead, "main", "merged")
			case "unprotected merge":
				base = "integration"
			}
			finalize(settlementPull, head, base, state)
			before := f.workflow(t)
			switch tc {
			case "exact delivery", "changed head", "unrelated merge", "unprotected merge":
				if !before.Open || taskSlotIn(t, before, "other").Attempt != "" {
					t.Fatalf("the unrelated task did not keep the issue open: %+v", before)
				}
				slot := taskSlotIn(t, before, "build")
				if slot.DeliveryReady == nil || *slot.DeliveryReady != (tc == "exact delivery") {
					t.Fatalf("%s: the original attempt %s has wrong delivery standing: %+v", tc, source, slot)
				}
			}
			if (tc == "exact delivery" || afterPrune) && (!taskAttemptIn(t, before, source).Delivered ||
				!taskAttemptIn(t, before, test).PassStands || len(before.Checks) != 1 || !before.Checks[0].Current) {
				t.Fatalf("before pruning, expected protected delivery and the current tested check set: %+v", before)
			}
			if tc == "changed branch" && (!taskAttemptIn(t, before, source).Delivered ||
				taskAttemptIn(t, before, test).PassStands || len(before.Checks) != 1 || !before.Checks[0].Current) {
				t.Fatalf("the protected merge changed only the applicability branch: %+v", before)
			}
			pruneMarks := f.scopeMarks(t)
			if (tc == "exact delivery" || tc == "changed branch") && len(pruneMarks) == 0 {
				t.Fatal("the finalized pull left no applicability wake to prune")
			}
			computed, err := f.settler.compute(ctx, f.issue.Key)
			if err != nil || len(computed.heads) != 0 {
				t.Fatalf("a closed pull is still a live check subject: %d heads, %v", len(computed.heads), err)
			}
			computed.pullScopeOwed = pruneMarks
			for range 2 {
				if _, err := f.settler.publish(ctx, f.issue.Key, nil, 0, computed); err != nil {
					t.Fatal(err)
				}
			}
			after := f.workflow(t)
			if len(after.Checks) != 0 {
				t.Fatalf("pruning still exposes live check sets: %+v", after.Checks)
			}
			result := taskAttemptIn(t, after, test)
			if result.Report == nil || result.Report.ID != receipt.ID || result.Report.Commit != standing.Report.Commit ||
				result.CheckSerial != standing.CheckSerial {
				t.Fatalf("the same report and check serial were not preserved: before %+v, after %+v", standing, result)
			}
			want := tc == "exact delivery" || afterPrune
			if result.PassStands != want || (result.Decision == "pass") != want {
				t.Fatalf("after the live check set was pruned, recorded tester pass stands=%t decision=%q, want standing=%t", result.PassStands, result.Decision, want)
			}
			if !afterPrune {
				return
			}
			requireNoStanding := func(stage string) {
				t.Helper()
				result := taskAttemptIn(t, f.workflow(t), test)
				if result.Report == nil || result.Report.ID != receipt.ID || result.PassStands || result.Decision != "waiting" {
					t.Fatalf("%s should invalidate the retained pass of receipt %s: %+v", stage, receipt.ID, result)
				}
			}
			switch tc {
			case "after prune/changed head":
				finalize(settlementPull, lifecycleNextHead, "main", "merged")
			case "after prune/different input":
				changeInput()
			case "after prune/replaced checks":
				replaceChecks()
				requireNoStanding("publishing a replacement check set")
				if _, err := f.settler.publish(ctx, f.issue.Key, nil, 0, computed); err != nil {
					t.Fatal(err)
				}
				if checks := f.workflow(t).Checks; len(checks) != 0 {
					t.Fatalf("the replacement set survived pruning: %+v", checks)
				}
			case "after prune/revoked tester":
				revokeTester()
			case "after prune/replaced launch":
				revokeTester()
				seedExec(t, f.database, "record a replacement launch without a tester report", `
					insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					select issue_key, run_id, 2, task, kind, place, start_no, 'session-replacement-tester', gen_random_uuid()
					from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
					f.issue.Key, test)
				result := taskAttemptIn(t, f.workflow(t), test)
				replacement := result.LatestLaunch()
				if replacement == nil || replacement.Number != 2 || replacement.Session != "session-replacement-tester" {
					t.Fatalf("replacement launch control did not become the latest launch: %+v", replacement)
				}
			case "after prune/attestation becomes a need", "after prune/a recorded defect loses its attestation":
				sourceKey := taskSlotIn(t, after, "build").Key
				if !slices.Equal(result.Independent, []string{sourceKey}) {
					t.Fatalf("protected pruning did not preserve independence for %s: %+v", sourceKey, result)
				}
				if !taskSlotIn(t, after, "consume").Ready {
					t.Fatal("the current protected tester pass did not satisfy its dependent task")
				}
				if defectCase {
					f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "replacement", state: "no", reason: "fail", version: 1})
					failed := f.workflow(t)
					if !slices.ContainsFunc(failed.Defects, func(defect workflowstore.TaskDefect) bool {
						return defect.Receipt == receipt.ID && defect.Attempt == source
					}) || !taskAttemptIn(t, failed, test).PassStands {
						t.Fatalf("failure did not record the defect against the original delivered work and receipt: %+v", failed.Defects)
					}
				}
				amendPlan()
				read := decodeBody[report.Receipt](t, wantStatus(t, "read the historical tester receipt after plan selection",
					f.call(t, http.MethodGet, "/runs/"+test+"/reports/"+receipt.ID, tester, nil), http.StatusOK))
				if read.ID != receipt.ID || read.Run != test || read.Status != report.Accepted || read.Commit != taskWorkflowHead {
					t.Fatalf("plan amendment changed the accepted tester receipt: %+v", read)
				}
				amended := f.workflow(t)
				pull := taskAttemptIn(t, amended, source)
				if !pull.Delivered || pull.TaskKey != sourceKey || taskSlotIn(t, amended, "build").Attempt != source || !defectCase && len(amended.Checks) != 0 {
					t.Fatalf("plan amendment changed the delivered result or live checks: source %+v, checks %+v", pull, amended.Checks)
				}
				assertNoStanding := func(stage string) {
					t.Helper()
					got := taskAttemptIn(t, f.workflow(t), test)
					if got.Report == nil || got.Report.ID != receipt.ID || !got.Current || got.TaskKey != result.TaskKey ||
						!slices.Equal(got.Inputs, standing.Inputs) {
						t.Fatalf("%s did not keep the exact tester attempt and its historical inputs: %+v", stage, got)
					}
					if got.PassStands || got.Decision != "waiting" || slices.Contains(got.Independent, sourceKey) {
						t.Errorf("%s kept tester standing or independence for %s: %+v", stage, sourceKey, got)
					}
					state := f.workflow(t)
					if taskSlotIn(t, state, "consume").Ready {
						t.Errorf("%s made downstream work ready using the stale tester receipt", stage)
					}
					if taskSlotIn(t, state, "test").Ready {
						t.Errorf("%s made the tester ready to take again before ending its old launch", stage)
					}
				}
				assertNoStanding("selecting the amended plan")
				if defectCase {
					if !slices.ContainsFunc(f.workflow(t).Defects, func(defect workflowstore.TaskDefect) bool {
						return defect.Receipt == receipt.ID && defect.Attempt == source
					}) {
						t.Fatal("amending the plan erased the defect on the delivered source")
					}
					return
				}
				f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "replacement", state: "yes", version: 1})
				checks := f.workflow(t).Checks
				if len(checks) != 1 || !checks[0].Current || checks[0].Head != taskWorkflowHead || checks[0].Serial <= result.CheckSerial {
					t.Fatalf("replacement did not publish a newer current check set at the tested head: %+v", checks)
				}
				assertNoStanding("publishing a newer passing check set")
				path := "/tasks/" + url.PathEscape(result.TaskKey) + "/release/"
				closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the stale tester's exact grant",
					f.call(t, http.MethodPost, path+"close", f.daemon, map[string]string{"team_run": f.team, "attempt": test}), http.StatusOK))
				wantStatus(t, "open the tester's stale grant after the original session stops",
					f.call(t, http.MethodPost, path+"open", tourPerson("alice"), map[string]any{
						"team_run": f.team, "release_id": closed.ReleaseID, "ended": closed.Launches, "verified_team_stop": true,
					}), http.StatusOK)
				reopened := f.workflow(t)
				slot := taskSlotIn(t, reopened, "test")
				if slot.Attempt != "" || slot.ClosedAt != nil || slot.Key != result.TaskKey {
					t.Fatalf("the exact tester slot did not reopen: %+v", slot)
				}
				if !slot.Ready {
					raw, err := workflowstore.ReadTaskWorkflow(taskDependencyContext(ctx, reopened.Project), f.database.Pool, f.issue.Key)
					if err != nil {
						t.Fatal(err)
					}
					_, definition := raw.MatchTask(slot.Key)
					if definition == nil {
						t.Fatalf("the reopened slot has no selected tester definition: %+v", slot)
					}
					inputs, ready := raw.CurrentInputs(*definition)
					t.Fatalf("the reopened tester cannot be taken: %+v, inputs ready=%t %+v, selected %+v, prior %+v",
						slot, ready, inputs, definition, raw.Attempt(test))
				}
				next := takeDispositionTask(t, f.taskWorkflowRig, slot, f.team)
				after := f.workflow(t)
				fresh := taskAttemptIn(t, after, next)
				old := taskAttemptIn(t, after, test)
				if next == test || fresh.Previous != test || !slices.Equal(fresh.Inputs, []workflowstore.AttemptInput{{Attempt: source}}) ||
					old.Report == nil || old.Report.ID != receipt.ID || old.PassStands || len(old.Independent) != 0 {
					t.Fatalf("retake did not preserve the historical report and take the new needs: fresh %+v, historical %+v", fresh, old)
				}
				return
			}
			requireNoStanding(tc)
		})
	}
}

func (f taskSettlementFixture) selectSettlementAttestationPlan(t *testing.T, build, tester map[string]any) func() {
	t.Helper()
	const initial = ":::plan_task{#build}\nBuild the change.\n:::\n\n" +
		":::plan_task{#test}\nTest the change.\n:::\n\n" +
		":::plan_task{#consume}\nUse the verified test outcome.\n:::\n"
	consumer := map[string]any{"id": "consume", "role": "implementer", "merges": false, "needs": []string{"test"}}
	plan := createIssueDocument(t, f.handler, f.issue.Key, "plan.md", initial)
	planID := uuid.NewString()
	selectPlan := func(version int, testingTask map[string]any) model.PlanRecord {
		t.Helper()
		awaitSettled(t, f.database, plan.ID)
		selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the exact task plan version",
			f.call(t, http.MethodPut, "/plans/"+planID, f.daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": version,
				"tasks": []map[string]any{build, testingTask, consumer},
			}), http.StatusOK))
		if selected.ID != planID || selected.ArtifactID == nil || *selected.ArtifactID != plan.ID ||
			selected.Version == nil || *selected.Version != version || len(selected.Tasks) != 3 ||
			selected.Tasks[0].ID != "build" || selected.Tasks[1].ID != "test" ||
			selected.Tasks[0].BlockID == "" || selected.Tasks[1].BlockID == "" {
			t.Fatalf("plan version %d was not selected with the exact task identities: %+v", version, selected)
		}
		return selected
	}
	first := selectPlan(1, tester)
	if !slices.Equal(first.Tasks[1].Attests, []string{"build"}) {
		t.Fatalf("initial plan did not select the attestation edge: %+v", first.Tasks[1])
	}
	return func() {
		t.Helper()
		changed := strings.Replace(initial, "Test the change.", "Test the revised instructions.", 1)
		draft := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue.Key, "plan.md", changed)
		if draft.Artifact.ID != plan.ID || draft.Version.Number != 2 {
			t.Fatalf("edited document did not become version 2 of the selected plan: %+v", draft)
		}
		second := selectPlan(2, map[string]any{"id": "test", "role": "tester", "needs": []string{"build"}})
		testingTask := second.Tasks[1]
		if second.Tasks[0].BlockID != first.Tasks[0].BlockID || testingTask.BlockID != first.Tasks[1].BlockID ||
			len(testingTask.Attests) != 0 || testingTask.Needs == nil || !slices.Equal(*testingTask.Needs, []string{"build"}) {
			t.Fatalf("amendment did not change the edge of the same task blocks: first %+v, second %+v", first.Tasks, second.Tasks)
		}
	}
}

func TestTaskTesterFailureAfterReportOpensOneFailureRound(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	architect := f.registerCIRetryArchitect(t)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	producer := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-joiner")
	f.reportFor(t, producer, f.confirmAt(t, producer, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead,
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull}})
	test := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	testBinding := f.confirmAt(t, test, tester, taskWorkflowHead)
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)

	ciPending := checkStateAt{check: "build", state: "no", reason: "no_result", ciCase: "not_completed", version: 1}
	proof := checkStateAt{check: "functional-proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	receipt := f.reportFor(t, test, testBinding, tester, report.Facts{Summary: "Test recorded", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if before := f.workflow(t); len(before.FailureRounds) != 0 {
		t.Fatalf("a pending test opened failure rounds: %+v", before.FailureRounds)
	}

	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	f.requireStoredDecision(t, receipt.ID, "fail")
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	opened := f.workflow(t).FailureRounds
	if len(opened) != 1 || len(opened[0].Members) != 2 || !slices.Contains(opened[0].Members, test) ||
		!slices.Contains(opened[0].Members, review) || !slices.Equal(opened[0].Failed, []string{producer}) {
		t.Fatalf("publishing and replaying the failure opened %+v, want one round holding the tester and reviewer", opened)
	}
	owed := f.reportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "Review complete", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"})
	settled := f.workflow(t)
	findings := []string{receipt.ID, owed.ID}
	slices.Sort(findings)
	if len(settled.FailureRounds) != 1 || len(settled.Attempts) != 3 ||
		taskSlotIn(t, settled, "join").Attempt != producer ||
		!slices.Equal(settled.FailureRounds[0].Reports, findings) {
		t.Fatalf("the owed review must retain one ready failure round and the original producer: rounds %+v, attempts %d",
			settled.FailureRounds, len(settled.Attempts))
	}
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "the daemon's authenticated retry reopens the producer",
		f.retryAt(t, "join", architect, settled, report.TaskRetry{
			Attempt: producer, Round: settled.FailureRounds[0].ID, Reports: findings,
		}), http.StatusOK))
	reopened := f.workflow(t)
	if len(reopened.Attempts) != 4 || taskSlotIn(t, reopened, "join").Attempt != grant.Attempt ||
		taskAttemptIn(t, reopened, grant.Attempt).Previous != producer {
		t.Fatalf("the retry did not reopen the exact producer once: grant %+v, attempts %+v", grant, reopened.Attempts)
	}
}

func TestTaskTesterSettlesWhenOnlyVerificationBasisClears(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	pass := checkStateAt{check: "functional-proof", state: "yes", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, pass)
	var basis string
	if err := f.database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.issue.Key).Scan(&basis); err != nil || basis == "" {
		t.Fatalf("mark the existing verification basis owed: %q %v", basis, err)
	}
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Test recorded", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	events := f.publishAt(t, taskWorkflowHead, &basis, pass)
	if slices.ContainsFunc(events, func(e model.Event) bool { return e.Type == model.CheckStateChangedEventType }) {
		t.Fatalf("the fixture changed a check state instead of clearing only the basis: %+v", events)
	}
	var owed bool
	if err := f.database.Pool.QueryRow(t.Context(), `select basis_owed is not null from check_state_serials where issue_key = $1`, f.issue.Key).
		Scan(&owed); err != nil || owed {
		t.Fatalf("the verification basis was not cleared: owed=%t err=%v", owed, err)
	}
	f.requireStoredDecision(t, receipt.ID, "pass")
	if len(events) != 1 || events[0].Type != report.TaskChangedEvent || events[0].IssueKey == nil || *events[0].IssueKey != f.issue.Key {
		t.Fatalf("settling the stored decision emitted %+v, want one task wake for %s", events, f.issue.Key)
	}
	workflow := f.workflow(t)
	if len(workflow.Attempts) != 1 || !workflow.Attempts[0].PassStands || len(workflow.FailureRounds) != 0 {
		t.Fatalf("the current test did not settle after a basis-only publication: %+v", workflow)
	}
}

// TestTaskTesterSettlesAsStaleAfterReleaseOfItsExactInput releases the exact input of a waiting
// tester. A release ends the stopped launch but keeps the input's accepted pass standing (spec.md:213:
// a release waives no evidence; TestTaskStopKeepsItsSelectedPassButRefusesItsLaunchUntilRelease), so
// the tester's inputs stay current and its waiting report settles as pass once its check passes.
func TestTaskTesterSettlesAsStaleAfterReleaseOfItsExactInput(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	joined := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-joiner")
	joinBinding := f.confirmAt(t, joined, joiner, taskWorkflowHead)
	f.reportFor(t, joined, joinBinding, joiner, report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "functional-proof", state: "no", reason: "no_result", version: 1})
	receipt := f.reportFor(t, attempt, binding, tester, report.Facts{Summary: "Tested the original input", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	release := closeReportedTask(t, f, "join", joined)
	ended := slices.Clone(release.Launches)
	ended[0].BindingID = joinBinding
	wantStatus(t, "release the exact input before the test checks settle", f.call(t, http.MethodPost, "/tasks/join/release/open", f.daemon,
		report.TaskOpenInput{TeamRun: f.team, ReleaseID: release.ReleaseID, Ended: ended}), http.StatusOK)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "functional-proof", state: "yes", version: 1})
	f.requireStoredDecision(t, receipt.ID, "pass")
	workflow := f.workflow(t)
	if input := taskAttemptIn(t, workflow, joined); !input.PassStands {
		t.Fatalf("the release dropped the exact input's accepted pass: %+v", input)
	}
	got := taskAttemptIn(t, workflow, attempt)
	if !got.PassStands || got.Report == nil || got.Report.ID != receipt.ID {
		t.Fatalf("the tester's report on its released but standing input did not settle as its pass: %+v", got)
	}
}

func TestTaskCIFailureOnFixHeadOpensNewRoundAfterPriorRoundCloses(t *testing.T) {
	const fixedHead = "abcdef0123456789abcdef0123456789abcdef01"
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	architect := f.registerCIRetryArchitect(t)
	producer := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	f.reportFor(t, producer, f.confirmAt(t, producer, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	failedCI := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, failedCI)
	first := f.workflow(t)
	if len(first.Attempts) != 1 || len(first.CIFailures) != 0 || len(first.FailureRounds) != 1 ||
		taskSlotIn(t, first, "join").Attempt != producer {
		t.Fatalf("the first CI failure must freeze the original join without granting a fix: %+v", first)
	}
	prior := f.takeObservedCIFix(t, first, "join", producer, taskWorkflowHead, architect)
	f.reportFor(t, prior.Fix, f.confirmAt(t, prior.Fix, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Applied the first CI fix", Verdict: "pass", Commit: fixedHead})
	if closed := f.workflow(t); len(closed.FailureRounds) != 0 {
		t.Fatalf("the first fix left a round open: %+v", closed.FailureRounds)
	}
	writeHead(t, f.database, settlementRepo, settlementPull, fixedHead, "open", f.issue.Key)
	f.publishAt(t, fixedHead, nil, failedCI)
	f.publishAt(t, fixedHead, nil, failedCI)
	after := f.workflow(t)
	if len(after.CIFailures) != 1 || len(after.FailureRounds) != 1 || len(after.Attempts) != 2 {
		t.Fatalf("the new failure and re-publication must open a round without granting a fix: %+v", after)
	}
	next := f.takeObservedCIFix(t, after, "join", prior.Fix, fixedHead, architect)
	if next.Source != prior.Fix || next.Fix == prior.Fix || next.Head != fixedHead || next.Round == prior.Round {
		t.Fatalf("new failure %+v did not start a different round and fix on %s after %+v", next, fixedHead, prior)
	}
}

func TestTaskProducerConsumesCIRecordedBeforeItsReport(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	architect := f.registerCIRetryArchitect(t)
	producer := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	binding := f.confirmAt(t, producer, worker, taskWorkflowHead)
	failedCI := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	events := f.publishAt(t, taskWorkflowHead, nil, failedCI)
	if len(events) == 0 {
		t.Fatal("the fixture did not publish the CI failure")
	}
	if pending := f.workflow(t); len(pending.Attempts) != 1 || len(pending.CIFailures) != 0 ||
		taskSlotIn(t, pending, "join").Attempt != producer {
		t.Fatalf("CI publication changed the selected producer before its report: %+v", pending)
	}
	facts := report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead}
	first := f.reportFor(t, producer, binding, worker, facts)
	wantRepositoryID, wantPullID := testPullIDs(settlementRepo, settlementPull)
	var repositoryID, pullID int64
	if err := f.database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id from workflow_run_reports where id = $1`,
		first.ID).Scan(&repositoryID, &pullID); err != nil || repositoryID != wantRepositoryID || pullID != wantPullID {
		t.Fatalf("report placement identity = (%d, %d), want (%d, %d): %v", repositoryID, pullID, wantRepositoryID, wantPullID, err)
	}
	if replay := f.reportFor(t, producer, binding, worker, facts); replay.ID != first.ID {
		t.Fatalf("report replay returned %s, want %s", replay.ID, first.ID)
	}
	after := f.workflow(t)
	if len(after.CIFailures) != 0 || len(after.FailureRounds) != 1 || len(after.Attempts) != 1 ||
		len(after.CIObservations) != 1 || after.CIObservations[0].Attempt != producer ||
		after.CIObservations[0].Failure.Head != taskWorkflowHead {
		t.Fatalf("the producer's report did not freeze the exact observed failure without granting a fix: %+v", after)
	}
	var published int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`,
		f.issue.Key, model.CheckStateChangedEventType).Scan(&published); err != nil || published != len(events) {
		t.Fatalf("reporting published %d check events, want the same %d events from the earlier publication: %v", published, len(events), err)
	}

	fix := f.takeObservedCIFix(t, after, "join", producer, taskWorkflowHead, architect).Fix
	f.reportFor(t, fix, f.confirmAt(t, fix, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Fix kept the same revision", Verdict: "pass", Commit: taskWorkflowHead})
	f.publishAt(t, taskWorkflowHead, nil, failedCI)
	unchanged := f.workflow(t)
	if len(unchanged.CIFailures) != 1 || len(unchanged.FailureRounds) != 0 || len(unchanged.Attempts) != 2 {
		t.Fatalf("the same reported revision and check started a second fix: %+v", unchanged)
	}
}

func TestAnUnchangedCIFixKeepsTheAuthoredTestPass(t *testing.T) {
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	architect := f.registerCIRetryArchitect(t)
	work := f.take(t, "work", f.team)
	implementer := f.worker(t, "session-unchanged-implementer")
	f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the change", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"})
	test := f.take(t, "test", f.team)
	tester := f.worker(t, "session-unchanged-tester")
	binding := f.confirmAt(t, test, tester, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{
		check: "build", state: "no", reason: "no_result", ciCase: "not_completed", version: 1,
	})
	pass := f.reportFor(t, test, binding, tester, report.Facts{
		Summary: "Observed the expected behavior", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}",
	})
	failed := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, failed)
	view := f.workflow(t)
	if len(view.CIFailures) != 0 || len(view.FailureRounds) != 1 || len(view.Attempts) != 2 ||
		taskSlotIn(t, view, "work").Attempt != work {
		t.Fatalf("the job must retain its failure on the same producer before a retry: %+v", view)
	}
	if got := taskAttemptIn(t, view, test); got.Report == nil || got.Report.ID != pass.ID || got.Decision == "fail" {
		t.Fatalf("the failed CI job supplanted the tester's authored pass: %+v", got)
	}
	fix := f.takeObservedCIFix(t, view, "work", work, taskWorkflowHead, architect).Fix
	f.reportFor(t, fix, f.confirmAt(t, fix, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Inspected the failure without changing the work", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"})
	f.publishAt(t, taskWorkflowHead, nil, failed)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "build", state: "yes", ciCase: "success", version: 1})
	final := f.workflow(t)
	if got := taskAttemptIn(t, final, test); !got.Current || !got.PassStands || got.Report == nil || got.Report.ID != pass.ID {
		t.Fatalf("the passing rerun did not preserve the original test report: %+v", got)
	}
	if len(final.CIFailures) != 1 || len(final.FailureRounds) != 0 || len(final.Attempts) != 3 {
		t.Fatalf("the unchanged fix or its replay started other work: %d fixes, %d rounds, %d attempts",
			len(final.CIFailures), len(final.FailureRounds), len(final.Attempts))
	}
}

func TestUnchangedCIFixNotifiesOnlyItsArchitectWhileTheFailureStands(t *testing.T) {
	for _, example := range []struct {
		name                      string
		passes, fork, leavesScope bool
	}{
		{name: "still failing"},
		{name: "passed before the fix reported", passes: true},
		{name: "still failing through a fork", fork: true},
		{name: "only the sibling still owes the failure", fork: true, leavesScope: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
			const forkRepo = "acme-fork/widgets"
			const sibling = settlementPull + 1
			var document string
			if example.fork {
				writeHead(t, f.database, forkRepo, sibling, taskWorkflowHead, "open", f.issue.Key)
				seedExec(t, f.database, "record the original pull as read through the fork", `
					update pull_request_heads set read_via = $3, head_ref = 'checked'
					where repo = $1 and number = $2`, settlementRepo, settlementPull, forkRepo)
				seedExec(t, f.database, "give the fork sibling the same required check", `
					update pull_request_heads set head_ref = 'checked'
					where repo = $1 and number = $2`, forkRepo, sibling)
				verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
				verifyFixturePullRepository(t, f.database, forkRepo, sibling)
				document = createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
					checkStatesBlock("build", ciCheckOrdinary+` ci_check="unit" branches="checked"`, "Run the unit tests.")).ID
			}
			const architect = "session-unresolved-job-architect"
			wantStatus(t, "record the issue's assigned architect", f.call(t, http.MethodPut,
				"/role-holder-session-set", f.daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": architect}}}), http.StatusOK)
			confirmed, err := currentTaskArchitect(t.Context(), f.database.Pool, f.issue.Key)
			if err != nil || confirmed != architect {
				t.Fatalf("fixture did not prove the assigned architect: %q (%v)", confirmed, err)
			}
			worker := f.worker(t, "session-unresolved-job-implementer")
			work := f.take(t, "work", f.team)
			f.reportFor(t, work, f.confirmAt(t, work, worker, taskWorkflowHead), worker,
				report.Facts{Summary: "Implemented the work", Commit: taskWorkflowHead, Body: "{}"})
			const logURL = "https://github.com/example-org/source/actions/runs/21/job/34"
			failed := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure",
				version: 1, ciJobName: "unit", ciLogURL: logURL}
			publish := func(state checkStateAt, originalApplies bool) {
				t.Helper()
				if !example.fork {
					f.publishAt(t, taskWorkflowHead, nil, state)
					return
				}
				original := workflowstore.PullCheckScope{Repository: settlementRepo, Number: settlementPull, Branch: "checked", Checks: []string{"build"}}
				if !originalApplies {
					original.Branch, original.Checks = "plain", []string{}
				}
				set := headStates{repo: forkRepo, head: taskWorkflowHead, verificationVersion: 1,
					pullRequests: []int{settlementPull, sibling}, checks: []string{"build"}, states: []checkStateAt{state},
					pullChecks: []workflowstore.PullCheckScope{
						original,
						{Repository: forkRepo, Number: sibling, Branch: "checked", Checks: []string{"build"}},
					}}
				if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
					checkStatesComputed{artifact: &document, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set}}); err != nil {
					t.Fatal(err)
				}
			}
			publish(failed, true)
			view := f.workflow(t)
			if len(view.Attempts) != 1 || len(view.CIFailures) != 0 || len(view.FailureRounds) != 1 ||
				len(view.CIObservations) != 1 || view.CIObservations[0].Round != view.FailureRounds[0].ID {
				t.Fatalf("the publication did not freeze one exact CI subject before taking the repair: %+v", view)
			}
			jobNotices := func() []taskCIDelivery {
				var selected []taskCIDelivery
				for _, notice := range taskCIFailureDeliveries(t, f) {
					if strings.Contains(notice.Body, logURL) {
						selected = append(selected, notice)
					}
				}
				return selected
			}
			fix := f.takeObservedCIFix(t, view, "work", work, taskWorkflowHead, architect).Fix
			binding := f.confirmAt(t, fix, worker, taskWorkflowHead)
			if notices := jobNotices(); len(notices) != 0 {
				t.Fatalf("the repair had not reported but the job already had a notice: %+v", notices)
			}
			if example.passes {
				publish(checkStateAt{check: "build", state: "yes", ciCase: "success", version: 1}, true)
			}
			if example.leavesScope {
				seedExec(t, f.database, "remove the check from the original pull without changing the head", `
					update pull_request_heads set head_ref = 'plain'
					where repo = $1 and number = $2`, settlementRepo, settlementPull)
				publish(failed, false)
			}
			facts := report.Facts{Summary: "Inspected the job without changing the work", Commit: taskWorkflowHead, Body: "{}"}
			receipt := f.reportFor(t, fix, binding, worker, facts)
			if replay := f.reportFor(t, fix, binding, worker, facts); replay.ID != receipt.ID {
				t.Fatalf("same report replayed with a different receipt: %+v", replay)
			}
			notices := jobNotices()
			if example.passes || example.leavesScope {
				if len(notices) != 0 {
					t.Fatalf("a job no longer failing on the original pull sent an unresolved-failure notice: %+v", notices)
				}
				return
			}
			if len(notices) != 1 || notices[0].Target != "session:"+architect || notices[0].Type != report.Event ||
				!strings.Contains(notices[0].Body, receipt.ID) || !strings.Contains(notices[0].Body, taskWorkflowHead) {
				t.Fatalf("the unchanged fix and its replay must send one exact notice to %s: %+v", architect, notices)
			}
		})
	}
}

type taskCIDelivery struct {
	Target  string
	Body    string
	Session string
	Type    string
	EventID int64
}

func taskCIFailureDeliveries(t *testing.T, f taskSettlementFixture) []taskCIDelivery {
	t.Helper()
	rows, err := f.database.Pool.Query(t.Context(), `
		select m.target, m.body, d.session_id, e.type, e.id
		from messages m
		join message_deliveries d on d.message_id = m.id
		join delivery_intents i on i.post_id = m.id and i.attempt = d.attempt
		join events e on e.id = i.event_id and e.issue_key = m.issue_key
		where m.issue_key = $1
		order by e.seq, m.id
	`, f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notices []taskCIDelivery
	for rows.Next() {
		var notice taskCIDelivery
		if err := rows.Scan(&notice.Target, &notice.Body, &notice.Session, &notice.Type, &notice.EventID); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return notices
}

func TestTaskCIActiveFixReceivesEachManualFinding(t *testing.T) {
	t.Run("waiting report fails", func(t *testing.T) {
		testTaskCIActiveFixReceivesEachManualFinding(t, "no", "no_result", report.TaskWaiting, false)
	})
	t.Run("previously passing report fails", func(t *testing.T) {
		testTaskCIActiveFixReceivesEachManualFinding(t, "yes", "", report.TaskPass, false)
	})
	t.Run("repair finishes while first-try stamp waits", func(t *testing.T) {
		testTaskCIActiveFixReceivesEachManualFinding(t, "no", "no_result", report.TaskWaiting, true)
	})
}

func testTaskCIActiveFixReceivesEachManualFinding(t *testing.T, state, reason string, beforeDecision report.TaskDecision, holdFirstTry bool) {
	t.Helper()
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	architect := f.registerCIRetryArchitect(t)
	work := f.take(t, "work", f.team)
	f.reportCIProducer(t, work, "session-ci-findings-implementer")
	test, review := f.take(t, "test", f.team), f.take(t, "review", f.team)
	tester, reviewer := f.worker(t, "session-ci-findings-tester"), f.worker(t, "session-ci-findings-reviewer")
	testBinding := f.confirmAt(t, test, tester, taskWorkflowHead)
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	before := f.workflow(t)
	if len(before.CIFailures) != 0 || len(before.FailureRounds) != 1 || len(before.Attempts) != 3 ||
		!slices.Contains(before.FailureRounds[0].Members, test) || !slices.Contains(before.FailureRounds[0].Members, review) {
		t.Fatalf("the provider must retain both running checks without starting a fix: %+v", before)
	}
	fix := f.takeObservedCIFix(t, before, "work", work, taskWorkflowHead, architect).Fix
	view := f.workflow(t)
	initialNotices := len(taskCIFailureDeliveries(t, f))
	reviewFacts := report.Facts{Summary: "Reviewer found a missing edge case", Verdict: "fail",
		FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: `{"finding":"specific review finding"}`}
	reviewReceipt := f.reportFor(t, review, reviewBinding, reviewer, reviewFacts)
	if notices := taskCIFailureDeliveries(t, f); len(notices) != initialNotices {
		t.Fatalf("the unconfirmed fix received a notice before it had a session: %+v", notices)
	}
	fixer := f.worker(t, tourRecipient)
	fixBinding := f.confirmAt(t, fix, fixer, taskWorkflowHead)
	held := taskAttemptIn(t, f.workflow(t), fix)
	launch := held.LatestLaunch()
	if !held.Current || held.Report != nil || launch == nil || launch.Session != fixer.Token {
		t.Fatalf("UNKNOWN: the known recipient does not hold the live fix: %+v", held)
	}
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.database.Pool, f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	checker := taskAttemptIn(t, *stored, review)
	var reportEvent int64
	err = f.database.Pool.QueryRow(t.Context(), `select id from events
		where issue_key = $1 and type = $2 and payload->>'receipt' = $3`, f.issue.Key, report.Event, reviewReceipt.ID).Scan(&reportEvent)
	if err != nil || reviewReceipt.Status != report.Accepted || checker.Decision != report.TaskFail ||
		!slices.Equal(checker.FailedInputs, []string{work}) {
		t.Fatalf("UNKNOWN: review did not retain its exact failed receipt and target: receipt %+v, decision %s, targets %v, event %d, %v",
			reviewReceipt, checker.Decision, checker.FailedInputs, reportEvent, err)
	}
	targets := stored.ActiveCIFixTargets(review, reviewReceipt.ID)
	if len(targets) != 1 || targets[0].ID != fix {
		t.Fatalf("the accepted failed review did not resolve to its live repair: round %+v, CI %+v, repair %+v, event %d",
			stored.FailureRounds, stored.CIFailures, held, reportEvent)
	}
	proof := checkStateAt{check: "functional-proof", state: state, reason: reason, version: 1}
	f.publishAt(t, taskWorkflowHead, nil, failedBuild(), proof)
	testFacts := report.Facts{Summary: "Independent tester observed a failing case",
		FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: `{"finding":"specific test finding"}`}
	testReceipt := f.reportFor(t, test, testBinding, tester, testFacts)
	f.requireStoredDecision(t, testReceipt.ID, string(beforeDecision))
	if beforeDecision == report.TaskPass && taskAttemptIn(t, f.workflow(t), test).CheckSerial <= 0 {
		t.Fatal("UNKNOWN: the passing tester report has no published check serial to supersede")
	}
	if notices := taskCIFailureDeliveries(t, f); len(notices) != initialNotices+1 {
		t.Fatalf("only the failed review should reach the fix before the tester fails: %+v", notices)
	}
	proof.state, proof.reason, proof.version = "no", "fail", 2
	f.publishAt(t, taskWorkflowHead, nil, failedBuild(), proof)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild(), proof)
	f.requireStoredDecision(t, testReceipt.ID, "fail")
	var queued []model.DeliveryIntent
	for _, finding := range []struct {
		attempt, binding string
		author           tourCaller
		facts            report.Facts
		receipt          report.Receipt
	}{
		{test, testBinding, tester, testFacts, testReceipt},
		{review, reviewBinding, reviewer, reviewFacts, reviewReceipt},
	} {
		facts, receipt := finding.facts, finding.receipt
		if replay := f.reportFor(t, finding.attempt, finding.binding, finding.author, facts); replay.ID != receipt.ID {
			t.Fatalf("the same finding replaced receipt %s with %s", receipt.ID, replay.ID)
		}
		var eventID int64
		if err := f.database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3`,
			f.issue.Key, report.Event, receipt.ID).Scan(&eventID); err != nil || eventID == 0 {
			t.Fatalf("UNKNOWN: the accepted finding %s had no exact event: %d %v", receipt.ID, eventID, err)
		}
		var matching []taskCIDelivery
		for _, notice := range taskCIFailureDeliveries(t, f) {
			if notice.EventID == eventID {
				matching = append(matching, notice)
			}
		}
		if len(matching) != 1 || matching[0].Target != "session:"+fixer.Token || matching[0].Session != fixer.Token ||
			!strings.Contains(matching[0].Body, receipt.ID) || !strings.Contains(matching[0].Body, facts.Summary) ||
			!strings.Contains(matching[0].Body, facts.Body) {
			t.Errorf("manual report %s owed one direct finding to %s with its exact report evidence, got %+v",
				receipt.ID, fixer.Token, matching)
		} else {
			intents, err := readDeliveryIntents(t.Context(), f.database.Pool, `event_id = $1 and state = 'pending'`, eventID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("UNKNOWN: the finding did not remain queued for the active repair: %+v %v", intents, err)
			}
			queued = append(queued, intents[0])
		}
	}
	if after := f.workflow(t); len(after.CIFailures) != 1 || len(after.Attempts) != len(view.Attempts) ||
		len(after.FailureRounds) != 1 || taskSlotIn(t, after, "work").Attempt != fix {
		t.Errorf("manual findings changed the current fix or created another return: %+v", after.CIFailures)
	}
	if notices := taskCIFailureDeliveries(t, f); len(notices) != initialNotices+2 {
		t.Errorf("two findings and their replays changed %d initial notices to %d, want exactly two additional notices", initialNotices, len(notices))
	}
	if len(queued) != 2 {
		return
	}
	finishRepair := func() {
		f.reportFor(t, fix, fixBinding, fixer,
			report.Facts{Summary: "Finished the repairs", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}"})
		settled := f.workflow(t)
		if len(settled.FailureRounds) != 0 || taskAttemptIn(t, settled, fix).Report == nil {
			t.Fatalf("UNKNOWN: the live fix's round did not finish: %+v", settled.FailureRounds)
		}
	}
	if holdFirstTry {
		listener, sends := newBroadcastListener(t, `[{"session_id":"`+fixer.Token+`","capabilities":["btw","steer","aside"],"last_seen":1}]`)
		f.served.deps.Envoy = dispatchenvoy.New(listener.URL)
		relaySeededIntents(t, f.served, f.database, queued[1].PostID)
		if got := sends.targets(); !slices.Equal(got, []string{fixer.Token}) {
			t.Fatalf("UNKNOWN: the live repair did not accept the control delivery: %v", got)
		}
		relayTaskNoticeAtFirstTry(t, f, queued[0], finishRepair)
		if got := sends.targets(); !slices.Equal(got, []string{fixer.Token}) {
			t.Errorf("a finding was sent after the repair finished while the first-try write waited: %v", got)
		}
		queued = queued[:1]
	} else {
		relayTaskNoticeAtSendTurn(t, f, queued[0], finishRepair)
	}
	if len(queued) == 2 {
		relaySeededIntents(t, f.served, f.database, queued[1].PostID)
	}
	for _, intent := range queued {
		delivery, err := loadMessageDeliveryAttempt(t.Context(), f.database.Pool, intent.PostID, 1)
		if err != nil || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
			t.Errorf("finding %s reached a repair after the round finished: %+v %v", intent.PostID, delivery, err)
		}
		retry := dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/messages/"+intent.PostID+"/deliveries",
			map[string]any{"delivery": "aside"}, "alice")
		if retry.Code != http.StatusCreated {
			t.Fatalf("UNKNOWN: the signed operator did not reach the mounted retry route: HTTP %d %s", retry.Code, retry.Body)
		}
		retryAttempt := decodeBody[model.MessageDelivery](t, retry)
		if retryAttempt.Attempt != 2 || retryAttempt.Delivery != "aside" {
			t.Fatalf("UNKNOWN: the retry did not create the exact new-mode attempt: %+v", retryAttempt)
		}
		attempts, err := readDeliveryIntents(t.Context(), f.database.Pool,
			`post_kind = 'message' and post_id = $1 and attempt = 2`, intent.PostID)
		if err != nil || len(attempts) != 1 {
			t.Fatalf("UNKNOWN: no exact retry intent for %s: %+v (%v)", intent.PostID, attempts, err)
		}
		retried := attempts[0]
		if intent.EventID == nil || retried.EventID == nil || *retried.EventID != *intent.EventID ||
			retried.EventSeq != intent.EventSeq || retried.DedupeID != intent.DedupeID {
			t.Errorf("the mounted retry lost the automatic finding's source or identity: original %+v, retry %+v", intent, retried)
		}
		relaySeededIntents(t, f.served, f.database, intent.PostID)
		delivery, err = loadMessageDeliveryAttempt(t.Context(), f.database.Pool, intent.PostID, retryAttempt.Attempt)
		if err != nil || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
			t.Errorf("the mounted retry delivered a stale automatic finding: %+v (%v)", delivery, err)
		}
	}
}

func relayTaskNoticeAtFirstTry(t *testing.T, f taskSettlementFixture, intent model.DeliveryIntent, whileHeld func()) {
	t.Helper()
	hold := newHeldStatement(t, "update delivery_intents set first_tried_at = now()")
	config := f.database.Pool.Config()
	config.ConnConfig.Tracer = hold
	relay, _, _ := oneConnectionServerOn(t, f.served.deps, config)
	hold.armed.Store(true)
	result := make(chan error, 1)
	go func() {
		_, err := relay.background().RelayIntent(t.Context(), intent, model.NewSendTurn(nil), model.Fence{})
		result <- err
	}()
	testwait.Receive(t, "the relay's first-try write for the exact finding", hold.reached)
	whileHeld()
	hold.let()
	if err := testwait.Receive(t, "the task notice relay to finish", result); err != nil {
		t.Fatal(err)
	}
}

func relayTaskNoticeAtSendTurn(t *testing.T, f taskSettlementFixture, intent model.DeliveryIntent, whileHeld func()) {
	t.Helper()
	seedExec(t, f.database, "observe both claim writes of the real delivery relay", `
		create table task_notice_claim_writes (intent text not null);
		create function observe_task_notice_claim() returns trigger language plpgsql as $$
		begin
			if new.claimed_at is distinct from old.claimed_at then
				insert into task_notice_claim_writes values (new.id::text);
			end if;
			return new;
		end $$;
		create trigger observe_task_notice_claim after update of claimed_at on delivery_intents
			for each row execute function observe_task_notice_claim()`)
	blocked := model.NewSendTurn(nil)
	t.Cleanup(func() { blocked.Release(true) })
	turn := model.NewSendTurn(blocked)
	result := make(chan error, 1)
	go func() {
		_, err := f.served.background().RelayIntent(t.Context(), intent, turn, model.Fence{})
		result <- err
	}()
	testwait.UntilBeforeAnswer(t, "the relay to commit the inspection and preparation claims", "the held relay", result, func() (bool, bool) {
		var prepared bool
		if err := f.database.Pool.QueryRow(t.Context(), `select count(*) = 2
			from task_notice_claim_writes where intent = $1`, intent.ID).Scan(&prepared); err != nil {
			t.Fatal(err)
		}
		return prepared, prepared
	})
	whileHeld()
	blocked.Release(true)
	if err := testwait.Receive(t, "the task notice relay to finish", result); err != nil {
		t.Fatal(err)
	}
}

func TestTaskCIFindingMailboxRetryRequiresActiveRepair(t *testing.T) {
	for _, control := range []string{"active-repair", "finished-repair"} {
		t.Run(control, func(t *testing.T) {
			f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			architect := f.registerCIRetryArchitect(t)
			work := f.take(t, "work", f.team)
			f.reportCIProducer(t, work, "session-mailbox-implementer")
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-mailbox-reviewer")
			reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
			f.publishAt(t, taskWorkflowHead, nil, failedBuild())
			view := f.workflow(t)
			if len(view.CIFailures) != 0 || len(view.FailureRounds) != 1 || len(view.Attempts) != 2 ||
				!slices.Contains(view.FailureRounds[0].Members, review) {
				t.Fatalf("the provider must retain the review without selecting a repair: %+v", view)
			}
			fix := f.takeObservedCIFix(t, view, "work", work, taskWorkflowHead, architect).Fix
			fixer := f.worker(t, tourRecipient)
			fixBinding := f.confirmAt(t, fix, fixer, taskWorkflowHead)
			finding := f.reportFor(t, review, reviewBinding, reviewer, report.Facts{
				Summary: "Manual finding for the repair mailbox", Verdict: "fail", FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: "{}",
			})
			intents, err := readDeliveryIntents(t.Context(), f.database.Pool, `event_id in (
				select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3) and state = 'pending'`,
				f.issue.Key, report.Event, finding.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("UNKNOWN: no exact automatic intent for finding %s: %+v (%v)", finding.ID, intents, err)
			}
			original := intents[0]
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+fixer.Token {
					WriteJSON(w, http.StatusOK, map[string]string{"session_id": fixer.Token, "state": dispatchenvoy.StateGone})
					return
				}
				t.Errorf("the gone-session fixture did not expect %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(listener.Close)
			f.served.deps.Envoy = dispatchenvoy.New(listener.URL)
			gone, err := f.served.deps.Envoy.SessionIncludingStopped(t.Context(), fixer.Token)
			if err != nil || gone.SessionID != fixer.Token || gone.State != dispatchenvoy.StateGone {
				t.Fatalf("UNKNOWN: the real registry client did not read the target as gone: %+v (%v)", gone, err)
			}
			f.served.deps.AgentPublisher = nil
			expireFindingTakeover(t, f, original.ID)
			relaySeededIntents(t, f.served, f.database, original.PostID)
			delivery, err := loadMessageDeliveryAttempt(t.Context(), f.database.Pool, original.PostID, 1)
			if err != nil || delivery.State != model.DeliveryStateFailed || delivery.EnvelopeID != nil ||
				delivery.Error == nil || !strings.HasPrefix(*delivery.Error, contracts.NoLiveSession) {
				t.Fatalf("UNKNOWN: the original attempt did not fail without a mailbox publisher: %+v (%v)", delivery, err)
			}
			if control == "finished-repair" {
				f.reportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Finished the repair", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}"})
				if after := f.workflow(t); len(after.FailureRounds) != 0 || taskAttemptIn(t, after, fix).Report == nil {
					t.Fatalf("UNKNOWN: the repair's active round did not finish: %+v", after.FailureRounds)
				}
			}
			publisher := NewAgentPublishRecorder()
			f.served.deps.AgentPublisher = publisher
			retry := decodeBody[model.MessageDelivery](t, wantStatus(t, "retry through the mounted route",
				dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/messages/"+original.PostID+"/deliveries",
					map[string]string{"delivery": "aside"}, "alice"), http.StatusCreated))
			retries, err := readDeliveryIntents(t.Context(), f.database.Pool, `post_kind = 'message' and post_id = $1 and attempt = 2 and state = 'pending'`, original.PostID)
			if err != nil || retry.Attempt != 2 || len(retries) != 1 {
				t.Fatalf("UNKNOWN: no mounted retry pending for the exact finding: %+v (%v)", retries, err)
			}
			if retried := retries[0]; retried.EventID == nil || original.EventID == nil || *retried.EventID != *original.EventID ||
				retried.EventSeq != original.EventSeq || retried.DedupeID != original.DedupeID {
				t.Fatalf("UNKNOWN: the retry lost its original finding provenance: original %+v, retry %+v", original, retried)
			}
			expireFindingTakeover(t, f, retries[0].ID)
			relaySeededIntents(t, f.served, f.database, original.PostID)
			published := publisher.Published()
			delivery, err = loadMessageDeliveryAttempt(t.Context(), f.database.Pool, original.PostID, 2)
			if err != nil {
				t.Fatal(err)
			}
			if control == "active-repair" {
				if len(published) != 1 || published[0].Topic != contracts.LegacyAgentSubject(fixer.Token) ||
					published[0].DedupeKey != contracts.AgentSendDedupeKey(fixer.Token, original.DedupeID) ||
					!strings.Contains(published[0].PayloadSummary+published[0].Payload, finding.ID) ||
					delivery.State != model.DeliveryStateQueued || delivery.EnvelopeID == nil {
					t.Fatalf("UNKNOWN: the active repair's mailbox control did not publish its exact automatic finding: %+v with delivery %+v", published, delivery)
				}
			} else if len(published) != 0 || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
				t.Fatalf("mailbox fallback published a finding after its repair finished: %+v with delivery %+v", published, delivery)
			}
		})
	}
}

func expireFindingTakeover(t *testing.T, f taskSettlementFixture, intent string) {
	t.Helper()
	var expired bool
	if err := f.database.Pool.QueryRow(t.Context(), `update delivery_intents set first_tried_at = now() - interval '1 hour'
		where id = $1 and state = 'pending' and first_tried_at is null returning first_tried_at < now() - interval '1 minute'`,
		intent).Scan(&expired); err != nil || !expired {
		t.Fatalf("UNKNOWN: the exact intent did not move past the listener takeover window: %t (%v)", expired, err)
	}
}

func TestTaskTesterRejectsReusedSourceSlugAfterProtectedPrune(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t)
	ctx := t.Context()
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	seedExec(t, f.database, "record the protected branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40))
	seedExec(t, f.database, "attribute the pull to the tested issue", `
		update pull_request_heads set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
		settlementRepo, settlementPull, f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)

	const build = ":::plan_task{#build}\nBuild the change.\n:::\n\n"
	const test = ":::plan_task{#test}\nTest the change.\n:::\n"
	movedBuild := strings.Replace(build, "{#build}", "{#build-original}", 1)
	plan := createIssueDocument(t, f.handler, f.issue.Key, "plan.md", build+test)
	planID := uuid.NewString()
	selectPlan := func(version int, tasks []map[string]any, extra map[string]any) model.PlanRecord {
		t.Helper()
		awaitSettled(t, f.database, plan.ID)
		answer := decodeBody[model.PlanRecord](t, wantStatus(t, "select the exact plan version",
			f.call(t, http.MethodPut, "/plans/"+planID, f.daemon, withFields(map[string]any{
				"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": version, "tasks": tasks,
			}, extra)), http.StatusOK))
		if answer.ID != planID || answer.ArtifactID == nil || *answer.ArtifactID != plan.ID ||
			answer.Version == nil || *answer.Version != version || len(answer.Tasks) != len(tasks) {
			t.Fatalf("plan version %d was not selected: %+v", version, answer)
		}
		return answer
	}
	upload := func(version int, text string) {
		t.Helper()
		draft := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue.Key, "plan.md", text)
		if draft.Artifact.ID != plan.ID || draft.Version.Number != version {
			t.Fatalf("expected version %d of the same document: %+v", version, draft)
		}
	}
	buildTask := map[string]any{"id": "build", "role": "implementer", "merges": true}
	testTask := map[string]any{"id": "test", "role": "tester", "attests": []string{"build"}}
	original := selectPlan(1, []map[string]any{buildTask, testTask}, nil)
	if original.Tasks[0].BlockID == "" || original.Tasks[1].BlockID == "" || !slices.Equal(original.Tasks[1].Attests, []string{"build"}) {
		t.Fatalf("initial plan lacks the source identity or attestation: %+v", original)
	}

	buildSlot := taskSlotIn(t, f.workflow(t), "build")
	source := takeDispositionTask(t, f.taskWorkflowRig, buildSlot, f.team)
	author := f.worker(t, "session-original-build")
	f.reportFor(t, source, f.confirmAt(t, source, author, taskWorkflowHead), author, report.Facts{
		Summary: "The original build is ready", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	testSlot := taskSlotIn(t, f.workflow(t), "test")
	attempt := takeDispositionTask(t, f.taskWorkflowRig, testSlot, f.team)
	tester := f.worker(t, "session-original-build-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil)
	receipt := f.reportFor(t, attempt, binding, tester, report.Facts{
		Summary: "I tested the original build", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}",
	})
	assertOriginalStanding := func(stage string, workflow workflowstore.TaskWorkflow) {
		t.Helper()
		got := taskAttemptIn(t, workflow, attempt)
		if got.Report == nil || got.Report.ID != receipt.ID || got.CheckSerial != 1 || got.TaskKey != testSlot.Key || !got.Current ||
			!got.PassStands || got.Decision != "pass" || !slices.Equal(got.Independent, []string{buildSlot.Key}) ||
			!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: source, Attests: true}}) {
			t.Fatalf("%s did not preserve the original receipt, standing and independent source: %+v", stage, got)
		}
	}
	assertOriginalStanding("reporting the pass on live checks", f.workflow(t))
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(ctx, f.database.Pool, f.served.deps.Events, withTestPullIDs(delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/" + f.issue.Key,
		BaseRef: "main", IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "merged", MergeCommitSHA: strings.Repeat("c", 40), MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: settlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	before := f.workflow(t)
	if !taskAttemptIn(t, before, source).Delivered || len(before.Checks) != 1 || !before.Checks[0].Current {
		t.Fatalf("the exact source was not protected and delivered with current checks: %+v", before)
	}
	computed, err := f.settler.compute(ctx, f.issue.Key)
	if err != nil || len(computed.heads) != 0 {
		t.Fatalf("a merged pull is still a live check subject: %d heads, %v", len(computed.heads), err)
	}
	if _, err := f.settler.publish(ctx, f.issue.Key, nil, 0, computed); err != nil {
		t.Fatal(err)
	}
	afterPrune := f.workflow(t)
	if len(afterPrune.Checks) != 0 {
		t.Fatalf("protected settlement did not prune the live checks: %+v", afterPrune.Checks)
	}
	assertOriginalStanding("pruning the exact protected check set", afterPrune)

	upload(2, movedBuild+test)
	movedTask := withFields(buildTask, map[string]any{"id": "build-original"})
	movedTestTask := withFields(testTask, map[string]any{"attests": []string{"build-original"}})
	transfer := selectPlan(2, []map[string]any{movedTask, movedTestTask}, map[string]any{
		"transfers": []map[string]string{{"task": "build", "binding": "build-original"}},
	})
	if transfer.Tasks[0].ID != "build-original" || transfer.Tasks[1].BlockID != original.Tasks[1].BlockID ||
		!slices.Equal(transfer.Tasks[1].Attests, []string{"build-original"}) {
		t.Fatalf("transfer did not select the same tester and its original source under a new binding: %+v", transfer)
	}
	afterTransfer := f.workflow(t)
	if moved := taskSlotIn(t, afterTransfer, "build-original"); moved.Key != buildSlot.Key || moved.Attempt != source || moved.Cancelled {
		t.Fatalf("transfer did not retain the original source slot and attempt: %+v", moved)
	}
	assertOriginalStanding("transferring the source with its original edge", afterTransfer)

	upload(3, movedBuild+build+test)
	reused := selectPlan(3, []map[string]any{movedTask, buildTask, testTask}, nil)
	if reused.Tasks[0].BlockID != transfer.Tasks[0].BlockID || reused.Tasks[1].ID != "build" ||
		reused.Tasks[1].BlockID == "" || reused.Tasks[1].BlockID == original.Tasks[0].BlockID ||
		reused.Tasks[1].Text != original.Tasks[0].Text || reused.Tasks[2].BlockID != original.Tasks[1].BlockID ||
		!slices.Equal(reused.Tasks[2].Attests, []string{"build"}) {
		t.Fatalf("reused slug did not select different source work while retaining the tester: original %+v, selected %+v", original.Tasks, reused.Tasks)
	}
	after := f.workflow(t)
	fresh, prior := taskSlotIn(t, after, "build"), taskSlotIn(t, after, "build-original")
	if fresh.Key == buildSlot.Key || fresh.Attempt != "" || fresh.Cancelled || prior.Key != buildSlot.Key ||
		prior.Attempt != source || prior.Cancelled || !taskAttemptIn(t, after, source).Delivered || len(after.Checks) != 0 {
		t.Fatalf("the old delivery must remain selected under the transferred key and the new source must have no attempt: old %+v, new %+v, checks %+v",
			prior, fresh, after.Checks)
	}
	got := taskAttemptIn(t, after, attempt)
	if got.Report == nil || got.Report.ID != receipt.ID || got.TaskKey != testSlot.Key || !got.Current ||
		!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: source, Attests: true}}) {
		t.Fatalf("reusing the source slug changed the tester's historical attempt or inputs: %+v", got)
	}
	if got.Decision != "waiting" || got.PassStands || len(got.Independent) != 0 {
		t.Fatalf("stale tester standing or independence survived reusing source slug build for a different task: %+v", got)
	}
}
