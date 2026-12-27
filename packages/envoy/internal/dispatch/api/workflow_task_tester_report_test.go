package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskTesterReportWaitsForCIAtItsBoundRevision(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "probe", "type": "testing"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-probe")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "yes", version: 1}
	ci := checkStateAt{check: "build", state: "no", reason: "no_result", ciCase: "not_completed", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof, ci)

	facts := report.Facts{Summary: "Functional evidence from the probe", Verdict: "fail", Commit: lifecycleNextHead}
	wantStatus(t, "refuse a report on a different revision", f.submit(t, attempt, binding, worker, facts), http.StatusConflict)
	facts.Commit = ""
	first := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, first.ID, "waiting")
	if before := f.workflow(t); taskSlotIn(t, before, "next").Ready || len(before.FailureRounds) != 0 {
		t.Fatalf("unfinished CI changed readiness or opened a round: %+v", before)
	}

	yes := ci
	yes.state, yes.reason, yes.ciCase = "yes", "", "success"
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, proof, ci), taskTesterHead(lifecycleNextHead, settlementPull, proof, yes))
	f.requireStoredDecision(t, first.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, proof, yes), taskTesterHead(lifecycleNextHead, settlementPull, proof, yes))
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

func TestTaskTesterHistoricalReportTakesOnlyItsBoundRevisionOnce(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		state, reason, ci    string
		merged, defect, tell bool
	}{
		{name: "pass", state: "yes", merged: true},
		{name: "merged failure", state: "no", reason: "fail", merged: true, defect: true},
		{name: "merged CI failure", state: "no", reason: "fail", ci: "failure", merged: true, defect: true},
		{name: "unmerged failure", state: "no", reason: "fail"},
		{name: "CI still running", state: "no", reason: "no_result", ci: "not_completed", merged: true, tell: true},
		{name: "missing check set", merged: true, tell: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(),
				map[string]any{"id": "late", "role": "tester", "attests": []string{"join"}},
				map[string]any{"id": "current", "role": "tester"})
			owner := f.worker(t, "session-architect")
			wantStatus(t, "register the issue architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			producer := f.take(t, "join", f.team)
			// The join's launch recorded no GitHub IDs: its original report stays pending until its pull
			// request is attributed, then is accepted once.
			f.reportJoinPendingUntilAttributed(t, producer)
			late := f.take(t, "late", f.team)
			worker := f.worker(t, "session-tester")
			binding := f.confirmAt(t, late, worker, taskWorkflowHead)
			wantStatus(t, "retire the tester's report launch", f.call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.daemon, nil), http.StatusOK)

			if tc.merged {
				markTesterInputMerged(t, f)
			} else {
				writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
			}
			if got := taskAttemptIn(t, f.workflow(t), producer).Delivered; got != tc.merged {
				t.Fatalf("fixture delivery is %t, want %t", got, tc.merged)
			}
			otherHead := taskTesterHead(lifecycleNextHead, settlementPull, checkStateAt{check: "proof", state: "yes", version: 1})
			heads := []headStates{otherHead}
			if tc.state != "" {
				heads = append(heads, taskTesterHead(taskWorkflowHead, settlementPull,
					checkStateAt{check: "proof", state: tc.state, reason: tc.reason, ciCase: tc.ci, version: 1}))
			}
			publishTesterHeads(t, f, heads...)
			current := f.take(t, "current", f.team)
			before := f.workflow(t)
			facts := report.Facts{Summary: "Evidence delivered after retirement", Verdict: "pass", Body: "{}"}
			if tc.name == "pass" {
				facts.Verdict = "fail"
			}
			first := decodeBody[report.Receipt](t, wantStatus(t, "accept the bound late tester evidence", f.submit(t, late, binding, worker, facts), http.StatusOK))
			if first.ID == "" || first.Status != report.Historical || !first.Facts.SameAs(facts) {
				t.Fatalf("historical receipt lost the report facts: %+v", first)
			}
			check := func(compareReadiness bool) {
				t.Helper()
				after := f.workflow(t)
				if !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.FailureRounds, before.FailureRounds) ||
					compareReadiness && !reflect.DeepEqual(after.Tasks, before.Tasks) {
					t.Fatalf("history changed task %s or failure rounds: before %+v, after %+v", current, before, after)
				}
				if tc.defect {
					if len(after.Defects) != 1 || after.Defects[0] != (workflowstore.TaskDefect{Attempt: producer, Receipt: first.ID}) {
						t.Fatalf("defects = %+v, want one for %s and %s", after.Defects, producer, first.ID)
					}
				} else if len(after.Defects) != 0 {
					t.Fatalf("history added an unexpected defect: %+v", after.Defects)
				}
				notices := taskNoticeDeliveries(t, f)
				if tc.tell {
					if len(notices) != 1 || notices[0].Target != "session:"+owner.Token ||
						!strings.Contains(notices[0].Body, first.ID) || !strings.Contains(notices[0].Body, taskWorkflowHead) {
						t.Fatalf("inconclusive history owed %+v, want one owner message identifying %s at %s", notices, first.ID, taskWorkflowHead)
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
	// The join's launch recorded no GitHub IDs: its original report stays pending until its pull request
	// is attributed, then is accepted once.
	f.reportJoinPendingUntilAttributed(t, producer)
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "The tester's own findings", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
	receipt := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, receipt.ID, "waiting")
	markTesterInputMerged(t, f)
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
	replay := decodeBody[report.Receipt](t, wantStatus(t, "resend the imported tester's report", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	current := taskAttemptIn(t, f.workflow(t), attempt)
	if replay.ID != old.ID || replay.Status != report.Applied || !replay.Facts.SameAs(facts) ||
		!current.PassStands || current.CheckSerial != 0 {
		t.Fatalf("imported tester's serial-less decision was replaced: original %+v, replay %+v, attempt %+v", old, replay, current)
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
	if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0, checkStatesComputed{artifact: &f.issue.Document, heads: heads}); err != nil {
		t.Fatal(err)
	}
}

// markTesterInputMerged records the join's merge as the pull_request webhook records it
// (recordPullRequestHead): the event names the head repository, so the pull's protection rests on
// that proof, and its envelope carries the repository and pull IDs.
func markTesterInputMerged(t *testing.T, f taskSettlementFixture) {
	t.Helper()
	if _, err := f.database.Pool.Exec(t.Context(), `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, settlementRepo, lifecycleNextHead); err != nil {
		t.Fatal(err)
	}
	repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
	mergedAt := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/work",
		VerifiedHeadRepository: settlementRepo, PullRepositoryID: repositoryID, PullRequestID: pullID,
		BaseRef: "main", State: "merged", IssueKey: &f.issue.Key, AttributionSource: "title", AttributionComplete: true,
		EventAt: &mergedAt, CheckedAt: &mergedAt, MergeCommitSHA: lifecycleNextHead, MergedAt: &mergedAt,
	}); err != nil {
		t.Fatalf("record the merge of %s#%d: %v", settlementRepo, settlementPull, err)
	}
}
