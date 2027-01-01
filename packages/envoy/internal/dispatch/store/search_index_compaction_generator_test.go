//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAKeyFillWhoseRowsMoveWritesNoNote fills the keys of search items, and each change gives every index new entries. The fill
// checks that a batch writes no other table, and a server of an earlier release checks the same. The trigger lets it pass: it
// writes no note and moves search_items_moved on.
//
// Negative control: a trigger that notes these rows stops the fill.
func TestAKeyFillWhoseRowsMoveWritesNoNote(t *testing.T) {
	t.Parallel()
	const items = 300
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		select 'ALPHA-' || n, 'ALPHA', n, 'Lantern ' || n, lpad(n::text, 20, '0'), '{"kind":"user","id":"carol"}' from generate_series(1, $1::int) n`, items)
	contentExec(t, database, `insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, text, search)
		select 'issue', key, project_key, key, now(), 'issue', key, title, to_tsvector('english', title) from issues where project_key = 'ALPHA'`)
	_, keys := rowSecurityStoredProtection(t, database, "search_items")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update search_items set `+strings.Join(keys, ` = null, `)+` = null`)
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `create index planted on search_items (subject_project); delete from search_items_unwritten; alter sequence search_items_moved restart`)
	fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.table != "search_items" })
	err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills)
	var stopped string
	var keyed, notes int
	var moved bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(stopped_because, ''), (select count(*) from search_items where subject_project = 'ALPHA'),
		(select count(*) from search_items_unwritten), (select is_called from search_items_moved) from key_fill_control`).Scan(&stopped, &keyed, &notes, &moved); err != nil {
		t.Fatal(err)
	}
	if err != nil || stopped != "" || keyed != items || notes != 0 || !moved {
		t.Errorf("the fill ends with %v, stopped by %q, with %d of %d items keyed, %d notes and the sequence moved on: %t; want no stop, every item, no note and true", err, stopped, keyed, items, notes, moved)
	}
}
