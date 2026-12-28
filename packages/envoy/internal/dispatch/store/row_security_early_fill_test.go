package store

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

// TestAFillFromBeforeTheMarkersIsFilledAgain: a release that knew no marker gave a row that lost its item to an owner. Such a
// row has every key, so nothing but the condition of its marker says that it is to be filled.
func TestAFillFromBeforeTheMarkersIsFilledAgain(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	// The migrations store the tuples of the catalogue and each seeded issue has a window, and each table is to hold the
	// one row of this test.
	changeRow(t, database, `set session_replication_role = replica; delete from graph_tuples; delete from embeddings; reset session_replication_role`)
	unmarked := cloneRowSecurityClasses(RowSecurityClasses)
	for name, table := range unmarked {
		table.EveryProjectWhen, table.NobodyWhen = "", ""
		unmarked[name] = table
	}
	type lostRow struct {
		insert string
		args   []any
	}
	rows := map[string]lostRow{}
	for table, held := range itemCopies {
		rows[table] = lostRow{held.insert, []any{held.standing, itemOfKind(held.standing, lostItem)}}
	}
	for table, links := range lostSources {
		for _, source := range links.sources {
			if source.marker != "" && source.fromKind != "later_kind" {
				rows[table] = lostRow{links.insert, []any{source.fromKind, source.fromID, "issue", "KEYCASE-1"}}
			}
		}
	}
	tables := slices.Sorted(maps.Keys(rows))
	held := func(table string) string {
		t.Helper()
		entry := RowSecurityClasses[table]
		target := "t." + entry.TargetColumn()
		var state string
		var stored int
		if err := database.Pool.QueryRow(t.Context(), fmt.Sprintf(`select case when %s is null then 'no keys' when %s then 'its marker' else 'keys' end, count(*) over () from public.%s t`,
			target, entry.holdsMarker(target, entry.ownMarkers()), table)).Scan(&state, &stored); err != nil || stored != 1 {
			t.Fatalf("read the row of %s among %d (%v), want one row alone", table, stored, err)
		}
		return state
	}
	for _, table := range tables {
		statement, err := unmarked.fillStatement(table)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), rows[table].insert, rows[table].args...); err != nil {
			t.Fatalf("store a row of %s: %v", table, err)
		}
		var filled int
		if err := tx.QueryRow(t.Context(), statement, "(0,0)", "(4294967295,0)").Scan(&filled); err != nil || filled != 1 {
			t.Fatalf("the earlier fill of %s fills %d rows (%v), want 1", table, filled, err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if state := held(table); state != "keys" {
			t.Fatalf("after the earlier fill the row of %s holds %s, want keys without a marker", table, state)
		}
	}
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	for _, table := range tables {
		if state := held(table); state != "its marker" {
			t.Errorf("after this release's fill the row of %s holds %s, want its marker", table, state)
		}
	}
}
