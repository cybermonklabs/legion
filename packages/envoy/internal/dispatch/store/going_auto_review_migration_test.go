package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const goingAutoReviewVersion = 20270101045622

// TestTheAutoReviewMigrationStampsWhatARunStoresOverMainsSchema: over a database that main's migrations made, where a run
// of shape 2 and a run of GoingRunShapeWithSources have stored their steps, events and plans, the Auto-review migration
// gives the three stamps the text that the generator renders, the primary-key read of 20261231231143 in it, a row that was
// stamped before it keeps its projects when it is written again, and a new row takes the run's projects only from
// GoingRunShapeWithSources on.
func TestTheAutoReviewMigrationStampsWhatARunStoresOverMainsSchema(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, goingAutoReviewVersion-1)
	for _, project := range []string{"HOME", "READ"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	rows := []struct{ table, key string }{{"going_run_steps", "step"}, {"going_run_events", "sequence"}, {"going_plans", "plan"}}
	write := func(run string, at int) {
		t.Helper()
		changeRow(t, database, `insert into going_run_steps (run_id, step, kind, body, note) values ($1, $2, 'tool', '{}', '')`, run, at)
		changeRow(t, database, `insert into going_run_events (run_id, sequence, name, data) values ($1, $2, 'text', '{}')`, run, at)
		changeRow(t, database, `insert into going_plans (run_id, plan, step, state, summary, version, proposal) values ($1, $2, $2, 'waiting', '', '', '{}')`, run, at)
	}
	store := func(shape int) string {
		t.Helper()
		var run string
		if err := database.Pool.QueryRow(t.Context(), `insert into going_runs (id, author_login, words, context, shape, state)
			values (gen_random_uuid(), 'carol', 'what is late?', '{"project":"HOME"}', $1, 'done') returning id::text`, shape).Scan(&run); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `update going_runs set copied_project_keys = copied_project_keys || '{READ}' where id = $1`, run)
		write(run, 1)
		return run
	}
	require := func(when, run string, at int, want []string) {
		t.Helper()
		for _, row := range rows {
			var held []string
			if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from `+row.table+` where run_id = $1 and `+row.key+` = $2`, run, at).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(held) != fmt.Sprint(want) || (held == nil) != (want == nil) {
				t.Errorf("%s: %s row %d belongs to %v too, want %v", when, row.table, at, held, want)
			}
		}
	}
	both := []string{"HOME", "READ"}
	autoReview, noted := store(2), store(GoingRunShapeWithSources)
	require("control: before the migration, a row of a shape 2 run", autoReview, 1, both)
	require("before the migration, a row of a run that notes its sources", noted, 1, both)

	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate over main's schema: %v", err)
	}
	up, err := RowSecurityGoingAutoReviewSQL()
	if err != nil {
		t.Fatal(err)
	}
	down, err := RowSecurityGoingAutoReviewDownSQL()
	if err != nil {
		t.Fatal(err)
	}
	stamps := func(unlike []string) []string {
		return slices.DeleteFunc(unlike, func(name string) bool {
			return !slices.ContainsFunc(goingRunRecords, func(table string) bool {
				return strings.Contains(name, " "+table+"_row_security_stamp(")
			})
		})
	}
	if unlike := stamps(unlikeGenerated(t, database, statedFunctions(t, up), nil)); len(unlike) > 0 {
		t.Errorf("the database holds another %v than RowSecurityGoingAutoReviewSQL renders", unlike)
	}
	if unlike := stamps(unlikeGenerated(t, database, statedFunctions(t, down), nil)); len(unlike) != len(goingRunRecords) {
		t.Errorf("control: the stamps as 20261231231143 left them differ from the database's in %v, want all of %v", unlike, goingRunRecords)
	}
	for _, function := range goingRunRecords {
		var read bool
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::regprocedure) like '%from public.going_runs p where (p.id = t.run_id);%'`,
			"public."+function+"_row_security_stamp()").Scan(&read); err != nil {
			t.Fatal(err)
		}
		if !read {
			t.Errorf("the stamp of %s does not read its run by id in a statement of its own, as 20261231231143 made it", function)
		}
	}

	for _, row := range rows {
		changeRow(t, database, `update `+row.table+` set run_id = run_id where run_id = any($1::uuid[])`, []string{autoReview, noted})
	}
	require("a row of a shape 2 run written again after the migration", autoReview, 1, both)
	require("a row of a run that notes its sources written again after the migration", noted, 1, both)
	write(autoReview, 2)
	write(noted, 2)
	require("a new row of a shape 2 run", autoReview, 2, nil)
	require("a new row of a run that notes its sources", noted, 2, both)
}
