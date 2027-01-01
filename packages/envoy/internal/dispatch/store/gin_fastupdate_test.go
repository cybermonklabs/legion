package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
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
	changeRow(t, database, `alter index comments_search set (fastupdate = on)`)
	if queueing := queueingGINIndexes(t, database, tables); !slices.Contains(queueing, "comments_search") {
		t.Errorf("with fastupdate = on for comments_search the indexes that queue are %v, so the reading above decides nothing", queueing)
	}
}

func TestASavedCommentLeavesNoWordsInAQueue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	changeRow(t, database, `alter table comments set (autovacuum_enabled = false)`)
	queued := func() (pages int64) {
		t.Helper()
		changeRow(t, database, `insert into comments (issue_key, author, body)
			select 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'The astrolabe measures altitude ' || n from generate_series(1, 20) n`)
		if err := database.Pool.QueryRow(t.Context(), `select gin_clean_pending_list('comments_search')`).Scan(&pages); err != nil {
			t.Fatalf("empty the queue of comments_search: %v", err)
		}
		return pages
	}
	if pages := queued(); pages != 0 {
		t.Errorf("saved comments left %d pages in the queue of comments_search, want none", pages)
	}
	changeRow(t, database, `alter index comments_search set (fastupdate = on)`)
	if pages := queued(); pages == 0 {
		t.Error("with fastupdate = on saved comments leave nothing in the queue either, so the reading above decides nothing")
	}
}
