//go:build testhooks

package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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
	*store.Pool
	fail, proofs atomic.Int32
	failProofs   atomic.Bool
}

func (db *failingReads) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	db.proofs.Add(1)
	if db.failProofs.Load() {
		return nil, errors.New("the test fails this proof")
	}
	return db.Pool.Acquire(ctx)
}

func (db *failingReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "search_items_queue") && db.fail.Load() > 0 {
		db.fail.Add(-1)
		return scanRow(func(...any) error { return errors.New("the test fails this read") })
	}
	return db.Pool.QueryRow(ctx, sql, args...)
}

type wakeRig struct {
	database *store.Store
	reads    *failingReads
	clock    *clocktest.Fake
	logged   *storetest.LockedLog
	horizon  *Horizon
	readers  []<-chan struct{}
	failed   atomic.Int32
}

func newWakeRig(t *testing.T) *wakeRig {
	t.Helper()
	database := storetest.Open(t)
	hub := &pglisten.Hub{}
	rig := &wakeRig{
		database: database, reads: &failingReads{Pool: database.Pool},
		clock:   clocktest.New(time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)),
		logged:  &storetest.LockedLog{},
		readers: []<-chan struct{}{hub.Wake(EventsChannel), hub.Wake(EventsChannel)},
	}
	waker := NewLogWaker(rig.reads)
	rig.horizon = waker.horizon
	waker.horizon.clock, waker.horizon.logger = rig.clock, slog.New(slog.NewTextHandler(rig.logged, nil))
	waker.Readers = func() { hub.Signal(EventsChannel) }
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
	rig.clock.AwaitArmedAt(t, "the wait before the loop's first look", rig.clock.Now().Add(lookEvery))
	return rig
}

const lookEvery = 50 * time.Millisecond

func (r *wakeRig) nextLook(t *testing.T) {
	t.Helper()
	r.clock.Advance(lookEvery)
	r.clock.AwaitArmedAt(t, "the wait after the loop's look", r.clock.Now().Add(lookEvery))
}

func (r *wakeRig) woken() (readers int) {
	for _, wake := range r.readers {
		select {
		case <-wake:
			readers++
		default:
		}
	}
	return readers
}

func (r *wakeRig) wakesOver(t *testing.T, span time.Duration) (wakes int) {
	t.Helper()
	for end := r.clock.Now().Add(span); r.clock.Now().Before(end); {
		r.nextLook(t)
		switch readers := r.woken(); readers {
		case 0:
		case len(r.readers):
			wakes++
		default:
			t.Fatalf("a look woke %d of %d readers, want all or none", readers, len(r.readers))
		}
	}
	return wakes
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
	const standing, queue = 250 * time.Millisecond, 500 * time.Millisecond
	for _, c := range []struct {
		name          string
		every, within time.Duration
		write         func(ctx context.Context, t *testing.T, rig *wakeRig) (commit func())
	}{
		{name: "an event", every: standing, within: 2 * lookEvery, write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
			return func() { commitHorizonEvent(ctx, t, rig.database) }
		}},
		{name: "an event below the newest id while an older write is open", every: standing, within: standing + lookEvery, write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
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
		{name: "a search item that joins an empty queue", every: queue, within: queue + lookEvery, write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
			return func() { rig.queueSearchItem(ctx, t) }
		}},
		{name: "a search item that joins one that waits", every: queue, within: queue + lookEvery, write: func(ctx context.Context, t *testing.T, rig *wakeRig) func() {
			rig.queueSearchItem(ctx, t)
			return func() { rig.queueSearchItem(ctx, t) }
		}},
	} {
		for _, looks := range []int{0, int(c.every/lookEvery) - 1} {
			t.Run(fmt.Sprintf("%s, %d looks after the last wake", c.name, looks), func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				ctx := testwait.Context(t)
				commit := c.write(ctx, t, rig)
				rig.nextLook(t)
				rig.woken()
				for range looks {
					rig.nextLook(t)
				}

				rig.reads.fail.Store(1)
				commit()
				committed := rig.clock.Now()
				rig.nextLook(t)
				if rig.reads.fail.Load() != 0 {
					t.Fatalf("the loop read nothing in %v, so no wake was lost", lookEvery)
				}
				readers := rig.woken()
				if readers != 0 {
					t.Fatalf("a read that failed woke %d readers", readers)
				}
				for readers == 0 && rig.clock.Now().Before(committed.Add(c.within)) {
					rig.nextLook(t)
					readers = rig.woken()
				}
				if readers != len(rig.readers) {
					t.Fatalf("%v after the commit %d of %d readers were woken, want all", rig.clock.Now().Sub(committed), readers, len(rig.readers))
				}
			})
		}
	}
}

func TestHowOftenWhatOnlyStandsWakesTheReaders(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		wakes int
		stand func(ctx context.Context, t *testing.T, rig *wakeRig) (end func() error)
	}{
		{"an open write below a committed event", 4, func(ctx context.Context, t *testing.T, rig *wakeRig) func() error {
			open := rig.commitAboveAnOpenWrite(ctx, t)
			return func() error { return open.Rollback(ctx) }
		}},
		{"a row in the search queue", 0, func(ctx context.Context, t *testing.T, rig *wakeRig) func() error {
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
			if readers := rig.woken(); readers != len(rig.readers) {
				t.Fatalf("the first look woke %d of %d readers, want all", readers, len(rig.readers))
			}
			if wakes := rig.wakesOver(t, time.Second); wakes != c.wakes {
				t.Errorf("the readers were woken %d times in a second, want %d", wakes, c.wakes)
			}
			if err := end(); err != nil {
				t.Fatalf("end what stands: %v", err)
			}
			rig.wakesOver(t, 250*time.Millisecond+lookEvery)
			if wakes := rig.wakesOver(t, time.Second); wakes != 0 {
				t.Errorf("the readers were woken %d times in the second after nothing stood any more, want none", wakes)
			}
		})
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
	if proofs := rig.reads.proofs.Load() - before; proofs != 8 {
		t.Errorf("the horizon was proven %d times in a stall of a second, want 8: at 5 looks, then every 250 ms", proofs)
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
		{"committed", pgx.Tx.Commit, 3 * lookEvery, lookEvery},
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
	if proofs := rig.reads.proofs.Load() - before; proofs != 8 {
		t.Errorf("the horizon was proven %d times in a stall of a second with a new event at each look, want 8", proofs)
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
	rig.nextLook(t)
	rig.nextLook(t)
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
	if wakes := rig.wakesOver(t, 500*time.Millisecond); wakes != 0 {
		t.Fatalf("a write that was open and then rolled back woke the readers %d times", wakes)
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

func TestTheProcesssReadCountsEachFailureAndLogsWhereTheyBeginAndEnd(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	lines := func() []string {
		return slices.DeleteFunc(strings.Split(rig.logged.String(), "\n"), func(line string) bool { return line == "" })
	}
	rig.nextLook(t)
	if failed, logged := rig.failed.Load(), lines(); failed != 0 || len(logged) != 0 {
		t.Fatalf("a read that succeeded counted %d failures and logged %q", failed, logged)
	}

	rig.reads.fail.Store(2)
	rig.nextLook(t)
	rig.nextLook(t)
	if failed, logged := rig.failed.Load(), lines(); failed != 2 || len(logged) != 1 || !strings.Contains(logged[0], "level=WARN") {
		t.Fatalf("two failed reads in a row counted %d failures and logged %q, want 2 and one warning", failed, logged)
	}
	rig.nextLook(t)
	rig.nextLook(t)
	if failed, logged := rig.failed.Load(), lines(); failed != 2 || len(logged) != 2 || !strings.Contains(logged[1], "failed_for=100ms") {
		t.Fatalf("after two reads that succeeded, the count is %d and the log %q; want 2 and one more line that says how long the reads failed", failed, logged)
	}
}

func (r *wakeRig) queueSearchItemsAt(ctx context.Context, t *testing.T, ids ...int64) {
	t.Helper()
	if _, err := r.database.Pool.Exec(ctx, `insert into search_items_queue (id, kind, item_id) select id, 'issue', 'WAKE-' || id from unnest($1::bigint[]) as id`, ids); err != nil {
		t.Fatalf("queue %d search items: %v", len(ids), err)
	}
}

func TestSearchItemsInThePlaceOfOthersWakeTheReadersUnderTheSameNewestIDCountAndSum(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	rig.queueSearchItemsAt(ctx, t, 1, 4, 5)
	rig.nextLook(t)
	rig.woken()
	if wakes := rig.wakesOver(t, time.Second); wakes != 0 {
		t.Fatalf("a queue that nothing changed woke the readers %d times in a second, want none", wakes)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		with taken as (delete from search_items_queue where id in (1, 4))
		insert into search_items_queue (id, kind, item_id) values (2, 'issue', 'WAKE-2'), (3, 'issue', 'WAKE-3')`); err != nil {
		t.Fatalf("take two search items and queue two others: %v", err)
	}
	if wakes := rig.wakesOver(t, time.Second); wakes != 1 {
		t.Errorf("two search items in the place of two others woke the readers %d times in a second, want once", wakes)
	}
}

func TestAQueueLongerThanALookReadsWakesTheReadersAtEachLook(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	ctx := testwait.Context(t)
	ids := make([]int64, wakeQueueRows+1)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	rig.queueSearchItemsAt(ctx, t, ids...)
	rig.nextLook(t)
	rig.woken()
	if wakes := rig.wakesOver(t, time.Second); wakes != 2 {
		t.Errorf("a queue of %d rows woke the readers %d times in a second, want twice", len(ids), wakes)
	}

	if _, err := rig.database.Pool.Exec(ctx, `delete from search_items_queue where id > 1`); err != nil {
		t.Fatalf("take all rows but one: %v", err)
	}
	if wakes := rig.wakesOver(t, time.Second); wakes != 1 {
		t.Errorf("the queue that shrank to one row woke the readers %d times in a second, want once", wakes)
	}
}
