package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// requireReadVectors holds each row of search_items in ids to its row's search being empty where
// empty names it and not empty otherwise, and to the vector its row is read by (SearchItemVector)
// being the vector main's row holds for its item (searchtest.ExpectedItemsQuery, read from the live
// tables), which holds more than SearchItemsRowLexemeBound lexemes where over names it.
func requireReadVectors(t *testing.T, ctx context.Context, store *Store, when string, rows map[searchItemKey][2]bool) {
	t.Helper()
	for key, want := range rows {
		empty, over := want[0], want[1]
		var rowEmpty, wide, same bool
		if err := store.Pool.QueryRow(ctx, `select length(s.search) = 0, length(e.search::tsvector) > $3,
				`+SearchItemVector("s")+` = e.search::tsvector
			  from search_items s join (`+searchtest.ExpectedItemsQuery+`) e on e.kind = s.kind and e.id = s.id
			 where s.kind = $1 and s.id = $2`, key.kind, key.id, SearchItemsRowLexemeBound).Scan(&rowEmpty, &wide, &same); err != nil {
			t.Fatalf("%s: read %s %s's vectors: %v", when, key.kind, key.id, err)
		}
		if wide != over {
			t.Fatalf("%s: %s %s's vector is over the bound %t; the fixture wants %t", when, key.kind, key.id, wide, over)
		}
		if rowEmpty != empty {
			t.Errorf("%s: %s %s's row holds an empty search %t; want %t", when, key.kind, key.id, rowEmpty, empty)
		}
		if !same {
			t.Errorf("%s: %s %s's row is read by a vector main's row does not hold", when, key.kind, key.id)
		}
	}
}

// The vector a row of search_items is read by (SearchItemVector) is the vector the release before
// holds in the row: for an issue, a comment, an ask, a message and a document each over the bound,
// which this release writes with an empty search, and for a comment that grows past the bound,
// is built, and shrinks within it again, whose row is empty only while it is over the bound.
func TestTheVectorARowIsReadByIsTheVectorTheReleaseBeforeHoldsInIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	wide := wideSpec("Quokka", 900)
	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 1, "Search table")
	spec := seedSearchItemsRow(t, store, "the issue's spec", `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('SRCH-1', 'SRCH', 'spec', 'spec.md', 'doc', true, $1) returning id::text`, searchItemsAlice)
	seedSearchItemsVersion(t, store, spec, 1, wide)
	for writes := 0; ; writes++ {
		_, more, err := store.WriteOwedIssueSearch(ctx)
		if err != nil {
			t.Fatalf("write the issue's owed search: %v", err)
		}
		if !more {
			break
		}
		if writes > 20 {
			t.Fatal("the issue's owed search writes never ended")
		}
	}
	comment := seedSearchItemsRow(t, store, "a wide comment",
		`insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`, searchItemsBob, wide)
	ask := seedSearchItemsRow(t, store, "a wide ask",
		`insert into asks (issue_key, author, question) values ('SRCH-1', $1, $2) returning id::text`, searchItemsBob, wide)
	message := seedSearchItemsRow(t, store, "a wide message",
		`insert into messages (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`, searchItemsSession, wide)
	growing := seedSearchItemsRow(t, store, "a short comment",
		`insert into comments (issue_key, author, body) values ('SRCH-1', $1, 'A short comment.') returning id::text`, searchItemsBob)
	drainSearchItems(t, store)
	requireReadVectors(t, ctx, store, "written", map[searchItemKey][2]bool{
		{"issue", issue}: {true, true}, {"comment", comment}: {true, true}, {"ask", ask}: {true, true},
		{"message", message}: {true, true}, {"document", spec}: {true, true}, {"comment", growing}: {false, false},
	})
	for _, step := range []struct {
		name  string
		write func()
		over  bool
	}{
		{"grown past the bound", func() {
			seedSearchItemsExec(t, store, "the comment's growth", `update comments set body = $2 where id = $1::uuid`, growing, wide)
			drainSearchItems(t, store)
		}, true},
		{"built", func() { buildAllOwedDocumentSearch(t, ctx, store) }, true},
		{"shrunk within the bound", func() {
			seedSearchItemsExec(t, store, "the comment's shrink", `update comments set body = 'Short again.' where id = $1::uuid`, growing)
			drainSearchItems(t, store)
		}, false},
		{"given back to its row", func() { buildAllOwedDocumentSearch(t, ctx, store) }, false},
	} {
		step.write()
		requireReadVectors(t, ctx, store, step.name, map[searchItemKey][2]bool{{"comment", growing}: {step.over, step.over}})
	}
}

// writeOneSearchItem is the worker's write of comment's row (writeSearchItems) on conn, as its
// source reads it, committed; and the blocks of the GIN indexes of search_items it read, hit or
// read from storage, from the index statistics conn's backend flushes once it is idle.
func writeOneSearchItem(t *testing.T, ctx context.Context, store *Store, conn *pgx.Conn, comment string) int64 {
	t.Helper()
	gins := func() int64 {
		var blocks int64
		if err := store.Pool.QueryRow(ctx, `select coalesce(sum(idx_blks_read + idx_blks_hit), 0)::bigint from pg_statio_all_indexes
			where relname = 'search_items' and indexrelname = any($1::text[])`,
			[]string{searchItemsSearchIndex, SearchItemsSmallSearchIndex}).Scan(&blocks); err != nil {
			t.Fatalf("read the GIN indexes' blocks: %v", err)
		}
		return blocks
	}
	before := gins()
	source, _, err := searchItemSourceOf("comment")
	if err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		items, err := readSearchItems(ctx, tx, source, source.byIDsQuery, []string{comment})
		if err != nil || len(items) != 1 {
			return fmt.Errorf("read the comment's row: %d items, %w", len(items), err)
		}
		_, err = writeSearchItems(ctx, tx, items)
		return err
	})
	if err != nil {
		t.Fatalf("write comment %s's row: %v", comment, err)
	}
	for _, statement := range []string{`select pg_stat_force_next_flush()`, `select 1`} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return gins() - before
}

// The worker's write of the row of an item over the bound reads no more blocks of the GIN indexes
// of search_items than the write of a row that holds no word: the row's search is empty, so each
// GIN takes the one entry of an empty vector, and the item's lexemes go to its owed row, which no
// GIN holds. A comment of 3,000 lexemes is written beside one of none, each on a connection whose
// index statistics are flushed after it.
func TestAWriteOfAnItemsRowOverTheBoundReadsNoMoreGINBlocksThanAnEmptyRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	seedSearchItemsProject(t, store)
	seedSearchItemsIssue(t, store, 1, "Search table")
	insert := func(body string) string {
		return seedSearchItemsRow(t, store, "a comment",
			`insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`, searchItemsBob, body)
	}
	warm, empty, wide := insert("..."), insert("--"), insert(wideSpec("Quokka", 2999))
	conn := connectForTest(t, ctx, store)
	writeOneSearchItem(t, ctx, store, conn, warm)
	emptyBlocks := writeOneSearchItem(t, ctx, store, conn, empty)
	wideBlocks := writeOneSearchItem(t, ctx, store, conn, wide)
	var rowEmpty bool
	var owed int
	if err := store.Pool.QueryRow(ctx, `select length(search) = 0, (select count(*) from search_chunk_owed where kind = 'comment' and id = $1)
		from search_items where kind = 'comment' and id = $1`, wide).Scan(&rowEmpty, &owed); err != nil || !rowEmpty || owed != 1 {
		t.Fatalf("the wide comment's row is empty %t with %d owed rows (%v); want empty and one", rowEmpty, owed, err)
	}
	if wideBlocks > emptyBlocks+4 {
		t.Fatalf("the write of the row of 3,000 lexemes read %d blocks of the GIN indexes; want at most the %d of an empty row's and 4 more",
			wideBlocks, emptyBlocks)
	}
}

// ginEntriesByBatch is, for each transaction that wrote rows of search_items of kind, how many rows
// it wrote and the GIN entries they hold in the two GIN indexes of search_items that hold a small
// item's row (lexemes of the row's own vector, twice).
func ginEntriesByBatch(t *testing.T, ctx context.Context, store *Store, kind string) [][2]int {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `select count(*)::int, 2 * coalesce(sum(length(search)), 0)::int
		from search_items where kind = $1 group by xmin::text`, kind)
	if err != nil {
		t.Fatalf("read the batches: %v", err)
	}
	batches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]int, error) {
		var batch [2]int
		return batch, row.Scan(&batch[0], &batch[1])
	})
	if err != nil {
		t.Fatalf("read the batches: %v", err)
	}
	return batches
}

// requireBatchesWithinTheEntryBudget holds every batch of more than one row to entering at most
// SearchItemsGINEntryBudget GIN entries, and some batch to holding more than one row.
func requireBatchesWithinTheEntryBudget(t *testing.T, writer string, batches [][2]int) {
	t.Helper()
	several := false
	for _, batch := range batches {
		several = several || batch[0] > 1
		if batch[0] > 1 && batch[1] > SearchItemsGINEntryBudget {
			t.Fatalf("a batch of the %s wrote %d rows entering %d GIN entries; want at most SearchItemsGINEntryBudget, %d, past its first row (%v)",
				writer, batch[0], batch[1], SearchItemsGINEntryBudget, batches)
		}
	}
	if !several {
		t.Fatalf("no batch of the %s wrote more than one row (%v); want the rows over the bound, which enter none, beside a small one", writer, batches)
	}
}

// No batch of the worker or of the search items fill enters more than SearchItemsGINEntryBudget
// entries in the GIN indexes of search_items past its first item: six comments of 600 lexemes,
// each 1,200 entries in search_items_search and the small items' partial GIN, are written one a
// batch, and each of three comments over the bound, which enter none, rides with one of them.
func TestNoBatchOfTheWorkerOrTheFillEntersMoreGINEntriesThanTheBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	seedSearchItemsProject(t, store)
	seedSearchItemsIssue(t, store, 1, "Search table")
	for n := range 6 {
		seedSearchItemsRow(t, store, "a comment of 600 lexemes", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`,
			searchItemsBob, wideSpec(strings.Repeat("Z", n+1), 599))
		if n%2 == 0 {
			seedSearchItemsRow(t, store, "a comment over the bound", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`,
				searchItemsBob, wideSpec(strings.Repeat("Q", n+1), 900))
		}
	}
	drainSearchItems(t, store)
	requireBatchesWithinTheEntryBudget(t, "worker", ginEntriesByBatch(t, ctx, store, "comment"))
	restartSearchItemsFill(t, store)
	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill the search table: %v", err)
	}
	requireBatchesWithinTheEntryBudget(t, "fill", ginEntriesByBatch(t, ctx, store, "comment"))
}
