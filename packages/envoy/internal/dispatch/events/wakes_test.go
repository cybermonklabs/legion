package events

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

type failingReads struct {
	*store.Pool
	fail atomic.Int32
}

func (db *failingReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "search_items_queue") && db.fail.Load() > 0 {
		db.fail.Add(-1)
		return scanRow(func(...any) error { return errors.New("the test fails this read") })
	}
	return db.Pool.QueryRow(ctx, sql, args...)
}

type wakeRig struct {
	database    *store.Store
	reads       *failingReads
	clock       *clocktest.Fake
	logged      *storetest.LockedLog
	readers     []<-chan struct{}
	searchItems chan struct{}
	failed      atomic.Int32
}

func newWakeRig(t *testing.T) *wakeRig {
	t.Helper()
	database := storetest.Open(t)
	hub := &pglisten.Hub{}
	rig := &wakeRig{
		database: database, reads: &failingReads{Pool: database.Pool},
		clock:       clocktest.New(time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)),
		logged:      &storetest.LockedLog{},
		readers:     []<-chan struct{}{hub.Wake(LogChannel), hub.Wake(LogChannel)},
		searchItems: make(chan struct{}, 1),
	}
	waker := NewLogWaker(rig.reads)
	waker.horizon.clock, waker.horizon.logger = rig.clock, slog.New(slog.NewTextHandler(rig.logged, nil))
	waker.Readers = func() { hub.Signal(LogChannel) }
	waker.SearchItems = func() {
		select {
		case rig.searchItems <- struct{}{}:
		default:
		}
	}
	waker.Failed = func() { rig.failed.Add(1) }
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		waker.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the loop to return once its context ended", stopped)
	})
	rig.clock.AwaitArmedAt(t, "the wait before the loop's first read", rig.clock.Now().Add(250*time.Millisecond))
	return rig
}

func (r *wakeRig) nextRead(t *testing.T) {
	t.Helper()
	r.clock.Advance(250 * time.Millisecond)
	r.clock.AwaitArmedAt(t, "the wait after the loop's read", r.clock.Now().Add(250*time.Millisecond))
}

func (r *wakeRig) woken() (readers int, searchItems bool) {
	for _, wake := range r.readers {
		select {
		case <-wake:
			readers++
		default:
		}
	}
	select {
	case <-r.searchItems:
		searchItems = true
	default:
	}
	return readers, searchItems
}

func (r *wakeRig) queueSearchItem(ctx context.Context, t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'WAKE-1')`); err != nil {
		t.Fatalf("queue a search item: %v", err)
	}
}

func TestALostWakeHealsWithinHalfASecond(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		write       func(ctx context.Context, t *testing.T, rig *wakeRig) (commit func())
		searchItems bool
	}{
		{name: "an event", write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
			return func() { commitHorizonEvent(ctx, t, rig.database) }
		}},
		{name: "an event below the newest id while an older write is open", write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
			older, _ := openEventWriter(ctx, t, rig.database)
			held := insertHorizonEvent(ctx, t, older)
			lower, _ := openEventWriter(ctx, t, rig.database)
			id := insertHorizonEvent(ctx, t, lower)
			newest := commitHorizonEvent(ctx, t, rig.database)
			if held >= id || id >= newest {
				t.Fatalf("the ids are %d (held open), %d and %d (committed), want them in that order", held, id, newest)
			}
			return func() {
				if err := lower.Commit(ctx); err != nil {
					t.Fatalf("commit the event below the newest id: %v", err)
				}
			}
		}},
		{name: "a queued search item with no event", searchItems: true, write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
			return func() { rig.queueSearchItem(ctx, t) }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			ctx := testwait.Context(t)
			commit := c.write(ctx, t, rig)
			rig.nextRead(t)
			rig.woken()

			rig.reads.fail.Store(1)
			commit()
			rig.nextRead(t)
			if rig.reads.fail.Load() != 0 {
				t.Fatal("the loop read nothing in 250 ms, so no wake was lost")
			}
			if readers, _ := rig.woken(); readers != 0 {
				t.Fatalf("a read that failed woke %d readers", readers)
			}
			rig.nextRead(t)
			readers, searchItems := rig.woken()
			if readers != len(rig.readers) || searchItems != c.searchItems {
				t.Fatalf("half a second after the commit, %d of %d readers were woken and the search queue's worker = %v, want every reader and %v",
					readers, len(rig.readers), searchItems, c.searchItems)
			}
		})
	}
}

func TestARolledBackWriteWakesNoReader(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	commitHorizonEvent(ctx, t, rig.database)
	rig.nextRead(t)
	if readers, _ := rig.woken(); readers != len(rig.readers) {
		t.Fatalf("the read after an event's commit woke %d readers, want %d", readers, len(rig.readers))
	}

	tx, _ := openEventWriter(ctx, t, rig.database)
	insertHorizonEvent(ctx, t, tx)
	if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'WAKE-2')`); err != nil {
		t.Fatalf("queue a search item in the event's transaction: %v", err)
	}
	rig.nextRead(t)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	rig.nextRead(t)
	if readers, searchItems := rig.woken(); readers != 0 || searchItems {
		t.Fatalf("a write that was open and then rolled back woke %d readers, and the search queue's worker = %v; want neither", readers, searchItems)
	}
}

func TestAReleasedHorizonWakesTheReadersThatStoppedBelowIt(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	older, _ := openEventWriter(ctx, t, rig.database)
	insertHorizonEvent(ctx, t, older)
	commitHorizonEvent(ctx, t, rig.database)
	rig.nextRead(t)
	rig.woken()

	if err := older.Rollback(ctx); err != nil {
		t.Fatalf("roll the older write back: %v", err)
	}
	rig.nextRead(t)
	if readers, _ := rig.woken(); readers != len(rig.readers) {
		t.Fatalf("the end of the write that held the horizon woke %d readers, want %d", readers, len(rig.readers))
	}
	rig.nextRead(t)
	if readers, _ := rig.woken(); readers != 0 {
		t.Fatalf("a read that found nothing new woke %d readers", readers)
	}
}

func TestALogWrittenAgainToTheSameNewestIDWakesTheReaders(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	reset := func() int64 {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
			t.Fatalf("reset the event log: %v", err)
		}
		return commitHorizonEvent(ctx, t, rig.database)
	}
	before := reset()
	rig.nextRead(t)
	rig.woken()
	rig.nextRead(t)
	if readers, _ := rig.woken(); readers != 0 {
		t.Fatalf("a read that found nothing new woke %d readers", readers)
	}

	if after := reset(); after != before {
		t.Fatalf("the new log's newest id is %d and the old log's %d, want the same id", after, before)
	}
	rig.nextRead(t)
	if readers, _ := rig.woken(); readers != len(rig.readers) {
		t.Fatalf("the read after the reset woke %d readers, want %d", readers, len(rig.readers))
	}
}

func TestTheSearchQueuesWorkerIsWokenWhileItsQueueHoldsARow(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.queueSearchItem(ctx, t)
	rig.nextRead(t)
	if readers, searchItems := rig.woken(); readers != len(rig.readers) || !searchItems {
		t.Fatalf("the read after a search item was queued woke %d readers and the queue's worker = %v, want %d and true", readers, searchItems, len(rig.readers))
	}
	rig.nextRead(t)
	if readers, searchItems := rig.woken(); readers != 0 || !searchItems {
		t.Fatalf("a later read of the same row woke %d readers and the queue's worker = %v, want none and true", readers, searchItems)
	}
	if _, err := rig.database.Pool.Exec(ctx, `delete from search_items_queue`); err != nil {
		t.Fatalf("drain the queue: %v", err)
	}
	rig.nextRead(t)
	if readers, searchItems := rig.woken(); readers != 0 || searchItems {
		t.Fatalf("a read of the drained queue woke %d readers and the queue's worker = %v, want neither", readers, searchItems)
	}
}

func TestTheProcesssReadCountsEachFailureAndLogsWhereTheyBeginAndEnd(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	lines := func() []string {
		return slices.DeleteFunc(strings.Split(rig.logged.String(), "\n"), func(line string) bool { return line == "" })
	}
	rig.nextRead(t)
	if failed, logged := rig.failed.Load(), lines(); failed != 0 || len(logged) != 0 {
		t.Fatalf("a read that succeeded counted %d failures and logged %q", failed, logged)
	}

	rig.reads.fail.Store(2)
	rig.nextRead(t)
	rig.nextRead(t)
	if failed, logged := rig.failed.Load(), lines(); failed != 2 || len(logged) != 1 || !strings.Contains(logged[0], "level=WARN") {
		t.Fatalf("two failed reads in a row counted %d failures and logged %q, want 2 and one warning", failed, logged)
	}
	rig.nextRead(t)
	rig.nextRead(t)
	if failed, logged := rig.failed.Load(), lines(); failed != 2 || len(logged) != 2 || !strings.Contains(logged[1], "failed_for=500ms") {
		t.Fatalf("after two reads that succeeded, the count is %d and the log %q; want 2 and one more line that says how long the reads failed", failed, logged)
	}
}
