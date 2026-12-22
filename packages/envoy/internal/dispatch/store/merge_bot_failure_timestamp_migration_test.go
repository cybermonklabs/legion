package store

import "testing"

func TestMergeBotFailureTimestampMigrationDropsAndRestoresTheColumn(t *testing.T) {
	t.Parallel()
	const version = 20261222105739
	ctx := t.Context()
	s := openMigratedTestStore(t, migrationBefore(t, version))
	checkColumn := func(want string) {
		t.Helper()
		var got string
		err := s.Pool.QueryRow(ctx, `select coalesce((
			select case when not attnotnull and atttypid='jsonb'::regtype then 'nullable JSONB' else 'other' end
			from pg_attribute where attrelid='merge_bot_stagings'::regclass and attname='first_failure' and not attisdropped
		), 'absent')`).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("merge_bot_stagings.first_failure: %s, %v; want %s", got, err, want)
		}
	}
	checkColumn("nullable JSONB")
	up := migrationsThrough(t, version)
	if err := s.migrate(ctx, up); err != nil {
		t.Fatal(err)
	}
	checkColumn("absent")
	down, err := migrationFiles.ReadFile("migrations/20261222105739_merge_bot_drop_first_failure.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	checkColumn("nullable JSONB")
	if err := s.migrate(ctx, up); err != nil {
		t.Fatal(err)
	}
	checkColumn("absent")
}
