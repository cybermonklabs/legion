package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type olderWork struct {
	name string
	run  func(context.Context, *store.Store) error
}

var olderUpkeepWork = []olderWork{
	{"the fold", func(ctx context.Context, database *store.Store) error {
		return CountsDeps{Store: database}.fold(ctx)
	}},
	{"the recount", func(ctx context.Context, database *store.Store) error {
		return CountsDeps{Store: database}.recount(ctx)
	}},
	{"the record of the issues' sources", func(ctx context.Context, database *store.Store) error {
		_, err := recordSources(ctx, database)
		return err
	}},
	{"the coverage report", func(ctx context.Context, database *store.Store) error {
		_, err := Coverage(ctx, database, configuredIdentity)
		return err
	}},
}

func seedOlderUpkeep(t *testing.T, database *store.Store) {
	t.Helper()
	seedEveryKind(t, database.Pool, "OLDR")
	embedRowAs(t, database.Pool, issueKind, "OLDR-1", configuredIdentity)
}

func beginRemoval(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	removal, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	t.Cleanup(func() { _ = removal.Rollback(context.Background()) })
	mustExec(t, removal, `lock table search_upkeep_switched in exclusive mode`)
	return removal
}

func commitRemoval(t *testing.T, removal pgx.Tx) {
	t.Helper()
	mustExec(t, removal, `update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
	mustExec(t, removal, kepttriggers.DropSQL)
	mustExec(t, removal, `drop table if exists embedding_issue_sources`)
	if err := removal.Commit(t.Context()); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
}

// The removal here switches the database in its own transaction. In service the switch commits long
// before, and work that read the probe ahead of it is what the removal can still meet.
func TestOlderUpkeepWorkThatWaitedForARemovalEndsWithoutAnError(t *testing.T) {
	t.Parallel()
	for _, work := range olderUpkeepWork {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedOlderUpkeep(t, database)
			removal := beginRemoval(t, database)
			ended := make(chan error, 1)
			go func() { ended <- work.run(t.Context(), database) }()
			storetest.WaitForLockWaiters(t, removal, 1)
			commitRemoval(t, removal)
			if err := testwait.Receive(t, work.name+" to end once the removal committed", ended); err != nil {
				t.Fatalf("%s after the removal it waited for: %v", work.name, err)
			}
		})
	}
}

type beforeStatement func(sql string)

func (before beforeStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	before(strings.ToLower(strings.TrimSpace(data.SQL)))
	return ctx
}

func (beforeStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func beginsOf(t *testing.T, work olderWork) int {
	t.Helper()
	database := storetest.Open(t)
	seedOlderUpkeep(t, database)
	begins := 0
	traced := storetest.TracedStore(t, database, beforeStatement(func(sql string) {
		if strings.HasPrefix(sql, "begin") {
			begins++
		}
	}))
	if err := work.run(t.Context(), traced); err != nil {
		t.Fatalf("%s with no removal: %v", work.name, err)
	}
	return begins
}

func TestARemovalBeforeAnyTransactionOfTheOlderUpkeepEndsItsWorkWithoutAnError(t *testing.T) {
	t.Parallel()
	for _, work := range olderUpkeepWork {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			begins := beginsOf(t, work)
			if begins == 0 {
				t.Fatalf("%s opened no transaction", work.name)
			}
			for at := 1; at <= begins; at++ {
				t.Run(fmt.Sprintf("transaction %d of %d", at, begins), func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					seedOlderUpkeep(t, database)
					begun := 0
					traced := storetest.TracedStore(t, database, beforeStatement(func(sql string) {
						if !strings.HasPrefix(sql, "begin") {
							return
						}
						if begun++; begun == at {
							commitRemoval(t, beginRemoval(t, database))
						}
					}))
					if err := work.run(t.Context(), traced); err != nil {
						t.Fatalf("%s with the removal committed before its transaction %d: %v", work.name, at, err)
					}
					if begun != at {
						t.Errorf("%s opened %d transactions, want none after transaction %d, which found the older upkeep gone", work.name, begun, at)
					}
				})
			}
		})
	}
}

var olderUpkeepObjects = regexp.MustCompile(`search_coverage_(counts|deltas|issues|issue_refresh|issue_inputs)|embedding_issue_sources|update embeddings e set dead`)

func requireRemovalHeldOff(t *testing.T, database *store.Store, name string, run func(*store.Store) error) {
	t.Helper()
	statements := 0
	traced := storetest.TracedStore(t, database, beforeStatement(func(sql string) {
		if !olderUpkeepObjects.MatchString(sql) {
			return
		}
		statements++
		err := pgx.BeginFunc(t.Context(), database.Pool, func(removal pgx.Tx) error {
			_, err := removal.Exec(t.Context(), `lock table search_upkeep_switched in exclusive mode nowait`)
			return err
		})
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != pgerrcode.LockNotAvailable {
			t.Errorf("%s: a removal could take the switch (%v) while the transaction of this statement was open:\n%s", name, err, sql)
		}
	}))
	if err := run(traced); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if statements == 0 {
		t.Fatalf("%s named no object of the older upkeep", name)
	}
}

func TestEachStatementOfTheOlderUpkeepHoldsARemovalOff(t *testing.T) {
	t.Parallel()
	for _, work := range olderUpkeepWork {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedOlderUpkeep(t, database)
			requireRemovalHeldOff(t, database, work.name, func(traced *store.Store) error {
				return work.run(t.Context(), traced)
			})
		})
	}
	t.Run("the schedule of a retry", func(t *testing.T) {
		t.Parallel()
		database := openBeforeUpkeepSwitch(t)
		seedIssue(t, database, "RTRY", "RTRY-1", "An issue the embedder refused")
		activateTestQueue(t, database)
		enqueueLegacyFixtures(t, database)
		deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
		rows, _, err := scanPending(t.Context(), deps, nil, scanStart)
		if err != nil || len(rows) != 1 {
			t.Fatalf("scanPending = %+v, %v, want RTRY-1's row", rows, err)
		}
		requireRemovalHeldOff(t, database, "the schedule of a retry", func(traced *store.Store) error {
			held := deps
			held.Store = traced
			if _, failed := retryRows(t.Context(), held, rows, true); failed {
				return errors.New("the retry was not written")
			}
			return nil
		})
	})
}
