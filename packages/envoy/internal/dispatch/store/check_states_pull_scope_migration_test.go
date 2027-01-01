package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestCheckScopeRollbackKeepsPublishedChecks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, 20261227102834)
	execFixture(t, ctx, db, "file the issue whose checks are published and a parent", `
		insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TEST-1', 'TEST', 1, 'Publish checks', '{"kind":"user","id":"alice"}', 'A'),
		       ('TEST-2', 'TEST', 2, 'Hold the change', '{"kind":"user","id":"alice"}', 'B');`)
	const oldWrite = `
		insert into check_state_sets (issue_key, repo, head_sha, checks, pull_requests, event_seq, verification_serial)
		values ('TEST-1', 'test/source', repeat('a', 40), array['build'], array[12], $1, $1)
		on conflict (issue_key, repo, head_sha) do update set event_seq = excluded.event_seq`
	// The previous publisher can still insert rows without knowing the scope.
	if _, err := db.Pool.Exec(ctx, oldWrite, 15); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "record a scope for the published state", `
		update check_state_sets set pull_checks = '{"event_seq":15,"verification_version":1,"pulls":[{"repository":"test/source","number":12,"branch":"legion/TEST-1","checks":["build"]}]}'
		where issue_key = 'TEST-1'`)
	for _, name := range []string{
		"20261227102834_check_scope_input_wakes.down.sql",
		"20261227093829_check_states_pull_scope_owed.down.sql",
		"20261227091410_check_states_pull_scope.down.sql",
	} {
		down, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, string(down)); err != nil {
			t.Fatalf("run %s: %v", name, err)
		}
	}
	var wakeRemoved bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('check_state_pull_scope_owed') is null
		and not exists (select from pg_trigger where left(tgname, length('check_scope_owe_')) = 'check_scope_owe_')
		and not exists (select from pg_proc where left(proname, length('check_scope_owe_')) = 'check_scope_owe_'
			or strpos(prosrc, 'check_scope_owe_') > 0)`).Scan(&wakeRemoved); err != nil || !wakeRemoved {
		t.Fatalf("the scope wake table, a trigger or a function that calls it survives rollback: removed=%t (%v)", wakeRemoved, err)
	}
	// The issue and project triggers run the bodies the earlier migrations wrote.
	execFixture(t, ctx, db, "change the issue and project inputs after rollback", `
		update issues set repo = 'test/source', parent_key = 'TEST-2' where key = 'TEST-1';
		update projects set default_repo = 'test/source', gated_steps = array['spec'] where key = 'TEST';`)
	if _, err := db.Pool.Exec(ctx, `select pull_checks from check_state_sets`); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("read rolled-back check scope: %v, want undefined_column", err)
	}
	if _, err := db.Pool.Exec(ctx, oldWrite, 16); err != nil {
		t.Fatalf("write with the previous publisher after rollback: %v", err)
	}
	var kept bool
	if err := db.Pool.QueryRow(ctx, `select checks = array['build'] and pull_requests = array[12]
		and event_seq = 16 and verification_serial = 15 from check_state_sets
		where issue_key = 'TEST-1' and repo = 'test/source' and head_sha = repeat('a', 40)`).Scan(&kept); err != nil || !kept {
		t.Fatalf("the previous check membership and cursor survive rollback: %t (%v)", kept, err)
	}
}
