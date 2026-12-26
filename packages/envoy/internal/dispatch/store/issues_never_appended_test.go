package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const issuesNeverAppendedVersion = 20261224163837

// TestIssuesNeverAppendedHoldEveryIssueAtLastSeqZeroThroughEachWrite holds issues_never_appended
// to the keys of the issues whose last_seq is 0, after the migration's fill over issues at 0 and
// above, and after each write kind: an insert at 0 and one above it, the first append of an issue
// at 0, a later append, a write that sets last_seq back to 0, several appends in one statement, a
// delete at 0 and above it, then, under session_replication_role = replica, an insert, a change of
// key at 0 and above it and a write back to 0, and a truncate. An append from one value above 0 to another leaves the table's row versions as they
// were, since its trigger's when clause is false and no function runs.
func TestIssuesNeverAppendedHoldEveryIssueAtLastSeqZeroThroughEachWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, issuesNeverAppendedVersion))
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, next_number) values ('NEVR', 'Never', 'alice', 20), ('MOVE', 'Moves', 'alice', 20)`)
	var rows [][]any
	for number := 1; number <= 6; number++ {
		rows = append(rows, []any{fmt.Sprintf("NEVR-%d", number), "NEVR", number, "Issue", "todo", `{"kind":"user","id":"alice"}`, fmt.Sprintf("%07d", number), number % 2 * number})
	}
	if _, err := store.Pool.CopyFrom(ctx, pgx.Identifier{"issues"}, []string{"key", "project_key", "number", "title", "status", "created_by", "rank", "last_seq"}, pgx.CopyFromRows(rows)); err != nil {
		t.Fatalf("copy the issues: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, issuesNeverAppendedVersion)); err != nil {
		t.Fatalf("apply %d: %v", issuesNeverAppendedVersion, err)
	}

	exact := func(after string, want ...string) {
		t.Helper()
		var held, atZero []string
		if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(key order by key), '{}') from issues_never_appended`).Scan(&held); err != nil {
			t.Fatalf("after %s: read issues_never_appended: %v", after, err)
		}
		if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(key order by key), '{}') from issues where last_seq = 0`).Scan(&atZero); err != nil {
			t.Fatalf("after %s: read the issues at last_seq 0: %v", after, err)
		}
		if !slices.Equal(held, atZero) {
			t.Fatalf("after %s, issues_never_appended holds %v, want the issues at last_seq 0, %v", after, held, atZero)
		}
		if slices.Sort(want); !slices.Equal(held, want) {
			t.Fatalf("after %s, issues_never_appended holds %v, want %v", after, held, want)
		}
	}
	exact("the migration's fill", "NEVR-2", "NEVR-4", "NEVR-6")

	rowVersion := func(key string) string {
		t.Helper()
		var xmin string
		if err := store.Pool.QueryRow(ctx, `select xmin::text from issues_never_appended where key = $1`, key).Scan(&xmin); err != nil {
			t.Fatalf("read the row of %s: %v", key, err)
		}
		return xmin
	}
	unwritten := rowVersion("NEVR-2")
	exec(`update issues set last_seq = last_seq + 1 where key = 'NEVR-1'`)
	exec(`update issues set key = key, last_seq = last_seq where key = 'NEVR-2'`)
	if after := rowVersion("NEVR-2"); after != unwritten {
		t.Fatalf("an append above 0 and an update that leaves the key and last_seq as they were rewrote NEVR-2's row (xmin %s, then %s)", unwritten, after)
	}

	for _, write := range []struct {
		name, statement string
		want            []string
	}{
		{"an insert at last_seq 0", `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('NEVR-7', 'NEVR', 7, 'Inserted', 'todo', '{"kind":"user","id":"alice"}', '0000007')`,
			[]string{"NEVR-2", "NEVR-4", "NEVR-6", "NEVR-7"}},
		{"an insert above last_seq 0", `insert into issues (key, project_key, number, title, status, created_by, rank, last_seq)
			values ('NEVR-8', 'NEVR', 8, 'Inserted', 'todo', '{"kind":"user","id":"alice"}', '0000008', 3)`,
			[]string{"NEVR-2", "NEVR-4", "NEVR-6", "NEVR-7"}},
		{"the first append of an issue at 0", `update issues set last_seq = 1 where key = 'NEVR-7'`,
			[]string{"NEVR-2", "NEVR-4", "NEVR-6"}},
		{"a later append", `update issues set last_seq = last_seq + 1 where key = 'NEVR-7'`,
			[]string{"NEVR-2", "NEVR-4", "NEVR-6"}},
		{"a write that sets last_seq back to 0", `update issues set last_seq = 0 where key = 'NEVR-7'`,
			[]string{"NEVR-2", "NEVR-4", "NEVR-6", "NEVR-7"}},
		{"several appends of issues at 0 and above in one statement", `update issues set last_seq = last_seq + 1 where key in ('NEVR-1', 'NEVR-6', 'NEVR-7')`,
			[]string{"NEVR-2", "NEVR-4"}},
		{"a delete at 0", `delete from issues where key = 'NEVR-2'`, []string{"NEVR-4"}},
		{"a delete above 0", `delete from issues where key = 'NEVR-5'`, []string{"NEVR-4"}},
	} {
		exec(write.statement)
		exact(write.name, write.want...)
	}

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('MOVE-3', 'MOVE', 3, 'Replica write', 'todo', '{"kind":"user","id":"alice"}', '0000009')`,
		`update issues set key = 'MOVE-1', project_key = 'MOVE', number = 1 where key = 'NEVR-4'`,
		`update issues set key = 'MOVE-2', project_key = 'MOVE', number = 2 where key = 'NEVR-3'`,
		`update issues set last_seq = 0 where key = 'NEVR-1'`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	exact("an insert at 0, a change of key at 0 and above it and a write back to 0 under session_replication_role = replica, which no foreign key checks", "MOVE-1", "MOVE-3", "NEVR-1")

	exec(`truncate table issues cascade`)
	exact("a truncate of issues")
}
