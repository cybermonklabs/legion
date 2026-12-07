package store

import "testing"

func TestTheProjectRankOrderMigrationKeepsAnExistingProject(t *testing.T) {
	t.Parallel()
	const version = 20261201141645
	ctx := t.Context()
	database := openEmptyTestStore(t)
	if err := database.migrate(ctx, migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate to the schema before %d: %v", version, err)
	}
	// Name only the columns the previous release inserts on project creation.
	var before string
	if err := database.Pool.QueryRow(ctx, `
		insert into projects as p (key, name, default_assignee) values ('RANK', 'Ranked work', 'alice')
		returning to_jsonb(p)::text
	`).Scan(&before); err != nil {
		t.Fatalf("create the project before %d: %v", version, err)
	}

	if err := database.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("migrate through %d: %v", version, err)
	}
	var after, rankOrder string
	var stored *string
	if err := database.Pool.QueryRow(ctx, `
		select (to_jsonb(p) - 'rank_order')::text, coalesce(p.rank_order, 'priority_first'), p.rank_order
		from projects p where p.key = 'RANK'
	`).Scan(&after, &rankOrder, &stored); err != nil {
		t.Fatalf("read the migrated project: %v", err)
	}
	if after != before {
		t.Errorf("the migration changed the existing columns:\n before %s\n after  %s", before, after)
	}
	if rankOrder != "priority_first" || stored != nil {
		t.Errorf("the migrated project reads rank_order %q with stored value %v, want priority_first with null stored", rankOrder, stored)
	}
}
