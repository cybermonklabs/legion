package store

import (
	"context"
	"testing"
)

const projectVisibilityStatesVersion = 20261223014010

// TestTheProjectVisibilityStatesMigrationFillsEveryProject: the migration gives each project that
// exists before it its state row, not closing, at a revision above the database clock read before
// it ran, so no project the release before wrote answers the missing-row fault.
func TestTheProjectVisibilityStatesMigrationFillsEveryProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, projectVisibilityStatesVersion-1)
	if _, err := db.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'olga@example.com', 'public'),
			('PRIV', 'Private', 'olga@example.com', 'private');
	`); err != nil {
		t.Fatalf("seed a public and a private project before the migration: %v", err)
	}
	var clock int64
	if err := db.Pool.QueryRow(ctx, `select (extract(epoch from clock_timestamp()) * 1000000)::bigint`).Scan(&clock); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate over the projects: %v", err)
	}
	for _, key := range []string{"PUB", "PRIV"} {
		var closing, stamped bool
		var revision int64
		if err := db.Pool.QueryRow(ctx, `
			select closing, closing_since is not null, visibility_revision from project_visibility_states where project_key = $1
		`, key).Scan(&closing, &stamped, &revision); err != nil {
			t.Errorf("read %s's state row after the migration: %v", key, err)
			continue
		}
		if closing || stamped || revision <= clock {
			t.Errorf("%s's state row after the migration = closing %t, closing_since set %t, revision %d; want not closing, no closing_since, revision above %d",
				key, closing, stamped, revision, clock)
		}
	}
}
