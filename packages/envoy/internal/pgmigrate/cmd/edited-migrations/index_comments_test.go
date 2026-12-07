package main

import "testing"

// A comment on an index belongs to its relation's owner, regardless of how many columns the
// index uses. A comment already in the shipped schema must not prevent the next migration.
func TestAnOwnerCanCommentOnItsMultiColumnIndex(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "graph_t": "graph"})
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `
		create table graph_t (a int, b int);
		create index graph_pair_idx on graph_t (a, b);`})
	commented := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `
		create table graph_t (a int, b int);
		create index graph_pair_idx on graph_t (a, b);
		comment on index graph_pair_idx is 'existing comment';`})
	checkRows(t, []fileRow{
		{"the index's owner comments on it", history, records, records,
			"-- owner: graph\ncomment on index graph_pair_idx is 'new comment';", ""},
		{"another owner cannot comment on it", history, records, records,
			"-- owner: issues\ncomment on index graph_pair_idx is 'new comment';",
			`owner "issues" cannot ` + ownedText(`comment on index "graph_pair_idx"`, "graph")},
		{"an existing index comment permits the next migration", commented, records, records,
			"-- owner: graph\ncomment on table graph_t is 'next migration';", ""},
	})
}
