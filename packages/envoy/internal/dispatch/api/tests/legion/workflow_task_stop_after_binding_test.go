//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAStopAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueResumes holds a native task's
// bound launch across a person's stop and resume of its issue. After the resume, the issue's
// last lifecycle event no longer stops work, the binding keeps its cutoff, and the attempt names
// no team issue, so the team check passes as it did before the stop. Only the stop that came
// after the binding is left to refuse the launch, and it does: the bound worker cannot receive
// that launch, and the refusal changes no slot, attempt or launch row.
func TestAStopAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueResumes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	attempt := rig.Take(t, "work", team)
	rig.Confirm(t, attempt, team, worker)
	path := "/runs/" + attempt + "/launches/1?task=work"
	apitest.WantStatus(t, "the bound worker receives its launch before the stop", rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)

	ctx, pool, issue := t.Context(), rig.Database.Pool, rig.Issue.Key
	var teamIssue string
	if err := pool.QueryRow(ctx, `select coalesce(task->>'team_issue', '') from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, attempt).Scan(&teamIssue); err != nil || teamIssue != "" {
		t.Fatalf("the native attempt names team issue %q (%v), want none: the team check would then read the team's own status", teamIssue, err)
	}

	apitest.SetIssueStatus(t, rig.Handler, issue, "backlog")
	apitest.SetIssueStatus(t, rig.Handler, issue, "todo")

	var cutoff *int64
	var stoppedAfter, resumed bool
	if err := pool.QueryRow(ctx, `select l.team_lifecycle_event_id,
			exists (select 1 from workflow_task_issue_lifecycle e
				where e.issue_key = $1 and e.stops_work and e.id > l.team_lifecycle_event_id),
			coalesce((select not e.stops_work from workflow_task_issue_lifecycle e
				where e.issue_key = $1 order by e.seq desc limit 1), false)
		from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
		issue, attempt).Scan(&cutoff, &stoppedAfter, &resumed); err != nil {
		t.Fatalf("read the launch's lifecycle cutoff: %v", err)
	}
	if cutoff == nil || !stoppedAfter || !resumed {
		t.Fatalf("premise: cutoff %v, a stop after it %t, the last lifecycle event resumes work %t; want a cutoff, a stop after it and a resume",
			cutoff, stoppedAfter, resumed)
	}
	var held, open bool
	var attempts, launches int
	if err := pool.QueryRow(ctx, `select s.closed_at is null and not s.cancelled,
			(select not l.retired from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1),
			(select count(*) from workflow_task_attempts a where a.issue_key = $1),
			(select count(*) from workflow_run_launches l where l.issue_key = $1)
		from workflow_task_slots s where s.issue_key = $1 and s.attempt = $2::uuid`, issue, attempt).Scan(&held, &open, &attempts, &launches); err != nil ||
		!held || !open || attempts != 1 || launches != 1 {
		t.Fatalf("premise: after the stop and resume the slot is held %t, the launch is open %t, %d attempts and %d launches (%v); "+
			"want the one held attempt and its one open launch", held, open, attempts, launches, err)
	}

	before := issueTaskRows(t, rig)
	refused := apitest.WantStatus(t, "the bound worker cannot receive a launch its issue stopped after binding",
		rig.Call(t, http.MethodGet, path, worker, nil), http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, refused); code != apicode.RunReportConflict.Name() {
		t.Fatalf("the launch after the stop was refused with %q, want %s", code, apicode.RunReportConflict.Name())
	}
	if after := issueTaskRows(t, rig); after != before {
		t.Fatalf("the refused launch changed task rows:\nbefore %v\nafter  %v", before, after)
	}
}

// TestACancelledCloseAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueReopens holds a native
// task's bound launch across a cancelled close of its issue and a reopen. The managing parent's
// architect closes the issue with a reason, a cancellation that is no fold, so the attempt is not
// revoked and the slot keeps it. A person then reopens the issue to testing, a move that writes no
// lifecycle row. After the reopen the issue is open, no lifecycle row but the cancelled close stops
// work, the binding keeps its cutoff below that close, and the attempt names no team issue. Only
// the cancelled close that came after the binding is left to refuse the launch, and it does: the
// bound worker cannot receive that launch, and the refusal changes no slot, attempt or launch row.
func TestACancelledCloseAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueReopens(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	ctx, pool, issue := t.Context(), rig.Database.Pool, rig.Issue.Key
	person := testserver.TourPerson("alice")
	parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the Legion parent",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(issue), "title": "The parent manages the work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "attach the issue to its parent", rig.Call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Key, "status": "testing"}), http.StatusOK)
	architect := rig.Worker(t, "session-parent-cancel-architect")
	parentRig := rig
	parentRig.Issue = parent
	apitest.WantStatus(t, "the daemon publishes the parent's proven architect", parentRig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
		map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)

	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-cancelled-close-worker")
	attempt := rig.Take(t, "work", team)
	rig.Confirm(t, attempt, team, worker)
	path := "/runs/" + attempt + "/launches/1?task=work"
	apitest.WantStatus(t, "the bound worker receives its launch before the close", rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
	var teamIssue string
	if err := pool.QueryRow(ctx, `select coalesce(task->>'team_issue', '') from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, attempt).Scan(&teamIssue); err != nil || teamIssue != "" {
		t.Fatalf("the native attempt names team issue %q (%v), want none: the team check would then read the team's own status", teamIssue, err)
	}

	apitest.WantStatus(t, "the parent's architect cancels the issue with a reason", rig.Call(t, http.MethodPost, "/close", architect, map[string]any{
		"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, issue),
		"reason": "The parent no longer wants this work.",
	}), http.StatusOK)
	closed := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close", rig.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
	if closed.State != "closed" || closed.Disposition == nil || *closed.Disposition != model.IssueCloseCancelled || closed.FoldedInto != "" {
		t.Fatalf("premise: the close recorded %+v, want a cancellation that is no fold", closed)
	}
	apitest.WantStatus(t, "a person reopens the issue", rig.Call(t, http.MethodPatch, "", person, map[string]any{"status": "testing"}), http.StatusOK)

	var cutoff *int64
	var open, cancelledAfter, otherStopAfter, unstopped bool
	if err := pool.QueryRow(ctx, `with lifecycle as (
			select id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $1
			union all
			select id, seq, true from events where issue_key = $1 and type = 'issue.stopped'
		)
		select l.team_lifecycle_event_id,
			(select i.closed_at is null from issues i where i.key = $1),
			exists (select 1 from events e where e.issue_key = $1 and e.type = 'issue.closed'
				and e.payload #>> '{close,disposition}' = 'cancelled' and e.id > l.team_lifecycle_event_id),
			exists (select 1 from lifecycle where stops_work and id > l.team_lifecycle_event_id),
			coalesce((select not stops_work from lifecycle order by seq desc limit 1), true)
		from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
		issue, attempt).Scan(&cutoff, &open, &cancelledAfter, &otherStopAfter, &unstopped); err != nil {
		t.Fatalf("read the launch's lifecycle cutoff: %v", err)
	}
	if cutoff == nil || !open || !cancelledAfter || otherStopAfter || !unstopped {
		t.Fatalf("premise: cutoff %v, the issue open %t, a cancelled close after the cutoff %t, another stop after it %t, "+
			"no lifecycle row but the cancelled close stops work %t; want a cutoff, an open issue, the cancelled close after the cutoff, "+
			"no other stop after it and no other row that stops work", cutoff, open, cancelledAfter, otherStopAfter, unstopped)
	}
	var held, launchOpen, revoked bool
	var attempts, launches int
	if err := pool.QueryRow(ctx, `select s.closed_at is null and not s.cancelled,
			(select not l.retired from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1),
			(select a.task->'revoked_by_fold' is not distinct from 'true'::jsonb from workflow_task_attempts a
				where a.issue_key = $1 and a.id = $2::uuid),
			(select count(*) from workflow_task_attempts a where a.issue_key = $1),
			(select count(*) from workflow_run_launches l where l.issue_key = $1)
		from workflow_task_slots s where s.issue_key = $1 and s.attempt = $2::uuid`, issue, attempt).Scan(&held, &launchOpen, &revoked, &attempts, &launches); err != nil ||
		!held || !launchOpen || revoked || attempts != 1 || launches != 1 {
		t.Fatalf("premise: after the cancelled close and reopen the slot is held %t, the launch is open %t, the attempt is revoked %t, "+
			"%d attempts and %d launches (%v); want the one held, unrevoked attempt and its one open launch", held, launchOpen, revoked, attempts, launches, err)
	}

	before := issueTaskRows(t, rig)
	refused := apitest.WantStatus(t, "the bound worker cannot receive a launch its issue cancelled after binding",
		rig.Call(t, http.MethodGet, path, worker, nil), http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, refused); code != apicode.RunReportConflict.Name() {
		t.Fatalf("the launch after the cancelled close was refused with %q, want %s", code, apicode.RunReportConflict.Name())
	}
	if after := issueTaskRows(t, rig); after != before {
		t.Fatalf("the refused launch changed task rows:\nbefore %v\nafter  %v", before, after)
	}
}

func issueTaskRows(t *testing.T, rig testserver.TaskWorkflowRig) [3]string {
	t.Helper()
	var got [3]string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		coalesce((select jsonb_agg(to_jsonb(s) order by to_jsonb(s)::text) from workflow_task_slots s where s.issue_key = $1), '[]')::text,
		coalesce((select jsonb_agg(to_jsonb(a) order by to_jsonb(a)::text) from workflow_task_attempts a where a.issue_key = $1), '[]')::text,
		coalesce((select jsonb_agg(to_jsonb(l) order by to_jsonb(l)::text) from workflow_run_launches l where l.issue_key = $1), '[]')::text`,
		rig.Issue.Key).Scan(&got[0], &got[1], &got[2]); err != nil {
		t.Fatalf("read the issue's slot, attempt and launch rows: %v", err)
	}
	return got
}
