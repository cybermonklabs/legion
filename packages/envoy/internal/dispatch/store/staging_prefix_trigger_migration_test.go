package store

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

// The rows from before stay for the migration that drops merge_bot_staging_prefixes. A build that still checks
// the groups of GitHub's merge queue finds a tested tree by these rows, so it needs the down file before it
// serves again. TestEveryDownFileRestoresTheSchemaBeforeItsUp compares the trigger and its function.
func TestABuiltBatchFillsTheStagingPrefixesOnlyWhileTheirTriggerStands(t *testing.T) {
	t.Parallel()
	const version, down = 20270101032400, "20270101032400_drop_merge_bot_staging_prefix_index.down.sql"
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, version))
	filled := []string{`1 [[7, "first"]] f`, `2 [[7, "first"], [8, "second"]] t`}
	type batch struct {
		id, built string
		want      []string
	}
	var batches []batch
	build := func(when string, want []string) {
		t.Helper()
		id := uuid.NewString()
		execFixture(t, ctx, database, "start a batch", `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits)
			values('acme/widgets',$1,$1,'base','[{"number":7,"head":"first"},{"number":8,"head":"second"}]','[]')`, id)
		// A repository has one open batch at a time.
		for _, step := range []string{`sha = 'built'`, `ended_at = now(), verdict = 'not_ready'`} {
			execFixture(t, ctx, database, "build the batch, then end it", `update merge_bot_stagings set `+step+` where repo = 'acme/widgets' and id = $1`, id)
		}
		batches = append(batches, batch{id, when, want})
		for _, b := range batches {
			var rows []string
			if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(concat_ws(' ', prefix_length, prefix_key, is_whole) order by prefix_length), '{}')
				from merge_bot_staging_prefixes where repo = 'acme/widgets' and staging = $1`, b.id).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rows, b.want) {
				t.Errorf("%s, the batch built %s has the rows %q, want %q", when, b.built, rows, b.want)
			}
		}
	}
	migrate := func() {
		t.Helper()
		if err := database.MigrateThrough(ctx, version); err != nil {
			t.Fatal(err)
		}
	}

	build("before the migration", filled)
	migrate()
	build("after the migration", nil)
	if err := runDownFile(ctx, connectForTest(t, ctx, database), down, readMigrationText(t, down)); err != nil {
		t.Fatal(err)
	}
	build("after the down file", filled)
	migrate()
	build("after the second upgrade", nil)
}
