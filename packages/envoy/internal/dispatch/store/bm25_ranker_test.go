package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

<<<<<<< 2536e1800696893fb659eca3d8f4310cbdc254e2
=======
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
			requests := store.RequestStore(store.Pool)
			requireRead := func(builtin bool, when string) {
				t.Helper()
				for _, reader := range []*Store{store, requests} {
					if read, err := reader.SearchRead(ctx, reader.Pool); err != nil || read.Builtin != builtin || (read.Missing != 0) != builtin {
						t.Errorf("%s: SearchRead answered %+v, %v; want the built-in read, and an index missing: %t", when, read, err, builtin)
					}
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
			if ranking, err := requests.searchRanking(ctx, requests.Pool); err != nil || ranking.Ranker() != RankerBM25 {
				t.Errorf("the store of requests ranks with %v once the move ended, %v; want RankerBM25", ranking.Ranker(), err)
			}
			if records := builtinRankingRecords(t, store); records != 0 {
				t.Errorf("search_builtin_ranking holds %d rows after the move, want none", records)
			}
		})
	}
}

>>>>>>> eab70d57575438b2a62f0ad33084c2d640e7ef10
func TestACreationOfPgTextsearchWaitsForAnotherSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name    string
		timeout time.Duration
		meet    func(t *testing.T, store *Store, fake *clocktest.Fake, migrated <-chan error, commit func())
		ranker  Ranker
		refusal string
	}{
		{name: "the other session commits while the creation waits", timeout: time.Minute, ranker: RankerBM25,
			meet: func(t *testing.T, store *Store, fake *clocktest.Fake, migrated <-chan error, commit func()) {
				pause := fake.Now().Add(retryPause(1))
				lockWaitBegan(t, store, "object", func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
				commit()
			}},
		{name: "the other session commits before the next attempt", timeout: shortLockTimeout, ranker: RankerBM25,
			meet: func(t *testing.T, _ *Store, fake *clocktest.Fake, _ <-chan error, commit func()) {
				awaitThePause(t, fake, 1)
				commit()
				fake.Advance(retryPause(1))
			}},
		{name: "the other session outlives every attempt", timeout: shortLockTimeout, ranker: RankerBuiltin,
			refusal: "canceling statement due to lock timeout",
			meet: func(t *testing.T, _ *Store, fake *clocktest.Fake, _ <-chan error, _ func()) {
				movePastEveryPause(t, fake)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := openTestStore(t)
			seedSearchItemsExec(t, store, "the drop of pg_textsearch", `drop extension pg_textsearch cascade`)
			store.locking.RetryBudget = threeAttempts
			fake := underLocking(store, row.timeout)
			holder, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the other session's transaction: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, `create extension pg_textsearch with schema public`); err != nil {
				t.Fatalf("create pg_textsearch in the other session: %v", err)
			}

			migrated := make(chan error, 1)
			go func() { migrated <- store.Migrate(ctx) }()
			commit := func() {
				if err := holder.Commit(ctx); err != nil {
					t.Fatalf("commit the other session's creation: %v", err)
				}
			}
			row.meet(t, store, fake, migrated, commit)
			if err := testwait.Receive(t, "the boot's migrate run to end", migrated); err != nil {
				t.Fatalf("migrate while another session creates pg_textsearch: %v", err)
			}
			ranking, err := store.SearchRanking(ctx, store.Pool)
			if err != nil || ranking.Ranker() != row.ranker || !strings.Contains(ranking.Reason(), row.refusal) {
				t.Errorf("SearchRanking answered ranker %v, reason %q, %v; want ranker %v and a reason with %q",
					ranking.Ranker(), ranking.Reason(), err, row.ranker, row.refusal)
			}
			if row.ranker == RankerBuiltin {
				commit()
				if read, err := store.SearchRead(ctx, store.Pool); err != nil || !read.Builtin {
					t.Errorf("once the extension came after the ranking was decided, SearchRead answered %+v, %v; want the built-in read", read, err)
				}
				migrations, err := EmbeddedMigrations()
				if err != nil {
					t.Fatal(err)
				}
				var newest int
				for _, migration := range migrations {
					if migration.Baseline != nil {
						newest = migration.Version
					}
				}
				seedSearchItemsExec(t, store, "the removal of the newest baseline's record", `delete from schema_migrations where version = $1`, newest)
				if err := store.MigrateDeferredIndexes(ctx); err != nil {
					t.Fatalf("record baseline %d as a serving process does in the background: %v", newest, err)
				}
				var recorded bool
				if err := store.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, newest).Scan(&recorded); err != nil || !recorded {
					t.Fatalf("baseline %d is recorded: %t, %v; want it recorded", newest, recorded, err)
				}
				if read, err := store.SearchRead(ctx, store.Pool); err != nil || !read.Builtin {
					t.Errorf("after the background recorded the baseline, SearchRead answered %+v, %v; want the built-in read", read, err)
				}
			}
		})
	}
}
