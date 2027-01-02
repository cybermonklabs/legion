//go:build testhooks

package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

type failingReads struct {
	*pgxpool.Pool
	fail, failQueue, proofs atomic.Int32
	failProofs              atomic.Bool
	beforeProof             func()
}

func (db *failingReads) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	db.proofs.Add(1)
	if db.beforeProof != nil {
		db.beforeProof()
	}
	if db.failProofs.Load() {
		return nil, errors.New("the test fails this proof")
	}
	return db.Pool.Acquire(ctx)
}

func (db *failingReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if db.fail.Load() > 0 {
		db.fail.Add(-1)
		return scanRow(func(...any) error { return errors.New("the test fails this read") })
	}
	return db.Pool.QueryRow(ctx, sql, args...)
}

func (db *failingReads) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if db.failQueue.Load() > 0 {
		db.failQueue.Add(-1)
		return nil, errors.New("the test fails this read of the search queue")
	}
	return db.Pool.BeginTx(ctx, options)
}

type wakeRig struct {
	database *store.Store
	reads    *failingReads
	clock    *clocktest.Fake
	logged   *storetest.LockedLog
	horizon  *Horizon
	waker    *LogWaker
	readers  []<-chan struct{}
	queue    []<-chan struct{}

	failed, queueFailed atomic.Int32
}

func newWakeRig(t *testing.T) *wakeRig {
	t.Helper()
	database := storetest.Open(t)
	pool, err := database.Pool.EventWakes()
	if err != nil {
		t.Fatal(err)
	}
	hub := &pglisten.Hub{}
	rig := &wakeRig{
		database: database, reads: &failingReads{Pool: pool},
		clock:   clocktest.New(time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)),
		logged:  &storetest.LockedLog{},
		readers: []<-chan struct{}{hub.Wake(EventsChannel), hub.Wake(EventsChannel)},
		queue:   []<-chan struct{}{hub.Wake(SearchQueueChannel), hub.Wake(SearchQueueChannel)},
	}
	waker := NewLogWaker(rig.reads)
	rig.horizon, rig.waker = waker.horizon, waker
	waker.horizon.clock, waker.horizon.logger = rig.clock, slog.New(slog.NewTextHandler(rig.logged, nil))
	waker.Readers = func() { hub.Signal(EventsChannel) }
	waker.QueueReaders = func() { hub.Signal(SearchQueueChannel) }
	waker.Failed = func() { rig.failed.Add(1) }
	waker.QueueFailed = func() { rig.queueFailed.Add(1) }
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
	rig.clock.AwaitArmedAt(t, "the wait before the loop's first look", rig.clock.Now().Add(lookEvery))
	return rig
}

const lookEvery = 125 * time.Millisecond

func (r *wakeRig) nextLook(t *testing.T) {
	t.Helper()
	r.clock.Advance(lookEvery)
	r.clock.AwaitArmedAt(t, "the wait after the loop's look", r.clock.Now().Add(lookEvery))
}

func wokenOf(wakes []<-chan struct{}) (readers int) {
	for _, wake := range wakes {
		select {
		case <-wake:
			readers++
		default:
		}
	}
	return readers
}

func (r *wakeRig) woken() (readers int) {
	wokenOf(r.queue)
	return wokenOf(r.readers)
}

func (r *wakeRig) wakesOver(t *testing.T, span time.Duration) (wakes int) {
	t.Helper()
	wakes, _ = r.bothWakesOver(t, span)
	return wakes
}

func (r *wakeRig) bothWakesOver(t *testing.T, span time.Duration) (events, queue int) {
	t.Helper()
	for end := r.clock.Now().Add(span); r.clock.Now().Before(end); {
		r.nextLook(t)
		for _, of := range []struct {
			what  string
			wakes []<-chan struct{}
			count *int
		}{{"readers of the event log", r.readers, &events}, {"readers of the search queue", r.queue, &queue}} {
			switch readers := wokenOf(of.wakes); readers {
			case 0:
			case len(of.wakes):
				*of.count++
			default:
				t.Fatalf("a look woke %d of %d %s, want all or none", readers, len(of.wakes), of.what)
			}
		}
	}
	return events, queue
}

func (r *wakeRig) queueSearchItem(ctx context.Context, t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'WAKE-1')`); err != nil {
		t.Fatalf("queue a search item: %v", err)
	}
}

func (r *wakeRig) commitAboveAnOpenWrite(ctx context.Context, t *testing.T) (open pgx.Tx) {
	t.Helper()
	open, _ = openEventWriter(ctx, t, r.database)
	insertHorizonEvent(ctx, t, open)
	commitHorizonEvent(ctx, t, r.database)
	return open
}

func TestALostWakeHealsInTime(t *testing.T) {
	t.Parallel()
	const standing = 250 * time.Millisecond
	for _, c := range []struct {
		name   string
		within time.Duration
		write  func(ctx context.Context, t *testing.T, rig *wakeRig) (commit func())
	}{
		{name: "an event", within: 2 * lookEvery, write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
			return func() { commitHorizonEvent(ctx, t, rig.database) }
		}},
		{name: "an event below the newest id while an older write is open", within: standing + lookEvery, write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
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
	} {
		for _, looks := range []int{0, int(standing/lookEvery) - 1} {
			t.Run(fmt.Sprintf("%s, %d looks after the last wake", c.name, looks), func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				ctx := testwait.Context(t)
				commit, wakes := c.write(ctx, t, rig), slices.Concat(rig.readers, rig.queue)
				rig.nextLook(t)
				rig.woken()
				for range looks {
					rig.nextLook(t)
				}

				fail := &rig.reads.fail
				fail.Store(1)
				commit()
				committed := rig.clock.Now()
				for fail.Load() != 0 && rig.clock.Now().Before(committed.Add(standing)) {
					rig.nextLook(t)
				}
				if fail.Load() != 0 {
					t.Fatalf("the loop made no such read in %v, so no wake was lost", standing)
				}
				readers := wokenOf(wakes)
				if readers != 0 {
					t.Fatalf("a read that failed woke %d of %d readers, want none", readers, len(wakes))
				}
				for readers == 0 && rig.clock.Now().Before(committed.Add(c.within)) {
					rig.nextLook(t)
					readers = wokenOf(wakes)
				}
				if readers != len(wakes) {
					t.Fatalf("%v after the commit %d of %d readers were woken, want all", rig.clock.Now().Sub(committed), readers, len(wakes))
				}
			})
		}
	}
}

func TestWhatOnlyStandsWakesItsReadersAFewTimesASecond(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		events, queue int
		stand         func(ctx context.Context, t *testing.T, rig *wakeRig) (end func() error)
	}{
		{"an open write below a committed event", 4, 4, func(ctx context.Context, t *testing.T, rig *wakeRig) func() error {
			open := rig.commitAboveAnOpenWrite(ctx, t)
			return func() error { return open.Rollback(ctx) }
		}},
		{"a row in the search queue", 0, 2, func(ctx context.Context, t *testing.T, rig *wakeRig) func() error {
			rig.queueSearchItem(ctx, t)
			return func() error {
				_, err := rig.database.Pool.Exec(ctx, `delete from search_items_queue`)
				return err
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			end := c.stand(testwait.Context(t), t, rig)
			rig.nextLook(t)
			rig.woken()
			if events, queue := rig.bothWakesOver(t, time.Second); events != c.events || queue != c.queue {
				t.Errorf("in a second the readers of the event log were woken %d times and those of the search queue %d times, want %d and %d", events, queue, c.events, c.queue)
			}
			if err := end(); err != nil {
				t.Fatalf("end what stands: %v", err)
			}
			rig.wakesOver(t, 250*time.Millisecond+lookEvery)
			if events, queue := rig.bothWakesOver(t, time.Second); events != 0 || queue != 0 {
				t.Errorf("in the second after nothing stood any more the readers of the event log were woken %d times and those of the search queue %d times, want none", events, queue)
			}
		})
	}
}

func TestAFailedReadOfTheQueueWakesItsReadersAlone(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.wakesOver(t, time.Second)
	rig.reads.failQueue.Store(1)
	if events, queue := rig.bothWakesOver(t, time.Second); events != 0 || queue != 1 {
		t.Errorf("in a second in which one read of an empty search queue failed the readers of the event log were woken %d times and those of the search queue %d times, want 0 and 1", events, queue)
	}
	if left := rig.reads.failQueue.Load(); left != 0 {
		t.Errorf("the loop made no read of the search queue in that second")
	}
}

func TestAFailedReadOfTheLogLeavesTheQueueToTheNextLook(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.wakesOver(t, time.Second)
	rig.reads.fail.Store(math.MaxInt32)
	rig.queueSearchItem(testwait.Context(t), t)
	if _, queue := rig.bothWakesOver(t, time.Second); queue != 0 {
		t.Errorf("in a second in which every read of the event log failed the readers of the search queue were woken %d times, want none", queue)
	}
	rig.reads.fail.Store(0)
	if _, queue := rig.bothWakesOver(t, lookEvery); queue != 1 {
		t.Errorf("the first look after the reads of the event log succeeded again woke the readers of the search queue %d times, want once", queue)
	}
}

func (r *wakeRig) quietSecond(ctx context.Context, t *testing.T) {
	t.Helper()
	commitHorizonEvent(ctx, t, r.database)
	r.nextLook(t)
	r.woken()
	if wakes := r.wakesOver(t, time.Second); wakes != 0 {
		t.Fatalf("the readers were woken %d times in a second with nothing new, want none", wakes)
	}
}

func TestAStallIsProvenAtEachLookFor250MsAndThenFourTimesASecond(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.quietSecond(ctx, t)

	rig.commitAboveAnOpenWrite(ctx, t)
	before := rig.reads.proofs.Load()
	rig.wakesOver(t, time.Second)
	if proofs := rig.reads.proofs.Load() - before; proofs != 5 {
		t.Errorf("the horizon was proven %d times in a stall of a second, want 5: at 2 looks, then every 250 ms", proofs)
	}
}

func TestTheEndOfAWriteThatHeldTheHorizonIsFoundInTime(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		how          string
		end          func(pgx.Tx, context.Context) error
		held, within time.Duration
	}{
		{"committed", pgx.Tx.Commit, lookEvery, lookEvery},
		{"rolled back", pgx.Tx.Rollback, lookEvery, lookEvery},
		{"committed", pgx.Tx.Commit, 2 * lookEvery, 2 * lookEvery},
		{"committed", pgx.Tx.Commit, time.Second, 300 * time.Millisecond},
	} {
		t.Run(fmt.Sprintf("%s after %v", c.how, c.held), func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			ctx := testwait.Context(t)
			rig.quietSecond(ctx, t)
			older, _ := openEventWriter(ctx, t, rig.database)
			insertHorizonEvent(ctx, t, older)
			newest := commitHorizonEvent(ctx, t, rig.database)
			rig.wakesOver(t, c.held)
			if err := c.end(older, ctx); err != nil {
				t.Fatalf("end the older write: %v", err)
			}

			ended, readers := rig.clock.Now(), 0
			for rig.horizon.Proven() < newest && rig.clock.Now().Before(ended.Add(c.within)) {
				rig.nextLook(t)
				readers = rig.woken()
			}
			if safe := rig.horizon.Proven(); safe != newest || readers != len(rig.readers) {
				t.Fatalf("%v after the older write ended the horizon stands at %d and %d of %d readers were woken, want %d and all", rig.clock.Now().Sub(ended), safe, readers, len(rig.readers), newest)
			}
			rig.nextLook(t)
			if readers := rig.woken(); readers != 0 {
				t.Fatalf("a read that found nothing new woke %d readers", readers)
			}
		})
	}
}

func TestNewEventsInAStallNeitherHastenNorPutOffItsProof(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.quietSecond(ctx, t)
	older := rig.commitAboveAnOpenWrite(ctx, t)
	before := rig.reads.proofs.Load()
	for range time.Second / lookEvery {
		commitHorizonEvent(ctx, t, rig.database)
		rig.nextLook(t)
	}
	if proofs := rig.reads.proofs.Load() - before; proofs != 5 {
		t.Errorf("the horizon was proven %d times in a stall of a second with a new event at each look, want 5", proofs)
	}

	if err := older.Commit(ctx); err != nil {
		t.Fatalf("commit the older write: %v", err)
	}
	last, ended := commitHorizonEvent(ctx, t, rig.database), rig.clock.Now()
	for rig.horizon.Proven() < last && rig.clock.Now().Before(ended.Add(300*time.Millisecond)) {
		rig.nextLook(t)
		commitHorizonEvent(ctx, t, rig.database)
	}
	if safe := rig.horizon.Proven(); safe < last {
		t.Errorf("300ms after the older write ended the horizon stands at %d, want %d or more", safe, last)
	}
}

func TestAHorizonThatMovesInAStallIsProvenAtEachLookAgain(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.quietSecond(ctx, t)
	first := rig.commitAboveAnOpenWrite(ctx, t)
	rig.nextLook(t)
	second, _ := openEventWriter(ctx, t, rig.database)
	insertHorizonEvent(ctx, t, second)
	newest := commitHorizonEvent(ctx, t, rig.database)
	rig.wakesOver(t, time.Second)
	held := rig.horizon.Proven()

	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first of the two open writes: %v", err)
	}
	for ended := rig.clock.Now(); rig.horizon.Proven() == held && rig.clock.Now().Before(ended.Add(300*time.Millisecond)); {
		rig.nextLook(t)
	}
	if safe := rig.horizon.Proven(); safe <= held || safe >= newest {
		t.Fatalf("with one of the two writes ended the horizon stands at %d, want it above %d and below %d", safe, held, newest)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatalf("commit the second open write: %v", err)
	}
	rig.nextLook(t)
	if safe := rig.horizon.Proven(); safe != newest {
		t.Errorf("a look after the second write ended the horizon stands at %d, want %d", safe, newest)
	}
}

func TestAStallWakesTheReadersThoughItsProofsFail(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.quietSecond(ctx, t)
	rig.commitAboveAnOpenWrite(ctx, t)
	rig.nextLook(t)
	rig.woken()

	rig.reads.failProofs.Store(true)
	if wakes := rig.wakesOver(t, time.Second); wakes != 4 {
		t.Errorf("with each proof failing the readers were woken %d times in a second of a stall, want 4", wakes)
	}
	if rig.failed.Load() == 0 {
		t.Error("no proof failed, so the wakes show nothing")
	}
}

func TestAnObservationThatHangsEndsAtTheBoundOfItsRead(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.quietSecond(ctx, t)
	newest := commitHorizonEvent(ctx, t, rig.database)
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the event log: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	held := make(chan error, 1)
	rig.reads.beforeProof = sync.OnceFunc(func() {
		_, err := holder.Exec(ctx, `lock table events in access exclusive mode`)
		held <- err
	})

	rig.clock.Advance(lookEvery)
	if err := testwait.Receive(t, "the look to come to its observation", held); err != nil {
		t.Fatalf("hold the event log: %v", err)
	}
	storetest.WaitForLockWaiters(t, holder, 1)
	rig.clock.Advance(wakeReadBound)
	rig.clock.AwaitArmedAt(t, "the wait after the look whose observation hung", rig.clock.Now().Add(lookEvery))
	if failed := rig.failed.Load(); failed != 1 {
		t.Errorf("%d reads failed, want the one whose observation hung", failed)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of the event log: %v", err)
	}
	rig.nextLook(t)
	if safe := rig.horizon.Proven(); safe != newest {
		t.Errorf("a look after the log was free the horizon stands at %d, want %d", safe, newest)
	}
}

func TestARolledBackWriteWakesNoReader(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	commitHorizonEvent(ctx, t, rig.database)
	rig.nextLook(t)
	if readers := rig.woken(); readers != len(rig.readers) {
		t.Fatalf("the read after an event's commit woke %d readers, want %d", readers, len(rig.readers))
	}

	tx, _ := openEventWriter(ctx, t, rig.database)
	insertHorizonEvent(ctx, t, tx)
	if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'WAKE-2')`); err != nil {
		t.Fatalf("queue a search item in the event's transaction: %v", err)
	}
	rig.nextLook(t)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	if events, queue := rig.bothWakesOver(t, 500*time.Millisecond); events != 0 || queue != 0 {
		t.Fatalf("a write that was open and then rolled back woke the readers of the event log %d times and those of the search queue %d times", events, queue)
	}
}

func TestAWakeOwedToTheReadersComesAtTheNextLookOnce(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.nextLook(t)
	rig.woken()
	if events, queue := rig.bothWakesOver(t, 250*time.Millisecond); events != 0 || queue != 0 {
		t.Fatalf("looks at a log that did not move woke the readers of the event log %d times and those of the search queue %d times", events, queue)
	}

	rig.waker.WakeReaders()
	rig.nextLook(t)
	if readers, queue := wokenOf(rig.readers), wokenOf(rig.queue); readers != len(rig.readers) || queue != len(rig.queue) {
		t.Fatalf("the look after WakeReaders woke %d of %d readers of the event log and %d of %d of the search queue", readers, len(rig.readers), queue, len(rig.queue))
	}
	if events, queue := rig.bothWakesOver(t, 500*time.Millisecond); events != 0 || queue != 0 {
		t.Fatalf("the looks after the one WakeReaders owed woke the readers of the event log %d times and those of the search queue %d times", events, queue)
	}
}

func TestACommitWithAWakeOwedWakesTheReadersOnce(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.nextLook(t)
	rig.woken()
	commitHorizonEvent(ctx, t, rig.database)
	rig.waker.WakeReaders()
	if events, _ := rig.bothWakesOver(t, 500*time.Millisecond); events != 1 {
		t.Fatalf("an event's commit with a wake owed woke the readers of the event log %d times, want once", events)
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
	rig.nextLook(t)
	rig.woken()
	rig.nextLook(t)
	if readers := rig.woken(); readers != 0 {
		t.Fatalf("a read that found nothing new woke %d readers", readers)
	}

	if after := reset(); after != before {
		t.Fatalf("the new log's newest id is %d and the old log's %d, want the same id", after, before)
	}
	rig.nextLook(t)
	if readers := rig.woken(); readers != len(rig.readers) {
		t.Fatalf("the read after the reset woke %d readers, want %d", readers, len(rig.readers))
	}
}

func TestAProofOfANewLogForgetsWhatTheOldOneProved(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	resetEventLog(ctx, t, rig.database)
	old := commitHorizonEvents(t, rig.database, 3)[2]
	rig.nextLook(t)
	if safe := rig.horizon.Proven(); safe != old {
		t.Fatalf("the horizon stands at event %d of the old log, want its newest, %d", safe, old)
	}

	resetEventLog(ctx, t, rig.database)
	open, _ := openEventWriter(ctx, t, rig.database)
	held := insertHorizonEvent(ctx, t, open)
	newest := commitHorizonEvents(t, rig.database, 4)[3]
	if held > old || newest <= old {
		t.Fatalf("the new log holds event %d open and %d committed, want them on both sides of the old log's %d", held, newest, old)
	}
	rig.nextLook(t)
	if safe := rig.horizon.Proven(); safe >= held {
		t.Errorf("the horizon stands at event %d while event %d of the new log is open", safe, held)
	}
}

func TestTheProcesssReadsCountEachFailureAndLogWhereTheyBeginAndEnd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what, failedFor string
		fail            func(*wakeRig) *atomic.Int32
		log, queue      int32
	}{
		{what: "the event log", failedFor: "250ms", fail: func(rig *wakeRig) *atomic.Int32 { return &rig.reads.fail }, log: 2},
		{what: "the search queue", failedFor: "500ms", fail: func(rig *wakeRig) *atomic.Int32 { return &rig.reads.failQueue }, queue: 2},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			lines := func() []string {
				return slices.DeleteFunc(strings.Split(rig.logged.String(), "\n"), func(line string) bool { return line == "" })
			}
			rig.wakesOver(t, time.Second)
			if failed, queueFailed, logged := rig.failed.Load(), rig.queueFailed.Load(), lines(); failed != 0 || queueFailed != 0 || len(logged) != 0 {
				t.Fatalf("a second of reads that succeeded counted %d failures of the log and %d of the queue, and logged %q", failed, queueFailed, logged)
			}

			c.fail(rig).Store(2)
			rig.wakesOver(t, 1500*time.Millisecond)
			if failed, queueFailed := rig.failed.Load(), rig.queueFailed.Load(); failed != c.log || queueFailed != c.queue {
				t.Errorf("two failed reads of %s counted %d failures of the log and %d of the queue, want %d and %d", c.what, failed, queueFailed, c.log, c.queue)
			}
			logged := lines()
			if len(logged) != 2 || !strings.Contains(logged[0], "level=WARN") || !strings.Contains(logged[0], c.what) || !strings.Contains(logged[1], "failed_for="+c.failedFor) || !strings.Contains(logged[1], c.what) {
				t.Errorf("two failed reads in a row and the reads after them logged %q, want one warning and then one line that says how long the reads of %s failed, %s", logged, c.what, c.failedFor)
			}
		})
	}
}
