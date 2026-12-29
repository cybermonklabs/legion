package api

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestCustomTesterWaitsForTheCheckAtItsBoundRevisionNotCI(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "probe", "type": "testing"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-probe")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	ci := checkStateAt{check: "build", state: "no", reason: "no_result", ciCase: "not_completed", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof, ci)

	facts := report.Facts{Summary: "Functional evidence from the probe", Commit: lifecycleNextHead}
	wantStatus(t, "refuse a report on a different revision", f.submit(t, attempt, binding, worker, facts), http.StatusConflict)
	facts.Commit = ""
	first := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, first.ID, "waiting")
	if before := f.workflow(t); taskSlotIn(t, before, "next").Ready || len(before.FailureRounds) != 0 {
		t.Fatalf("a missing independent check changed readiness or opened a round: %+v", before)
	}

	yes := proof
	yes.state, yes.reason = "yes", ""
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, proof, ci), taskTesterHead(lifecycleNextHead, settlementPull, yes, ci))
	f.requireStoredDecision(t, first.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, yes, ci), taskTesterHead(lifecycleNextHead, settlementPull, yes, ci))
	f.requireStoredDecision(t, first.ID, "pass")
	if after := f.workflow(t); !taskSlotIn(t, after, "next").Ready || !taskAttemptIn(t, after, attempt).PassStands {
		t.Fatalf("the check pass did not advance the task: %+v", after)
	}
	if replay := f.reportFor(t, attempt, binding, worker, facts); replay.ID != first.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay lost the first receipt or author evidence: first %+v, replay %+v", first, replay)
	}
}

func TestTaskTesterReportRequiresAnApplicableCheckSet(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	pass := checkStateAt{check: "proof", state: "yes", version: 1}
	const otherPull = 71
	writeHead(t, f.database, settlementRepo, otherPull, taskWorkflowHead, "open", f.issue.Key)
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, otherPull, pass))
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Tested the bound pull request", Verdict: "pass", Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, pass))
	f.requireStoredDecision(t, receipt.ID, "pass")
}

func TestTaskTesterWithoutPullUsesTheAttestedProducersChecks(t *testing.T) {
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	const sibling = settlementPull + 1
	writeHead(t, f.database, settlementRepo, sibling, taskWorkflowHead, "open", f.issue.Key)
	seedExec(t, f.database, "give the two pulls different check scopes", `
		update pull_request_heads set head_ref = case when number = $3 then 'original' else 'sibling' end
		where repo = $1 and issue_key = $2`, settlementRepo, f.issue.Key, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, sibling)
	document := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
		checkStatesBlock("original-proof", ciCheckOrdinary+` branches="original"`, "Exercise the original work.")+"\n"+
			checkStatesBlock("sibling-proof", ciCheckOrdinary+` branches="sibling"`, "Exercise the sibling work."))
	work := f.take(t, "work", f.team)
	producer := f.worker(t, "session-attested-producer")
	f.reportFor(t, work, f.confirmAt(t, work, producer, taskWorkflowHead), producer, report.Facts{
		Summary: "Produced the original work", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	test := f.take(t, "test", f.team)
	worker := f.worker(t, "session-revision-only-tester")
	binding := f.confirmRevision(t, test, worker, taskWorkflowHead)
	bound := taskAttemptIn(t, f.workflow(t), test)
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.PullRequest != 0 || launch.Placement.Revision != taskWorkflowHead ||
		len(bound.Inputs) != 1 || bound.Inputs[0] != (workflowstore.AttemptInput{Attempt: work, Attests: true}) {
		t.Fatalf("tester was not bound to the original work by revision and input: %+v", bound)
	}

	publish := func(original, other checkStateAt, includeOriginal bool) {
		t.Helper()
		set := headStates{repo: settlementRepo, head: taskWorkflowHead, verificationVersion: 1,
			pullRequests: []int{sibling}, checks: []string{"sibling-proof"}, states: []checkStateAt{other},
			pullChecks: []workflowstore.PullCheckScope{
				{Repository: settlementRepo, Number: sibling, Branch: "sibling", Checks: []string{"sibling-proof"}},
			}}
		if includeOriginal {
			set.pullRequests = append(set.pullRequests, settlementPull)
			set.checks = append(set.checks, "original-proof")
			set.states = append(set.states, original)
			set.pullChecks = append(set.pullChecks, workflowstore.PullCheckScope{
				Repository: settlementRepo, Number: settlementPull, Branch: "original", Checks: []string{"original-proof"},
			})
		}
		if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
			checkStatesComputed{artifact: &document.ID, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set}}); err != nil {
			t.Fatal(err)
		}
	}
	original := checkStateAt{check: "original-proof", version: 1, state: "no", reason: "no_result"}
	other := checkStateAt{check: "sibling-proof", version: 1, state: "no", reason: "fail"}
	publish(original, other, false)
	// A tester of a pull's merge names the head it tested, as a launched tester's report does.
	receipt := f.reportFor(t, test, binding, worker, report.Facts{Summary: "Reported the bound test", Verdict: "pass", Body: "{}", Commit: taskWorkflowHead})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	publish(original, other, true)
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if view := f.workflow(t); len(view.FailureRounds) != 0 || taskSlotIn(t, view, "work").Attempt != work {
		t.Fatalf("the sibling's failure returned the original work: %+v", view)
	}

	original.state, original.reason = "yes", ""
	publish(original, other, true)
	f.requireStoredDecision(t, receipt.ID, "pass")
	if got := taskAttemptIn(t, f.workflow(t), test); got.Report == nil || got.Report.ID != receipt.ID ||
		!got.Report.ForLaunch(f.issue.Key, test, 1, worker.Token) || !got.PassStands {
		t.Fatalf("the original check did not settle the bound tester's receipt: %+v", got)
	}

	original.state, original.reason = "no", "fail"
	other.state, other.reason = "yes", ""
	publish(original, other, true)
	f.requireStoredDecision(t, receipt.ID, "fail")
	after := f.workflow(t)
	next := taskSlotIn(t, after, "work").Attempt
	returned := taskAttemptIn(t, after, next)
	// R25: a failure round waits only for running checks that attest the same attempts. The tester
	// is the only one, so its failure finishes the round at once (FinishFailureRounds), and the
	// snapshot, which lists open rounds alone, holds none. The work's next attempt carries the
	// round's report as its findings, and the tester's own slot is not returned.
	if next == work || returned.Previous != work || !slices.Equal(returned.Findings, []string{receipt.ID}) ||
		len(after.FailureRounds) != 0 || taskSlotIn(t, after, "test").Attempt != test {
		t.Fatalf("the original check did not return exactly the attested attempt %s: %+v", work, after)
	}
	var rounds int
	var failed, members []string
	var finished bool
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) over (), failed::text[], members::text[], finished_at is not null
		from workflow_task_failure_rounds where issue_key = $1`, f.issue.Key).Scan(&rounds, &failed, &members, &finished); err != nil ||
		rounds != 1 || !finished || !slices.Equal(failed, []string{work}) || !slices.Equal(members, []string{test}) {
		t.Fatalf("the issue holds %d failure rounds, the first failing %v with members %v (finished=%t); want one finished round failing exactly %s, with the tester %s: %v",
			rounds, failed, members, finished, work, test, err)
	}
}

func (f taskSettlementFixture) confirmRevision(t *testing.T, attempt string, worker tourCaller, head string) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm the task with a revision and no pull request",
		f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, report.Binding{
			TeamRun: f.team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
			Repository: settlementRepo, Revision: head, ReadinessRevision: f.launchRevision(t, attempt),
		}), http.StatusOK)
	return binding
}

func TestHistoricalTesterWithoutATestedHeadKeepsNoOtherHeadsPass(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"})
	owner := f.worker(t, "session-architect")
	wantStatus(t, "register the architect for an inconclusive report", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-headless-tester")
	binding := uuid.NewString()
	wantStatus(t, "confirm the issue workspace without inventing a tested head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon,
		map[string]any{"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": settlementRepo, "readiness_revision": f.launchRevision(t, attempt)}), http.StatusOK)
	var head string
	if err := f.database.Pool.QueryRow(t.Context(), `select coalesce(placement->>'revision', '')
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, f.issue.Key, attempt).Scan(&head); err != nil || head != "" {
		t.Fatalf("the launch has tested head %q, want none (%v)", head, err)
	}
	wantStatus(t, "retire the headless launch", f.call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1", f.daemon, nil), http.StatusOK)
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, checkStateAt{check: "proof", state: "yes", version: 1}))
	before := f.workflow(t)
	facts := report.Facts{Summary: "The finished launch supplied no tested revision", Verdict: "pass", Body: "{}"}
	first := decodeBody[report.Receipt](t, wantStatus(t, "keep the report without borrowing the unrelated head", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if first.ID == "" || first.Status != report.Historical {
		t.Fatalf("headless report receipt = %+v, want history", first)
	}
	replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the headless report", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, checkStateAt{check: "proof", state: "no", reason: "fail", version: 1}))
	after := f.workflow(t)
	if !reflect.DeepEqual(replay, first) || !reflect.DeepEqual(after.Attempts, before.Attempts) ||
		len(after.Defects) != 0 || len(after.FailureRounds) != 0 {
		t.Fatalf("the headless report changed standing work: first %+v, replay %+v, before %+v, after %+v", first, replay, before, after)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, first.ID) {
		t.Fatalf("headless report notices = %+v, want one notice to %s identifying receipt %s", notices, owner.Token, first.ID)
	}
}

// R34: the report of a retired launch is history only. A failure at a merged input records no
// defect, the same as a failure at an unmerged one.
func TestTaskTesterHistoricalReportTakesOnlyItsBoundRevisionOnce(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		state, reason, ci     string
		merged, tell, missing bool
		bound, hidden         bool
	}{
		{name: "pass", state: "yes", merged: true},
		{name: "merged failure", state: "no", reason: "fail", merged: true},
		{name: "CI-only failure does not become a tester defect", state: "no", reason: "fail", ci: "failure", merged: true},
		{name: "unmerged failure", state: "no", reason: "fail"},
		{name: "CI still running does not make a tester report indecisive", state: "no", reason: "no_result", ci: "not_completed", merged: true},
		{name: "missing independent result", state: "no", reason: "no_result", merged: true, tell: true},
		{name: "one missing result alongside an independent failure", state: "no", reason: "fail", merged: true, tell: true, missing: true},
		{name: "missing check set", merged: true, tell: true},
		{name: "missing independent result at a hidden pull request", state: "no", reason: "no_result", merged: true, tell: true, hidden: true},
		{name: "missing check set at a head that the launch's pull request left", tell: true, bound: true},
		{name: "missing check set at a head that the launch's hidden pull request left", tell: true, bound: true, hidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(),
				map[string]any{"id": "late", "role": "tester", "attests": []string{"join"}},
				map[string]any{"id": "current", "role": "tester"})
			sight, pull := watchPullSight(t, f.database), pullName(settlementRepo, settlementPull)
			revision := " at revision `" + taskWorkflowHead + "`"
			if tc.hidden {
				sight.hide(pull)
				revision = ""
			}
			owner := f.worker(t, "session-architect")
			wantStatus(t, "register the issue architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			producer := f.take(t, "join", f.team)
			f.reportJoin(t, producer, taskWorkflowHead, taskWorkflowHead)
			late := f.take(t, "late", f.team)
			worker := f.worker(t, "session-tester")
			confirm := f.confirmRevision
			if tc.bound {
				confirm = f.confirmAt
			}
			binding := confirm(t, late, worker, taskWorkflowHead)
			wantStatus(t, "retire the tester's report launch", f.call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.daemon, nil), http.StatusOK)

			if tc.merged {
				recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
			} else {
				writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
			}
			if got := taskAttemptIn(t, f.workflow(t), producer).Delivered; got != tc.merged {
				t.Fatalf("fixture delivery is %t, want %t", got, tc.merged)
			}
			otherHead := taskTesterHead(lifecycleNextHead, settlementPull, checkStateAt{check: "proof", state: "yes", version: 1})
			heads := []headStates{otherHead}
			if tc.state != "" {
				tested := taskTesterHead(taskWorkflowHead, settlementPull,
					checkStateAt{check: "proof", state: tc.state, reason: tc.reason, ciCase: tc.ci, version: 1})
				if tc.missing {
					tested.checks = append(tested.checks, "another-proof")
				}
				heads = append(heads, tested)
			}
			publishTesterHeads(t, f, heads...)
			current := f.take(t, "current", f.team)
			before := f.workflow(t)
			facts := report.Facts{Summary: "Evidence delivered after retirement", Verdict: "pass", Body: "{}"}
			if tc.name == "pass" {
				facts.Commit = taskWorkflowHead
				facts.Verdict, facts.FailedTasks = "fail", []string{"join"}
			}
			first := decodeBody[report.Receipt](t, wantStatus(t, "accept the bound late tester evidence", f.submit(t, late, binding, worker, facts), http.StatusOK))
			if first.ID == "" || first.Status != report.Historical || !first.ForLaunch(f.issue.Key, late, 1, worker.Token) || !first.Facts.SameAs(facts) {
				t.Fatalf("historical receipt lost the report facts: %+v", first)
			}
			check := func(compareReadiness bool) {
				t.Helper()
				after := f.workflow(t)
				if !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.FailureRounds, before.FailureRounds) ||
					compareReadiness && !reflect.DeepEqual(after.Tasks, before.Tasks) {
					t.Fatalf("history changed task %s or failure rounds: before %+v, after %+v", current, before, after)
				}
				if len(after.Defects) != 0 {
					t.Fatalf("history receipt %s added defects %+v, want none on %s", first.ID, after.Defects, producer)
				}
				notices := taskNoticeDeliveries(t, f)
				if tc.tell {
					body := "Dispatch kept tester report `" + first.ID + "` for task `late` as history because the applicable check states" + revision +
						" were inconclusive. Dispatch will leave this report undecided."
					if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || notices[0].Body != body {
						t.Fatalf("inconclusive history owed %+v, want one owner message %q", notices, body)
					}
				} else if len(notices) != 0 {
					t.Fatalf("conclusive history owed an unexpected owner message: %+v", notices)
				}
			}
			check(true)
			replayed := decodeBody[report.Receipt](t, wantStatus(t, "resend historical evidence", f.submit(t, late, binding, worker, facts), http.StatusOK))
			if !reflect.DeepEqual(first, replayed) {
				t.Fatalf("historical resend changed the first receipt: %+v, want %+v", replayed, first)
			}
			read := decodeBody[report.Receipt](t, wantStatus(t, "reload the exact historical receipt", f.call(t, http.MethodGet, "/runs/"+late+"/reports/"+first.ID, worker, nil), http.StatusOK))
			if !reflect.DeepEqual(first, read) {
				t.Fatalf("historical reload changed the first receipt: %+v, want %+v", read, first)
			}
			publishTesterHeads(t, f, otherHead, taskTesterHead(taskWorkflowHead, settlementPull, checkStateAt{check: "proof", state: "no", reason: "fail", version: 1}))
			check(false)
			var asked []string
			if tc.tell {
				asked = append(asked, pull)
			}
			sight.requireAsked(t, asked...)
		})
	}
}

func TestTaskTesterHistoricalReportDoesNotSettleAnotherReportAtTheSameHead(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "late", "role": "tester"}, map[string]any{"id": "current", "role": "tester"})
	late := f.take(t, "late", f.team)
	current := f.take(t, "current", f.team)
	worker := f.worker(t, "session-tester")
	lateBinding := f.confirmAt(t, late, worker, taskWorkflowHead)
	currentBinding := f.confirmAt(t, current, worker, taskWorkflowHead)
	wantStatus(t, "retire the late launch", f.call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.daemon, nil), http.StatusOK)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Test evidence", Commit: taskWorkflowHead, Body: "{}"}
	standing := f.reportFor(t, current, currentBinding, worker, facts)
	f.requireStoredDecision(t, standing.ID, "waiting")
	tag, err := f.database.Pool.Exec(t.Context(), `update check_states set state = 'yes', reason = ''
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'proof' and event_seq > 0`,
		f.issue.Key, settlementRepo, taskWorkflowHead)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the exact stored check state before settlement: %s, %v", tag, err)
	}
	result := decodeBody[report.Receipt](t, wantStatus(t, "take the late report on the same head",
		f.submit(t, late, lateBinding, worker, facts), http.StatusOK))
	if result.Status != report.Historical || result.ID == "" || result.ID == standing.ID {
		t.Fatalf("got %+v, want a separate historical receipt beside %s", result, standing.ID)
	}
	f.requireStoredDecision(t, standing.ID, "waiting")
	proof.state, proof.reason, proof.roles = "yes", "", []string{"tester"}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.requireStoredDecision(t, standing.ID, "pass")
}

func TestTaskTesterMergedFailureSurvivesReload(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	producer := f.take(t, "join", f.team)
	f.reportJoin(t, producer, taskWorkflowHead, taskWorkflowHead)
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "The tester's own findings", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
	receipt := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, receipt.ID, "waiting")
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.publishAt(t, taskWorkflowHead, nil, proof)
	replay := f.reportFor(t, attempt, binding, worker, facts)
	if replay.ID != receipt.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay = %+v, want original tester evidence %+v", replay, receipt)
	}
	after := f.workflow(t)
	if !taskAttemptIn(t, after, attempt).PassStands || !taskAttemptIn(t, after, producer).Delivered ||
		len(after.Defects) != 1 || after.Defects[0] != (workflowstore.TaskDefect{Attempt: producer, Receipt: receipt.ID}) ||
		len(after.FailureRounds) != 0 || taskSlotIn(t, after, "join").Attempt != producer {
		t.Fatalf("failure on merged work did not leave one defect and the original standing attempts: %+v", after)
	}
}

func TestTaskTesterImportedSerialLessVerdictKeepsItsDisposition(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, settler: newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{})}
	worker := f.worker(t, "session-imported-tester")
	importID, planID, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	facts := report.Facts{Summary: "A test that completed before cutover", Verdict: "pass", Commit: taskWorkflowHead}
	old := report.Receipt{ID: uuid.NewString(), Issue: f.issue.Key, Run: attempt, Launch: 1,
		Session: worker.Token, Status: report.Applied, Facts: facts}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "test", "role": "tester"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "test", "team_run": uuid.NewString(), "current": true,
			"report": old, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: "default/test", Repository: settlementRepo, Revision: taskWorkflowHead}}}}},
	}
	checkImportReceipt(t, f.call(t, http.MethodPut, "/workflow/import", f.daemon, body), importID, planID, 1)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "proof", state: "no", reason: "fail", version: 1})
	requireImportedTaskReportReplay(t, f.taskWorkflowRig, binding, worker, old)
	current := taskAttemptIn(t, f.workflow(t), attempt)
	if !current.PassStands || current.CheckSerial != 0 || current.Report == nil || current.Report.ID != old.ID {
		t.Fatalf("imported tester's serial-less decision was replaced: original %+v, attempt %+v", old, current)
	}
}

func TestTaskTesterReportReturnsOnlyItsNamedInputAfterFailure(t *testing.T) {
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}})
	producer := f.worker(t, "session-implementer")
	left := f.take(t, "left", f.team)
	f.reportFor(t, left, f.confirmAt(t, left, producer, taskWorkflowHead), producer,
		report.Facts{Summary: "Left input", Commit: taskWorkflowHead, Body: "{}"})
	right := f.take(t, "right", f.team)
	f.reportFor(t, right, f.confirmAt(t, right, producer, taskWorkflowHead), producer,
		report.Facts{Summary: "Right input", Commit: taskWorkflowHead, Body: "{}"})
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Named evidence for the left input", Commit: taskWorkflowHead, Verdict: "pass",
		FailedTasks: []string{"left"}, Body: "{}"}
	first := f.reportFor(t, attempt, binding, tester, facts)
	f.requireStoredDecision(t, first.ID, "waiting")
	if before := f.workflow(t); taskSlotIn(t, before, "left").Attempt != left || taskSlotIn(t, before, "right").Attempt != right {
		t.Fatalf("a pending test returned named work: %+v", before.Tasks)
	}
	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.requireStoredDecision(t, first.ID, "fail")
	after := f.workflow(t)
	next := taskSlotIn(t, after, "left").Attempt
	if next == left || taskAttemptIn(t, after, next).Previous != left || taskSlotIn(t, after, "right").Attempt != right || len(after.Defects) != 0 {
		t.Fatalf("failure did not reopen only the named input %s: %+v", left, after)
	}
	if replay := f.reportFor(t, attempt, binding, tester, facts); replay.ID != first.ID ||
		taskSlotIn(t, f.workflow(t), "left").Attempt != next {
		t.Fatalf("resend created another transition for %s: first %s, replay %+v", next, first.ID, replay)
	}
}

func taskTesterHead(head string, pull int, states ...checkStateAt) headStates {
	set := headStates{repo: settlementRepo, head: head, pullRequests: []int{pull}, states: states}
	for _, state := range states {
		set.checks = append(set.checks, state.check)
	}
	return set
}

func publishTesterHeads(t *testing.T, f taskSettlementFixture, heads ...headStates) {
	t.Helper()
	if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
		checkStatesComputed{artifact: &f.issue.Document, pullScopeOwed: f.scopeMarks(t), heads: heads}); err != nil {
		t.Fatal(err)
	}
}
