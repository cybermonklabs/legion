//go:build testhooks

package workflow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// slotCloses records every write that leaves a task slot of issue closed, for the life of the test.
// It returns the table that holds them, each row a task key.
func slotCloses(t *testing.T, source testserver.TaskWorkflowRig, issue string) string {
	t.Helper()
	table := "slot_closes_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	apitest.SeedExec(t, source.Database, "make the table of slot closes", `create table `+table+` (task_key text not null)`)
	apitest.SeedExec(t, source.Database, "make the function that records slot closes",
		`create function `+table+`() returns trigger language plpgsql as $$
		begin insert into `+table+` (task_key) values (new.task_key); return new; end $$`)
	apitest.SeedExec(t, source.Database, "record each write that leaves a slot closed",
		`create trigger `+table+` after insert or update on workflow_task_slots for each row
		when (new.closed_at is not null and new.issue_key = '`+issue+`') execute function `+table+`()`)
	t.Cleanup(func() {
		// t.Context is cancelled before cleanups run.
		ctx := context.WithoutCancel(t.Context())
		for _, drop := range []string{`drop trigger ` + table + ` on workflow_task_slots`, `drop function ` + table + `()`, `drop table ` + table} {
			if _, err := source.Database.Pool.Exec(ctx, drop); err != nil {
				t.Errorf("%s: %v", drop, err)
			}
		}
	})
	return table
}

// closedSlots names each task that any write left closed, once.
func closedSlots(t *testing.T, source testserver.TaskWorkflowRig, table string) []string {
	t.Helper()
	rows, err := source.Database.Pool.Query(t.Context(), `select distinct task_key from `+table+` order by task_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

// handBackBody is the open that asks for the hand-back act of the one launch of attempt.
func handBackBody(team, attempt string, launch int64, binding, release string) map[string]any {
	return map[string]any{"team_run": team, "release_id": release, "ended": []any{},
		"hand_back": map[string]any{"attempt": attempt, "launch": launch, "binding_id": binding}}
}

// handBackTeam is an outside team that takes tasks of the source issue with its own daemon.
type handBackTeam struct {
	source, taker testserver.TaskWorkflowRig
	team          string
}

func newHandBackTeam(t *testing.T, source testserver.TaskWorkflowRig) handBackTeam {
	t.Helper()
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	return handBackTeam{source: source, taker: taker, team: team}
}

func (h handBackTeam) take(t *testing.T, task string) string {
	t.Helper()
	body := apitest.OutsideTaskTakeBody(h.taker.Issue.Key, h.team, h.source.Revision(t, task), "acme/source", "implementer")
	return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task,
		h.source.Call(t, http.MethodPost, "/tasks/"+task+"/take", h.taker.Daemon, body), http.StatusOK)).Attempt
}

func (h handBackTeam) confirm(t *testing.T, attempt, session string) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the launch of "+attempt, h.source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", h.taker.Daemon,
		map[string]any{"team_run": h.team, "session": session, "binding_id": binding,
			"readiness_revision": h.source.LaunchRevision(t, attempt)}), http.StatusOK)
	return binding
}

func (h handBackTeam) notStarted(t *testing.T, attempt, binding string) {
	t.Helper()
	apitest.WantStatus(t, "record that the launch of "+attempt+" never started", h.source.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1/execution", h.taker.Daemon, report.LaunchExecution{TeamRun: h.team, BindingID: binding,
			ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: time.Now()}}), http.StatusOK)
}

// reserved takes task and records that its one launch, which the team reserved, never started.
func (h handBackTeam) reserved(t *testing.T, task string) (attempt, binding string) {
	t.Helper()
	attempt = h.take(t, task)
	binding = h.confirm(t, attempt, "")
	h.notStarted(t, attempt, binding)
	return attempt, binding
}

func (h handBackTeam) handBack(t *testing.T, task string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return h.source.Call(t, http.MethodPost, "/tasks/"+task+"/release/open", h.taker.Daemon, body)
}

// held fails the test unless attempt still holds task, open, with its launch not retired.
func (h handBackTeam) held(t *testing.T, task, attempt string) workflowstore.TaskSlot {
	t.Helper()
	workflow := testserver.ReadDependencyWorkflow(t, h.source).TaskWorkflow
	slot := apitest.TaskSlotIn(t, *workflow, task)
	launches := apitest.TaskAttemptIn(t, *workflow, attempt).Launches
	if slot.Attempt != attempt || slot.ClosedAt != nil || len(launches) > 0 && launches[0].Retired {
		t.Fatalf("a refused hand back changed %s: slot %+v, launches %+v", task, slot, launches)
	}
	return slot
}

func TestOutsideTaskHandbackGivesTheUnstartedTaskBackWithoutAClose(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "unconfirmed", "role": "implementer"},
		map[string]any{"id": "started", "role": "implementer"}, map[string]any{"id": "unended", "role": "implementer"},
		map[string]any{"id": "closed", "role": "implementer"})
	h := newHandBackTeam(t, source)
	team := h.team
	closes := slotCloses(t, source, source.Issue.Key)
	handback := func(attempt string, launch int64, binding, release string) map[string]any {
		return handBackBody(team, attempt, launch, binding, release)
	}

	work, binding := h.reserved(t, "work")
	release := uuid.NewString()
	for _, arm := range []struct {
		name string
		body map[string]any
	}{
		{"another attempt", handback(uuid.NewString(), 1, binding, release)},
		{"another launch", handback(work, 2, binding, release)},
		{"another binding", handback(work, 1, uuid.NewString(), release)},
	} {
		apitest.RequireRefused(t, h.handBack(t, "work", arm.body), http.StatusConflict, "TASK_HANDBACK_MISMATCH")
		h.held(t, "work", work)
	}
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, "/tasks/work/release/open", testserver.TourPerson("alice"),
		handback(work, 1, binding, release)), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	h.held(t, "work", work)

	given := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "give the unstarted task back",
		h.handBack(t, "work", handback(work, 1, binding, release)), http.StatusOK))
	if given.ClosedAt != nil || given.ReleaseID != release || len(given.Launches) != 1 ||
		given.Launches[0] != (workflowstore.LaunchEnd{Attempt: work, Number: 1}) {
		t.Fatalf("hand back = %+v, want the open release %s naming launch 1 of %s", given, release, work)
	}
	replayed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "retry the hand back after losing its answer",
		h.handBack(t, "work", handback(work, 1, binding, release)), http.StatusOK))
	if replayed.ClosedAt != nil || replayed.ReleaseID != release {
		t.Fatalf("replayed hand back = %+v, want the same open release %s", replayed, release)
	}
	workflow := testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
	slot := apitest.TaskSlotIn(t, *workflow, "work")
	launches := apitest.TaskAttemptIn(t, *workflow, work).Launches
	if slot.Attempt != "" || slot.ClosedAt != nil || slot.ReleaseID != release || !slot.Ready ||
		len(launches) != 1 || !launches[0].Retired {
		t.Fatalf("after the hand back: slot %+v, launches %+v, want a ready open slot under %s and a retired launch", slot, launches, release)
	}

	unconfirmed := h.take(t, "unconfirmed")
	apitest.WantStatus(t, "give back a task whose launch Dispatch never received, with no binding to compare",
		h.handBack(t, "unconfirmed", handback(unconfirmed, 1, uuid.NewString(), uuid.NewString())), http.StatusOK)
	if slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "unconfirmed"); slot.Attempt != "" || slot.ClosedAt != nil {
		t.Fatalf("the unconfirmed task was not given back open: %+v", slot)
	}

	started := h.take(t, "started")
	startedBinding := h.confirm(t, started, h.taker.Worker(t, "session-started-worker").Token)
	apitest.RequireRefused(t, h.handBack(t, "started", handback(started, 1, startedBinding, uuid.NewString())),
		http.StatusConflict, "TASK_HANDBACK_MISMATCH")
	h.held(t, "started", started)
	unended := h.take(t, "unended")
	unendedBinding := h.confirm(t, unended, "")
	apitest.RequireRefused(t, h.handBack(t, "unended", handback(unended, 1, unendedBinding, uuid.NewString())),
		http.StatusConflict, "TASK_HANDBACK_MISMATCH")
	h.held(t, "unended", unended)

	if got := closedSlots(t, source, closes); len(got) != 0 {
		t.Fatalf("Dispatch wrote a closed state for %v; a hand back never closes a task", got)
	}
	// The record of closes can see one: a close of another task is recorded.
	closedTask := h.take(t, "closed")
	apitest.WantStatus(t, "close another task", source.Call(t, http.MethodPost, "/tasks/closed/release/close", h.taker.Daemon,
		map[string]any{"team_run": team, "attempt": closedTask}), http.StatusOK)
	if got := closedSlots(t, source, closes); len(got) != 1 {
		t.Fatalf("the record of slot closes holds %v after one close, want one row", got)
	}
}

// TestAPersonAndTheIssuesOwnDaemonAreRefusedTheHandBackAndStillOpenTheirTasks sends the hand-back
// act as a signed-in person and as the source issue's own daemon, while an outside team holds the
// task. Only the executing team's daemon may ask for the act: the person gets RUN_REPORT_FORBIDDEN,
// and the issue's own daemon, which does not prove the team's project, gets RUN_REPORT_CONFLICT.
// Neither changes the held task. The act takes no ended launch and no verified stop. Each of the two
// callers still opens, with the same route, a task that it closed while no team held it.
func TestAPersonAndTheIssuesOwnDaemonAreRefusedTheHandBackAndStillOpenTheirTasks(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "by-person", "role": "implementer"},
		map[string]any{"id": "by-daemon", "role": "implementer"})
	h := newHandBackTeam(t, source)
	work, binding := h.reserved(t, "work")
	act := handBackBody(h.team, work, 1, binding, uuid.NewString())
	person := testserver.TourPerson("alice")
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, "/tasks/work/release/open", person, act), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	h.held(t, "work", work)
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, "/tasks/work/release/open", source.Daemon, act), http.StatusConflict, "RUN_REPORT_CONFLICT")
	h.held(t, "work", work)
	for name, change := range map[string]func(map[string]any){
		"an ended launch": func(body map[string]any) {
			body["ended"] = []any{map[string]any{"attempt": work, "number": 1, "binding_id": binding}}
		},
		"a verified stop":    func(body map[string]any) { body["verified_team_stop"] = true },
		"launch 0":           func(body map[string]any) { body["hand_back"].(map[string]any)["launch"] = 0 },
		"no team run":        func(body map[string]any) { delete(body, "team_run") },
		"a binding not UUID": func(body map[string]any) { body["hand_back"].(map[string]any)["binding_id"] = "binding" },
	} {
		body := handBackBody(h.team, work, 1, binding, uuid.NewString())
		change(body)
		response := h.handBack(t, "work", body)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("the hand back with %s answered %d %s, want 400", name, response.Code, response.Body.String())
		}
		h.held(t, "work", work)
	}

	for _, opener := range []struct {
		task string
		as   testserver.TourCaller
	}{{"by-person", person}, {"by-daemon", source.Daemon}} {
		slot := url.PathEscape(apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, opener.task).Key)
		closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the untaken "+opener.task,
			source.Call(t, http.MethodPost, "/tasks/"+slot+"/release/close", opener.as, map[string]any{}), http.StatusOK))
		opened := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "open the untaken "+opener.task,
			source.Call(t, http.MethodPost, "/tasks/"+slot+"/release/open", opener.as, map[string]any{"release_id": closed.ReleaseID, "ended": []any{}}), http.StatusOK))
		if got := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, opener.task); closed.ClosedAt == nil ||
			opened.ClosedAt != nil || opened.ReleaseID != closed.ReleaseID || got.ClosedAt != nil || got.Attempt != "" {
			t.Fatalf("%s: close %+v, open %+v, slot %+v, want the task closed and then open again", opener.task, closed, opened, got)
		}
	}
}

// TestTheHandBackNeverAnswersAConflictWhileTheTeamHoldsTheTask holds the answers a Dispatch that
// runs the act gives the team that holds the task, where the team's daemon reads RUN_REPORT_CONFLICT
// as a Dispatch that predates the act and closes the task. A task its plan cancelled, which the team
// still holds, is no longer a task of the plan: the act and the team's close, each sent to the
// slot's key as the daemon sends them, answer RUN_REPORT_NOT_FOUND and write nothing. A release
// that commits while the act waits for the issue's lock is seen by the act: either the close came
// first and the act answers TASK_HANDBACK_MISMATCH, or the act came first and gave the task back.
// TestOutsideTaskHandbackGivesTheUnstartedTaskBackWithoutAClose holds the other held states, each
// with its exact answer.
func TestTheHandBackNeverAnswersAConflictWhileTheTeamHoldsTheTask(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	keep, raced := map[string]any{"id": "keep", "role": "implementer"}, map[string]any{"id": "raced", "role": "implementer"}
	source.SetPlan(t, keep, raced, map[string]any{"id": "cancelled", "role": "implementer"})
	h := newHandBackTeam(t, source)

	cancelled, binding := h.reserved(t, "cancelled")
	apitest.WantStatus(t, "cancel the held task with a plan that leaves it out", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
		map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{keep, raced}}), http.StatusOK)
	slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "cancelled")
	if !slot.Cancelled || slot.Attempt != cancelled {
		t.Fatalf("the plan did not cancel the held task: %+v", slot)
	}
	key := url.PathEscape(slot.Key)
	apitest.RequireRefused(t, h.handBack(t, key, handBackBody(h.team, cancelled, 1, binding, uuid.NewString())),
		http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, "/tasks/"+key+"/release/close", h.taker.Daemon,
		map[string]any{"team_run": h.team, "attempt": cancelled}), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	if after := h.held(t, "cancelled", cancelled); !after.Cancelled || after.ReleaseID != "" {
		t.Fatalf("the refused hand back of the cancelled task changed it: %+v", after)
	}

	attempt, binding := h.reserved(t, "raced")
	holding, err := source.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holding.Rollback(context.Background()) })
	if err := store.LockOwners(t.Context(), holding, store.IssueOwner(source.Issue.Key)); err != nil {
		t.Fatal(err)
	}
	send := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- source.Serve(request) }()
		return answered
	}
	closing := send(source.RequestFor(t, http.MethodPost, "/tasks/raced/release/close", h.taker.Daemon, map[string]any{"team_run": h.team, "attempt": attempt}))
	apitest.AwaitLockWaiters(t, source.Database, 1)
	release := uuid.NewString()
	acting := send(source.RequestFor(t, http.MethodPost, "/tasks/raced/release/open", h.taker.Daemon, handBackBody(h.team, attempt, 1, binding, release)))
	if answer, early := storetest.AwaitWriterInMemory(t, source.Database, "the hand back behind the close", acting); early {
		t.Fatalf("the hand back answered %d %s while another transaction held the issue", answer.Code, answer.Body)
	}
	if err := holding.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	closed, acted := apitest.AwaitAnswer(t, closing, "the close"), apitest.AwaitAnswer(t, acting, "the hand back")
	slot = apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "raced")
	switch {
	case closed.Code == http.StatusOK:
		apitest.RequireRefused(t, acted, http.StatusConflict, "TASK_HANDBACK_MISMATCH")
		if slot.ClosedAt == nil || slot.Attempt != attempt {
			t.Fatalf("the close came first, and the task is %+v, want it closed and held by %s", slot, attempt)
		}
	case acted.Code == http.StatusOK:
		apitest.RequireRefused(t, closed, http.StatusConflict, "RUN_REPORT_CONFLICT")
		if slot.ClosedAt != nil || slot.Attempt != "" || slot.ReleaseID != release {
			t.Fatalf("the hand back came first, and the task is %+v, want it open under %s", slot, release)
		}
	default:
		t.Fatalf("the concurrent close answered %d %s and the hand back %d %s; want one of them to win",
			closed.Code, closed.Body.String(), acted.Code, acted.Body.String())
	}
}

// TestADispatchThatIgnoresTheHandBackAnswersAConflictAndOpensOnlyWhatTheTeamWouldOpen sends the act's
// body without hand_back, as a Dispatch that predates the act reads it: that Dispatch ignores an
// undeclared member. For a task the team holds open, the plain open answers RUN_REPORT_CONFLICT and
// changes nothing, which the team's daemon reads as that Dispatch and closes the task instead under
// the same release. A late copy of the act after that close opens the task only where Dispatch holds
// no launch of it, which is the open the team's daemon sends next; where Dispatch holds the reserved
// launch, the empty end proof does not match and the task stays closed.
func TestADispatchThatIgnoresTheHandBackAnswersAConflictAndOpensOnlyWhatTheTeamWouldOpen(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "unconfirmed", "role": "implementer"}, map[string]any{"id": "reserved", "role": "implementer"})
	h := newHandBackTeam(t, source)
	for _, tc := range []struct {
		task  string
		opens bool
	}{{"unconfirmed", true}, {"reserved", false}} {
		attempt := h.take(t, tc.task)
		if tc.task == "reserved" {
			h.notStarted(t, attempt, h.confirm(t, attempt, ""))
		}
		release := uuid.NewString()
		plain := map[string]any{"team_run": h.team, "release_id": release, "ended": []any{}}
		apitest.RequireRefused(t, h.handBack(t, tc.task, plain), http.StatusConflict, "RUN_REPORT_CONFLICT")
		h.held(t, tc.task, attempt)
		apitest.WantStatus(t, "close "+tc.task+" under the release", source.Call(t, http.MethodPost, "/tasks/"+tc.task+"/release/close", h.taker.Daemon,
			map[string]any{"team_run": h.team, "attempt": attempt, "release_id": release}), http.StatusOK)
		late := h.handBack(t, tc.task, plain)
		slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, tc.task)
		switch {
		case tc.opens && (late.Code != http.StatusOK || slot.ClosedAt != nil || slot.Attempt != "" || slot.ReleaseID != release):
			t.Fatalf("%s: the late plain open answered %d %s and left %+v, want the task open under %s", tc.task, late.Code, late.Body.String(), slot, release)
		case !tc.opens:
			apitest.RequireRefused(t, late, http.StatusConflict, "RUN_REPORT_CONFLICT")
			if slot.ClosedAt == nil || slot.Attempt != attempt {
				t.Fatalf("%s: the refused late plain open left %+v, want it closed and held by %s", tc.task, slot, attempt)
			}
		}
	}
}

// TestAHandbackOfAnOutsideTaskWaitsForItsRetiredPredecessorsEnd drives an outside team's hand back
// of an unstarted task through the real route while a retired launch of the same team's grant has
// no recorded execution end. After a failed review the team takes the task back, which gives it a
// same-grant replacement, and the team retires the original worker without recording that it
// stopped, so that worker may still run. The
// team reserves the replacement's one launch and records that it never started: the state the
// daemon gives back, which the daemon's own test answers only from a fake Dispatch. Dispatch must
// refuse with TASK_HANDBACK_MISMATCH and write nothing, because a slot open for a fresh take beside
// a worker that may still run lets two workers hold one task. Once the predecessor's exact end is
// recorded, the same hand back gives the task back open.
func TestAHandbackOfAnOutsideTaskWaitsForItsRetiredPredecessorsEnd(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), apitest.SettlementRepo)
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	take := func(task, role string) string {
		t.Helper()
		return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the outside "+task, source.Call(t, http.MethodPost, "/tasks/"+task+"/take",
			taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, task), apitest.SettlementRepo, role)), http.StatusOK)).Attempt
	}
	confirm := func(attempt string, worker testserver.TourCaller) string {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the outside attempt", source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"readiness_revision": source.LaunchRevision(t, attempt),
		}), http.StatusOK)
		return binding
	}
	work := take("work", "implementer")
	worker := taker.Worker(t, "session-handback-retired-producer")
	binding := confirm(work, worker)
	produced := source.ReportFor(t, work, binding, worker, report.Facts{Summary: "Produced the input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	review := take("review", "reviewer")
	reviewer := taker.Worker(t, "session-handback-retired-reviewer")
	failed := source.ReportFor(t, review, confirm(review, reviewer), reviewer,
		report.Facts{Summary: "The input needs a correction", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	source.TaskWorkflowRig.TakeReturnedAs(t, taker.Daemon, "work", "session-architect", produced, []string{failed.ID})
	workflow := source.Workflow(t)
	next := apitest.TaskAttemptIn(t, workflow, apitest.TaskSlotIn(t, workflow, "work").Attempt)
	if next.ID == work || next.Previous != work || next.TeamRun != team || next.TeamIssue != taker.Issue.Key {
		t.Fatalf("failed review did not create a same-grant replacement: %+v", next)
	}
	apitest.WantStatus(t, "retire the original outside worker without recording its end", source.Call(t, http.MethodDelete,
		"/runs/"+work+"/launches/1?cancel=true", taker.Daemon, nil), http.StatusOK)
	reserved := uuid.NewString()
	apitest.WantStatus(t, "reserve the replacement's launch before a worker registers", source.Call(t, http.MethodPut,
		"/runs/"+next.ID+"/launches/1", taker.Daemon, map[string]any{
			"team_run": team, "binding_id": reserved, "readiness_revision": source.LaunchRevision(t, next.ID),
		}), http.StatusOK)
	apitest.WantStatus(t, "record that the replacement's launch never started", source.Call(t, http.MethodPut,
		"/runs/"+next.ID+"/launches/1/execution", taker.Daemon, report.LaunchExecution{TeamRun: team, BindingID: reserved,
			ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: time.Now()}}), http.StatusOK)
	release := uuid.NewString()
	handback := handBackBody(team, next.ID, 1, reserved, release)
	call := func() *httptest.ResponseRecorder {
		t.Helper()
		return source.Call(t, http.MethodPost, "/tasks/work/release/open", taker.Daemon, handback)
	}

	apitest.RequireRefused(t, call(), http.StatusConflict, "TASK_HANDBACK_MISMATCH")
	workflow = source.Workflow(t)
	slot := apitest.TaskSlotIn(t, workflow, "work")
	prior := apitest.TaskAttemptIn(t, workflow, work).Launches
	launches := apitest.TaskAttemptIn(t, workflow, next.ID).Launches
	if slot.Attempt != next.ID || slot.ClosedAt != nil || slot.ReleaseID != "" || slot.Ready ||
		len(launches) != 1 || launches[0].Retired || len(prior) != 1 || !prior[0].Retired || prior[0].ScopeEndedAt != nil {
		t.Fatalf("a refused hand back changed custody: slot %+v, replacement launches %+v, predecessor launches %+v", slot, launches, prior)
	}

	apitest.WantStatus(t, "record the predecessor's exact execution end", source.Call(t, http.MethodPut,
		"/runs/"+work+"/launches/1/execution", taker.Daemon, stoppedOutsideExecution(team, binding, worker.Token, time.Now())), http.StatusOK)
	given := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the same hand back gives the task back after the predecessor's end",
		call(), http.StatusOK))
	if given.ClosedAt != nil || given.ReleaseID != release || len(given.Launches) != 1 ||
		given.Launches[0] != (workflowstore.LaunchEnd{Attempt: next.ID, Number: 1}) {
		t.Fatalf("hand back = %+v, want the open release %s naming launch 1 of %s", given, release, next.ID)
	}
	workflow = source.Workflow(t)
	slot = apitest.TaskSlotIn(t, workflow, "work")
	launches = apitest.TaskAttemptIn(t, workflow, next.ID).Launches
	if slot.Attempt != "" || slot.ClosedAt != nil || slot.ReleaseID != release || !slot.Ready ||
		len(launches) != 1 || !launches[0].Retired {
		t.Fatalf("after the hand back: slot %+v, launches %+v, want a ready open slot under %s and a retired launch", slot, launches, release)
	}
}
