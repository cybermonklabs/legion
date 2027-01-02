//go:build testhooks

package delivery_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const finishedWindowStepsPerTask = 4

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
		project               = "DEEP"
		issueCount            = 1000
		tasksPerIssue         = 20
		stepsPerIssue         = tasksPerIssue * finishedWindowStepsPerTask
		otherProjectCount     = 32
		otherIssuesPerProject = 25
		maxScanLoops          = 50
		maxPositionalRows     = maxScanLoops * stepsPerIssue
		maxBuffersPerLookup   = 128
	)
	database := storetest.Open(t)
	q := database.Pool
	asOf := time.Now()
	seedFinishedWindowProjects(t, q, []string{project})
	seedFinishedWindowPositionalHistoryBulk(t, database, []string{project}, 1, issueCount, tasksPerIssue, asOf.Add(-24*time.Hour))

	otherProjects := make([]string, otherProjectCount)
	for i := range otherProjects {
		otherProjects[i] = fmt.Sprintf("OTHER%d", i+1)
	}
	seedFinishedWindowProjects(t, q, otherProjects)
	seedFinishedWindowPositionalHistoryBulk(t, database, otherProjects, 1, otherIssuesPerProject, tasksPerIssue, asOf.Add(-24*time.Hour))
	wantDB := storetest.Open(t)
	seedFinishedWindowProjects(t, wantDB.Pool, []string{project})
	seedFinishedWindowPositionalHistory(t, wantDB.Pool, []string{project}, 1, issueCount, tasksPerIssue, asOf.Add(-24*time.Hour))
	seedFinishedWindowProjects(t, wantDB.Pool, otherProjects)
	seedFinishedWindowPositionalHistory(t, wantDB.Pool, otherProjects, 1, otherIssuesPerProject, tasksPerIssue, asOf.Add(-24*time.Hour))
	compareFinishedWindowPositionalSeed(t, q, wantDB.Pool, issueCount+otherProjectCount*otherIssuesPerProject,
		(issueCount+otherProjectCount*otherIssuesPerProject)*stepsPerIssue)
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
	execFinishedWindowPrefix(t, q, `insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
		select p.key || '-' || n, p.key, n, 'Finished', 'done', closed_at, closed_at - interval '2 days', 'Z' || n,
			'{"kind":"user","id":"alice"}'
		from projects p cross join generate_series($2::int, $3::int) n
		cross join lateral (select $4::timestamptz - (n - $2::int) * interval '1 minute' as closed_at) c
		where p.key = any($1::text[])`, projects, first, last, newestClose)
}

func seedFinishedWindowProjects(t *testing.T, q *store.Pool, projects []string) {
	t.Helper()
	execFinishedWindowPrefix(t, q, `insert into projects (key, name, visibility, default_assignee)
		select key, key, 'public', 'alice' from unnest($1::text[]) p(key)`, projects)
}

const finishedWindowPositionalNodes = `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', 't' || lpad(k::text, 3, '0'), 'kind', 'step', 'step', v,
				'role', case when v % 2 = 1 then 'implementer' else 'tester' end,
				'started_at', i.closed_at - (12 - v) * interval '1 hour',
				'ended_at', i.closed_at - (11 - v) * interval '1 hour', 'result', 'passed'),
			i.closed_at, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || i.project_key), 0
		from issues i cross join generate_series(1, $4::int) k cross join generate_series(1, $5::int) v
		where i.project_key = any($1::text[]) and i.number between $2 and $3`

const finishedWindowPositionalTuples = `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', i.key, n.made_at, n.made_by, 0
		from workflow_nodes n join issues i on i.key = n.attributes->>'issue'
		where n.kind = 'step' and i.project_key = any($1::text[]) and i.number between $2 and $3`

func seedFinishedWindowPositionalHistory(t *testing.T, q *store.Pool, projects []string, first, last, tasks int, newestClose time.Time) {
	t.Helper()
	seedFinishedWindowIssues(t, q, projects, first, last, newestClose)
	execFinishedWindowPrefix(t, q, finishedWindowPositionalNodes, projects, first, last, tasks, finishedWindowStepsPerTask)
	execFinishedWindowPrefix(t, q, `analyze workflow_nodes`)
	execFinishedWindowPrefix(t, q, finishedWindowPositionalTuples, projects, first, last)
}

func seedFinishedWindowPositionalHistoryBulk(t *testing.T, database *store.Store, projects []string, first, last, tasks int, newestClose time.Time) {
	t.Helper()
	seedFinishedWindowIssues(t, database.Pool, projects, first, last, newestClose)
	// This fixture has a fresh step id for every node and one asserted part_of edge for each step.
	// Keep the graph mirror and positional order from those same writes, in their original transactions.
	apitest.RunCutBulk(t, database, "seed positional step nodes and their graph copies", []apitest.CutBulkStatement{
		{Text: `set local enable_seqscan = off`},
		{Text: `alter table workflow_nodes disable trigger workflow_step_node_insert, disable trigger graph_store_copy`},
		{Text: `with written as (` + finishedWindowPositionalNodes + `
			returning kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		select w.kind, w.id, w.supertag, w.visibility, w.state, w.attributes, w.made_at, w.made_by, w.source_event, i.project_key
		from written w join issues i on i.key = w.attributes->>'issue'`,
			Arguments: []any{projects, first, last, tasks, finishedWindowStepsPerTask}},
		{Text: `set constraints all immediate`},
		{Text: `alter table workflow_nodes enable always trigger workflow_step_node_insert, enable trigger graph_store_copy`},
	})
	execFinishedWindowPrefix(t, database.Pool, `analyze workflow_nodes`)
	apitest.RunCutBulk(t, database, "seed positional step edges and their order", []apitest.CutBulkStatement{
		{Text: `set local enable_seqscan = off`},
		{Text: `alter table workflow_tuples disable trigger workflow_step_link_insert`},
		{Text: `with written as (` + finishedWindowPositionalTuples + `
			returning seq, from_kind, from_id, kind, to_kind, to_id, asserted)
		insert into workflow_step_order (edge, id, issue, task, generation, started, writer_projects)
		select t.seq, n.id, t.to_id, coalesce(n.attributes->>'task', ''),
			coalesce((n.attributes->>'generation')::bigint, 0),
			coalesce(left(n.attributes->>'started_at', 19) ||
				rpad(split_part(split_part(n.attributes->>'started_at', '.', 2), 'Z', 1), 9, '0'), ''),
			public.workflow_step_writer_projects(n.made_by)
		from written t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.from_kind = 'step' and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted`,
			Arguments: []any{projects, first, last}},
		{Text: `set constraints all immediate`},
		{Text: `alter table workflow_tuples enable always trigger workflow_step_link_insert`},
	})
}

func execFinishedWindowPrefix(t *testing.T, q *store.Pool, sql string, args ...any) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0; set local enable_seqscan = off`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

func compareFinishedWindowPositionalSeed(t *testing.T, got, want *store.Pool, issues, steps int) {
	t.Helper()
	const orderByStep = ` order by n.attributes->>'issue', n.attributes->>'task', (n.attributes->>'step')::int`
	for _, inventory := range []struct {
		name, statement string
		rows            int
	}{
		{"issues", `select jsonb_build_array(key, project_key, number, title, status, closed_at, created_at, rank, created_by)::text
			from issues where project_key = 'DEEP' or project_key like 'OTHER%' order by key`, issues},
		{"workflow_nodes", `select (to_jsonb(n) - 'id')::text from workflow_nodes n
			where n.kind = 'step'` + orderByStep, steps},
		{"workflow_tuples", `select (to_jsonb(t) - 'seq' - 'from_id')::text from workflow_nodes n
			join workflow_tuples t on t.from_kind = n.kind and t.from_id = n.id
			where n.kind = 'step'` + orderByStep, steps},
		{"graph_nodes", `select (to_jsonb(g) - 'id')::text from workflow_nodes n
			join graph_nodes g on g.kind = n.kind and g.id = n.id
			where n.kind = 'step'` + orderByStep, steps},
		{"graph_tuples", `select (to_jsonb(g) - 'seq' - 'from_id')::text from workflow_nodes n
			join workflow_tuples t on t.from_kind = n.kind and t.from_id = n.id
			join graph_tuples g on g.seq = t.seq + 1500000000000 and g.from_kind = n.kind and g.from_id = n.id
			where n.kind = 'step'` + orderByStep, steps},
		{"workflow_step_order", `select (to_jsonb(o) - 'edge' - 'id')::text from workflow_nodes n
			join workflow_tuples t on t.from_kind = n.kind and t.from_id = n.id
			join workflow_step_order o on o.edge = t.seq and o.id = n.id
			where n.kind = 'step'` + orderByStep, steps},
		{"table_counts", `select jsonb_build_array(
			(select count(*) from workflow_nodes where kind = 'step'),
			(select count(*) from workflow_tuples where from_kind = 'step'),
			(select count(*) from graph_nodes where kind = 'step'),
			(select count(*) from graph_tuples where from_kind = 'step'),
			(select count(*) from workflow_step_order))::text`, 1},
		{"triggers", `select format('%s %s %s', tgrelid::regclass, tgname, tgenabled)
			from pg_trigger where tgrelid in ('workflow_nodes'::regclass, 'workflow_tuples'::regclass,
				'graph_nodes'::regclass, 'graph_tuples'::regclass, 'workflow_step_order'::regclass) order by 1`, 0},
	} {
		gotCount, gotRows := finishedWindowFixtureFingerprint(t, got, inventory.statement)
		wantCount, wantRows := finishedWindowFixtureFingerprint(t, want, inventory.statement)
		if wantCount == 0 || (inventory.rows > 0 && wantCount != inventory.rows) || gotCount != wantCount || gotRows != wantRows {
			t.Fatalf("positional fixture %s: bulk %d rows %x, trigger path %d rows %x, expected count %d",
				inventory.name, gotCount, gotRows, wantCount, wantRows, inventory.rows)
		}
		t.Logf("positional fixture equivalence %s rows=%d sha256=%x", inventory.name, gotCount, gotRows)
	}
}

func finishedWindowFixtureFingerprint(t *testing.T, q *store.Pool, statement string) (int, string) {
	t.Helper()
	rows, err := q.Query(t.Context(), statement)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	digest := sha256.New()
	var count int
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(digest, row)
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return count, string(digest.Sum(nil))
}
