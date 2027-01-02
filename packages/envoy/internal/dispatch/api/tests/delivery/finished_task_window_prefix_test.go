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
	q := storetest.Open(t).Pool
	asOf := time.Now()
	seedFinishedWindowProjects(t, q, []string{project})
	seedFinishedWindowPositionalHistory(t, q, []string{project}, 1, issueCount, tasksPerIssue, asOf.Add(-24*time.Hour))

	otherProjects := make([]string, otherProjectCount)
	for i := range otherProjects {
		otherProjects[i] = fmt.Sprintf("OTHER%d", i+1)
	}
	seedFinishedWindowProjects(t, q, otherProjects)
	seedFinishedWindowPositionalHistory(t, q, otherProjects, 1, otherIssuesPerProject, tasksPerIssue, asOf.Add(-24*time.Hour))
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
	database := storetest.Open(t)
	q := database.Pool
	asOf := time.Now()
	projects := []string{project}
	seedFinishedWindowProjects(t, q, projects)
	seedFinishedWindowNativeIssues(t, database, project, issueCount, asOf.Add(-24*time.Hour))
	wantDB := storetest.Open(t)
	seedFinishedWindowProjects(t, wantDB.Pool, projects)
	seedFinishedWindowIssues(t, wantDB.Pool, projects, 1, issueCount, asOf.Add(-24*time.Hour))
	compareFinishedWindowNativeSeed(t, q, wantDB.Pool, project, issueCount)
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

const finishedWindowIssuesInsert = `insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
		select p.key || '-' || n, p.key, n, 'Finished', 'done', closed_at, closed_at - interval '2 days', 'Z' || n,
			'{"kind":"user","id":"alice"}'
		from projects p cross join generate_series($2::int, $3::int) n
		cross join lateral (select $4::timestamptz - (n - $2::int) * interval '1 minute' as closed_at) c
		where p.key = any($1::text[])`

func seedFinishedWindowIssues(t *testing.T, q *store.Pool, projects []string, first, last int, newestClose time.Time) {
	t.Helper()
	execFinishedWindowPrefix(t, q, finishedWindowIssuesInsert, projects, first, last, newestClose)
}

func seedFinishedWindowNativeIssues(t *testing.T, database *store.Store, project string, count int, newestClose time.Time) {
	t.Helper()
	// The original fixture inserts new issues and queues their first embeddings. The embeddings
	// trigger refreshes their search coverage from the new rows, as in the per-issue enqueue.
	const embeddingKeys = `array(select key from issues
		where project_key = $1 and number between 1 and $2 and not public.search_upkeep_has_switched())`
	statements := []apitest.CutBulkStatement{
		{Text: `set local enable_seqscan = off`},
		{Text: `alter table issues disable trigger issues_embeddings_enqueue,
			disable trigger meaning_vectors_issue_insert, disable trigger search_coverage_issues_rows,
			disable trigger issues_issue_resolved_insert`},
		{Text: finishedWindowIssuesInsert, Arguments: []any{[]string{project}, 1, count, newestClose}},
		{Text: apitest.IssueEmbeddingsInsert(embeddingKeys), Arguments: []any{project, count}},
		{Text: `select public.meaning_vectors_queue_owner_if_source('issue', e.id)
			from embeddings e join issues i on i.key = e.id
			where i.project_key = $1 and i.number between 1 and $2 and e.kind = 'issue'
				and e.embedding is not null and e.model is not null`, Arguments: []any{project, count}},
		{Text: `set constraints all immediate`},
		{Text: `alter table issues enable trigger issues_embeddings_enqueue,
			enable trigger meaning_vectors_issue_insert, enable trigger search_coverage_issues_rows,
			enable trigger issues_issue_resolved_insert`},
	}
	const batchSize = 500
	for first := 1; first <= count; first += batchSize {
		statements = append(statements, apitest.CutBulkStatement{
			Text: `select public.issue_resolved_recompute(array(select key from issues
				where project_key = $1 and number between $2 and $3), false)`,
			Arguments: []any{project, first, min(count, first+batchSize-1)},
		})
	}
	apitest.RunCutBulk(t, database, "seed native task window issues and their search and resolved rows", statements)
}

func seedFinishedWindowProjects(t *testing.T, q *store.Pool, projects []string) {
	t.Helper()
	execFinishedWindowPrefix(t, q, `insert into projects (key, name, visibility, default_assignee)
		select key, key, 'public', 'alice' from unnest($1::text[]) p(key)`, projects)
}

func seedFinishedWindowPositionalHistory(t *testing.T, q *store.Pool, projects []string, first, last, tasks int, newestClose time.Time) {
	t.Helper()
	seedFinishedWindowIssues(t, q, projects, first, last, newestClose)
	execFinishedWindowPrefix(t, q, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		select 'step', gen_random_uuid()::text, 'step', 'live', 'project',
			jsonb_build_object('issue', i.key, 'generation', 1, 'task', 't' || lpad(k::text, 3, '0'), 'kind', 'step', 'step', v,
				'role', case when v % 2 = 1 then 'implementer' else 'tester' end,
				'started_at', i.closed_at - (12 - v) * interval '1 hour',
				'ended_at', i.closed_at - (11 - v) * interval '1 hour', 'result', 'passed'),
			i.closed_at, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || i.project_key), 0
		from issues i cross join generate_series(1, $4::int) k cross join generate_series(1, $5::int) v
		where i.project_key = any($1::text[]) and i.number between $2 and $3`, projects, first, last, tasks, finishedWindowStepsPerTask)
	execFinishedWindowPrefix(t, q, `analyze workflow_nodes`)
	execFinishedWindowPrefix(t, q, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', i.key, n.made_at, n.made_by, 0
		from workflow_nodes n join issues i on i.key = n.attributes->>'issue'
		where n.kind = 'step' and i.project_key = any($1::text[]) and i.number between $2 and $3`, projects, first, last)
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

func compareFinishedWindowNativeSeed(t *testing.T, got, want *store.Pool, project string, count int) {
	t.Helper()
	// Compare every stored field. Transaction-specific values must match the original
	// derivation inside each fixture before they can be normalized across fixtures.
	const coverage = `select case when e.id is not null
		and c.waited_since is not distinct from greatest(e.pending_since, i.created_at)
		and c.inputs = public.search_coverage_issue_inputs('-:-:' || e.content_hash || ':' || i.title,
			i.created_at, e.id, e.xmin) then (to_jsonb(c) - 'inputs' - 'waited_since')::text end
		from search_coverage_issues c
		left join issues i on i.key = c.key
		left join embeddings e on e.kind = 'issue' and e.id = c.key
		where c.key like $1 || '-%' order by c.key`
	stockCoverage := finishedWindowNativeFingerprint(t, want, coverage, project)
	ctx := t.Context()
	tx, err := got.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	deleted, err := tx.Exec(ctx, `delete from search_coverage_issues where key = $1`, project+"-1")
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("remove one actual native coverage row for the control: %s, %v", deleted, err)
	}
	shortCoverage := finishedWindowNativeFingerprint(t, tx, coverage, project)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if stockCoverage.rows != count || shortCoverage.rows != count-1 || stockCoverage == shortCoverage {
		t.Fatalf("native fixture coverage control failed: stock %v, with one row missing %v", stockCoverage, shortCoverage)
	}
	t.Logf("native fixture coverage control rejected %d rows against %d", shortCoverage.rows, stockCoverage.rows)
	for _, inventory := range []struct {
		name, query string
		rows        int
	}{
		{"issues", `select case when updated_at = min(updated_at) over() and updated_at > closed_at
			and updated_at <= clock_timestamp() then (to_jsonb(i) - 'updated_at')::text end
			from issues i where project_key = $1 order by key`, count},
		{"issue_folds", `select to_jsonb(f)::text from issue_folds f where key like $1 || '-%' order by key`, count},
		{"issue_list_times", `select case when l.updated_at = i.updated_at then (to_jsonb(l) - 'updated_at')::text end
			from issue_list_times l left join issues i using (key) where l.key like $1 || '-%' order by l.key`, count},
		{"issues_never_appended", `select to_jsonb(n)::text from issues_never_appended n where key like $1 || '-%' order by key`, count},
		{"issue_resolved", `select to_jsonb(r)::text from issue_resolved r where issue_key like $1 || '-%' order by issue_key`, count},
		{"embeddings", `select case when e.created_at = i.updated_at and e.pending_since = e.created_at
			and e.next_attempt_at = e.created_at and e.xmin = i.xmin
			then (to_jsonb(e) - 'created_at' - 'next_attempt_at' - 'pending_since')::text end
			from embeddings e left join issues i on i.key = e.id
			where e.kind = 'issue' and e.id like $1 || '-%' order by e.id`, count},
		{"embedding_queue", `select case when e.pending_since = i.updated_at and e.next_attempt_at = i.updated_at
			then (to_jsonb(e) - 'pending_since' - 'next_attempt_at')::text end
			from embedding_queue e left join issues i on i.key = e.id
			where e.kind = 'issue' and e.id like $1 || '-%' order by e.id`, -1},
		{"embedding_issue_sources", `select to_jsonb(s)::text from embedding_issue_sources s where key like $1 || '-%' order by key`, -1},
		{"meaning_vectors_owner_repairs", `select (to_jsonb(r) - 'id' - 'queued_at')::text from meaning_vectors_owner_repairs r
			where kind = 'issue' and owner_id like $1 || '-%' order by owner_id`, 0},
		{"priority_members", `select to_jsonb(p)::text from priority_members p where issue_key like $1 || '-%' order by issue_key, priority_id`, 0},
		{"search_coverage_issues", coverage, count},
		{"search_items_queue", `select (to_jsonb(s) - 'id')::text from search_items_queue s
			where kind = 'issue' and item_id like $1 || '-%' order by item_id`, count},
		{"search_term_queue", `select case when s.xid::xid = i.xmin then (to_jsonb(s) - 'id' - 'xid')::text end
			from search_term_queue s left join issues i on i.key = s.issue_key
			where s.kind = 'issue' and s.issue_key like $1 || '-%' order by s.issue_key`, count},
		{"task_progress_owed", `select case when o.owed_at = i.updated_at then (to_jsonb(o) - 'id' - 'owed_at')::text end
			from task_progress_owed o left join issues i on i.key = o.issue_key
			where o.issue_key like $1 || '-%' order by o.issue_key`, -1},
		{"search_upkeep_marks", `select case when m.xid::xid = i.xmin and m.written_at = i.updated_at
			then (to_jsonb(m) - 'id' - 'xid' - 'written_at')::text end from search_upkeep_marks m
			left join issues i on i.key = m.key where m.kind = 'issue' and m.key like $1 || '-%'
			order by m.key, m.source`, -1},
	} {
		gotRows := finishedWindowNativeFingerprint(t, got, inventory.query, project)
		wantRows := finishedWindowNativeFingerprint(t, want, inventory.query, project)
		if (inventory.rows >= 0 && wantRows.rows != inventory.rows) || gotRows != wantRows {
			t.Fatalf("native fixture %s: bulk %v, trigger path %v, expected count %d", inventory.name, gotRows, wantRows, inventory.rows)
		}
		t.Logf("native fixture equivalence %s rows=%d sha256=%x", inventory.name, gotRows.rows, gotRows.digest)
	}
	const triggers = `select format('%s %s %s', tgrelid::regclass, tgname, tgenabled) from pg_trigger
		where tgrelid in ('issues'::regclass, 'embeddings'::regclass, 'search_coverage_issues'::regclass,
			'issue_resolved'::regclass) order by 1`
	gotTriggers := finishedWindowNativeFingerprint(t, got, triggers)
	wantTriggers := finishedWindowNativeFingerprint(t, want, triggers)
	if wantTriggers.rows == 0 || gotTriggers != wantTriggers {
		t.Fatalf("native fixture triggers: bulk %v, trigger path %v", gotTriggers, wantTriggers)
	}
	t.Logf("native fixture equivalence triggers rows=%d sha256=%x", gotTriggers.rows, gotTriggers.digest)
}

type finishedWindowNativeInventory struct {
	rows   int
	digest string
}

func finishedWindowNativeFingerprint(t *testing.T, q store.Queryer, statement string, args ...any) finishedWindowNativeInventory {
	t.Helper()
	rows, err := q.Query(t.Context(), statement, args...)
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
	return finishedWindowNativeInventory{rows: count, digest: string(digest.Sum(nil))}
}
