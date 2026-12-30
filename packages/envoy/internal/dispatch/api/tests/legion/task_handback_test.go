//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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

func TestOutsideTaskHandbackGivesTheUnstartedTaskBackWithoutAClose(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "unconfirmed", "role": "implementer"},
		map[string]any{"id": "started", "role": "implementer"}, map[string]any{"id": "unended", "role": "implementer"},
		map[string]any{"id": "closed", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	closes := slotCloses(t, source, source.Issue.Key)
	take := func(task string) string {
		t.Helper()
		body := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, task), "acme/source", "implementer")
		return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task,
			source.Call(t, http.MethodPost, "/tasks/"+task+"/take", taker.Daemon, body), http.StatusOK)).Attempt
	}
	confirm := func(attempt, session string) string {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the launch of "+attempt, source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", taker.Daemon,
			map[string]any{"team_run": team, "session": session, "binding_id": binding,
				"readiness_revision": source.LaunchRevision(t, attempt)}), http.StatusOK)
		return binding
	}
	notStarted := func(attempt, binding string) {
		t.Helper()
		apitest.WantStatus(t, "record that the launch of "+attempt+" never started", source.Call(t, http.MethodPut,
			"/runs/"+attempt+"/launches/1/execution", taker.Daemon, report.LaunchExecution{TeamRun: team, BindingID: binding,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: time.Now()}}), http.StatusOK)
	}
	handback := func(attempt string, launch int64, binding, release string) map[string]any {
		return map[string]any{"team_run": team, "attempt": attempt, "launch": launch, "binding_id": binding, "release_id": release}
	}
	call := func(task string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return source.Call(t, http.MethodPost, "/tasks/"+task+"/release/handback", taker.Daemon, body)
	}
	held := func(task, attempt string) {
		t.Helper()
		workflow := testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
		slot := apitest.TaskSlotIn(t, *workflow, task)
		launches := apitest.TaskAttemptIn(t, *workflow, attempt).Launches
		if slot.Attempt != attempt || slot.ClosedAt != nil || len(launches) > 0 && launches[0].Retired {
			t.Fatalf("a refused hand back changed %s: slot %+v, launches %+v", task, slot, launches)
		}
	}

	work := take("work")
	binding := confirm(work, "")
	notStarted(work, binding)
	release := uuid.NewString()
	for _, arm := range []struct {
		name string
		body map[string]any
	}{
		{"another attempt", handback(uuid.NewString(), 1, binding, release)},
		{"another launch", handback(work, 2, binding, release)},
		{"another binding", handback(work, 1, uuid.NewString(), release)},
	} {
		apitest.RequireRefused(t, call("work", arm.body), http.StatusConflict, "TASK_HANDBACK_MISMATCH")
		held("work", work)
	}
	apitest.WantStatus(t, "a person cannot give the task back", source.Call(t, http.MethodPost, "/tasks/work/release/handback",
		testserver.TourPerson("alice"), handback(work, 1, binding, release)), http.StatusForbidden)
	held("work", work)

	given := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "give the unstarted task back",
		call("work", handback(work, 1, binding, release)), http.StatusOK))
	if given.ClosedAt != nil || given.ReleaseID != release || len(given.Launches) != 1 ||
		given.Launches[0] != (workflowstore.LaunchEnd{Attempt: work, Number: 1}) {
		t.Fatalf("hand back = %+v, want the open release %s naming launch 1 of %s", given, release, work)
	}
	replayed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "retry the hand back after losing its answer",
		call("work", handback(work, 1, binding, release)), http.StatusOK))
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

	unconfirmed := take("unconfirmed")
	apitest.WantStatus(t, "give back a task whose launch Dispatch never received, with no binding to compare",
		call("unconfirmed", handback(unconfirmed, 1, uuid.NewString(), uuid.NewString())), http.StatusOK)
	if slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "unconfirmed"); slot.Attempt != "" || slot.ClosedAt != nil {
		t.Fatalf("the unconfirmed task was not given back open: %+v", slot)
	}

	started := take("started")
	startedBinding := confirm(started, taker.Worker(t, "session-started-worker").Token)
	apitest.RequireRefused(t, call("started", handback(started, 1, startedBinding, uuid.NewString())),
		http.StatusConflict, "TASK_HANDBACK_MISMATCH")
	held("started", started)
	unended := take("unended")
	unendedBinding := confirm(unended, "")
	apitest.RequireRefused(t, call("unended", handback(unended, 1, unendedBinding, uuid.NewString())),
		http.StatusConflict, "TASK_HANDBACK_MISMATCH")
	held("unended", unended)

	if got := closedSlots(t, source, closes); len(got) != 0 {
		t.Fatalf("Dispatch wrote a closed state for %v; a hand back never closes a task", got)
	}
	// The record of closes can see one: a close of another task is recorded.
	closedTask := take("closed")
	apitest.WantStatus(t, "close another task", source.Call(t, http.MethodPost, "/tasks/closed/release/close", taker.Daemon,
		map[string]any{"team_run": team, "attempt": closedTask}), http.StatusOK)
	if got := closedSlots(t, source, closes); len(got) != 1 {
		t.Fatalf("the record of slot closes holds %v after one close, want one row", got)
	}
}

// TestAHandbackOfAnOutsideTaskWaitsForItsRetiredPredecessorsEnd drives an outside team's hand back
// of an unstarted task through the real route while a retired launch of the same team's grant has
// no recorded execution end. A failed review gives the team a same-grant replacement, and the team
// retires the original worker without recording that it stopped, so that worker may still run. The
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
	source.ReportFor(t, work, binding, worker, report.Facts{Summary: "Produced the input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	review := take("review", "reviewer")
	reviewer := taker.Worker(t, "session-handback-retired-reviewer")
	source.ReportFor(t, review, confirm(review, reviewer), reviewer,
		report.Facts{Summary: "The input needs a correction", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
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
	handback := map[string]any{"team_run": team, "attempt": next.ID, "launch": 1, "binding_id": reserved, "release_id": release}
	call := func() *httptest.ResponseRecorder {
		t.Helper()
		return source.Call(t, http.MethodPost, "/tasks/work/release/handback", taker.Daemon, handback)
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
