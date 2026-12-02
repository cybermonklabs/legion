package store

import (
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// These are the two migrations the deploy's census reads before it fills priority_members.
const (
	priorityMembersVersion    = 20261202012639
	issuesOpenInFlightVersion = 20261202012734
)

// TestThePriorityMembersMigrationFillsEveryStoredRelation checks the census at the depth limit,
// the backfill over an earlier schema, the rebuild of a copy that bypassed the triggers, and
// whether the census reports the existing tables the backfill migration locks.
func TestThePriorityMembersMigrationFillsEveryStoredRelation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	before := migrationBefore(t, priorityMembersVersion)
	database := openMigratedTestStore(t, before)
	seedPriorityMembershipBeforeMigration(t, database)

	// One more link under CORE-33 reaches a 33rd parent. The census must count that issue
	// alone, not the 32-link chain the projection is required to represent.
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		values ('SIDE-2', 'SIDE', 2, 'Over the depth limit', '{"kind":"user","id":"alice"}', '2', 'CORE-33')
	`); err != nil {
		t.Fatalf("write the issue beyond the limit: %v", err)
	}
	migrations := migrationsThrough(t, issuesOpenInFlightVersion)
	checkCensus := func(membersCount int64) {
		t.Helper()
		report, err := census(ctx, database.Pool.Config().ConnString(), migrations, pgmigrate.CensusOptions{})
		if err != nil {
			t.Fatalf("take the deploy's census: %v", err)
		}
		if len(report.Pending) != 2 || report.Refused() != (membersCount != 0) {
			t.Fatalf("want both migrations pending, with a refusal only above the depth limit:\n%s", reportText(report))
		}
		for i, version := range []int{priorityMembersVersion, issuesOpenInFlightVersion} {
			entry := report.Pending[i]
			want := int64(0)
			if version == priorityMembersVersion {
				want = membersCount
			}
			if entry.Migration.Version != version || entry.Count == nil || *entry.Count != want {
				t.Fatalf("want version %d's census to answer %d:\n%s", version, want, reportText(report))
			}
		}
	}
	checkCensus(1)
	if _, err := database.Pool.Exec(ctx, `delete from issues where key = 'SIDE-2'`); err != nil {
		t.Fatalf("remove the issue beyond the limit: %v", err)
	}
	checkCensus(0)

	want := prioritytest.ExpectedMembers(prioritytest.ReadRawRows(t, database.Pool))
	if len(want) != 65 {
		t.Fatalf("the fixture has %d pairs, want 33 live and 32 gone", len(want))
	}
	if err := database.migrate(ctx, migrations); err != nil {
		t.Fatalf("apply the two migrations: %v", err)
	}
	t.Run("backfill", func(t *testing.T) {
		prioritytest.CheckMembers(t, database.Pool, want)
	})
	t.Run("rebuild", func(t *testing.T) {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin rebuilding the copy: %v", err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `
			alter table issues disable trigger user;
			alter table priority_tuples disable trigger user;
			truncate priority_members;
		`); err != nil {
			t.Fatalf("empty priority_members with triggers off: %v", err)
		}
		if _, err := tx.Exec(t.Context(), `select priority_members_rebuild()`); err != nil {
			t.Fatalf("rebuild priority_members: %v", err)
		}
		prioritytest.CheckMembers(t, tx, want)
	})
	t.Run("migration-locks", func(t *testing.T) {
		// The audit applies the migration without recording its version. Use a separate copy
		// of the earlier schema so the backfill check above still exercises the store runner.
		database := openMigratedTestStore(t, before)
		conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(t.Context())
		const path = "migrations/20261202012639_priority_members.up.sql"
		if err := pgmigratetest.CheckTouchedTablesAgainstLocks(t.Context(), conn, fstest.MapFS{path: migrations[path]}, "migrations"); err != nil {
			t.Fatal(err)
		}
	})
}

// seedPriorityMembershipBeforeMigration writes a 32-link tree with an own-and-carried pair, a
// retracted relation, a gone priority, and members with cached, uncached and absent events.
func seedPriorityMembershipBeforeMigration(t *testing.T, database *Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice'), ('SIDE', 'Side', 'alice');
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue ' || n,
		       case when n > 1 then 'CORE-' || (n - 1) end, '{"kind":"user","id":"alice"}', lpad(n::text, 4, '0')
		from generate_series(1, 33) n;
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('SIDE-1', 'SIDE', 1, 'No priority', '{"kind":"user","id":"alice"}', '1');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
		  ('CORE-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false, '2026-11-02T00:00:00Z'),
		  ('CORE-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false, '2026-11-01T00:00:00Z'),
		  ('CORE-2', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false, '2026-11-03T00:00:00Z');
		update issues set last_seq = 2, last_event_at_seq = 2, last_event_at = '2026-11-01T00:00:00Z',
		       claimed_by = '{"kind":"user","id":"alice"}', claimed_at = '2026-11-01T00:00:00Z'
		where key = 'CORE-1';
		update issues set last_seq = 1, status = 'done', closed_at = '2026-11-04T00:00:00Z' where key = 'CORE-2';
		insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'priority', p.id, 'priority', 'public', p.state, '2026-11-01T00:00:00Z', '{"kind":"user","id":"alice"}', 0
		from (values ('live', 'live'), ('gone', 'gone'), ('retracted', 'live')) as p(id, state);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'issue', p.issue, 'advances', 'priority', p.priority, '2026-11-01T00:00:00Z', '{"kind":"user","id":"alice"}', 0, p.asserted
		from (values ('CORE-1', 'live', true), ('CORE-2', 'live', true), ('CORE-2', 'gone', true),
		             ('CORE-1', 'retracted', true)) as p(issue, priority, asserted);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'CORE-1', 'advances', 'priority', 'retracted', '2026-11-02T00:00:00Z',
		        '{"kind":"user","id":"alice"}', 0, false);
	`); err != nil {
		t.Fatalf("seed the schema before the priority-members migration: %v", err)
	}
}
