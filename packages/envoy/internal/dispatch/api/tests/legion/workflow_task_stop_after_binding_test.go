//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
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

	rows := func() [3]string {
		t.Helper()
		var got [3]string
		if err := pool.QueryRow(ctx, `select
			coalesce((select jsonb_agg(to_jsonb(s) order by to_jsonb(s)::text) from workflow_task_slots s where s.issue_key = $1), '[]')::text,
			coalesce((select jsonb_agg(to_jsonb(a) order by to_jsonb(a)::text) from workflow_task_attempts a where a.issue_key = $1), '[]')::text,
			coalesce((select jsonb_agg(to_jsonb(l) order by to_jsonb(l)::text) from workflow_run_launches l where l.issue_key = $1), '[]')::text`,
			issue).Scan(&got[0], &got[1], &got[2]); err != nil {
			t.Fatalf("read the issue's slot, attempt and launch rows: %v", err)
		}
		return got
	}
	before := rows()
	refused := apitest.WantStatus(t, "the bound worker cannot receive a launch its issue stopped after binding",
		rig.Call(t, http.MethodGet, path, worker, nil), http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, refused); code != apicode.RunReportConflict.Name() {
		t.Fatalf("the launch after the stop was refused with %q, want %s", code, apicode.RunReportConflict.Name())
	}
	if after := rows(); after != before {
		t.Fatalf("the refused launch changed task rows:\nbefore %v\nafter  %v", before, after)
	}
}
