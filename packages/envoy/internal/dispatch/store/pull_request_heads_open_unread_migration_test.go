package store

import (
	"context"
	"testing"
	"time"
)

// pullRequestHeadsOpenUnreadVersion is the migration that leaves every open pull request's head
// row unread once, so the delivery reconcile, which from its release reads an open row only while
// it is unread, reads each open row once more (delivery.ListStalePullRequestHeads).
const pullRequestHeadsOpenUnreadVersion = 20261129203708

// TestTheOpenUnreadMigrationLeavesEveryOpenRowUnread: the census counts no row; after the
// migration every open row is unread, an open row that was unread stays so, and a merged or a
// closed row keeps the time its read stamped, so the merged arm offers no merged row it did not
// offer before and no closed row is read at all.
func TestTheOpenUnreadMigrationLeavesEveryOpenRowUnread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, pullRequestHeadsOpenUnreadVersion-1)
	read := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		number int
		state  string
		read   *time.Time
	}{{1, "open", &read}, {2, "open", nil}, {3, "merged", &read}, {4, "closed", &read}} {
		if _, err := store.Pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, state, checked_at) values ('acme/widgets', $1, repeat('a', 40), $2, $3)
		`, row.number, row.state, row.read); err != nil {
			t.Fatalf("seed the %s row #%d: %v", row.state, row.number, err)
		}
	}

	if got := censusCount(t, store, pullRequestHeadsOpenUnreadVersion); got != 0 {
		t.Fatalf("census = %d, want 0: the migration refuses no row", got)
	}
	if err := store.migrate(ctx, migrationsThrough(t, pullRequestHeadsOpenUnreadVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", pullRequestHeadsOpenUnreadVersion, err)
	}

	for _, want := range []struct {
		number int
		read   *time.Time
	}{{1, nil}, {2, nil}, {3, &read}, {4, &read}} {
		var checked *time.Time
		if err := store.Pool.QueryRow(ctx, `
			select checked_at from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, want.number).Scan(&checked); err != nil {
			t.Fatalf("read #%d: %v", want.number, err)
		}
		switch {
		case want.read == nil && checked != nil:
			t.Errorf("#%d is read at %v after the migration, want unread", want.number, checked)
		case want.read != nil && (checked == nil || !checked.Equal(*want.read)):
			t.Errorf("#%d is read at %v after the migration, want the read it held, %v", want.number, checked, want.read)
		}
	}
}
