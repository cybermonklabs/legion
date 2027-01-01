//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func windowExec(t *testing.T, q *store.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func requireFinishedTaskWindowPlanWork(t *testing.T, q *store.Pool, statement explaintest.Statement, limits map[string]float64) {
	t.Helper()
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, t.Context(), q, statement, mode, "json")
		total := make(map[string]float64)
		for _, scan := range explaintest.ScanReads(t, plan) {
			total[scan.Relation] += scan.RowsRead
		}
		for relation, limit := range limits {
			t.Logf("%s examined %.0f rows of %s", mode, total[relation], relation)
			if total[relation] == 0 || total[relation] > limit {
				t.Errorf("%s read %.0f rows of %s, want a nonempty read of at most %.0f rows:\n%s",
					mode, total[relation], relation, limit, explaintest.Outline(t, plan))
			}
		}
	}
}

func TestFinishedTaskWindowBoundsSparseAndHiddenProjects(t *testing.T) {
	q := seedWindowProject(t)
	t.Run("recent issues have no tasks", func(t *testing.T) {
		checkProjectWindowWork(t, q, *model.ServerViewer, true)
	})
	t.Run("recent tasks belong to a hidden team", func(t *testing.T) {
		seedWindowSlots(t, q, true)
		var hidden int
		if err := q.QueryRow(t.Context(), `select count(distinct issue_key)
			from workflow_task_attempts where team_project = 'HIDE'`).Scan(&hidden); err != nil || hidden != 9850 {
			t.Fatalf("fixture has %d recent issues with hidden tasks, want 9850: %v", hidden, err)
		}
		outsider := model.Viewer{Person: "outsider@example.test", Open: true, AnyPrivate: true, Sees: []string{"HIST"}}
		checkProjectWindowWork(t, q, outsider, false)
	})
}

func seedWindowProject(t *testing.T) *store.Pool {
	t.Helper()
	q := storetest.Open(t).Pool
	windowExec(t, q, `insert into projects (key, name, visibility, default_assignee)
		values ('HIST', 'History', 'public', 'alice'), ('HIDE', 'Private team', 'private', 'alice')`)
	windowFixtureExec(t, q, `insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
		select 'HIST-' || n, 'HIST', n, 'Closed issue', 'done', made + interval '14 hours', made, 'Z' || n,
			'{"kind":"user","id":"alice"}'
		from generate_series(1,10000) n
		cross join lateral (select now() - interval '1 week' + n * interval '1 second') c(made)`)
	seedWindowSlots(t, q, false)
	windowExec(t, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', v.place,
				'role', v.role, 'started_at', i.created_at + v.starts * interval '1 hour',
				'ended_at', i.created_at + v.ends * interval '1 hour', 'result', 'passed'),
			i.closed_at, '{"kind":"session","id":"legion-daemon:HIST"}', 0
		from issues i cross join (values (1,'implementer',1,3),(2,'reviewer',4,5)) v(place,role,starts,ends)
		where i.project_key = 'HIST' and i.number between 101 and 150`)
	windowExec(t, q, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', i.key, n.made_at, n.made_by, 0
		from workflow_nodes n join issues i on i.key = n.attributes->>'issue'
		where n.kind = 'step' and i.project_key = 'HIST'`)
	var total, withTasks int
	if err := q.QueryRow(t.Context(), `select count(*), count(*) filter (where
		exists (select from workflow_task_slots s where s.issue_key = i.key)
		or exists (select from workflow_step_order o where o.issue = i.key))
		from issues i where i.project_key = 'HIST' and i.status = 'done'`).Scan(&total, &withTasks); err != nil || total != 10000 || withTasks != 150 {
		t.Fatalf("fixture has %d done issues and %d with tasks, want 10000 and 150: %v", total, withTasks, err)
	}
	return q
}

func windowFixtureExec(t *testing.T, q *store.Pool, sql string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), q, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), sql, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedWindowSlots(t *testing.T, q *store.Pool, hidden bool) {
	t.Helper()
	windowFixtureExec(t, q, `with slots as (
		insert into workflow_task_slots (issue_key, task_key, task_id, closed_at)
		select i.key, 'work', 'work', case when i.number <= 50 or $1 then i.closed_at end
		from issues i where i.project_key = 'HIST' and (not $1 and i.number <= 100 or $1 and i.number > 150)
		returning issue_key, task_key, task_id
	), attempts as (
		insert into workflow_task_attempts
			(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select s.issue_key, s.task_key, s.task_id, gen_random_uuid(), case when $1 then 'HIDE' else 'HIST' end,
			'plan', 1, jsonb_build_object('role', v.role), i.created_at + v.starts * interval '1 hour'
		from slots s join issues i on i.key = s.issue_key
		cross join (values ('implementer',1),('reviewer',4)) v(role,starts)
		returning issue_key, id, task_id, started_at, task
	)
	insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
	select issue_key, id, 1, task_id, 'step', case when task->>'role' = 'implementer' then 1 else 2 end,
		1, 'fixture', gen_random_uuid(), started_at + interval '2 hours' from attempts`, hidden)
}

func checkProjectWindowWork(t *testing.T, q *store.Pool, viewer model.Viewer, sparse bool) {
	t.Helper()
	for _, table := range []string{"issues", "workflow_task_slots", "workflow_task_attempts", "workflow_run_launches", "workflow_step_order", "workflow_nodes"} {
		windowExec(t, q, "analyze "+table)
	}
	tx, err := q.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	asOf := time.Now()
	windowRead := &explaintest.RecordedTx{Tx: tx}
	window, err := core.ReadFinishedTaskWindow(t.Context(), windowRead, viewer, "HIST", asOf)
	if err != nil {
		t.Fatal(err)
	}
	if sparse && len(window) != 150 {
		t.Fatalf("found %d finished tasks behind issues with no runs, want 150", len(window))
	}
	visible := make(map[string]bool, 150)
	for n := 1; n <= 150; n++ {
		visible[fmt.Sprintf("HIST-%d", n)] = true
	}
	for i, task := range window {
		if !visible[task.IssueKey] || task.TaskKey != "work" || task.FinishedAt.IsZero() {
			t.Errorf("unexpected task in visible window: %+v", task)
		}
		if sparse && task.IssueKey != fmt.Sprintf("HIST-%d", 150-i) {
			t.Errorf("task %d in the sparse window is %s, want HIST-%d", i, task.IssueKey, 150-i)
		}
	}
	limits := map[string]float64{"issues": 4000, "workflow_task_slots": 4000, "workflow_task_attempts": 4000}
	requireFinishedTaskWindowPlanWork(t, q, windowRead.Holding(t, "select issue, task, finished_at from selected"), limits)
}
