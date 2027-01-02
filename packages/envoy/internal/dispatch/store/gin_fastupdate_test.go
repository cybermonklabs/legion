package store

import (
	"maps"
	"slices"
	"testing"
)

func keyFilledTables() []string {
	filled := map[string]bool{}
	for _, fill := range rowSecurityKeyFills() {
		for table := range RowSecurityClasses.fedBy(fill.table) {
			filled[table] = true
		}
	}
	return slices.Sorted(maps.Keys(filled))
}

func queueingGINIndexes(t *testing.T, database *Store, tables []string) []string {
	t.Helper()
	var queueing []string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(c.relname::text order by c.relname), '{}')
		from pg_index i
		join pg_class c on c.oid = i.indexrelid
		join pg_am method on method.oid = c.relam and method.amname = 'gin'
		join pg_class held on held.oid = coalesce(pg_partition_root(i.indrelid), i.indrelid)
		where held.relnamespace = 'public'::regnamespace and held.relname = any($1::text[])
			and not exists (select from pg_options_to_table(c.reloptions) where option_name = 'fastupdate' and not option_value::boolean)`,
		tables).Scan(&queueing); err != nil {
		t.Fatalf("read the GIN indexes that queue their entries: %v", err)
	}
	return queueing
}

// TestNoGINIndexOfATableThatTheKeyFillWritesQueuesItsEntries: the write that fills such a queue empties it before it
// returns, which can take longer than a transaction of the fill may.
//
// Set fastupdate = off on each GIN index of a table that the fill writes, itself or by passing keys on. With the default,
// new entries go into a queue, and the write that takes the queue past gin_pending_list_limit (4 MB) moves all of it into
// the index before it returns. On a copy of production that took from half a second to several seconds, more than a
// transaction of the fill usually has, and a save that meets the full queue waits as long.
func TestNoGINIndexOfATableThatTheKeyFillWritesQueuesItsEntries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tables := keyFilledTables()
	if queueing := queueingGINIndexes(t, database, tables); len(queueing) != 0 {
		t.Errorf("the GIN indexes %v queue their entries, want fastupdate = off on each", queueing)
	}
	changeRow(t, database, `alter index document_search_vector set (fastupdate = on)`)
	if queueing := queueingGINIndexes(t, database, tables); !slices.Contains(queueing, "document_search_vector") {
		t.Errorf("with fastupdate = on for document_search_vector the indexes that queue are %v, so the reading above decides nothing", queueing)
	}
}
