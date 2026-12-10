package storetest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A database Restore hands back holds every row of its source: each table's count and a digest of
// its rows read the same on both, over a fixture that writes a project, issues, a comment, an
// event and a check's result, so a dump or a restore that dropped or changed a row of any table
// fails here by the table's name. A tool that does not run, and a tool of another major than the
// server's, fail the restore, naming the tool's version and the server's, rather than skip it: a
// skipped restore would read as a pass of every test that restores.
func TestARestoredDatabaseHoldsEveryRowOfItsSource(t *testing.T) {
	t.Parallel()
	t.Run("every row of every table", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		source := Open(t)
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('RESTORE', 'Restore', 'alice')`,
			`insert into issues (key, project_key, number, title, status, created_by, rank) values
				('RESTORE-1', 'RESTORE', 1, 'First', 'todo', '{"kind":"user","id":"alice"}', 'U'),
				('RESTORE-2', 'RESTORE', 2, 'Second, with a ''quote''', 'done', '{"kind":"session","id":"implementer"}', 'V')`,
			`insert into comments (issue_key, author, body)
				values ('RESTORE-1', '{"kind":"user","id":"alice"}', E'A body with a line end\nand ünïcode.')`,
			`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
				('RESTORE-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{"body":"A body"}', false, '2026-11-30T12:00:00Z'),
				('RESTORE-2', 1, 'issue.closed', '{"kind":"session","id":"implementer"}', '{}', false, '2026-11-30T13:00:00Z')`,
		} {
			if _, err := source.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("write the restore fixture: %v", err)
			}
		}
		before := tableDigests(t, source)
		if before[`public.issues`].rows != 2 || before[`public.comments`].rows != 1 || before[`public.events`].rows != 2 {
			t.Fatalf("the fixture holds %d issues, %d comments and %d events; want 2, 1 and 2",
				before[`public.issues`].rows, before[`public.comments`].rows, before[`public.events`].rows)
		}
		after := tableDigests(t, Restore(t, source))
		for table, want := range before {
			got, restored := after[table]
			switch {
			case !restored:
				t.Errorf("%s: %d rows in the source, and no such table restored", table, want.rows)
			case got != want:
				t.Errorf("%s: %d rows of digest %s in the source, %d rows of digest %s restored", table, want.rows, want.digest, got.rows, got.digest)
			}
		}
		for table := range after {
			if _, held := before[table]; !held {
				t.Errorf("%s: restored, and the source holds no such table", table)
			}
		}
	})

	t.Run("a tool that does not run fails the restore, naming it", func(t *testing.T) {
		t.Parallel()
		err := requireServerMajor(context.Background(), []string{"env", "PATH=/nonexistent"}, "pg_dump", 180007)
		if err == nil {
			t.Fatal("pg_dump run with no PATH passed the check; want it refused")
		}
		for _, want := range []string{"pg_dump --version", "did not run", "18.7 (server_version_num 180007)", `PATH=/nonexistent`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal reads %q; want it to name %q", err, want)
			}
		}
	})

	t.Run("a tool of another major fails the restore, naming both versions", func(t *testing.T) {
		t.Parallel()
		err := toolAgrees("pg_restore", toolsPlace(nil), "pg_restore (PostgreSQL) 17.2 (Debian 17.2-1)", 180007)
		if err == nil {
			t.Fatal("pg_restore 17.2 passed the check of a PostgreSQL 18.7 server; want it refused")
		}
		for _, want := range []string{"pg_restore (PostgreSQL) 17.2", "major 17", "18.7 (server_version_num 180007)", "major 18"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal reads %q; want it to name %q", err, want)
			}
		}
		if err := toolAgrees("pg_restore", toolsPlace(nil), "pg_restore (PostgreSQL) 18.6", 180007); err != nil {
			t.Errorf("pg_restore 18.6 against a PostgreSQL 18.7 server: %v; want it taken, one major", err)
		}
		if err := toolAgrees("pg_dump", toolsPlace(nil), "pg_dump: unknown", 180007); err == nil {
			t.Error("a --version naming no PostgreSQL version passed the check; want it refused")
		}
	})
}

// tableDigest is one table's row count and an md5 of its rows' text, each row in its own line,
// in the order of that text.
type tableDigest struct {
	rows   int64
	digest string
}

// tableDigests reads the digest of every table rowCounts counts, by its schema-qualified name.
func tableDigests(t *testing.T, database *store.Store) map[string]tableDigest {
	t.Helper()
	ctx := context.Background()
	counts, err := rowCounts(ctx, database.Pool)
	if err != nil {
		t.Fatalf("count the rows of every table: %v", err)
	}
	digests := make(map[string]tableDigest, len(counts))
	for table := range counts {
		var read tableDigest
		statement := fmt.Sprintf(`select count(*), md5(coalesce(string_agg(t::text, E'\n' order by t::text), '')) from %s t`, table)
		if err := database.Pool.QueryRow(ctx, statement).Scan(&read.rows, &read.digest); err != nil {
			t.Fatalf("read the digest of %s: %v", table, err)
		}
		digests[table] = read
	}
	return digests
}
