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
				for reader, of := range map[string]*Store{"the server": store, "requests": store.RequestStore(store.Pool)} {
					if read, err := of.SearchRead(ctx, of.Pool); err != nil || !read.Builtin {
						t.Errorf("once the extension came after the ranking was decided, SearchRead of the store of %s answered %+v, %v; want the built-in read", reader, read, err)
					}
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
