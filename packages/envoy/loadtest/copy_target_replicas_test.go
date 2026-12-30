package main

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const copyReplicaIssueRows = `
insert into projects (key, name, default_assignee, visibility) values ('WORK', 'Work project', 'fixture@example.invalid', 'public');
insert into issues (key, project_key, number, title, created_by, rank)
select 'WORK-' || n, 'WORK', n, 'Fixture issue', '{"kind":"user","id":"fixture@example.invalid"}', lpad(n::text, 8, '0') from unnest(array[1, 9]) n;`

// openReplicas restores the target server's own database, writes the two public issues WORK-1 and
// WORK-9 and the given rows, and prepares the tables' replicas up to the first one. The replicas
// of WORK-1 are WORK-10 and WORK-19, and those of WORK-9 are WORK-18 and WORK-27.
func openReplicas(t *testing.T, multiple int, rows string, tables ...string) *copyMultiplier {
	t.Helper()
	ctx := t.Context()
	target := openFillCompatibilityDatabase(t, "f860341")
	if _, err := target.Pool.Exec(ctx, copyReplicaIssueRows+rows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the source rows: %v", err)
	}
	meta, err := loadCopyTableMeta(ctx, target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: target.Pool, copyID: "target-replicas"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	order, deferred := copyReplicatedTables(meta)
	order = slices.DeleteFunc(order, func(table string) bool { return !slices.Contains(tables, table) })
	if len(order) != len(tables) {
		t.Fatalf("the copy replicates %v of the tables %v", order, tables)
	}
	mp := &copyMultiplier{db: target, progress: progress, rec: &copyRecord{Multiple: multiple}, meta: meta, deferred: deferred, writeWorkers: 1}
	if err := mp.maps(ctx, order); err != nil {
		t.Fatalf("map the replicas' keys: %v", err)
	}
	if err := mp.writeTexts(ctx, newLogger("copy"), copyOptions{}, order); err != nil {
		t.Fatalf("write the replicas' texts: %v", err)
	}
	return mp
}

func writeReplicas(t *testing.T, mp *copyMultiplier, tables ...string) {
	t.Helper()
	for r := 1; r < mp.rec.Multiple; r++ {
		for _, table := range tables {
			if err := mp.replicate(t.Context(), newLogger("copy"), table, r); err != nil {
				t.Fatalf("write replica %d of %s: %v", r, table, err)
			}
		}
	}
}

func wantReplicas(t *testing.T, mp *copyMultiplier, query string, want ...string) {
	t.Helper()
	rows, err := mp.db.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s\nreads  %q\nwanted %q", query, got, want)
	}
}

// TestTheTargetServerTakesEachReplicasRows writes at multiple 3 the rows whose constraints a plain
// copy of the source's columns breaks: a pull-scope mark, whose transaction id has no default, a
// task import, whose id is unique by itself, and a rating's reason of the most characters the
// server takes, which grows with its replica's longer issue key.
func TestTheTargetServerTakesEachReplicasRows(t *testing.T) {
	t.Parallel()
	mp := openReplicas(t, 3, `
insert into check_state_pull_scope_owed (issue_key, generation) values ('WORK-1', '7');
insert into workflow_task_imports (issue_key, import_id, contents) values ('WORK-1', '20000000-0000-4000-8000-000000000001', '{}');
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
values ('WORK-1', '20000000-0000-4000-8000-000000000002', 1, 'task-1', 'retro', 0, 1, 'fixture-session', '20000000-0000-4000-8000-000000000003');
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, rating, rating_reason)
values ('WORK-1', '20000000-0000-4000-8000-000000000002', 1, 'Report', '', '', '{}', 5, repeat('x', 1993) || ' WORK-9');`,
		"issues", "check_state_pull_scope_owed", "workflow_task_imports", "workflow_run_launches", "workflow_run_reports")
	writeReplicas(t, mp, "issues", "workflow_run_launches")
	t.Run("pull-scope mark", func(t *testing.T) {
		writeReplicas(t, mp, "check_state_pull_scope_owed")
		wantReplicas(t, mp, `select issue_key || ' ' || generation::text from check_state_pull_scope_owed where generation = '7' order by length(issue_key), issue_key`,
			"WORK-1 7", "WORK-10 7", "WORK-19 7")
	})
	t.Run("task import", func(t *testing.T) {
		writeReplicas(t, mp, "workflow_task_imports")
		wantReplicas(t, mp, `select i.issue_key || ' ' || (i.import_id = case r.n when 0 then s.id else md5(s.id::text || ':' || r.n)::uuid end)::text
			from workflow_task_imports i join (values (0, 'WORK-1'), (1, 'WORK-10'), (2, 'WORK-19')) r (n, key) on r.key = i.issue_key
			cross join (values ('20000000-0000-4000-8000-000000000001'::uuid)) s (id) order by r.n`,
			"WORK-1 true", "WORK-10 true", "WORK-19 true")
	})
	t.Run("rating reason", func(t *testing.T) {
		writeReplicas(t, mp, "workflow_run_reports")
		wantReplicas(t, mp, `select issue_key || ' ' || char_length(rating_reason) || ltrim(rating_reason, 'x')
			from workflow_run_reports order by length(issue_key), issue_key`,
			"WORK-1 2000 WORK-9", "WORK-10 2000 WORK-18", "WORK-19 2000 WORK-27")
	})
}
