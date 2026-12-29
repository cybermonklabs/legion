package store

import (
	"context"
	"testing"
	"time"
)

// The stored-answers migration (20261229052000) leaves each hold the release before it stored as it
// was: a finite hold keeps its end and gets no answered_at, so a read after that end asks GitHub as
// that release's read would, and only a read that answers again stores a hold for good. Moving
// such a hold to the moment no clock reaches renewed the answer of a commit with only an old result
// from the migration's time, past the end the release before it set (INFRA-3663).
func TestTheStoredAnswersMigrationKeepsEachHoldsEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version = 20261229052000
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
