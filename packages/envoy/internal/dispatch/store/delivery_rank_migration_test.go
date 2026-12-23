package store

import (
	"context"
	"io/fs"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// TestDeliveryRankMigrationsKeepOldWriters checks the actual migration statements on a bloated
// 6,000-issue database. It measures each statement's transaction and verifies its table locks.
// No migration rewrites issues. An old writer first holds the issues table, which must make the
// issue trigger's migration time out. Once the triggers are installed, an old writer's ordinary
// SQL must advance the revision.
//
//nolint:paralleltest // this test reports migration timings without another test's database load.
func TestDeliveryRankMigrationsKeepOldWriters(t *testing.T) {
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, 20261212070412))
	const issueCount = 96
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('MIG', 'Migration', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'MIG-' || n, 'MIG', n, repeat('x', 256), '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::integer) n`, issueCount); err != nil {
		t.Fatal(err)
	}
	var initialBytes int64
	if err := db.Pool.QueryRow(ctx, `select pg_relation_size('issues')`).Scan(&initialBytes); err != nil {
		t.Fatal(err)
	}
	snapshot, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Rollback(ctx)
	var count int
	if err := snapshot.QueryRow(ctx, `select count(*) from issues`).Scan(&count); err != nil || count != issueCount {
		t.Fatalf("snapshot contains %d issues, want %d: %v", count, issueCount, err)
	}
	for range 3 {
		if _, err := db.Pool.Exec(ctx, `update issues set updated_at = updated_at + interval '1 second' where project_key = 'MIG'`); err != nil {
			t.Fatal(err)
		}
	}
	var bloatedBytes int64
	var beforeNode uint32
	if err := db.Pool.QueryRow(ctx, `select pg_relation_size('issues'), pg_relation_filenode('issues')`).Scan(&bloatedBytes, &beforeNode); err != nil {
		t.Fatal(err)
	}
	if bloatedBytes <= initialBytes {
		t.Fatalf("the fixture did not bloat: initial %d bytes, after updates %d", initialBytes, bloatedBytes)
	}
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("issues: %d rows, initial %d bytes, bloated %d bytes, filenode %d", count, initialBytes, bloatedBytes, beforeNode)

	trigger, err := fs.ReadFile(migrationFiles, "migrations/20261212070505_delivery_rank_issue_trigger.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	old, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `update issues set rank = 'A' where key = 'MIG-1'`); err != nil {
		t.Fatal(err)
	}
	blocked, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = blocked.Exec(ctx, string(trigger))
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("issue trigger migration while the old writer holds issues = %v, want lock timeout SQLSTATE %s", err, pgerrcode.LockNotAvailable)
	}
	t.Logf("an open old writer made the issue trigger migration return PostgreSQL %s at its lock timeout", pgerrcode.LockNotAvailable)
	if err := blocked.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	for _, migration := range []struct{ file, table, mode string }{
		{"20261212070412_delivery_rank_revisions.up.sql", "delivery_rank_issue_revisions", "AccessExclusiveLock"},
		{"20261212070437_delivery_rank_project_revisions.up.sql", "delivery_rank_project_revisions", "AccessExclusiveLock"},
		{"20261212070505_delivery_rank_issue_trigger.up.sql", "issues", "ShareRowExclusiveLock"},
		{"20261212070521_delivery_rank_link_trigger.up.sql", "issue_links", "ShareRowExclusiveLock"},
		{"20261212070554_delivery_rank_setting_trigger.up.sql", "project_rank_orders", "ShareRowExclusiveLock"},
		{"20261212092902_delivery_rank_visibility_trigger.up.sql", "projects", "ShareRowExclusiveLock"},
	} {
		body, err := fs.ReadFile(migrationFiles, "migrations/"+migration.file)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", migration.file, err)
		}
		var held bool
		if err := tx.QueryRow(ctx, `select exists (select from pg_locks where pid = pg_backend_pid() and relation = $1::regclass and mode = $2 and granted)`, migration.table, migration.mode).Scan(&held); err != nil || !held {
			t.Fatalf("%s held %s on %s = %t: %v", migration.file, migration.mode, migration.table, held, err)
		}
		var node uint32
		if err := tx.QueryRow(ctx, `select pg_relation_filenode('issues')`).Scan(&node); err != nil || node != beforeNode {
			t.Fatalf("%s rewrote issues: filenode %d became %d: %v", migration.file, beforeNode, node, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: lock %s on %s, transaction %s, issues filenode %d", migration.file, migration.mode, migration.table, time.Since(began), node)
		if migration.table == "delivery_rank_issue_revisions" {
			// The old server can write after the revision table's transaction and before the
			// trigger. The new reader is not deployed in that interval.
			if _, err := db.Pool.Exec(ctx, `update issues set rank = 'B' where key = 'MIG-1'`); err != nil {
				t.Fatal(err)
			}
			var revision int64
			if err := db.Pool.QueryRow(ctx, `select `+IssueRankRevisionOf("'MIG-1'")).Scan(&revision); err != nil || revision != 0 {
				t.Fatalf("pre-trigger old writer left revision %d, want 0: %v", revision, err)
			}
		}
	}
	if _, err := db.Pool.Exec(ctx, `update issues set priority = 1 where key = 'MIG-1'`); err != nil {
		t.Fatal(err)
	}
	var revision int64
	if err := db.Pool.QueryRow(ctx, `select `+IssueRankRevisionOf("'MIG-1'")).Scan(&revision); err != nil || revision != 1 {
		t.Fatalf("old writer left revision %d, want 1: %v", revision, err)
	}
	t.Logf("an old writer after trigger installation advanced the issue revision to %d", revision)
}
