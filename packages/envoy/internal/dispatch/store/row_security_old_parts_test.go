//go:build testhooks

package store

import (
	"slices"
	"testing"
)

func TestTheOldTablesOfPartsTakeNoKeys(t *testing.T) {
	t.Parallel()
	ended := RowSecurityClasses.keysEnded()
	if want := []string{
		"ask_block_state", "ask_block_texts", "ask_blocks", "comment_block_state", "comment_block_texts", "comment_blocks", "post_body_history",
	}; !slices.Equal(ended, want) {
		t.Fatalf("the tables that take no keys any more are %v, want %v", ended, want)
	}
	for _, fill := range rowSecurityKeyFills() {
		if slices.Contains(ended, fill.table) {
			t.Errorf("the key fill takes the step %s for %s", fill.progress, fill.table)
		}
	}
	for name, table := range RowSecurityClasses {
		for _, parent := range slices.Concat(table.Parents, table.Targets) {
			if slices.Contains(ended, parent.Table) && !table.KeysEnded {
				t.Errorf("%s takes its keys from %s, which gets none any more", name, parent.Table)
			}
		}
	}

	database := openTestStore(t)
	var passed []string
	var open int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select coalesce(array_agg(p.proname || ' to ' || old.name), '{}') from pg_proc p, unnest($1::text[]) old (name)
			where p.proname like '%row_security_propagate' and p.prosrc like '%update public.' || old.name || ' %'),
		       (select count(*) from unnest($1::text[]) old (name) left join key_fills f on f.table_name = old.name where f.done_at is null)`,
		ended).Scan(&passed, &open); err != nil {
		t.Fatalf("read which functions pass keys on to the old tables: %v", err)
	}
	if len(passed) != 0 || open != 0 {
		t.Fatalf("the functions %v pass keys on, and %d steps of the key fill are open, want none", passed, open)
	}
}
