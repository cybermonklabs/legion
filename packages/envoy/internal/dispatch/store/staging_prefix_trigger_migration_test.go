package store

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dbcompare"
)

// No release reads merge_bot_staging_prefixes any more, so only its rows from before have to stay, for the migration that
// drops it. A release from before the trigger went can come back by the down file, and then each built batch has to have
// one row for each of its leading parts again.
func TestABuiltBatchFillsTheStagingPrefixesOnlyWhileTheirTriggerStands(t *testing.T) {
	t.Parallel()
	const version, down = 20270101032400, "20270101032400_drop_merge_bot_staging_prefix_index.down.sql"
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, version))
	standing := func() string {
		t.Helper()
		return readText(t, database, `select concat_ws(E'\n',
			(select pg_get_functiondef(p.oid) || p.proowner::regrole || ' ' || coalesce(p.proacl::text, 'open to PUBLIC')
			 from pg_proc p where p.oid = to_regprocedure('public.merge_bot_index_staging_prefixes()')),
			(select pg_get_triggerdef(t.oid) || ' ' || t.tgenabled::text from pg_trigger t
			 where t.tgrelid = 'public.merge_bot_stagings'::regclass and t.tgname = 'merge_bot_staging_prefix_index'))`)
	}
	rowsOf := func(batch string) (rows []string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(concat_ws(' ', prefix_length, prefix_key, is_whole) order by prefix_length), '{}')
			from merge_bot_staging_prefixes where repo = 'acme/widgets' and staging = $1`, batch).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	parts := []string{`1 [[7, "first"]] f`, `2 [[7, "first"], [8, "second"]] f`, `3 [[7, "first"], [8, "second"], [9, "third"]] t`}
	requireRows := func(when, batch string, want []string) {
		t.Helper()
		if rows := rowsOf(batch); !slices.Equal(rows, want) {
			t.Errorf("%s has the rows %q, want %q", when, rows, want)
		}
	}
	build := func(when string, want []string) string {
		t.Helper()
		batch := uuid.NewString()
		execFixture(t, ctx, database, "start a batch", `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits)
			values('acme/widgets',$1,$1,'base','[{"number":7,"head":"first"},{"number":8,"head":"second"},{"number":9,"head":"third"}]','[]')`, batch)
		requireRows("a batch that isn't built, "+when+",", batch, nil)
		for _, sha := range []string{"built", "built again"} {
			execFixture(t, ctx, database, "build the batch", `update merge_bot_stagings set sha=$2 where repo='acme/widgets' and id=$1`, batch, sha)
			requireRows("a batch "+sha+", "+when+",", batch, want)
		}
		// A repository has one open batch at a time.
		execFixture(t, ctx, database, "end the batch", `update merge_bot_stagings set ended_at=now(), verdict='not_ready' where repo='acme/widgets' and id=$1`, batch)
		return batch
	}

	before := standing()
	old := build("before the migration", parts)
	if err := database.MigrateThrough(ctx, version); err != nil {
		t.Fatal(err)
	}
	if left := standing(); left != "" {
		t.Errorf("after the migration there stands:\n%s", left)
	}
	between := build("after the migration", nil)
	requireRows("after the migration, the batch from before", old, parts)

	if err := runDownFile(ctx, connectForTest(t, ctx, database), down, readMigrationText(t, down)); err != nil {
		t.Fatal(err)
	}
	if diff := dbcompare.SchemaDiff(before, standing()); diff != "" {
		t.Errorf("the down file does not give back the function and the trigger that stood before:\n%s", diff)
	}
	back := build("after the down file", parts)

	if err := database.MigrateThrough(ctx, version); err != nil {
		t.Fatal(err)
	}
	if left := standing(); left != "" {
		t.Errorf("after the second upgrade there stands:\n%s", left)
	}
	build("after the second upgrade", nil)
	requireRows("after the second upgrade, the batch from before", old, parts)
	requireRows("after the second upgrade, the batch from between the two migrations", between, nil)
	requireRows("after the second upgrade, the batch from after the down file", back, parts)
}
