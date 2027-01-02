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

const finishedWindowStepsPerTask = 4

const (
	deepWindowProject               = "DEEP"
	deepWindowIssues                = 1000
	deepWindowTasksPerIssue         = 20
	deepWindowOtherProjects         = 32
	deepWindowOtherIssuesPerProject = 25
)

var deepFinishedWindowHistory = storetest.Filled{
	Key:  "DEEP's 1000 finished issues and 25 of each of 32 other projects, 20 tasks of 4 steps each (TestFinishedTaskWindowStopsAfterEnoughPositionalTasks)",
	Fill: fillDeepFinishedWindowHistory,
}

func fillDeepFinishedWindowHistory(ctx context.Context, database *store.Store) error {
	q := database.Pool
	closed := time.Now().Add(-24 * time.Hour)
	deep := []string{deepWindowProject}
	if err := insertFinishedWindowProjects(ctx, q, deep); err != nil {
		return err
	}
	if err := insertFinishedWindowPositionalHistory(ctx, q, deep, 1, deepWindowIssues, deepWindowTasksPerIssue, closed); err != nil {
		return err
	}
	others := make([]string, deepWindowOtherProjects)
	for i := range others {
		others[i] = fmt.Sprintf("OTHER%d", i+1)
	}
	if err := insertFinishedWindowProjects(ctx, q, others); err != nil {
		return err
	}
	if err := insertFinishedWindowPositionalHistory(ctx, q, others, 1, deepWindowOtherIssuesPerProject, deepWindowTasksPerIssue, closed); err != nil {
		return err
	}
	return finishedWindowPrefix(ctx, q, `analyze issues; analyze workflow_step_order; analyze workflow_nodes`)
}

func TestFinishedTaskWindowIncludesAllTasksFromOversizedIssue(t *testing.T) {
	const largeIssueTasks = 60
	q := storetest.Open(t).Pool
	asOf := time.Now()
	projects := []string{"BIG"}
	seedFinishedWindowProjects(t, q, projects)
	seedFinishedWindowPositionalHistory(t, q, projects, 1000, 1000, largeIssueTasks, asOf.Add(-24*time.Hour))
	seedFinishedWindowPositionalHistory(t, q, projects, 1, 200, 1, asOf.Add(-48*time.Hour))

	var largeIssueRows int
	if err := q.QueryRow(t.Context(), `select count(*) from workflow_step_order where issue = 'BIG-1000'`).Scan(&largeIssueRows); err != nil {
		t.Fatal(err)
	}
	if want := largeIssueTasks * finishedWindowStepsPerTask; largeIssueRows != want {
		t.Fatalf("BIG-1000 has %d positional rows, want %d", largeIssueRows, want)
	}

	window, err := core.ReadFinishedTaskWindow(t.Context(), q, *model.ServerViewer, "BIG", asOf)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != 200 {
		t.Fatalf("want a full 200-task window, got %d tasks", len(window))
	}
	for i, task := range window[:largeIssueTasks] {
		if key := fmt.Sprintf("t%03d", i+1); task.IssueKey != "BIG-1000" || task.TaskKey != key {
			t.Fatalf("task %d = %s/%s, want BIG-1000/%s", i+1, task.IssueKey, task.TaskKey, key)
		}
	}
	for i, task := range window[largeIssueTasks:] {
		if issue := fmt.Sprintf("BIG-%d", i+1); task.IssueKey != issue || task.TaskKey != "t001" {
			t.Fatalf("task %d = %s/%s, want %s/t001", largeIssueTasks+i+1, task.IssueKey, task.TaskKey, issue)
		}
	}
}

func TestFinishedTaskWindowStopsAfterEnoughPositionalTasks(t *testing.T) {
	const (
		project               = deepWindowProject
		issueCount            = deepWindowIssues
		tasksPerIssue         = deepWindowTasksPerIssue
		stepsPerIssue         = tasksPerIssue * finishedWindowStepsPerTask
		otherProjectCount     = deepWindowOtherProjects
		otherIssuesPerProject = deepWindowOtherIssuesPerProject
		maxScanLoops          = 50
		maxPositionalRows     = maxScanLoops * stepsPerIssue
		maxBuffersPerLookup   = 128
	)
	q := storetest.OpenFilled(t, deepFinishedWindowHistory).Pool
	asOf := time.Now()
	execFinishedWindowPrefix(t, q, `analyze issues; analyze workflow_step_order; analyze workflow_nodes`)

	var targetIssues, targetRows, otherProjectsWithRows, otherRows int
	if err := q.QueryRow(t.Context(), `select
		count(distinct i.key) filter (where i.project_key = $1),
		count(*) filter (where i.project_key = $1),
		count(distinct i.project_key) filter (where i.project_key <> $1),
		count(*) filter (where i.project_key <> $1)
		from workflow_step_order o join issues i on i.key = o.issue
		where i.status = 'done' and i.closed_at <= $2`, project, asOf).Scan(&targetIssues, &targetRows, &otherProjectsWithRows, &otherRows); err != nil {
		t.Fatal(err)
	}
	if targetIssues != issueCount || targetRows != issueCount*stepsPerIssue {
		t.Fatalf("fixture has %d done %s issues with %d positional rows, want %d issues with %d rows",
			targetIssues, project, targetRows, issueCount, issueCount*stepsPerIssue)
	}
	if want := otherProjectCount * otherIssuesPerProject * stepsPerIssue; otherProjectsWithRows != otherProjectCount || otherRows != want {
		t.Fatalf("fixture has %d other projects with %d positional rows, want %d projects with %d rows",
			otherProjectsWithRows, otherRows, otherProjectCount, want)
	}

	tx, err := q.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	if _, err := tx.Exec(t.Context(), `set local statement_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	read := &explaintest.RecordedTx{Tx: tx}
	window, err := core.ReadFinishedTaskWindow(t.Context(), read, *model.ServerViewer, project, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != 200 {
		t.Errorf("want a full 200-task window, got %d tasks", len(window))
	} else {
		first, last := window[0], window[len(window)-1]
		if first.IssueKey != "DEEP-1" || first.TaskKey != "t001" || last.IssueKey != "DEEP-10" || last.TaskKey != "t020" {
			t.Errorf("got window from %s/%s through %s/%s, want DEEP-1/t001 through DEEP-10/t020",
				first.IssueKey, first.TaskKey, last.IssueKey, last.TaskKey)
		}
	}
	if len(read.Sent) != 1 {
		t.Fatalf("finished task window sent %d statements, want 1", len(read.Sent))
	}
	statement := read.Sent[0]
	for _, mode := range explaintest.PlanCacheModes {
		t.Run(mode, func(t *testing.T) {
			plan := explaintest.ExplainBuffered(t, t.Context(), tx, statement, mode, "json")
			var rowsRead, probes, nodeRowsRead float64
			var sawRepeatedLookup bool
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "workflow_nodes" {
					nodeRowsRead += scan.RowsRead
				}
				if scan.Relation != "workflow_step_order" || scan.Node.Loops == 0 {
					continue
				}
				rowsRead += scan.RowsRead
				probes += scan.Node.Loops
				if scan.Node.Loops == 1 {
					continue
				}
				if scan.RowsRead > 0 {
					sawRepeatedLookup = true
				}
				buffers := (scan.Node.SharedHitBlocks + scan.Node.SharedReadBlocks) / scan.Node.Loops
				t.Logf("%s used %.1f shared buffers per lookup across %.0f lookups", scan.Node, buffers, scan.Node.Loops)
				if buffers <= 0 || buffers > maxBuffersPerLookup {
					t.Errorf("%s used %.1f shared buffers per lookup, want more than zero and at most %d:\n%s",
						scan.Node, buffers, maxBuffersPerLookup, explaintest.Outline(t, plan))
				}
			}
			t.Logf("examined %.0f positional rows in %.0f probes", rowsRead, probes)
			if rowsRead == 0 || rowsRead > maxPositionalRows || probes > maxScanLoops {
				t.Errorf("examined %.0f positional rows in %.0f probes, want a nonempty read of at most %d rows in %d probes:\n%s",
					rowsRead, probes, maxPositionalRows, maxScanLoops, explaintest.Outline(t, plan))
			}
			t.Logf("examined %.0f workflow nodes", nodeRowsRead)
			if nodeRowsRead == 0 || nodeRowsRead > maxPositionalRows {
				t.Errorf("examined %.0f workflow nodes, want a nonempty read of at most %d rows:\n%s",
					nodeRowsRead, maxPositionalRows, explaintest.Outline(t, plan))
			}
			if !sawRepeatedLookup {
				t.Errorf("found no repeated positional lookup that read rows:\n%s", explaintest.Outline(t, plan))
			}
		})
	}
}

func TestFinishedTaskWindowBoundsNativeLookups(t *testing.T) {
	const (
		project         = "NATIVE"
		issueCount      = 10000
		windowSize      = 200
		maxRowsPerTable = 4000
	)
	ctx := t.Context()
	q := storetest.Open(t).Pool
	asOf := time.Now()
	projects := []string{project}
	seedFinishedWindowProjects(t, q, projects)
	seedFinishedWindowIssues(t, q, projects, 1, issueCount, asOf.Add(-24*time.Hour))
	execFinishedWindowPrefix(t, q, `insert into workflow_task_slots (issue_key, task_key, task_id, closed_at)
		select key, 'build', 'build', closed_at - interval '1 hour'
		from issues where project_key = $1`, project)
	execFinishedWindowPrefix(t, q, `insert into workflow_task_attempts
		(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select s.issue_key, s.task_key, s.task_id, gen_random_uuid(), $1, 'plan', 1,
			'{"role":"implementer"}', s.closed_at - interval '2 hours'
		from workflow_task_slots s where split_part(s.issue_key, '-', 1) = $1`, project)
	execFinishedWindowPrefix(t, q, `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
		select a.issue_key, a.id, 1, a.task_id, 'step', 1, 1, 'worker',
			gen_random_uuid(), a.started_at + interval '1 hour'
		from workflow_task_attempts a where split_part(a.issue_key, '-', 1) = $1`, project)
	execFinishedWindowPrefix(t, q, `analyze issues; analyze workflow_task_slots; analyze workflow_task_attempts; analyze workflow_run_launches`)

	var slots, attempts int
	if err := q.QueryRow(ctx, `select
		(select count(*) from workflow_task_slots where split_part(issue_key, '-', 1) = $1),
		(select count(*) from workflow_task_attempts where split_part(issue_key, '-', 1) = $1)`, project).Scan(&slots, &attempts); err != nil {
		t.Fatal(err)
	}
	if slots != issueCount || attempts != issueCount {
		t.Fatalf("native fixture has %d slots and %d attempts, want %d of each", slots, attempts, issueCount)
	}

	tx, err := q.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	read := &explaintest.RecordedTx{Tx: tx}
	window, err := core.ReadFinishedTaskWindow(ctx, read, *model.ServerViewer, project, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != windowSize {
		t.Errorf("want %d native tasks, got %d", windowSize, len(window))
	} else {
		first, last := window[0], window[windowSize-1]
		if first.IssueKey != "NATIVE-1" || first.TaskKey != "build" || last.IssueKey != "NATIVE-200" || last.TaskKey != "build" {
			t.Errorf("got window from %s/%s through %s/%s, want NATIVE-1/build through NATIVE-200/build",
				first.IssueKey, first.TaskKey, last.IssueKey, last.TaskKey)
		}
	}
	if len(read.Sent) != 1 {
		t.Fatalf("finished task window sent %d statements, want 1", len(read.Sent))
	}
	for _, mode := range explaintest.PlanCacheModes {
		t.Run(mode, func(t *testing.T) {
			plan := explaintest.ExplainBuffered(t, t.Context(), tx, read.Sent[0], mode, "json")
			rows := map[string]float64{}
			for _, scan := range explaintest.ScanReads(t, plan) {
				rows[scan.Relation] += scan.RowsRead
			}
			for _, table := range []string{"workflow_task_slots", "workflow_task_attempts"} {
				t.Logf("%s: read %.0f rows", table, rows[table])
				if rows[table] == 0 || rows[table] > maxRowsPerTable {
					t.Errorf("%s: read %.0f rows, want more than zero and at most %d:\n%s",
						table, rows[table], maxRowsPerTable, explaintest.Outline(t, plan))
				}
			}
		})
	}
}

func seedFinishedWindowIssues(t *testing.T, q *store.Pool, projects []string, first, last int, newestClose time.Time) {
	t.Helper()
	if err := insertFinishedWindowIssues(t.Context(), q, projects, first, last, newestClose); err != nil {
		t.Fatal(err)
	}
}

func insertFinishedWindowIssues(ctx context.Context, q *store.Pool, projects []string, first, last int, newestClose time.Time) error {
	return finishedWindowPrefix(ctx, q, `insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
		select p.key || '-' || n, p.key, n, 'Finished', 'done', closed_at, closed_at - interval '2 days', 'Z' || n,
			'{"kind":"user","id":"alice"}'
		from projects p cross join generate_series($2::int, $3::int) n
		cross join lateral (select $4::timestamptz - (n - $2::int) * interval '1 minute' as closed_at) c
		where p.key = any($1::text[])`, projects, first, last, newestClose)
}

func seedFinishedWindowProjects(t *testing.T, q *store.Pool, projects []string) {
	t.Helper()
	if err := insertFinishedWindowProjects(t.Context(), q, projects); err != nil {
		t.Fatal(err)
	}
}

func insertFinishedWindowProjects(ctx context.Context, q *store.Pool, projects []string) error {
	return finishedWindowPrefix(ctx, q, `insert into projects (key, name, visibility, default_assignee)
		select key, key, 'public', 'alice' from unnest($1::text[]) p(key)`, projects)
}

func seedFinishedWindowPositionalHistory(t *testing.T, q *store.Pool, projects []string, first, last, tasks int, newestClose time.Time) {
	t.Helper()
	if err := insertFinishedWindowPositionalHistory(t.Context(), q, projects, first, last, tasks, newestClose); err != nil {
		t.Fatal(err)
	}
}

func insertFinishedWindowPositionalHistory(ctx context.Context, q *store.Pool, projects []string, first, last, tasks int, newestClose time.Time) error {
	if err := insertFinishedWindowIssues(ctx, q, projects, first, last, newestClose); err != nil {
		return err
	}
	if err := finishedWindowPrefix(ctx, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', 't' || lpad(k::text, 3, '0'), 'kind', 'step', 'step', v,
				'role', case when v % 2 = 1 then 'implementer' else 'tester' end,
				'started_at', i.closed_at - (12 - v) * interval '1 hour',
				'ended_at', i.closed_at - (11 - v) * interval '1 hour', 'result', 'passed'),
			i.closed_at, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || i.project_key), 0
		from issues i cross join generate_series(1, $4::int) k cross join generate_series(1, $5::int) v
		where i.project_key = any($1::text[]) and i.number between $2 and $3`, projects, first, last, tasks, finishedWindowStepsPerTask); err != nil {
		return err
	}
	if err := finishedWindowPrefix(ctx, q, `analyze workflow_nodes`); err != nil {
		return err
	}
	return finishedWindowPrefix(ctx, q, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', i.key, n.made_at, n.made_by, 0
		from workflow_nodes n join issues i on i.key = n.attributes->>'issue'
		where n.kind = 'step' and i.project_key = any($1::text[]) and i.number between $2 and $3`, projects, first, last)
}

func execFinishedWindowPrefix(t *testing.T, q *store.Pool, sql string, args ...any) {
	t.Helper()
	if err := finishedWindowPrefix(t.Context(), q, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func finishedWindowPrefix(ctx context.Context, q *store.Pool, sql string, args ...any) error {
	if err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0; set local enable_seqscan = off`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}); err != nil {
		return fmt.Errorf("%w\n%s", err, sql)
	}
	return nil
}
