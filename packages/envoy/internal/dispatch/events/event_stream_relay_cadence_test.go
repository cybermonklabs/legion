//go:build testhooks

package events

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events/relaytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The cadence a relay generation reads a gap on (eventGapReread), step by step: a gap only the
// read's own observation holds is re-read at once; a held one waits for the next notification,
// read without the coalescing window, or the fallback, which doubles while the horizon stands
// still and drops the eager read until it moves; an immediate re-read is never asked twice
// without the horizon moving between; and no gap schedules nothing.
func TestEventGapRereadCadence(t *testing.T) {
	t.Parallel()
	var gaps eventGapReread
	defer gaps.stop()
	for step, want := range []struct {
		safe     int64
		gap      Gap
		now      bool
		fallback time.Duration
	}{
		{safe: 5, gap: GapUnproven, now: true},
		{safe: 5, gap: GapHeld, fallback: eventRelayGapMin},
		{safe: 5, gap: GapHeld, fallback: 2 * eventRelayGapMin},
		{safe: 5, gap: GapUnproven, fallback: 4 * eventRelayGapMin},
		{safe: 8, gap: GapHeld, fallback: eventRelayGapMin},
		{safe: 9, gap: GapUnproven, now: true},
		{safe: 9, gap: GapNone},
	} {
		gaps.schedule(want.safe, want.gap)
		due := gaps.due()
		var fallback time.Duration
		if gaps.timer != nil {
			fallback = gaps.wait
		}
		now := due != nil && due == gapRereadNow
		if now != want.now || fallback != want.fallback || (want.gap == GapNone && due != nil) {
			t.Fatalf("step %d (safe %d, gap %d): now %v, fallback %s; want %v, %s",
				step+1, want.safe, want.gap, now, fallback, want.now, want.fallback)
		}
	}
}

func TestAHeldGapIsReadAgainAfterTenMillisecondsDoubledUpToAQuarterSecond(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	want := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms}
	var gaps eventGapReread
	defer gaps.stop()
	var got []time.Duration
	for range want {
		gaps.schedule(5, GapHeld)
		got = append(got, gaps.wait)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a gap that stays held is read again after %v, want %v", got, want)
	}
}

const cadenceXid = uint64(1) << 40

// A relay with nothing to publish observes nothing; an event's notification wakes one read, whose
// observation sees the event but does not prove itself, and the relay observes again at once
// rather than after a delay: with no older event writer open, that second observation proves the
// first and the event is published. The script's observations never prove themselves
// (cadenceRow), so this holds the relay to the cadence whatever the test Postgres was doing. The
// relay's timers run on a fake clock of its own that the test moves, and its fallback is an hour,
// so only an immediate second observation can publish the event: a re-read after a delay waits on
// a timer the fake never reaches, and the second read is waited for with the fake standing still.
// Before the event and once it is published the relay is at rest, read from its state rather than
// from a span it observed nothing in: its last read left no immediate re-read, no notification is
// pending, and no timer of the relay's own is armed short of the hour (requireCadenceRelayAtRest).
// The store writes no event of its own, so nothing but the test's commit notifies the relay.
func TestEventStreamRelayProvesItsOwnObservationAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	relay, fake, horizon, reads := newCadenceRelay(t, database)
	subscription, _, _ := subscribeRelay(t, relay)
	requireCadenceRelayAtRest(t, relay, fake, reads, settleCadenceRelay(t, relay, fake, reads), "an idle relay")

	horizon.arm(eventHead(t, database)+1,
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 1},
		cadenceObservation{writer: cadenceXid + 2, xid: cadenceXid + 2},
	)
	id := commitCadenceEvent(t, database)
	if first := nextCadenceRead(t, relay, fake, reads, "the read the event's notification wakes"); first.gap != GapUnproven {
		t.Fatalf("the notification's read left gap %d, want %d: its observation sees the event and does not prove itself", first.gap, GapUnproven)
	}
	second := testwait.Receive(t, "the relay's second observation, at once, with its clock standing still", reads)
	requireRelayPublishes(t, subscription, id)
	if left := horizon.left(); left != 0 {
		t.Fatalf("the relay published after %d of its 2 scripted observations", 2-left)
	}
	requireCadenceRelayAtRest(t, relay, fake, reads, second, "the relay once it published")
}

// A gap an older event writer holds open is closed by that writer's commit notification: the
// read it wakes skips the coalescing window, since the events it publishes have waited already.
// Here a write holds the lower id open while the higher one commits; the relay's read of the
// higher one, and the immediate observation after it, find the write still open (the oldest event
// writer their reads find is the write's id), so the gap is held. The write's commit notifies,
// and the read it wakes proves both and publishes the two events in id order. The relay's timers,
// and its listener's waits, run on a fake clock of its own that the test moves (relaytest.Clock), its
// coalescing window is production's (eventRelayCoalesce) and its fallback an hour, and after the
// commit the fake stands still: the read the commit wakes must publish both events without arming
// the window, and one that arms it fails the test at the arm, however short the window, since the
// fake never reaches it.
// While the write is open the relay publishes nothing, read from its state: it has no read due
// (requireCadenceRelayAtRest), and it publishes only within a read, so its subscription is read
// once as it stands. The scripted proof applies only to an observation taken once the lower id is
// committed, so the script never claims the write ended before it did.
func TestEventStreamRelayClosesAHeldGapOnTheHoldersCommitNotification(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, horizon, reads := newCadenceRelay(t, database)
	subscription, _, _ := subscribeRelay(t, relay)
	settleCadenceRelay(t, relay, fake, reads)

	var low atomic.Int64
	committed := func() bool {
		var visible bool
		id := low.Load()
		return id != 0 && database.Pool.QueryRow(context.Background(), `select exists(select 1 from events where id = $1)`, id).Scan(&visible) == nil && visible
	}
	horizon.arm(eventHead(t, database)+1,
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 1},
		cadenceObservation{writer: cadenceXid, xid: cadenceXid + 2},
		cadenceObservation{writer: cadenceXid + 3, xid: cadenceXid + 3, when: committed},
	)
	lowID, high, commitLow := appendOutOfOrder(t, database)
	low.Store(lowID)
	nextCadenceRead(t, relay, fake, reads, "the read the higher id's commit wakes")
	held := testwait.Receive(t, "the relay's second observation, at once, with its clock standing still", reads)
	if held.gap != GapHeld {
		t.Fatalf("the second observation left gap %d, want %d: the write holding id %d still runs", held.gap, GapHeld, lowID)
	}
	if left := horizon.left(); left != 1 {
		t.Fatalf("the relay's two reads left %d of its 3 scripted observations, want 1: they took the first two", left)
	}
	requireCadenceRelayAtRest(t, relay, fake, reads, held, "the relay holding the gap")
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d while the write holding %d is open", event.Event.ID, lowID)
	default:
	}

	commitLow()
	window := fake.Now().Add(relay.window())
	if testwait.Until(t, "the relay to publish both events, or to arm its coalescing window", func() (string, bool) {
		switch {
		case len(subscription) >= 2:
			return "published", true
		case slices.ContainsFunc(fake.Armed(), window.Equal):
			return "window armed", true
		}
		return fmt.Sprintf("%d published, timers armed for %v", len(subscription), fake.Armed()), false
	}) != "published" {
		t.Fatalf("the read the write's commit notification woke waits the %s coalescing window (armed on the relay's clock for %s); want it read at once (eventGapReread.eager)",
			relay.window(), window.Format(time.RFC3339Nano))
	}
	requireRelayPublishes(t, subscription, lowID, high)
	if left := horizon.left(); left != 0 {
		t.Fatalf("the relay published after %d of its 3 scripted observations", 3-left)
	}
}

func newCadenceRelay(t *testing.T, database *store.Store) (*EventStreamRelay, *relaytest.Clock, *cadenceHorizonDB, <-chan relayRead) {
	t.Helper()
	horizon := &cadenceHorizonDB{Pool: database.Pool}
	deps := newRelayDeps(t, database)
	scripted := NewHorizon(horizon)
	deps.Horizon = func() *Horizon { return scripted }
	lifetime, stop := context.WithCancel(t.Context())
	relay := NewEventStreamRelay(deps, lifetime)
	fake := relaytest.NewClock()
	relay.clock = fake
	relay.gapFallback = time.Hour
	reads := make(chan relayRead, 64)
	relay.hooks.afterRead = func(safe int64, gap Gap) {
		select {
		case reads <- relayRead{safe: safe, gap: gap}:
		case <-lifetime.Done():
		}
	}
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the cadence relay's generation goroutines (its listener and its run) to return once its lifetime ended", relay.Wait)
	})
	return relay, fake, horizon, reads
}

func wakePending(relay *EventStreamRelay) bool {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.generation != nil && len(relay.generation.wake) > 0
}

func passCoalescingWindow(fake *relaytest.Clock, window time.Duration) ([]time.Time, bool) {
	if fake.InFlight() > 0 {
		return fake.Armed(), false
	}
	return fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		end := now.Add(window)
		return end, slices.ContainsFunc(armed, end.Equal)
	})
}

func nextCadenceRead(t *testing.T, relay *EventStreamRelay, fake *relaytest.Clock, reads <-chan relayRead, what string) relayRead {
	t.Helper()
	var taken relayRead
	testwait.Until(t, what, func() (string, bool) {
		select {
		case taken = <-reads:
			return fmt.Sprintf("%+v", taken), true
		default:
		}
		if armed, moved := passCoalescingWindow(fake, relay.window()); !moved {
			return fmt.Sprintf("no read; the fake at %s holds %v armed", fake.Now().Format(time.RFC3339Nano), armed), false
		}
		return "no read; moved the fake past the coalescing window", false
	})
	return taken
}

func settleCadenceRelay(t *testing.T, relay *EventStreamRelay, fake *relaytest.Clock, reads <-chan relayRead) relayRead {
	t.Helper()
	var last relayRead
	taken := 0
	testwait.Until(t, "the relay to come to rest after its start", func() (string, bool) {
		select {
		case last = <-reads:
			taken++
			rest := last.gap != GapUnproven && !wakePending(relay) && len(reads) == 0
			return fmt.Sprintf("%d reads, the last leaving gap %d", taken, last.gap), rest
		default:
		}
		passCoalescingWindow(fake, relay.window())
		return fmt.Sprintf("%d reads, waiting for the next", taken), false
	})
	return last
}

func requireCadenceRelayAtRest(t *testing.T, relay *EventStreamRelay, fake *relaytest.Clock, reads <-chan relayRead, last relayRead, what string) {
	t.Helper()
	if last.gap == GapUnproven {
		t.Fatalf("%s re-reads at once: its last read left gap %d", what, last.gap)
	}
	if wakePending(relay) {
		t.Fatalf("%s has a notification pending", what)
	}
	for _, at := range fake.OwnArmed(t, what) {
		if at.Sub(fake.Now()) < relay.gapFallback {
			t.Fatalf("%s has a timer armed for %s, %s from now, want none before its %s fallback", what, at.Format(time.RFC3339Nano), at.Sub(fake.Now()), relay.gapFallback)
		}
	}
	if untaken := len(reads); untaken != 0 {
		t.Fatalf("%s reported %d reads after its last, want none", what, untaken)
	}
}

type cadenceHorizonDB struct {
	*store.Pool

	mu     sync.Mutex
	from   int64
	script []cadenceObservation
}

type cadenceObservation struct {
	writer, xid uint64
	when        func() bool
}

func (db *cadenceHorizonDB) arm(from int64, script ...cadenceObservation) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.from, db.script = from, script
}

func (db *cadenceHorizonDB) left() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return len(db.script)
}

// Acquire hands out a connection of the pool on which the observations and marks the Horizon
// sends have their rows rewritten (cadenceResults).
func (db *cadenceHorizonDB) Acquire(ctx context.Context) (cadenceConn, error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return cadenceConn{}, err
	}
	return cadenceConn{HorizonConn: conn, db: db}, nil
}

type cadenceConn struct {
	HorizonConn
	db *cadenceHorizonDB
}

func (c cadenceConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return &cadenceResults{BatchResults: c.HorizonConn.SendBatch(ctx, batch), db: c.db}
}

type cadenceResults struct {
	pgx.BatchResults
	db       *cadenceHorizonDB
	rows     int
	scripted *cadenceObservation
}

func (r *cadenceResults) QueryRow() pgx.Row {
	r.rows++
	return cadenceRow{Row: r.BatchResults.QueryRow(), results: r, writers: r.rows == 2}
}

type cadenceRow struct {
	pgx.Row
	results *cadenceResults
	writers bool
}

func (row cadenceRow) Scan(dest ...any) error {
	if err := row.Row.Scan(dest...); err != nil {
		return err
	}
	if row.writers {
		if scripted := row.results.scripted; scripted != nil {
			writer := strconv.FormatUint(scripted.writer, 10)
			*dest[0].(**string) = &writer
		}
		return nil
	}
	db := row.results.db
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.from == 0 || len(db.script) == 0 || *dest[0].(*int64) < db.from {
		return nil
	}
	next := db.script[0]
	if next.when != nil && !next.when() {
		return nil
	}
	db.script = db.script[1:]
	row.results.scripted = &next
	*dest[2].(*string) = strconv.FormatUint(next.xid, 10)
	return nil
}

func commitCadenceEvent(t *testing.T, database *store.Store) int64 {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var id int64
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the event's transaction id: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'relay.cadence', '{"kind":"user","id":"alice"}', '{}', false)
		returning id
	`).Scan(&id); err != nil {
		t.Fatalf("insert the event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	return id
}

func requireRelayPublishes(t *testing.T, subscription <-chan RelayedEvent, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if event := testwait.Receive(t, fmt.Sprintf("the relay to publish event %d (of %v)", id, ids), subscription); event.Event.ID != id {
			t.Fatalf("the relay published event %d, want %d (of %v); 0 is its subscription's end", event.Event.ID, id, ids)
		}
	}
}
