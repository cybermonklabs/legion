package store

import (
	"context"
	"slices"
	"testing"
)

// The down files of the merge bot's notice columns each drop their columns and the version row of
// their migration in one transaction, as README's rollback runs them (psql --single-transaction), so
// the next migrate of a build that reads the columns adds them again. A version row that stays makes
// the runner skip the migration, and that build's reads and writes of the columns then fail: an
// intent of a merge writes notice_issues.
func TestTheMergeBotNoticeDownFilesLetTheNextMigrateAddTheirColumnsAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := []struct {
		version int
		name    string
		table   string
		columns []string
	}{
		{20270101101042, "20270101101042_merge_bot_merges_notices", "merge_bot_merges", []string{"notice_issues", "refused_notices"}},
		{20270101101041, "20270101101041_merge_bot_tells_refused", "merge_bot_tells", []string{"refused"}},
		{20270101101040, "20270101101040_merge_bot_staging_left_unproven_check", "merge_bot_staging_left", []string{"unproven_check"}},
	}
	store := openMigratedTestStore(t, files[0].version)
	held := func(table string, columns []string) []string {
		t.Helper()
		var found []string
		if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(column_name::text order by column_name), '{}') from information_schema.columns
			where table_schema='public' and table_name=$1 and column_name=any($2)`, table, columns).Scan(&found); err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		return found
	}
	recorded := func(version int) bool {
		t.Helper()
		var is bool
		if err := store.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, version).Scan(&is); err != nil {
			t.Fatalf("read whether %d is recorded: %v", version, err)
		}
		return is
	}
	for _, f := range files {
		if got := held(f.table, f.columns); !slices.Equal(got, f.columns) || !recorded(f.version) {
			t.Fatalf("before %s.down.sql %s holds %v and %d is recorded %t; want %v, recorded", f.name, f.table, got, f.version, recorded(f.version), f.columns)
		}
		if err := runDownFile(ctx, connectForTest(t, ctx, store), f.name+".down.sql", readMigrationText(t, f.name+".down.sql")); err != nil {
			t.Fatalf("run %s.down.sql: %v", f.name, err)
		}
		if got := held(f.table, f.columns); len(got) != 0 {
			t.Errorf("after %s.down.sql %s still holds %v", f.name, f.table, got)
		}
		if recorded(f.version) {
			t.Errorf("after %s.down.sql schema_migrations still records %d, so the next migrate skips it and adds no %v to %s", f.name, f.version, f.columns, f.table)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, files[0].version)); err != nil {
		t.Fatalf("migrate through %d again: %v", files[0].version, err)
	}
	for _, f := range files {
		if got := held(f.table, f.columns); !slices.Equal(got, f.columns) || !recorded(f.version) {
			t.Errorf("after the next migrate %s holds %v and %d is recorded %t; want %v, recorded", f.table, got, f.version, recorded(f.version), f.columns)
		}
	}
}
