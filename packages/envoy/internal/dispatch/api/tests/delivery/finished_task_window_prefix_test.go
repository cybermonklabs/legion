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

func TestFinishedTaskWindowPrefix(t *testing.T) {
	t.Run("HiddenClosedSlots", func(t *testing.T) {
		q := openFinishedWindowPrefixWRG(t)
		seedFinishedWindowPrefixIssues(t, q, 1, 900, 0)
		seedFinishedWindowPrefixNative(t, q, 1, 900, "HIDE", 2, false)
		seedFinishedWindowPrefixIssues(t, q, 1001, 1200, 3)
		seedFinishedWindowPrefixNative(t, q, 1001, 1200, "WRG", 10, true)
		seedFinishedWindowPrefixIssues(t, q, 2001, 2200, 6)
		seedFinishedWindowPrefixLegion(t, q, 2001, 2200, 1)

		viewer := model.Viewer{Person: "outsider@example.test", Open: true, AnyPrivate: true, Sees: []string{"WRG"}}
		window := readFinishedWindowPrefix(t, q, viewer, "WRG")
		if len(window) != 0 {
			t.Fatalf("want empty window, got %s", finishedWindowPrefixBounds(window))
		}
	})

	t.Run("DoneIssuesWithoutTasks", func(t *testing.T) {
		q := openFinishedWindowPrefixWRG(t)
		seedFinishedWindowPrefixIssues(t, q, 1, 900, 1)
		seedFinishedWindowPrefixIssues(t, q, 1001, 1200, 3)
		seedFinishedWindowPrefixLegion(t, q, 1001, 1200, 10)
		seedFinishedWindowPrefixIssues(t, q, 2001, 2200, 6)
		seedFinishedWindowPrefixNative(t, q, 2001, 2200, "WRG", 1, true)
		seedFinishedWindowPrefixIssues(t, q, 3001, 3700, 9)
		seedFinishedWindowPrefixNative(t, q, 3001, 3700, "WRG", 1, false)

		window := readFinishedWindowPrefix(t, q, *model.ServerViewer, "WRG")
		if len(window) != 0 {
			t.Fatalf("want empty window, got %s", finishedWindowPrefixBounds(window))
		}
	})

	t.Run("LargeIssue", func(t *testing.T) {
		q := storetest.Open(t).Pool
		seedFinishedWindowPrefixBIG(t, q, 20, false)

		window := readFinishedWindowPrefix(t, q, *model.ServerViewer, "BIG")
		if len(window) != 200 || window[0].IssueKey != "BIG-1000" || window[len(window)-1].IssueKey != "BIG-180" {
			t.Fatalf("want 200 tasks from BIG-1000 through BIG-180, got %s", finishedWindowPrefixBounds(window))
		}
		largeIssueTasks := make(map[string]bool, 20)
		for _, task := range window[:20] {
			if task.IssueKey == "BIG-1000" {
				largeIssueTasks[task.TaskKey] = true
			}
		}
		for i := 1; i <= 20; i++ {
			if key := fmt.Sprintf("t%02d", i); !largeIssueTasks[key] {
				t.Fatalf("missing BIG-1000/%s, got %s", key, finishedWindowPrefixBounds(window))
			}
		}
		for i, task := range window[20:] {
			if issue := fmt.Sprintf("BIG-%d", i+1); task.IssueKey != issue || task.TaskKey != "work" {
				t.Fatalf("want %s/work, got %s/%s", issue, task.IssueKey, task.TaskKey)
			}
		}
	})

	t.Run("LargeIssueCutsOffOlderWork", func(t *testing.T) {
		const largeIssueTasks = 60
		q := storetest.Open(t).Pool
		seedFinishedWindowPrefixBIG(t, q, largeIssueTasks, true)

		window := readFinishedWindowPrefix(t, q, *model.ServerViewer, "BIG")
		if len(window) < 2 || len(window) > largeIssueTasks || window[0].IssueKey != "BIG-1" || window[0].TaskKey != "work" {
			t.Fatalf("want a partial prefix starting with BIG-1/work, got %s", finishedWindowPrefixBounds(window))
		}
		for i, task := range window[1:] {
			if key := fmt.Sprintf("t%02d", i+1); task.IssueKey != "BIG-1000" || task.TaskKey != key {
				t.Fatalf("want BIG-1000/%s, got %s/%s (%s)", key, task.IssueKey, task.TaskKey, finishedWindowPrefixBounds(window))
			}
		}
	})
}

func TestFinishedTaskWindowBoundsLookupsAcrossProjects(t *testing.T) {
	q := openFinishedWindowPrefixWRG(t)
	seedFinishedWindowPrefixIssues(t, q, 1, 1000, 1)
	seedFinishedWindowPrefixLegion(t, q, 1, 1000, 1)
	windowExec(t, q, `insert into projects (key, name, default_assignee)
		select 'OTHER' || n, 'Unrelated project', 'alice' from generate_series(1, 32) n`)
	windowFixtureExec(t, q, `insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
		select p.key || '-' || i.number, p.key, i.number, i.title, i.status, i.closed_at, i.created_at, i.rank, i.created_by
		from issues i cross join projects p where i.project_key = 'WRG' and p.key like 'OTHER%'`)
	windowFixtureExec(t, q, `insert into workflow_nodes (id, kind, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select gen_random_uuid()::text, n.kind, n.supertag, n.state, n.visibility,
			jsonb_set(n.attributes, '{issue}', to_jsonb(p.key || '-' || split_part(n.attributes->>'issue', '-', 2))),
			n.made_at, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || p.key), n.source_event
		from workflow_nodes n cross join projects p
		where n.kind = 'step' and split_part(n.attributes->>'issue', '-', 1) = 'WRG' and p.key like 'OTHER%'`)
	windowExec(t, q, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select kind, id, 'part_of', 'issue', attributes->>'issue', made_at, made_by, 0
		from workflow_nodes where kind = 'step' and attributes->>'issue' like 'OTHER%'`)
	windowExec(t, q, `analyze issues; analyze workflow_step_order; analyze workflow_nodes`)
	var foreignProjects, foreignRows int
	if err := q.QueryRow(t.Context(), `select count(distinct split_part(issue, '-', 1)), count(*)
		from workflow_step_order where split_part(issue, '-', 1) <> 'WRG'`).Scan(&foreignProjects, &foreignRows); err != nil {
		t.Fatal(err)
	}
	if foreignProjects != 32 || foreignRows != 32*2000 {
		t.Fatalf("added %d step rows across %d unrelated projects, want %d rows across 32 projects", foreignRows, foreignProjects, 32*2000)
	}
	tx, err := q.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	read := &explaintest.RecordedTx{Tx: tx}
	window, err := core.ReadFinishedTaskWindow(t.Context(), read, *model.ServerViewer, "WRG", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != 200 || window[0].IssueKey != "WRG-1" || window[len(window)-1].IssueKey != "WRG-200" {
		t.Fatalf("want 200 tasks from WRG-1 through WRG-200, got %s", finishedWindowPrefixBounds(window))
	}
	statement := read.Holding(t, "select issue, task, finished_at from selected")
	if _, err := tx.Exec(t.Context(), `drop index workflow_step_order_task`); err != nil {
		t.Fatalf("isolate the project-history index in the plan test: %v", err)
	}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, t.Context(), tx, statement, mode, "json")
		var lookups float64
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation != "workflow_step_order" || scan.Node.Loops <= 1 {
				continue
			}
			if scan.Node.Index == "workflow_step_order_project_history" {
				lookups += scan.Node.Loops
			}
			blocks := (scan.Node.SharedHitBlocks + scan.Node.SharedReadBlocks) / scan.Node.Loops
			t.Logf("%s %s used %.1f shared buffers per lookup across %.0f lookups", mode, scan.Node, blocks, scan.Node.Loops)
			if blocks > 16 {
				t.Errorf("%s %s used %.1f shared buffers per lookup, want at most 16:\n%s", mode, scan.Node, blocks, explaintest.Outline(t, plan))
			}
		}
		if lookups == 0 {
			t.Errorf("%s performed no repeated lookups through the project-history index:\n%s", mode, explaintest.Outline(t, plan))
		}
	}
}

func readFinishedWindowPrefix(t *testing.T, q *store.Pool, viewer model.Viewer, project string) []core.FinishedTask {
	t.Helper()
	execFinishedWindowPrefix(t, q, `analyze`)
	ctx := t.Context()
	asOf := time.Now()
	start := time.Now()
	window, err := core.ReadFinishedTaskWindow(ctx, q, viewer, project, asOf)
	elapsed := time.Since(start)
	t.Logf("ReadFinishedTaskWindow took %s, returned %s", elapsed, finishedWindowPrefixBounds(window))
	if err != nil {
		t.Fatal(err)
	}
	var slots, issues, steps, largeIssueSteps int
	if err := q.QueryRow(ctx, `select
		(select count(*) from workflow_task_slots where split_part(issue_key, '-', 1) = $1 and closed_at <= $2 and not cancelled),
		(select count(*) from issues where project_key = $1 and status = 'done' and closed_at <= $2),
		count(*), count(*) filter (where issue = $1 || '-1000')
		from workflow_step_order where split_part(issue, '-', 1) = $1`, project, asOf).Scan(&slots, &issues, &steps, &largeIssueSteps); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s candidates: %d closed slots, %d done issues, %d step rows (%d on %s-1000)", project, slots, issues, steps, largeIssueSteps, project)
	return window
}

func finishedWindowPrefixBounds(window []core.FinishedTask) string {
	first, last := "-", "-"
	if len(window) != 0 {
		first = window[0].IssueKey + "/" + window[0].TaskKey
		last = window[len(window)-1].IssueKey + "/" + window[len(window)-1].TaskKey
	}
	return fmt.Sprintf("count=%d first=%s last=%s", len(window), first, last)
}

func execFinishedWindowPrefix(t *testing.T, q *store.Pool, sql string, args ...any) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

func openFinishedWindowPrefixWRG(t *testing.T) *store.Pool {
	t.Helper()
	q := storetest.Open(t).Pool
	execFinishedWindowPrefix(t, q, `insert into projects (key, name, visibility, default_assignee)
		values ('WRG', 'Wrong', 'public', 'alice'), ('HIDE', 'Hidden', 'private', 'alice')`)
	return q
}

func seedFinishedWindowPrefixIssues(t *testing.T, q *store.Pool, from, to, daysAgo int) {
	t.Helper()
	if daysAgo == 0 {
		execFinishedWindowPrefix(t, q, `insert into issues (key, project_key, number, title, rank, created_by)
			select 'WRG-' || n, 'WRG', n, 't', 'Z' || n, '{"kind":"user","id":"alice"}' from generate_series($1::int, $2::int) n`, from, to)
		return
	}
	execFinishedWindowPrefix(t, q, `insert into issues (key, project_key, number, title, status, closed_at, rank, created_by)
		select 'WRG-' || n, 'WRG', n, 't', 'done', now() - $3::int * interval '1 day' - n * interval '1 minute', 'Z' || n, '{"kind":"user","id":"alice"}'
		from generate_series($1::int, $2::int) n`, from, to, daysAgo)
}

func seedFinishedWindowPrefixNative(t *testing.T, q *store.Pool, from, to int, team string, hours float64, review bool) {
	t.Helper()
	execFinishedWindowPrefix(t, q, `insert into workflow_task_slots (issue_key, task_key, task_id, closed_at)
		select i.key, 'work', 'work', coalesce(i.closed_at, now() - interval '1 day' - i.number * interval '1 second') - interval '1 hour'
		from issues i where i.project_key = 'WRG' and i.number between $1 and $2`, from, to)
	execFinishedWindowPrefix(t, q, `insert into workflow_task_attempts
		(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select s.issue_key, 'work', 'work', gen_random_uuid(), $3, 'plan', 1, jsonb_build_object('role', v.role),
			s.closed_at - interval '30 hours' + v.place * (($4::double precision + (i.number % 100) / 100.0) * interval '1 hour' + interval '10 minutes')
		from workflow_task_slots s join issues i on i.key = s.issue_key
		cross join (values (0, 'implementer'), (1, 'reviewer')) v(place, role)
		where i.project_key = 'WRG' and i.number between $1 and $2 and (v.place = 0 or $5::boolean)`, from, to, team, hours, review)
	execFinishedWindowPrefix(t, q, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
		select a.issue_key, a.id, 1, 'work', 'step', 1, row_number() over (partition by a.issue_key order by a.started_at), 'bound', gen_random_uuid(),
			a.started_at + case when a.task->>'role' = 'implementer' then ($3::double precision + (i.number % 100) / 100.0) * interval '1 hour' else interval '20 minutes' end
		from workflow_task_attempts a join issues i on i.key = a.issue_key
		where i.project_key = 'WRG' and i.number between $1 and $2`, from, to, hours)
}

func seedFinishedWindowPrefixLegion(t *testing.T, q *store.Pool, from, to int, hours float64) {
	t.Helper()
	execFinishedWindowPrefix(t, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', v.place, 'role', v.role,
				'started_at', i.closed_at - interval '30 hours' + v.starts * ($3::double precision + (i.number % 100) / 100.0) * interval '1 hour' + v.starts * interval '10 minutes',
				'ended_at', i.closed_at - interval '30 hours' + (v.starts + 1) * ($3::double precision + (i.number % 100) / 100.0) * interval '1 hour', 'result', 'passed'),
			i.closed_at, '{"kind":"session","id":"legion-daemon:WRG"}', 0
		from issues i cross join (values (1, 'implementer', 0), (2, 'tester', 1)) v(place, role, starts)
		where i.project_key = 'WRG' and i.number between $1 and $2`, from, to, hours)
	linkFinishedWindowPrefixSteps(t, q, "WRG")
}

func seedFinishedWindowPrefixBIG(t *testing.T, q *store.Pool, tasks int, newestIssueHasOneTask bool) {
	t.Helper()
	execFinishedWindowPrefix(t, q, `insert into projects (key, name, visibility, default_assignee) values ('BIG', 'Big', 'public', 'alice')`)
	execFinishedWindowPrefix(t, q, `insert into issues (key, project_key, number, title, status, closed_at, rank, created_by)
		select 'BIG-' || n, 'BIG', n, 't', 'done',
			case when $1::boolean and n = 1 then now() - interval '12 hours' else now() - interval '2 days' - n * interval '1 minute' end,
			'Z' || n, '{"kind":"user","id":"alice"}'::jsonb
		from generate_series(1, 300) n
		union all select 'BIG-1000', 'BIG', 1000, 't', 'done', now() - interval '1 day', 'Z1000', '{"kind":"user","id":"alice"}'::jsonb`, newestIssueHasOneTask)
	execFinishedWindowPrefix(t, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', t.task, 'kind', 'step', 'step', v.place, 'role', v.role,
				'started_at', i.closed_at - interval '20 hours' + v.place * interval '1 hour',
				'ended_at', i.closed_at - interval '20 hours' + v.place * interval '1 hour' + interval '50 minutes', 'result', 'passed'),
			i.closed_at, '{"kind":"session","id":"legion-daemon:BIG"}', 0
		from issues i
		cross join lateral (select case when i.number = 1000 then 't' || lpad(k::text, 2, '0') else 'work' end as task
			from generate_series(1, case when i.number = 1000 then $1::int else 1 end) k) t
		cross join (values (1, 'implementer'), (2, 'tester'), (3, 'implementer'), (4, 'tester')) v(place, role)
		where i.project_key = 'BIG'`, tasks)
	linkFinishedWindowPrefixSteps(t, q, "BIG")
}

func linkFinishedWindowPrefixSteps(t *testing.T, q *store.Pool, project string) {
	t.Helper()
	execFinishedWindowPrefix(t, q, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', n.attributes->>'issue', n.made_at, n.made_by, 0
		from workflow_nodes n where n.kind = 'step' and split_part(n.attributes->>'issue', '-', 1) = $1`, project)
}
