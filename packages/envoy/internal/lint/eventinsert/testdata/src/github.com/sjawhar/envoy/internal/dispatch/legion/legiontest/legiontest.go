// Package legiontest seeds a synthetic Legion history into a test database.
package legiontest

// Seed bulk-inserts the history's events.
func Seed(exec func(string, ...any)) {
	events := `
		insert into events (issue_key, seq, type)
		select issue, seq, kind from unnest($1::text[], $2::int[], $3::text[]) as seeded(issue, seq, kind)`
	exec(events) // allowed: the fixture seeder's one insert, which eventinsert.Writers counts, is the literal above
}
