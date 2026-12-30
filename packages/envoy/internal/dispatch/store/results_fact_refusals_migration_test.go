package store

import (
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

func TestResultsFactRefusalsCanRollBackAndRedeploy(t *testing.T) {
	t.Parallel()
	const version = 20261227175023
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, version))
	databaseURL := database.Pool.Config().ConnString()
	before := schemaDump(t, databaseURL)
	if err := database.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("migrate Results refusals: %v", err)
	}
	rows := []struct {
		table, insert string
	}{
		{"commit_pull_coverage", `insert into commit_pull_coverage (repo, sha, unread_reason, failure)
			values ('acme/widgets', 'commit', 'read_refused', 'forbidden')`},
		{"branch_commit_reads", `insert into branch_commit_reads (repo, branch, sha, read_at, unread_reason, failure)
			values ('acme/widgets', 'main', 'commit', now(), 'read_refused', 'forbidden')`},
		{"commit_holds_unread", `insert into commit_holds_unread (repo, commit_sha, merge_sha, failed_by, failed_at, unread_reason, failure)
			values ('acme/widgets', 'commit', 'merge', 'fill', now(), 'read_refused', 'forbidden')`},
		{"pull_request_merge_unread", `insert into pull_request_merge_unread (repo, number, failed_by, failed_at, unread_reason, failure)
			values ('acme/widgets', 7, 'fill', now(), 'read_refused', 'forbidden')`},
	}
	for _, row := range rows {
		if _, err := database.Pool.Exec(ctx, row.insert); err != nil {
			t.Fatalf("seed %s: %v", row.table, err)
		}
	}
	for _, migration := range shippedMigrations(t) {
		if migration.Version == version && migration.Down != "" {
			if _, err := database.Pool.Exec(ctx, migration.Down); err != nil {
				t.Fatalf("roll back Results refusals: %v", err)
			}
		}
	}
	for _, row := range rows {
		var reason, failure string
		if err := database.Pool.QueryRow(ctx, "select unread_reason, failure from "+row.table).Scan(&reason, &failure); err != nil {
			t.Fatalf("read rolled-back %s fact: %v", row.table, err)
		}
		if reason != "read_failed" || failure != "forbidden" {
			t.Errorf("rolled-back %s fact = (%q, %q), want (read_failed, forbidden)", row.table, reason, failure)
		}
		if _, err := database.Pool.Exec(ctx, "update "+row.table+" set unread_reason = 'read_refused'"); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Errorf("write a new refusal to rolled-back %s: %v, want check violation", row.table, err)
		}
	}
	if diff := dbcompare.SchemaDiff(before, schemaDump(t, databaseURL)); diff != "" {
		t.Errorf("Results refusals rollback changed the preceding schema:\n%s", diff)
	}
	if err := database.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("redeploy Results refusals: %v", err)
	}
	for _, row := range rows {
		if _, err := database.Pool.Exec(ctx, "update "+row.table+" set unread_reason = 'read_refused'"); err != nil {
			t.Errorf("write refusal to redeployed %s: %v", row.table, err)
		}
	}
}
