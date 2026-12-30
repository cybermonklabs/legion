package store

import (
	"context"
	"testing"
	"time"
)

func TestTheStoredAnswersMigrationKeepsEachHoldsEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version = 20261230123814
	const sha = "3535353535353535353535353535353535353535"
	migrated := openMigratedTestStore(t, migrationBefore(t, version))
	var seeded time.Time
	if err := migrated.Pool.QueryRow(ctx, `insert into commit_pull_reads (repo, sha, not_before, answered)
		values ('acme/widgets', $1, now() + interval '3 hours', true) returning not_before`, sha).Scan(&seeded); err != nil {
		t.Fatalf("store a hold as the release before the migration stores it: %v", err)
	}
	if err := migrated.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("apply the stored-answers migration: %v", err)
	}
	var until time.Time
	var answeredAt *time.Time
	if err := migrated.Pool.QueryRow(ctx, `select not_before, answered_at from commit_pull_reads where sha = $1`, sha).Scan(&until, &answeredAt); err != nil {
		t.Fatalf("read the hold after the migration: %v", err)
	}
	if !until.Equal(seeded) || answeredAt != nil {
		t.Fatalf("after the migration the hold ends at %s with answered_at %v, want its end %s kept and no answered_at", until, answeredAt, seeded)
	}
}
