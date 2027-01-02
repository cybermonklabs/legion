//go:build testhooks

package store

import "testing"

// TestAKeyFillUnderWayWaitsForTheReleaseOfTheDirectPosts: the release pass that makes the comments writes the rows that
// the fill of an older server is walking over.
func TestAKeyFillUnderWayWaitsForTheReleaseOfTheDirectPosts(t *testing.T) {
	t.Parallel()
	const waits = 20270102002900
	before := migrationBefore(t, waits)
	for name, tc := range map[string]struct {
		begun, ended []string
		paused       bool
	}{
		"not begun": {},
		"ended":     {ended: stepsOfTheReleaseBefore()},
		"under way": {begun: []string{"asks"}, ended: []string{"issues"}, paused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			changeRow(t, database, `delete from key_fills`)
			setKeyFillSteps(t, database, tc.begun, 7, tc.ended)
			changeRow(t, database, unpauseKeyFill)
			steps := `select coalesce(string_agg(concat_ws(' ', table_name, next_block, started_at, done_at), '; ' order by table_name), '') from key_fills`
			var place string
			if err := database.Pool.QueryRow(t.Context(), steps).Scan(&place); err != nil {
				t.Fatal(err)
			}
			migrateAbove(t, database, before, waits)
			requireKeyFillPaused(t, database, "after the migration", tc.paused)
			contentWant(t, database, steps, place)
		})
	}
}
