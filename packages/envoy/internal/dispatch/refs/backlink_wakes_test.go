package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type backlinkRecordingPool struct {
	BacklinkPool
	mu    sync.Mutex
	sent  map[string]int
	begun int
}

func newBacklinkRecordingPool(pool BacklinkPool) *backlinkRecordingPool {
	return &backlinkRecordingPool{BacklinkPool: pool, sent: map[string]int{}}
}

func (p *backlinkRecordingPool) record(sql string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent[sql]++
}

func (p *backlinkRecordingPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.record(sql)
	return p.BacklinkPool.Query(ctx, sql, args...)
}

func (p *backlinkRecordingPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	p.record(sql)
	return p.BacklinkPool.QueryRow(ctx, sql, args...)
}

func (p *backlinkRecordingPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	p.record(sql)
	return p.BacklinkPool.Exec(ctx, sql, args...)
}

func (p *backlinkRecordingPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	p.mu.Lock()
	p.begun++
	p.mu.Unlock()
	return p.BacklinkPool.BeginTx(ctx, options)
}

func (p *backlinkRecordingPool) sends(sql string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent[sql]
}

func (p *backlinkRecordingPool) begins() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.begun
}

func send[T any](t *testing.T, what string, ch chan<- T, value T) {
	t.Helper()
	select {
	case ch <- value:
	case <-testwait.Context(t).Done():
		t.Fatalf("%s: the loop never took it", what)
	}
}

func deleteBacklinkDefinitionRow(t *testing.T, database *store.Store, definition string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from issue_backlink_count_definitions where id = $1`, definition); err != nil {
		t.Fatalf("delete the row of definition %s: %v", definition, err)
	}
}

func backlinkDefinitionRowExists(t *testing.T, database *store.Store, definition string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from issue_backlink_count_definitions where id = $1)
	`, definition).Scan(&exists); err != nil {
		t.Fatalf("read whether definition %s has its row: %v", definition, err)
	}
	return exists
}

func backlinkDefinitionSeenAt(t *testing.T, database *store.Store, definition string) time.Time {
	t.Helper()
	var seen time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select seen_at from issue_backlink_count_definitions where id = $1
	`, definition).Scan(&seen); err != nil {
		t.Fatalf("read the seen_at of definition %s: %v", definition, err)
	}
	return seen
}

type backlinkIdentityLoop struct {
	identity   *BacklinkIdentity
	pool       *backlinkRecordingPool
	membership chan struct{}
	fallback   chan time.Time
	goroutine  uint64
}

func startBacklinkIdentityLoop(t *testing.T, database *store.Store) *backlinkIdentityLoop {
	t.Helper()
	pool := newBacklinkRecordingPool(database.Pool)
	loop := &backlinkIdentityLoop{
		identity:   newBacklinkIdentity(pool, "backlink-identity", slog.New(slog.DiscardHandler), thisBacklinkBuild()),
		pool:       pool,
		membership: make(chan struct{}, 1),
		fallback:   make(chan time.Time),
	}
	loop.goroutine = startBacklinkLoop(t, func(ctx context.Context) {
		RunBacklinkIdentity(ctx, loop.identity, loop.membership, loop.fallback)
	})
	testwait.Eventually(t, "the identity loop's first refresh to register the process's definition", func() bool {
		_, ok := loop.identity.Current()
		return ok
	})
	loop.waits(t, "the identity loop to wait after its first refresh")
	return loop
}

func (l *backlinkIdentityLoop) waits(t *testing.T, what string) {
	t.Helper()
	untilBacklinkLoopWaits(t, l.goroutine, what)
}

func (l *backlinkIdentityLoop) fullReads() int { return l.pool.sends(backlinkCatalogSQL) }

func (l *backlinkIdentityLoop) stampReads() int { return l.pool.sends(backlinkCatalogRowsReadSQL) }

// TestTheIdentityLoopRefreshesOnItsWakes holds the identity loop (RunBacklinkIdentity) to its
// wakes, each case over the correctness seed in a database of its own, its process's pool counting
// the whole catalog statement (backlinkCatalogSQL) and the read of G2 alone
// (backlinkCatalogRowsReadSQL):
//
//   - membership: the loop reads the whole catalog once at its start, and once more at a signal
//     of its membership wake, as the registry's notice of a process that joined or left sends it;
//   - mark-loop-catalog-moved: with the definition's row deleted, a mark loop's count of an issue
//     the definition owes meets ErrBacklinkCatalogMoved, and the identity loop, given no other
//     signal, reads the catalog again and registers the definition anew, after which the mark loop
//     counts the issue;
//   - fill-catalog-moved: likewise for a round of the fill;
//   - report-finds-the-row-gone: after the definition's fill ended, three reports of the
//     process's reporter, each ended before the row is touched, move its seen_at and wake
//     nothing; then, with the row and its counts deleted, the stored read of ACME-4 answers none
//     and the identity loop still waits, since the fill had ended and runs no round that could
//     meet the catalog moved; one tick, whose refresh of seen_at finds no row, wakes it: it reads
//     the catalog again and registers the definition anew, after which the fill counts every
//     issue again and every stored read answers Q;
//   - fallback: a fallback tick reads G2 alone and not the whole catalog; once a counted function
//     is made again with its own text, which moves G2 and not the fingerprint, the next tick reads
//     G2 and then the whole catalog, and stores the moved stamp.
func TestTheIdentityLoopRefreshesOnItsWakes(t *testing.T) {
	t.Parallel()
	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("membership", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		loop := startBacklinkIdentityLoop(t, database)
		if reads := loop.fullReads(); reads != 1 {
			t.Fatalf("the identity loop read the whole catalog %d times at its start, want once", reads)
		}
		send(t, "the membership wake", loop.membership, struct{}{})
		testwait.Until(t, "the identity loop to read the whole catalog at the membership wake", func() (int, bool) {
			reads := loop.fullReads()
			return reads, reads == 2
		})
		loop.waits(t, "the identity loop to wait after the membership wake")
	})

	t.Run("mark-loop-catalog-moved", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		loop := startBacklinkIdentityLoop(t, database)
		definition, _ := loop.identity.Current()
		settleBacklinks(t, database, loop.identity.worker(definition))
		markBacklinkIssue(t, database, "ACME-4")
		takeBacklinks(t, loop.identity.worker(definition))
		deleteBacklinkDefinitionRow(t, database, definition.ID)
		before := loop.fullReads()
		wake := make(chan struct{}, 1)
		wake <- struct{}{}
		startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkMarks(ctx, loop.identity, wake, nil, nil) })
		testwait.Until(t, "the identity loop to read the catalog again and register the definition anew", func() (string, bool) {
			reads, exists := loop.fullReads(), backlinkDefinitionRowExists(t, database, definition.ID)
			return fmt.Sprintf("%d whole reads after %d, the row there %t", reads, before, exists), reads > before && exists
		})
		testwait.Until(t, "the mark loop to count ACME-4 under the definition registered anew", func() (int64, bool) {
			_, issueMarks := backlinkOwed(t, database.Pool, definition.ID)
			return issueMarks, issueMarks == 0
		})
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders, "ACME-4")
	})

	t.Run("fill-catalog-moved", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		loop := startBacklinkIdentityLoop(t, database)
		definition, _ := loop.identity.Current()
		deleteBacklinkDefinitionRow(t, database, definition.ID)
		before := loop.fullReads()
		startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, loop.identity, 1) })
		testwait.Until(t, "the identity loop to read the catalog again and register the definition anew", func() (string, bool) {
			reads, exists := loop.fullReads(), backlinkDefinitionRowExists(t, database, definition.ID)
			return fmt.Sprintf("%d whole reads after %d, the row there %t", reads, before, exists), reads > before && exists
		})
	})

	t.Run("report-finds-the-row-gone", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		loop := startBacklinkIdentityLoop(t, database)
		definition, _ := loop.identity.Current()
		startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, loop.identity, 1) })
		testwait.Until(t, "the definition's fill to end", func() (time.Time, bool) {
			_, ended := fillTimes(t, database, definition.ID)
			return ended, !ended.IsZero()
		})
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
		ticks := make(chan time.Time)
		reporter := NewBacklinkReporter(loop.identity, nil, slog.New(slog.DiscardHandler))
		reporting := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkReport(ctx, reporter, ticks) })
		seenBefore := backlinkDefinitionSeenAt(t, database, definition.ID)
		before := loop.fullReads()
		for range 3 {
			send(t, "the reporter's tick with the definition's row there", ticks, time.Now())
		}
		untilBacklinkLoopIdles(t, reporting, "RunBacklinkReport", "the reporter to wait in its own select after its third report")
		untilBacklinkLoopIdles(t, loop.goroutine, "RunBacklinkIdentity", "the identity loop to wait in its own select after three reports with the definition's row there")
		if reads := loop.fullReads(); reads != before {
			t.Errorf("three reports with the definition's row there read the whole catalog %d times, want none", reads-before)
		}
		if seenAfter := backlinkDefinitionSeenAt(t, database, definition.ID); !seenAfter.After(seenBefore) {
			t.Errorf("three reports with the definition's row there left its seen_at at %s from %s, want it moved forward", seenAfter, seenBefore)
		}
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "delete the definition's counts", `delete from issue_backlink_counts where definition_id = $1`, definition.ID)
			execFixture(t, tx, "delete the definition's row", `delete from issue_backlink_count_definitions where id = $1`, definition.ID)
		})
		if read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-4", definition, backlinkAlice); err != nil || read.Stored {
			t.Fatalf("with the definition's row and counts deleted, the stored read of ACME-4 answers %+v (error %v), want none", read, err)
		}
		untilBacklinkLoopIdles(t, loop.goroutine, "RunBacklinkIdentity", "the identity loop to wait in its own select with the definition's row gone")
		if backlinkDefinitionRowExists(t, database, definition.ID) {
			t.Fatal("the definition's row came back before the next report")
		}
		before = loop.fullReads()
		send(t, "the reporter's tick with the definition's row gone", ticks, time.Now())
		testwait.Until(t, "the identity loop to read the catalog again and register the definition anew after the report", func() (string, bool) {
			reads, exists := loop.fullReads(), backlinkDefinitionRowExists(t, database, definition.ID)
			return fmt.Sprintf("%d whole reads after %d, the row there %t", reads, before, exists), reads > before && exists
		})
		testwait.Until(t, "the definition registered anew to fill again", func() (time.Time, bool) {
			_, ended := fillTimes(t, database, definition.ID)
			return ended, !ended.IsZero()
		})
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
	})

	t.Run("fallback", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		loop := startBacklinkIdentityLoop(t, database)
		definition, _ := loop.identity.Current()
		full, stamps := loop.fullReads(), loop.stampReads()
		send(t, "a fallback tick", loop.fallback, time.Now())
		loop.waits(t, "the identity loop to wait after a fallback tick")
		if reads := loop.stampReads(); reads != stamps+1 {
			t.Errorf("a fallback tick read G2 %d times, want once", reads-stamps)
		}
		if reads := loop.fullReads(); reads != full {
			t.Errorf("a fallback tick with G2 where it was read the whole catalog %d times, want none", reads-full)
		}

		stamp, _ := registeredCatalogRows(t, database.Pool, definition.ID)
		var text string
		if err := database.Pool.QueryRow(ctx, `
			select pg_catalog.pg_get_functiondef(pg_catalog.to_regprocedure('public.' || $1))
		`, blockRefListedFunction).Scan(&text); err != nil {
			t.Fatalf("read the counted function: %v", err)
		}
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "make the counted function again with its own text", text)
		})
		full, stamps = loop.fullReads(), loop.stampReads()
		send(t, "a fallback tick after G2 moved", loop.fallback, time.Now())
		loop.waits(t, "the identity loop to wait after a fallback tick")
		if reads := loop.stampReads(); reads != stamps+1 {
			t.Errorf("a fallback tick after G2 moved read G2 %d times, want once", reads-stamps)
		}
		if reads := loop.fullReads(); reads != full+1 {
			t.Errorf("a fallback tick after G2 moved read the whole catalog %d times, want once", reads-full)
		}
		if moved, _ := registeredCatalogRows(t, database.Pool, definition.ID); moved == stamp {
			t.Error("a fallback tick after G2 moved left the definition's stored stamp where it was")
		}
		if after, _ := loop.identity.Current(); after.ID != definition.ID {
			t.Errorf("the fallback's refresh moved the definition from %s to %s", definition.ID, after.ID)
		}
	})
}

func relayBacklinkReleases(t *testing.T, database *store.Store, identity *BacklinkIdentity) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		cancel()
		t.Fatalf("connect the relay of the release notices: %v", err)
	}
	for _, channel := range []string{BacklinkCountsChannel, BacklinkClaimsChannel} {
		if _, err := conn.Exec(ctx, `listen `+channel); err != nil {
			cancel()
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, err := conn.WaitForNotification(ctx); err != nil {
				return
			}
			identity.CountCommitted()
		}
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the relay of the release notices to stop", done)
		_ = conn.Close(context.Background())
	})
}

const backlinkUnconditionalReleaseNoticeSQL = `select pg_catalog.pg_notify('` + BacklinkClaimsChannel + `', '')`

type backlinkNoticePool struct {
	BacklinkPool
	statement string
}

func (p *backlinkNoticePool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case sql != backlinkReleaseNoticeSQL:
		return p.BacklinkPool.Exec(ctx, sql, args...)
	case p.statement == "":
		return pgconn.CommandTag{}, nil
	}
	return p.BacklinkPool.Exec(ctx, p.statement)
}

func silenceBacklinkNotice(before, after backlinkPoint) func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
	return func(ctx context.Context, point backlinkPoint, tx pgx.Tx, _ string) error {
		switch point {
		case before:
			_, err := tx.Exec(ctx, `savepoint backlink_silenced`)
			return err
		case after:
			_, err := tx.Exec(ctx, `rollback to savepoint backlink_silenced`)
			return err
		}
		return nil
	}
}

func backlinkNotices(t *testing.T, database *store.Store) (before func(marker string) map[string]int) {
	t.Helper()
	ctx := context.Background()
	listener, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the listener: %v", err)
	}
	t.Cleanup(func() {
		_, _ = listener.Exec(ctx, `unlisten *`)
		listener.Release()
	})
	for _, channel := range []string{BacklinkCountsChannel, BacklinkClaimsChannel, BacklinkMarksChannel} {
		if _, err := listener.Exec(ctx, `listen `+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return func(marker string) map[string]int {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, $2)`, BacklinkClaimsChannel, marker); err != nil {
			t.Fatalf("notify %q from another connection: %v", marker, err)
		}
		notices := map[string]int{}
		for {
			notification, err := listener.Conn().WaitForNotification(testwait.Context(t))
			if err != nil {
				t.Fatalf("wait for the notification %q: %v", marker, err)
			}
			if notification.Payload == marker {
				return notices
			}
			notices[notification.Channel]++
		}
	}
}

type backlinkRelease struct {
	name, transaction string
	claimed           backlinkPoint
	before, after     backlinkPoint
	issue             func() string
	arrange           func(t *testing.T)
	release           func(t *testing.T)
}

// TestEveryClaimReleaseNotifies holds each way a transaction lets an issue's claim go to a notice
// that wakes a mark loop whose pass skipped the issue (BacklinkIdentity.CountCommitted, or the
// loop's own wake for a mark), where a mark of the issue waits, and to no release notice
// (BacklinkClaimsChannel) where none waits. Every transaction that claims an issue claims it in
// countIn (claimBacklinkIssue) or in sweepIn, and it is one of three: a mark loop's count pass
// (BacklinkWorker.count), a fill pass's count (fillCount), both through countIn, and the sweep's
// comparison of an issue (sweepIssue). A transaction that fails rolls back, which no notice
// follows, and the mark loop's probe covers it (TestTheMarkLoopProbeWakesItForAnOverdueMarkAlone).
// The ways, over the correctness seed settled, each brought about as its arrange says:
//
//   - a count pass whose part set changed, which notifies its count;
//   - a count pass whose part set is the one stored, which notifies its release after its commit;
//   - a fill pass's count of an issue made after the fill's end, with the fill opened again, which
//     notifies its count;
//   - a sweep that finds nothing differs, and one of an issue the definition owes a count, which
//     each notify their release after they roll back;
//   - a sweep that finds a part differs, whose mark notifies.
//
// A mark waits where the check writes an issue mark of the issue while the release holds its
// claim, after the release's snapshot, as a mark loop's take does before its pass tries the claim.
// The listener's notices on BacklinkCountsChannel, BacklinkClaimsChannel and BacklinkMarksChannel
// are read up to a marker another connection sends after the release. One control takes each
// release's notice back, with a mark waiting, and the reading names the release; the other sends
// the release notice with no test of a waiting mark, with none waiting, and the reading names each
// release that sends it.
func TestEveryClaimReleaseNotifies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, worker := backlinkSettledSeed(t, "definition")
	noticesBefore := backlinkNotices(t, database)
	settle := func(t *testing.T) {
		t.Helper()
		settleBacklinks(t, database, worker)
	}
	issue := func(key string) func() string { return func() string { return key } }
	made := 10
	madeKey := func() string { return fmt.Sprintf("ACME-%d", made) }
	releases := []backlinkRelease{
		{
			name: "a count pass whose part set changed", transaction: "BacklinkWorker.count",
			claimed: backlinkCountAfterClaim, before: backlinkCountBeforeNotice, after: backlinkCountAfterStoreAndDelete,
			issue: issue("ACME-2"),
			arrange: func(t *testing.T) {
				settle(t)
				commitBacklinkWrite(t, database, func(tx pgx.Tx) {
					execFixture(t, tx, "cite ACME-2", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-2', 'mentions')`,
						createReferenceComment(t, tx, "ACME-1"))
				})
			},
			release: func(t *testing.T) {
				before := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition)[""]
				if counted, err := worker.count(ctx, "ACME-2"); err != nil || !counted {
					t.Fatalf("count ACME-2 after a write that cites it: counted %t, %v", counted, err)
				}
				if after := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition)[""]; after == before {
					t.Fatalf("the count of ACME-2 after a write that cites it left its stored count at %d", before)
				}
			},
		},
		{
			name: "a count pass whose part set is the one stored", transaction: "BacklinkWorker.count",
			claimed: backlinkCountAfterClaim, issue: issue("ACME-4"), arrange: settle,
			release: func(t *testing.T) {
				stored := storedBacklinkRows(t, database.Pool, "ACME-4", worker.Definition)
				if counted, err := worker.count(ctx, "ACME-4"); err != nil || !counted {
					t.Fatalf("count the settled ACME-4: counted %t, %v", counted, err)
				}
				if after := storedBacklinkRows(t, database.Pool, "ACME-4", worker.Definition); !maps.EqualFunc(stored, after, backlinkStoredRow.equal) {
					t.Fatalf("the count of the settled ACME-4 stored its parts again: %v, then %v", stored, after)
				}
			},
		},
		{
			name: "a fill pass's count", transaction: "BacklinkWorker.fillCount",
			claimed: backlinkCountAfterClaim, before: backlinkCountBeforeNotice, after: backlinkCountAfterStoreAndDelete,
			issue: madeKey,
			arrange: func(t *testing.T) {
				settle(t)
				made++
				commitBacklinkWrite(t, database, func(tx pgx.Tx) {
					execFixture(t, tx, "make "+madeKey(), `
						insert into issues (key, project_key, number, title, created_by, rank)
						values ($1, 'ACME', $2, 'Made after the fill', '{"kind":"user","id":"alice"}', 'U')
					`, madeKey(), made)
				})
				if _, err := database.Pool.Exec(ctx, `
					update issue_backlink_count_definitions set fill_ended_at = null where id = $1
				`, worker.Definition); err != nil {
					t.Fatalf("open the fill again: %v", err)
				}
			},
			release: func(t *testing.T) {
				if round := fillRound(t, worker); round.counted != 1 {
					t.Fatalf("the fill's round counted %d issues, want the one made after its end", round.counted)
				}
			},
		},
		{
			name: "a sweep that finds nothing differs", transaction: "BacklinkWorker.sweepIssue",
			claimed: backlinkSweepAfterClaim, issue: issue("ACME-4"), arrange: settle,
			release: func(t *testing.T) {
				compared, _, differences, err := worker.sweepIssue(ctx, "ACME-4")
				if err != nil || !compared || len(differences) != 0 {
					t.Fatalf("sweep the settled ACME-4: compared %t, differences %v, %v", compared, differences, err)
				}
			},
		},
		{
			name: "a sweep that finds a part differs", transaction: "BacklinkWorker.sweepIssue",
			claimed: backlinkSweepAfterClaim, before: backlinkSweepAfterClaim, after: backlinkSweepBeforeCommit,
			issue: issue("ACME-5"),
			arrange: func(t *testing.T) {
				settle(t)
				if _, err := database.Pool.Exec(ctx, `
					update issue_backlink_counts set count = count + 1 where issue_key = 'ACME-5' and definition_id = $1 and part = ''
				`, worker.Definition); err != nil {
					t.Fatalf("make ACME-5's stored count differ: %v", err)
				}
			},
			release: func(t *testing.T) {
				compared, _, differences, err := worker.sweepIssue(ctx, "ACME-5")
				if err != nil || !compared || len(differences) == 0 {
					t.Fatalf("sweep ACME-5, whose stored count differs: compared %t, differences %v, %v", compared, differences, err)
				}
			},
		},
		{
			name: "a sweep of an issue the definition owes a count", transaction: "BacklinkWorker.sweepIssue",
			claimed: backlinkSweepAfterClaim, issue: issue("ACME-3"),
			arrange: func(t *testing.T) {
				settle(t)
				markBacklinkIssue(t, database, "ACME-3")
			},
			release: func(t *testing.T) {
				compared, _, _, err := worker.sweepIssue(ctx, "ACME-3")
				if err != nil || compared {
					t.Fatalf("sweep ACME-3, which the definition owes a count: compared %t, %v", compared, err)
				}
			},
		},
	}
	waitingMark := int64(1_000_000)
	run := func(t *testing.T, release backlinkRelease, waiting, silenced bool, statement string) map[string]int {
		t.Helper()
		release.arrange(t)
		key := release.issue()
		noticesBefore("before " + release.name)
		silence := func(context.Context, backlinkPoint, pgx.Tx, string) error { return nil }
		switch {
		case silenced && release.before != "":
			silence = silenceBacklinkNotice(release.before, release.after)
		case silenced:
			worker.Pool = &backlinkNoticePool{BacklinkPool: database.Pool}
		case statement != "":
			worker.Pool = &backlinkNoticePool{BacklinkPool: database.Pool, statement: statement}
		}
		worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
			if waiting && point == release.claimed && issue == key {
				waitingMark++
				if _, err := database.Pool.Exec(ctx, `
					insert into issue_backlink_issue_marks (definition_id, issue_key, mark_id, at) values ($1, $2, $3, pg_catalog.clock_timestamp())
				`, worker.Definition, key, waitingMark); err != nil {
					return fmt.Errorf("write a mark of %s that waits on its claim: %w", key, err)
				}
			}
			return silence(ctx, point, tx, issue)
		}
		release.release(t)
		worker.at, worker.Pool = nil, database.Pool
		return noticesBefore("after " + release.name)
	}
	woken := func(notices map[string]int) int {
		return notices[BacklinkCountsChannel] + notices[BacklinkClaimsChannel] + notices[BacklinkMarksChannel]
	}
	for _, release := range releases {
		if notices := run(t, release, true, false, ""); woken(notices) == 0 {
			t.Errorf("%s (%s) let its claim go with a mark of its issue waiting and sent no notice that wakes a loop", release.name, release.transaction)
		}
		if notices := run(t, release, false, false, ""); notices[BacklinkClaimsChannel] != 0 {
			t.Errorf("%s (%s) let its claim go with no mark of its issue waiting and sent %d notices on %s, want none",
				release.name, release.transaction, notices[BacklinkClaimsChannel], BacklinkClaimsChannel)
		}
	}
	t.Run("control-a-mark-waiting", func(t *testing.T) {
		for _, release := range releases {
			if notices := run(t, release, true, true, ""); woken(notices) != 0 {
				t.Errorf("with the notice of %s (%s) taken back, the reading finds %v, want it to name that release as sending none", release.name, release.transaction, notices)
			}
		}
	})
	t.Run("control-no-mark-waiting", func(t *testing.T) {
		for _, release := range releases {
			if release.before != "" {
				continue
			}
			if notices := run(t, release, false, false, backlinkUnconditionalReleaseNoticeSQL); notices[BacklinkClaimsChannel] == 0 {
				t.Errorf("with %s (%s) sending its release notice with no test of a waiting mark, the reading finds none on %s with no mark waiting, want it to name that release",
					release.name, release.transaction, BacklinkClaimsChannel)
			}
		}
	})
}

// TestTheMarkProbeIsAnIndexProbeAtEveryQueueSize holds the plan of the mark loop's liveness probe
// (issue_backlink_issue_mark_overdue, the function backlinkOverdueSQL calls) to one probe of the
// index of the issue marks by definition and at (issue_backlink_issue_marks_definition_at), under
// a Limit, with no sequential scan and no sort, at every size of the definition's issue marks: an
// empty table, one mark of the definition, and many of it beside many of another definition. Each
// plan is read with the function's own settings (its proconfig, enable_seqscan off) and under a
// custom and a generic plan alike (explaintest.PlanCacheModes), with each table's statistics taken
// at that size, and logged. Its control drops the index in the plan's transaction, at the largest
// size, and the same reading finds no such probe.
func TestTheMarkProbeIsAnIndexProbeAtEveryQueueSize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	live := registerBacklinkTestDefinition(t, database, backlinkTestBuild("live")).ID
	other := registerBacklinkTestDefinition(t, database, backlinkTestBuild("other")).ID
	var body string
	var settings []string
	if err := database.Pool.QueryRow(ctx, `
		select p.prosrc, coalesce(p.proconfig, '{}') from pg_catalog.pg_proc p
		where p.oid = pg_catalog.to_regprocedure('public.issue_backlink_issue_mark_overdue(text, timestamptz)')
	`).Scan(&body, &settings); err != nil {
		t.Fatalf("read the probe's function: %v", err)
	}
	if !slices.Contains(settings, "enable_seqscan=off") {
		t.Errorf("the probe's function runs with the settings %q, want enable_seqscan=off among them", settings)
	}
	written := 0
	marks := func(definition string, n int) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into issue_backlink_issue_marks (definition_id, issue_key, mark_id, at)
			select $1, 'ACME-' || (g % 50), g, pg_catalog.clock_timestamp() - interval '1 hour' from pg_catalog.generate_series($2::int + 1, $2::int + $3::int) g
		`, definition, written, n); err != nil {
			t.Fatalf("write %d issue marks of %s: %v", n, definition, err)
		}
		written += n
	}
	analyze := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `analyze issue_backlink_issue_marks`); err != nil {
			t.Fatalf("take the issue marks' statistics: %v", err)
		}
	}
	prepared := 0
	plan := func(size, mode string, before ...string) []string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the plan's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		for _, statement := range before {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		for _, setting := range append(slices.Clone(settings), "plan_cache_mode="+mode) {
			name, value, _ := strings.Cut(setting, "=")
			if _, err := tx.Exec(ctx, `select pg_catalog.set_config($1, $2, true)`, name, value); err != nil {
				t.Fatalf("set %s: %v", setting, err)
			}
		}
		prepared++
		name := fmt.Sprintf("backlink_probe_%d", prepared)
		if _, err := tx.Exec(ctx, `prepare `+name+` (text, timestamptz) as `+body); err != nil {
			t.Fatalf("prepare the probe's statement: %v", err)
		}
		defer func() { _, _ = tx.Exec(context.Background(), `deallocate `+name) }()
		var explain string
		if err := tx.QueryRow(ctx, `
			select pg_catalog.format('explain (costs off) execute %s(%L, pg_catalog.clock_timestamp() - interval ''1 second'')', $1::text, $2::text)
		`, name, live).Scan(&explain); err != nil {
			t.Fatalf("write the plan's statement: %v", err)
		}
		rows, err := tx.Query(ctx, explain)
		if err != nil {
			t.Fatalf("read the probe's plan: %v", err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the probe's plan: %v", err)
		}
		t.Logf("the probe's plan with %s, under %s:\n%s", size, mode, strings.Join(lines, "\n"))
		return lines
	}
	indexProbe := func(lines []string) bool {
		text := strings.Join(lines, "\n")
		probe := strings.Contains(text, "Index Scan using issue_backlink_issue_marks_definition_at on issue_backlink_issue_marks") ||
			strings.Contains(text, "Index Only Scan using issue_backlink_issue_marks_definition_at on issue_backlink_issue_marks")
		return len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[0]), "Limit") && probe &&
			!strings.Contains(text, "Seq Scan") && !strings.Contains(text, "Sort")
	}
	requireIndexProbe := func(size string) {
		t.Helper()
		for _, mode := range explaintest.PlanCacheModes {
			if lines := plan(size, mode); !indexProbe(lines) {
				t.Errorf("with %s, under %s, the probe's plan is\n%s\nwant a Limit over one scan of issue_backlink_issue_marks_definition_at, with no sequential scan and no sort", size, mode, strings.Join(lines, "\n"))
			}
		}
	}
	analyze()
	requireIndexProbe("an empty table")
	marks(live, 1)
	analyze()
	requireIndexProbe("one mark of the definition")
	marks(live, 5000)
	marks(other, 5000)
	analyze()
	requireIndexProbe("5,001 marks of the definition beside 5,000 of another")
	t.Run("control", func(t *testing.T) {
		for _, mode := range explaintest.PlanCacheModes {
			if lines := plan("the index dropped", mode, `drop index issue_backlink_issue_marks_definition_at`); indexProbe(lines) {
				t.Errorf("with the index dropped, under %s, the reading takes the plan\n%s\nfor a probe of it", mode, strings.Join(lines, "\n"))
			}
		}
	})
}

type probedMarkLoop struct {
	database   *store.Store
	seed       markSeed
	identity   *BacklinkIdentity
	definition BacklinkDefinition
	pool       *backlinkRecordingPool
	wake       chan struct{}
	probe      chan time.Time
	goroutine  uint64
}

func startProbedMarkLoop(t *testing.T) *probedMarkLoop {
	t.Helper()
	database := storetest.Open(t)
	loop := &probedMarkLoop{database: database, seed: newBacklinkSeed(t, database), pool: newBacklinkRecordingPool(database.Pool),
		wake: make(chan struct{}, 1), probe: make(chan time.Time)}
	loop.identity = newBacklinkIdentity(loop.pool, "backlink-probe", slog.New(slog.DiscardHandler), thisBacklinkBuild())
	if err := loop.identity.Refresh(context.Background()); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	var ok bool
	if loop.definition, ok = loop.identity.Current(); !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	settleBacklinks(t, database, loop.identity.worker(loop.definition))
	loop.goroutine = startBacklinkLoop(t, func(ctx context.Context) {
		RunBacklinkMarks(ctx, loop.identity, loop.wake, nil, loop.probe)
	})
	loop.waits(t, "the mark loop to wait after its first pass")
	return loop
}

func (l *probedMarkLoop) waits(t *testing.T, what string) {
	t.Helper()
	untilBacklinkLoopWaits(t, l.goroutine, what)
}

func (l *probedMarkLoop) tick(t *testing.T) {
	t.Helper()
	send(t, "a probe tick", l.probe, time.Now())
	l.waits(t, "the mark loop to wait after a probe tick")
}

func (l *probedMarkLoop) owing(t *testing.T) ([]string, time.Time) {
	t.Helper()
	var oldest *time.Time
	if err := l.database.Pool.QueryRow(context.Background(), `
		select pg_catalog.min(at) from issue_backlink_issue_marks where definition_id = $1
	`, l.definition.ID).Scan(&oldest); err != nil {
		t.Fatalf("read the oldest issue mark of %s: %v", l.definition.ID, err)
	}
	if oldest == nil {
		return backlinkIssuesOwing(t, l.database.Pool, l.definition.ID), time.Time{}
	}
	return backlinkIssuesOwing(t, l.database.Pool, l.definition.ID), *oldest
}

func (l *probedMarkLoop) holdAndRelease(t *testing.T, silenced bool) time.Time {
	t.Helper()
	ctx := context.Background()
	holder := l.identity.worker(l.definition)
	if silenced {
		holder.Pool = &backlinkNoticePool{BacklinkPool: holder.Pool}
	}
	standing, release := make(chan struct{}), make(chan struct{})
	holder.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
		if point == backlinkCountAfterClaim {
			close(standing)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	counted := make(chan error, 1)
	go func() {
		ok, err := holder.count(ctx, "ACME-4")
		if err == nil && !ok {
			err = fmt.Errorf("the holder's count of ACME-4 did not count it")
		}
		counted <- err
	}()
	testwait.Receive(t, "the holder's count to stand after its claim of ACME-4", standing)
	before := lastMark(t, l.database.Pool)
	citeFromTheComment(t, l.database, l.seed, "ACME-4")
	written := markIDsAbove(t, l.database.Pool, before)
	if len(written) == 0 {
		t.Fatal("the write that cites ACME-4 left no raw mark")
	}
	at := backlinkMarkAt(t, l.database.Pool, written[0])
	awaitMarkAge(t, l.database, at, backlinkMarkDelay)
	send(t, "the wake of the write that cites ACME-4", l.wake, struct{}{})
	testwait.Until(t, "the loop's pass to take the write's mark", func() (string, bool) {
		untaken, _ := backlinkOwed(t, l.database.Pool, l.definition.ID)
		owing, _ := l.owing(t)
		return fmt.Sprintf("%d raw marks untaken, issue marks of %v", untaken, owing), untaken == 0 && slices.Equal(owing, []string{"ACME-4"})
	})
	l.waits(t, "the mark loop to wait after the pass that took the mark and skipped ACME-4, whose claim the holder holds")
	relayBacklinkReleases(t, l.database, l.identity)
	close(release)
	if err := testwait.Receive(t, "the holder's count of ACME-4 to commit", counted); err != nil {
		t.Fatalf("the holder's count of ACME-4: %v", err)
	}
	return at
}

// TestTheMarkLoopProbeWakesItForAnOverdueMarkAlone holds the mark loop's liveness probe
// (RunBacklinkMarks): each case over the correctness seed settled, in a database of its own, the
// loop driven by a wake and a probe tick the check sends.
//
//   - idle: two probe ticks with nothing owed each run the probe's one statement
//     (backlinkOverdueSQL) and no pass: the loop begins no transaction;
//   - a-release-with-its-notice: another worker's count holds ACME-4's claim while a write cites it
//     and the loop skips it; the count commits, its snapshot older than the write, and its notice,
//     relayed as a process's hub relays it, wakes the loop, which counts ACME-4 with no probe tick;
//   - a-release-whose-notice-is-taken-back: the same, the count's notice taken back before its
//     commit, so the loop hears nothing; once ACME-4's mark is older than backlinkOverdue the loop
//     still waits and still owes it, and at the next probe tick it counts ACME-4.
//
//nolint:paralleltest // it holds a mark to backlinkOverdue, a wall-clock bound the database's clock reads.
func TestTheMarkLoopProbeWakesItForAnOverdueMarkAlone(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		loop := startProbedMarkLoop(t)
		probes, begun := loop.pool.sends(backlinkOverdueSQL), loop.pool.begins()
		loop.tick(t)
		loop.tick(t)
		if sent := loop.pool.sends(backlinkOverdueSQL); sent != probes+2 {
			t.Errorf("two probe ticks with nothing owed ran the probe %d times, want twice", sent-probes)
		}
		if began := loop.pool.begins(); began != begun {
			t.Errorf("two probe ticks with nothing owed began %d transactions, want none: the loop passed", began-begun)
		}
	})

	t.Run("a-release-with-its-notice", func(t *testing.T) {
		loop := startProbedMarkLoop(t)
		probes := loop.pool.sends(backlinkOverdueSQL)
		loop.holdAndRelease(t, false)
		testwait.Until(t, "the loop, woken by the release's notice, to count ACME-4", func() (string, bool) {
			owing, _ := loop.owing(t)
			return fmt.Sprintf("issue marks of %v", owing), len(owing) == 0
		})
		if sent := loop.pool.sends(backlinkOverdueSQL); sent != probes {
			t.Errorf("the loop ran its probe %d times with no probe tick", sent-probes)
		}
		requireBacklinkCountsAreQ(t, loop.database, loop.definition.ID, backlinkReaders, "ACME-4")
	})

	t.Run("a-release-whose-notice-is-taken-back", func(t *testing.T) {
		loop := startProbedMarkLoop(t)
		marked := loop.holdAndRelease(t, true)
		awaitMarkAge(t, loop.database, marked, time.Second)
		loop.waits(t, "the mark loop, which no notice reached, to wait")
		if owing, _ := loop.owing(t); !slices.Equal(owing, []string{"ACME-4"}) {
			t.Fatalf("with the release's notice taken back, the loop's definition owes issue marks of %v before the probe tick, want ACME-4's: something but the probe woke the loop", owing)
		}
		loop.tick(t)
		testwait.Until(t, "the loop, woken by its probe, to count ACME-4", func() (string, bool) {
			owing, _ := loop.owing(t)
			return fmt.Sprintf("issue marks of %v", owing), len(owing) == 0
		})
		requireBacklinkCountsAreQ(t, loop.database, loop.definition.ID, backlinkReaders, "ACME-4")
	})
}

const (
	backlinkFillOpenRounds    = 6 * time.Second
	backlinkFillOpenRoundsWhy = "no state the check reads shows a round the fill has not begun yet: a fill that ran a round on a timer, as the 5 s tick it had did, reads its fill's end within the span"
)

// TestTheFillIsWokenByACountsCommitAndAfterItsEndByRegistrationAlone holds the fill's wakes
// (RunBacklinkFill), over the fill's seed, its process's pool counting what the fill sends, its
// release notices relayed as a process's hub relays them (relayBacklinkReleases): another worker's
// count holds ACME-4's claim from before the fill starts, so the fill counts every other issue and
// its last round, which found ACME-4 claimed, counts nothing and does not end the fill. The count
// commits, and within backlinkWokenWithin of it the fill has run a round and ended. After its end,
// three release notices and a span past the 5 s tick it used to run a round at bring no round: the
// fill sends no statement. The registration of a definition the process did not hold then brings
// one round, which reads that the fill has ended.
//
//nolint:paralleltest // it holds the fill to backlinkWokenWithin and its end to a span, wall-clock bounds the parallel tests' load could make it miss.
func TestTheFillIsWokenByACountsCommitAndAfterItsEndByRegistrationAlone(t *testing.T) {
	ctx := context.Background()
	database := newFillSeed(t)
	pool := newBacklinkRecordingPool(database.Pool)
	identity := newBacklinkIdentity(pool, "backlink-test", slog.New(slog.DiscardHandler), thisBacklinkBuild())
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	relayBacklinkReleases(t, database, identity)
	holder := identity.worker(definition)
	standing, release := make(chan struct{}), make(chan struct{})
	holder.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point == backlinkCountAfterClaim && issue == "ACME-4" {
			close(standing)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	counted := make(chan error, 1)
	go func() {
		_, err := holder.count(ctx, "ACME-4")
		counted <- err
	}()
	testwait.Receive(t, "the holder's count to stand after its claim of ACME-4", standing)
	fill := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, identity, 1) })
	testwait.Until(t, "the fill to store every issue but ACME-4, whose claim the holder holds", func() (string, bool) {
		var unstored []string
		for _, key := range fillOrder {
			if _, stored := storedBacklinkParts(t, database.Pool, key, definition.ID)[""]; !stored {
				unstored = append(unstored, key)
			}
		}
		return fmt.Sprintf("no stored count of %v", unstored), slices.Equal(unstored, []string{"ACME-4"})
	})
	untilBacklinkLoopWaits(t, fill, "the fill, its last round having counted nothing, to wait")
	if _, ended := fillTimes(t, database, definition.ID); !ended.IsZero() {
		t.Fatalf("the fill ended at %s with ACME-4 holding no stored count", ended)
	}

	released := time.Now()
	close(release)
	if err := testwait.Receive(t, "the holder's count of ACME-4 to commit", counted); err != nil {
		t.Fatalf("the holder's count of ACME-4: %v", err)
	}
	testwait.Until(t, "the fill to end", func() (string, bool) {
		_, ended := fillTimes(t, database, definition.ID)
		return fmt.Sprintf("the fill ended at %s", ended), !ended.IsZero()
	})
	requireWokenWithin(t, "the fill's end, from the commit of the count its last round found claimed", released)
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)

	untilBacklinkLoopWaits(t, fill, "the fill to wait after its end")
	reads := pool.sends(backlinkFillEndedSQL)
	for range 3 {
		identity.CountCommitted()
	}
	testwait.Span(t, backlinkFillOpenRounds, backlinkFillOpenRoundsWhy)
	if sent := pool.sends(backlinkFillEndedSQL); sent != reads {
		t.Errorf("after the fill's end, three release notices and %s ran %d rounds of the fill, want none: once its fill has ended it waits for a registration alone", backlinkFillOpenRounds, sent-reads)
	}
	identity.fillRegistered.signal()
	testwait.Until(t, "a registration to bring one round of the fill", func() (int, bool) {
		sent := pool.sends(backlinkFillEndedSQL) - reads
		return sent, sent == 1
	})
}

// TestAFillIsWokenByAChangeOfMembershipAfterAClaimItSkippedEndsWithNoNotice holds the fill's wake
// on a change of the registry's members, which the process's mark loop passes on
// (RunBacklinkMarks): over the fill's seed with its marks dropped, so the mark loop counts
// nothing, another worker's count holds ACME-4's claim, and the fill counts every other issue and
// its last round counts nothing. The count then rolls back, as the transaction of a process that
// ends does, and sends no notice. A membership signal, as the registry's prune of that process
// sends, brings a round within backlinkWokenWithin, which counts ACME-4 and ends the fill.
//
//nolint:paralleltest // it holds the fill to backlinkWokenWithin, a wall-clock bound the parallel tests' load could make it miss.
func TestAFillIsWokenByAChangeOfMembershipAfterAClaimItSkippedEndsWithNoNotice(t *testing.T) {
	ctx := context.Background()
	database := newFillSeed(t)
	dropBacklinkMarks(t, database)
	identity := newBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler), thisBacklinkBuild())
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	holder := identity.worker(definition)
	standing, end := make(chan struct{}), make(chan struct{})
	holder.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point == backlinkCountAfterClaim && issue == "ACME-4" {
			close(standing)
			select {
			case <-end:
				return errors.New("the holder's process ended")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	counted := make(chan error, 1)
	go func() {
		_, err := holder.count(ctx, "ACME-4")
		counted <- err
	}()
	testwait.Receive(t, "the holder's count to stand after its claim of ACME-4", standing)
	membership := make(chan struct{}, 1)
	marks := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkMarks(ctx, identity, nil, membership, nil) })
	fill := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, identity, 1) })
	testwait.Until(t, "the fill to store every issue but ACME-4, whose claim the holder holds", func() (string, bool) {
		var unstored []string
		for _, key := range fillOrder {
			if _, stored := storedBacklinkParts(t, database.Pool, key, definition.ID)[""]; !stored {
				unstored = append(unstored, key)
			}
		}
		return fmt.Sprintf("no stored count of %v", unstored), slices.Equal(unstored, []string{"ACME-4"})
	})
	untilBacklinkLoopWaits(t, fill, "the fill, its last round having counted nothing, to wait")
	untilBacklinkLoopWaits(t, marks, "the mark loop, with nothing to count, to wait")
	close(end)
	if err := testwait.Receive(t, "the holder's count of ACME-4 to roll back", counted); err == nil {
		t.Fatal("the holder's count of ACME-4 committed, want it rolled back")
	}
	if _, ended := fillTimes(t, database, definition.ID); !ended.IsZero() {
		t.Fatalf("the fill ended at %s before the change of membership", ended)
	}

	left := time.Now()
	membership <- struct{}{}
	testwait.Until(t, "the fill to count ACME-4 and end", func() (string, bool) {
		_, ended := fillTimes(t, database, definition.ID)
		return fmt.Sprintf("the fill ended at %s", ended), !ended.IsZero()
	})
	requireWokenWithin(t, "the fill's end, from the change of membership after the claim it skipped ended", left)
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
}

// TestReleasingTheIssueHoldWakesTheFillAndTheMarkLoop holds the issue hold's release
// (ReleaseBacklinkIssues): over the fill's seed, with ACME-3 held and a write that cites it, the
// process's fill and mark loop count every other issue and wait, ACME-3 holding no stored count
// and owing its marks; within backlinkWokenWithin of the release, ACME-3 is counted, it owes
// nothing and the fill has ended. The loops start once every mark is older than backlinkMarkDelay,
// so the mark loop skips ACME-3 as held with no timer left for its mark to ripen, and only the
// release can wake the loops after it.
//
//nolint:paralleltest // the hold (HoldBacklinkIssues) is a package variable every worker of the test process reads, and it holds the loops to backlinkWokenWithin, a wall-clock bound.
func TestReleasingTheIssueHoldWakesTheFillAndTheMarkLoop(t *testing.T) {
	ctx := context.Background()
	database := newFillSeed(t)
	identity := newBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler), thisBacklinkBuild())
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	HoldBacklinkIssues([]string{"ACME-3"})
	t.Cleanup(func() { ReleaseBacklinkIssues() })
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "cite ACME-3", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-3', 'mentions')`,
			createReferenceComment(t, tx, "ACME-1"))
	})
	testwait.Until(t, "every mark, the write's among them, to be older than backlinkMarkDelay", func() (string, bool) {
		var ripe bool
		if err := database.Pool.QueryRow(ctx, `
			select pg_catalog.clock_timestamp() - pg_catalog.max(at) > pg_catalog.make_interval(secs => $1) from issue_backlink_marks
		`, backlinkMarkDelay.Seconds()).Scan(&ripe); err != nil {
			t.Fatalf("read the age of the newest mark: %v", err)
		}
		return fmt.Sprintf("every mark older than %s: %t", backlinkMarkDelay, ripe), ripe
	})
	marks := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkMarks(ctx, identity, nil, nil, nil) })
	fill := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, identity, 1) })
	testwait.Until(t, "the loops to count every issue but the held ACME-3", func() (string, bool) {
		var unstored []string
		for _, key := range fillOrder {
			if _, stored := storedBacklinkParts(t, database.Pool, key, definition.ID)[""]; !stored {
				unstored = append(unstored, key)
			}
		}
		untaken, _ := backlinkOwed(t, database.Pool, definition.ID)
		owing := backlinkIssuesOwing(t, database.Pool, definition.ID)
		return fmt.Sprintf("no stored count of %v, %d raw marks untaken, issue marks of %v", unstored, untaken, owing),
			slices.Equal(unstored, []string{"ACME-3"}) && untaken == 0 && slices.Equal(owing, []string{"ACME-3"})
	})
	untilBacklinkLoopWaits(t, marks, "the mark loop to wait with ACME-3 held")
	untilBacklinkLoopWaits(t, fill, "the fill to wait with ACME-3 held")

	released := time.Now()
	if !ReleaseBacklinkIssues() {
		t.Fatal("the release found no issue held")
	}
	testwait.Until(t, "ACME-3 to be counted, owe nothing, and the fill to end", func() (string, bool) {
		_, stored := storedBacklinkParts(t, database.Pool, "ACME-3", definition.ID)[""]
		owing := backlinkIssuesOwing(t, database.Pool, definition.ID)
		_, ended := fillTimes(t, database, definition.ID)
		return fmt.Sprintf("ACME-3 stored %t, issue marks of %v, the fill ended at %s", stored, owing, ended), stored && len(owing) == 0 && !ended.IsZero()
	})
	requireWokenWithin(t, "ACME-3's count, its marks and the fill's end, from the hold's release", released)
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
}

func TestTheFillRecoversItsLastMissingCountAfterAnotherDefinitionsClaimEnds(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"clean-sweep", "rollback"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			newBacklinkSeed(t, database)
			a := newBacklinkProcess(t, database, "fill-holder", backlinkTestBuild("fill-holder"))
			holder := a.fill(t, database)
			b := newBacklinkProcess(t, database, "fill-waiter", backlinkTestBuild("fill-waiter"))
			definition := b.current(t)

			hold := newBacklinkHold()
			holder.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
				if point == backlinkSweepAfterClaim && issue == "ACME-4" {
					hold.stand()
					if name == "rollback" {
						return errBacklinkStopped
					}
				}
				return nil
			}
			released, stopped := make(chan error, 1), make(chan struct{})
			go func() {
				defer close(stopped)
				compared, _, differences, err := holder.sweepIssue(ctx, "ACME-4")
				if err == nil && (!compared || len(differences) != 0) {
					err = fmt.Errorf("the clean sweep compared %t and found %d differences", compared, len(differences))
				}
				released <- err
			}()
			t.Cleanup(func() {
				hold.release()
				testwait.Receive(t, "the claim holder to stop", stopped)
			})
			testwait.Receive(t, "A's sweep to hold ACME-4's claim", hold.standing)

			fake := clocktest.New(backlinkSweepStart)
			fill := startBacklinkLoop(t, func(ctx context.Context) { runBacklinkFillOn(ctx, fake, b.identity, 1) })
			testwait.Until(t, "B to count every issue except ACME-4", func() ([]string, bool) {
				missing := fillUnstored(t, database.Pool, definition.ID)
				return missing, slices.Equal(missing, []string{"ACME-4"})
			})
			untilBacklinkLoopIdles(t, fill, "runBacklinkFillOn", "B's fill to wait after its last round counted nothing")
			if _, ended := fillTimes(t, database, definition.ID); !ended.IsZero() {
				t.Fatalf("B's fill ended at %s with ACME-4 missing", ended)
			}
			if raw, expanded := backlinkOwed(t, database.Pool, definition.ID); raw != 0 || expanded != 0 {
				t.Fatalf("B owes %d raw marks and %d issue marks, want no mark that could recover its missing count", raw, expanded)
			}
			armed := fake.Armed()
			if len(armed) == 0 || !armed[0].After(fake.Now()) || armed[0].After(fake.Now().Add(backlinkRetryMax)) {
				t.Fatalf("the fill's own recovery is armed at %v, want a future check within %s without a notice or membership change", armed, backlinkRetryMax)
			}

			hold.release()
			err := testwait.Receive(t, "A's sweep to release its claim", released)
			if name == "rollback" {
				if !errors.Is(err, errBacklinkStopped) {
					t.Fatalf("A's rolled-back sweep = %v, want its injected stop", err)
				}
			} else if err != nil {
				t.Fatalf("A's clean sweep: %v", err)
			}
			fake.Set(armed[0])
			testwait.Until(t, "B's own recovery to count ACME-4 and end its fill", func() (time.Time, bool) {
				_, ended := fillTimes(t, database, definition.ID)
				return ended, !ended.IsZero()
			})
			if missing := fillUnstored(t, database.Pool, definition.ID); len(missing) != 0 {
				t.Errorf("B's fill ended with counts missing for %v", missing)
			}
			requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
		})
	}
}

type backlinkRefusedTakePool struct {
	BacklinkPool
	armed    atomic.Bool
	refusals atomic.Int32
}

func (p *backlinkRefusedTakePool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.BacklinkPool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &backlinkRefusedTakeTx{Tx: tx, pool: p}, nil
}

type backlinkRefusedTakeTx struct {
	pgx.Tx
	pool *backlinkRefusedTakePool
}

func (tx *backlinkRefusedTakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "public.issue_backlink_queue_take(") && tx.pool.armed.CompareAndSwap(true, false) {
		tx.pool.refusals.Add(1)
		_, err := tx.Tx.Exec(ctx, `do $$ begin raise exception using errcode = '40001', message = 'refuse one raw take'; end $$`)
		if err == nil {
			err = errors.New("the raw take's serialization failure was not raised")
		}
		return nil, err
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func TestTheRunningMarkLoopRetriesARefusedRawTakeWithoutAnotherWake(t *testing.T) {
	t.Parallel()
	database, seed, worker := backlinkSettledSeed(t, "refused-take")
	pool := &backlinkRefusedTakePool{BacklinkPool: database.Pool}
	identity := newBacklinkIdentity(pool, "refused-take", slog.New(slog.DiscardHandler), worker.builtBy())
	if err := identity.Refresh(context.Background()); err != nil {
		t.Fatalf("register the loop's definition: %v", err)
	}
	before := baseBacklinkCount(t, database.Pool, "ACME-4", nil)
	citeFromTheComment(t, database, seed, "ACME-4")
	if live := baseBacklinkCount(t, database.Pool, "ACME-4", nil); live != before+1 {
		t.Fatalf("the citation changed the live count from %d to %d, want %d", before, live, before+1)
	}
	pool.armed.Store(true)
	onBacklinkMarkClock(t, identity, time.Now().Add(time.Hour), func(t *testing.T, _ *backlinkMarkClockPool, _ chan<- struct{}) {
		synctest.Sleep(backlinkRetryMax)
		synctest.Wait()
		if refused := pool.refusals.Load(); refused != 1 {
			t.Fatalf("the loop met %d raw-take refusals, want one", refused)
		}
		if raw, expanded := backlinkOwed(t, database.Pool, worker.Definition); raw != 0 || expanded != 0 {
			t.Errorf("after its own retry the loop owes %d raw marks and %d issue marks, want none without another wake", raw, expanded)
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-4", worker.Definition); parts[""] != before+1 {
			t.Errorf("after the refused take the stored public count is %v, want %d", parts, before+1)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-4")
	})
}

func TestTheFillProbeUsesBoundedIndexedKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	issues := make([]backlinkFillIssue, 257)
	keys := make([]string, len(issues))
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "ACME")
		for index := range issues {
			key := fmt.Sprintf("ACME-%d", index+1)
			createFillIssue(t, tx, key)
			issues[index], keys[index] = backlinkFillIssue{key: key}, key
		}
	})
	definition := registerBacklinkTestDefinition(t, database, thisBacklinkBuild())
	pool := newBacklinkRecordingPool(database.Pool)
	worker := &BacklinkWorker{Pool: pool, Definition: definition.ID, Process: "fill-probe", build: definition.build}
	if err := worker.makeClaims(ctx, issues); err != nil {
		t.Fatalf("make the missing issues' claim rows: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the missing issues' claim hold: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if tag, err := holder.Exec(ctx, `
		select issue_key from issue_backlink_count_claims
		where issue_key = any($1::text[]) for update
	`, keys[:256]); err != nil || tag.RowsAffected() != 256 {
		t.Fatalf("hold the first 256 claims: %v (%d rows)", err, tag.RowsAffected())
	}
	probe := backlinkFillProbe{issues: issues}
	requireReady := func(label string, want bool) {
		t.Helper()
		if ready, err := probe.ready(ctx, worker); err != nil || ready != want {
			t.Fatalf("%s: ready = %t (%v), want %t", label, ready, err, want)
		}
	}
	requireReady("the first bounded chunk is held", false)
	requireReady("the next chunk includes the free 257th key", true)
	if begun := pool.begins(); begun != 0 {
		t.Errorf("two fill probes began %d transactions through the worker, want keyed reads without a ranked fill round", begun)
	}
	requireSQLReady := func(label string, keys []string, want bool) {
		t.Helper()
		var ready bool
		if err := database.Pool.QueryRow(ctx, backlinkFillReadySQL, definition.ID, keys).Scan(&ready); err != nil || ready != want {
			t.Fatalf("%s: the SQL probe = %t (%v), want %t", label, ready, err, want)
		}
	}
	requireSQLReady("no keys", []string{}, false)
	requireSQLReady("the free key lies beyond the SQL bound", keys, false)
	requireSQLReady("a removed issue needs another fill round", []string{"ACME-9999"}, true)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		storeBacklinkParts(t, tx, keys[0], definition.ID, map[string]int{"": 0})
	})
	requireSQLReady("a public count stored elsewhere needs the fill's completion check", keys[:1], true)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "remove the stored-count probe fixture", `
			delete from issue_backlink_counts where issue_key = $1 and definition_id = $2
		`, keys[0], definition.ID)
		execFixture(t, tx, "remove the unheld claim row", `
			delete from issue_backlink_count_claims where issue_key = $1
		`, keys[256])
	})
	requireSQLReady("a missing claim row can be made by the next round", keys[256:], true)

	function, exists := backlinkFunctionAttributesOf(t, database.Pool, "public.issue_backlink_fill_ready(text, text[])")
	if !exists {
		t.Fatal("the migrations installed no fill liveness probe")
	}
	if !slices.Contains(function.Config, "enable_seqscan=off") {
		t.Fatalf("the fill probe's settings are %q, want enable_seqscan=off", function.Config)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issues, issue_backlink_counts, issue_backlink_count_claims`); err != nil {
		t.Fatalf("take the probe tables' statistics: %v", err)
	}
	for _, mode := range explaintest.PlanCacheModes {
		t.Run(mode, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the probe plan: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			for _, setting := range append(slices.Clone(function.Config), "plan_cache_mode="+mode) {
				name, value, _ := strings.Cut(setting, "=")
				if _, err := tx.Exec(ctx, `select pg_catalog.set_config($1, $2, true)`, name, value); err != nil {
					t.Fatalf("set %s: %v", setting, err)
				}
			}
			const name = "backlink_fill_probe"
			if _, err := tx.Exec(ctx, `prepare `+name+` (text, text[]) as `+function.Source); err != nil {
				t.Fatalf("prepare the fill probe's body: %v", err)
			}
			defer func() { _, _ = tx.Exec(context.Background(), `deallocate `+name) }()
			var explain string
			if err := tx.QueryRow(ctx, `
				select pg_catalog.format('explain (format json) execute %s(%L::text, %L::text[])', $1::text, $2::text, $3::text[])
			`, name, definition.ID, keys).Scan(&explain); err != nil {
				t.Fatalf("write the fill probe's plan statement: %v", err)
			}
			var raw []byte
			if err := tx.QueryRow(ctx, explain).Scan(&raw); err != nil {
				t.Fatalf("read the fill probe's plan: %v", err)
			}
			plan := explaintest.OnePlan(t, raw)
			explaintest.LogPlan(t, mode, plan)
			if scans := explaintest.ScansWithoutIndexCond(t, plan); len(scans) != 0 {
				t.Errorf("the fill probe reads unkeyed rows through %v:\n%s", scans, plan)
			}
			indexes := explaintest.NewIndexKeys(tx)
			for _, index := range []string{"issues_pkey", "issue_backlink_counts_pkey", "issue_backlink_count_claims_pkey"} {
				indexes.RequireIndexKeyed(t, plan, index, "the fill's bounded liveness probe", explaintest.CondRequired)
			}
		})
	}
}
