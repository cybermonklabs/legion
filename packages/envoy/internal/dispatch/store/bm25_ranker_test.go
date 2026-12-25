package store

import (
	"context"
	"testing"
)

func dropBM25Indexes(t *testing.T, store *Store) {
	t.Helper()
	for _, index := range searchIndexes {
		if index.bm25() {
			seedSearchItemsExec(t, store, "the drop of "+index.Name, "drop index "+index.Name)
		}
	}
}

func recordBuiltinRanking(t *testing.T, store *Store) {
	t.Helper()
	seedSearchItemsExec(t, store, "the record of the built-in ranking", `insert into search_builtin_ranking default values`)
}

func TestAMoveIsReadFromItsRecordAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, *Store)
		ranker  Ranker
		records int
	}{
		{name: "no record, and an index missing", prepare: dropBM25Indexes, ranker: RankerBM25},
		{name: "the record, and an index missing", ranker: RankerMoving, records: 1, prepare: func(t *testing.T, store *Store) {
			recordBuiltinRanking(t, store)
			dropBM25Indexes(t, store)
		}},
		{name: "the record, and no index missing", prepare: recordBuiltinRanking, ranker: RankerBM25},
		{name: "the extension came after this process decided", ranker: RankerBuiltin, prepare: func(_ *testing.T, store *Store) {
			builtin := ranksBuiltin(textsearchNotAllowed)
			store.ranking.Store(&builtin)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := openTestStore(t)
			insertBM25Comment(t, store, "a", "the harbor freezes in winter")
			row.prepare(t, store)
			ranking, err := store.SettleSearchRanking(ctx)
			if err != nil || ranking.Ranker() != row.ranker {
				t.Fatalf("SettleSearchRanking answered ranker %v, reason %q, %v; want ranker %v", ranking.Ranker(), ranking.Reason(), err, row.ranker)
			}
			if records := builtinRankingRecords(t, store); records != row.records {
				t.Errorf("search_builtin_ranking holds %d rows after the boot settled, want %d", records, row.records)
			}
			if row.ranker != RankerMoving {
				return
			}
			requireRead := func(builtin bool, when string) {
				t.Helper()
				if read, err := store.SearchRead(ctx, store.Pool); err != nil || read.Builtin != builtin || (read.Missing != 0) != builtin {
					t.Errorf("%s: SearchRead answered %+v, %v; want the built-in read, and an index missing: %t", when, read, err, builtin)
				}
			}
			requireRead(true, "before the build")
			if _, ended, err := store.EndSearchMove(ctx); err != nil || ended {
				t.Errorf("EndSearchMove before the build answered ended %t, %v; want false", ended, err)
			}
			if _, err := store.BuildSearchIndexes(ctx); err != nil {
				t.Fatalf("build the search indexes: %v", err)
			}
			requireRead(false, "after the build")
			for _, want := range []bool{true, false} {
				ranking, ended, err := store.EndSearchMove(ctx)
				if err != nil || ended != want || ranking.Ranker() != RankerBM25 {
					t.Errorf("EndSearchMove after the build answered ranker %v, ended %t, %v; want RankerBM25 and %t", ranking.Ranker(), ended, err, want)
				}
			}
			if records := builtinRankingRecords(t, store); records != 0 {
				t.Errorf("search_builtin_ranking holds %d rows after the move, want none", records)
			}
		})
	}
}
