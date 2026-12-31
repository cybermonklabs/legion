//go:build testhooks

package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events/relaytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newReadAheadDeps(t *testing.T, database *store.Store) RelayDeps {
	t.Helper()
	deps := newRelayDeps(t, database)
	deps.ReadAhead = func(ctx context.Context, after int64, ids []int64, limit int) ([]model.Event, string, error) {
		return readOnLog(ctx, database, `
			(select e.id, e.type, e.created_at from events e where e.id > $1 order by e.id limit $2)
			union all
			select e.id, e.type, e.created_at from events e where e.id = any($3::bigint[])
		`, after, limit, ids)
	}
	return deps
}

type relayStop struct {
	armed           atomic.Bool
	reached, resume chan struct{}
}

func newRelayStop() *relayStop {
	return &relayStop{reached: make(chan struct{}), resume: make(chan struct{})}
}

func (s *relayStop) pass(ctx context.Context) {
	if !s.armed.CompareAndSwap(true, false) {
		return
	}
	close(s.reached)
	select {
	case <-s.resume:
	case <-ctx.Done():
	}
}

func (s *relayStop) await(t *testing.T, fake *relaytest.Clock, database *store.Store, what string) {
	t.Helper()
	untilOn(t, fake, database, what, func() bool {
		select {
		case <-s.reached:
			return true
		default:
			return false
		}
	})
}

func (s *relayStop) holdTurn(t *testing.T, fake *relaytest.Clock, database *store.Store, relay *EventStreamRelay) {
	t.Helper()
	s.armed.Store(true)
	relay.mu.Lock()
	signal(relay.generation.wake)
	relay.mu.Unlock()
	s.await(t, fake, database, "a turn of the ordered feed to stop")
}

func (s *relayStop) letGo() { close(s.resume) }

func stopBeforeReadAhead(deps *RelayDeps) *relayStop {
	stop, readAhead := newRelayStop(), deps.ReadAhead
	deps.ReadAhead = func(ctx context.Context, after int64, ids []int64, limit int) ([]model.Event, string, error) {
		stop.pass(ctx)
		return readAhead(ctx, after, ids, limit)
	}
	return stop
}

func stopAfterReadAhead(deps *RelayDeps) *relayStop {
	stop, readAhead := newRelayStop(), deps.ReadAhead
	deps.ReadAhead = func(ctx context.Context, after int64, ids []int64, limit int) ([]model.Event, string, error) {
		found, log, err := readAhead(ctx, after, ids, limit)
		stop.pass(ctx)
		return found, log, err
	}
	return stop
}

func stopBeforePage(deps *RelayDeps) *relayStop {
	stop, readLog := newRelayStop(), deps.ReadLog
	deps.ReadLog = func(ctx context.Context, after, through int64, limit int) (page, stored []model.Event, log string, err error) {
		stop.pass(ctx)
		return readLog(ctx, after, through, limit)
	}
	return stop
}

func stopAfterPage(deps *RelayDeps) *relayStop {
	stop, readLog := newRelayStop(), deps.ReadLog
	deps.ReadLog = func(ctx context.Context, after, through int64, limit int) (page, stored []model.Event, log string, err error) {
		page, stored, log, err = readLog(ctx, after, through, limit)
		stop.pass(ctx)
		return page, stored, log, err
	}
	return stop
}

func stopBeforeTurn(t *testing.T, relay *EventStreamRelay) *relayStop {
	t.Helper()
	stop := newRelayStop()
	relay.aroundRead = func() func() {
		stop.pass(t.Context())
		return nil
	}
	return stop
}

func readingAhead(relay *EventStreamRelay) bool {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.generation != nil && relay.generation.readingAhead
}

func awaitReadAhead(t *testing.T, relay *EventStreamRelay) {
	t.Helper()
	testwait.Until(t, "the relay's read ahead to end (whether it runs)", func() (bool, bool) {
		reading := readingAhead(relay)
		return reading, !reading
	})
}

func awaitCatchUp(t *testing.T, fake *relaytest.Clock, database *store.Store, relay *EventStreamRelay, reads <-chan relayRead) {
	t.Helper()
	awaitRelayTurn(t, fake, database, reads, "the relay's catch-up after its LISTEN", anyRelayTurn)
	awaitReadAhead(t, relay)
}

func awaitHeldTurn(t *testing.T, fake *relaytest.Clock, database *store.Store, reads <-chan relayRead, below int64) {
	t.Helper()
	awaitRelayTurn(t, fake, database, reads, fmt.Sprintf("a turn that left the gap below event %d held", below), func(read relayRead) bool {
		return read.gap == GapHeld && read.safe < below
	})
}

func newReadAheadRelay(t *testing.T, deps RelayDeps) (*EventStreamRelay, *relaytest.Clock, *metrics.Registry) {
	t.Helper()
	relay, _, fake := newCountedRelay(t, deps)
	registry := metrics.New()
	relay.Count(registry)
	return relay, fake, registry
}

func readAheadCount(t *testing.T, registry *metrics.Registry, name string) int64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, found := strings.CutPrefix(line, name+" "); found {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %s from %q: %v", name, line, err)
			}
			return count
		}
	}
	return 0
}

type committedLog struct {
	relay  *EventStreamRelay
	feed   CommittedSubscription
	counts map[int64]int
}

func logCommitted(t *testing.T, relay *EventStreamRelay) *committedLog {
	t.Helper()
	return logCommittedInto(t, relay, 1024)
}

func logCommittedInto(t *testing.T, relay *EventStreamRelay, buffer int) *committedLog {
	t.Helper()
	feed, err := relay.SubscribeCommitted(testwait.Context(t), buffer)
	if err != nil {
		t.Fatalf("subscribe to the relay's committed events: %v", err)
	}
	testcleanup.Add(t, feed.Cancel)
	return &committedLog{relay: relay, feed: feed, counts: map[int64]int{}}
}

func awaitHandOver(relay *EventStreamRelay) { relay.HoldForTest()() }

func (log *committedLog) drain(t *testing.T) {
	t.Helper()
	awaitHandOver(log.relay)
	for {
		select {
		case event, open := <-log.feed.Events:
			if !open {
				t.Fatal("the feed of committed events closed")
			}
			log.counts[event.ID]++
		default:
			return
		}
	}
}

func (log *committedLog) await(t *testing.T, fake *relaytest.Clock, database *store.Store, what string, ids ...int64) {
	t.Helper()
	untilOn(t, fake, database, fmt.Sprintf("the committed events %v, %s", ids, what), func() bool {
		log.drain(t)
		return !slices.ContainsFunc(ids, func(id int64) bool { return log.counts[id] == 0 })
	})
}

func (log *committedLog) requireOnce(t *testing.T, ids ...int64) {
	t.Helper()
	log.drain(t)
	for _, id := range ids {
		if count := log.counts[id]; count != 1 {
			t.Errorf("event %d came %d times, want once", id, count)
		}
	}
}

func (log *committedLog) requireNone(t *testing.T, why string, ids ...int64) {
	t.Helper()
	log.drain(t)
	for _, id := range ids {
		if count := log.counts[id]; count != 0 {
			t.Errorf("event %d came %d times, want none: %s", id, count, why)
		}
	}
}

func (log *committedLog) awaitResetEnd(t *testing.T, fake *relaytest.Clock, database *store.Store) {
	t.Helper()
	untilOn(t, fake, database, "the feed of committed events to close after the reset", func() bool {
		select {
		case event, open := <-log.feed.Events:
			if open {
				t.Fatalf("the feed of the old log was handed event %d of %s after the reset", event.ID, event.CreatedAt)
			}
			return true
		default:
			return false
		}
	})
	select {
	case <-log.feed.Ended:
	default:
		t.Error("the feed closed at the reset with its generation not ended, which reads as an overflow")
	}
}

func awaitRelayTurn(t *testing.T, fake *relaytest.Clock, database *store.Store, reads <-chan relayRead, what string, holds func(relayRead) bool) {
	t.Helper()
	untilOn(t, fake, database, what, func() bool {
		for {
			select {
			case read := <-reads:
				if holds(read) {
					return true
				}
			default:
				return false
			}
		}
	})
}

func anyRelayTurn(relayRead) bool { return true }

func awaitPublished(t *testing.T, fake *relaytest.Clock, database *store.Store, relay *EventStreamRelay, id int64) {
	t.Helper()
	untilOn(t, fake, database, fmt.Sprintf("the ordered feed to publish through event %d", id), func() bool {
		return relayPublished(relay) >= id
	})
}

func requireOrderedBelow(t *testing.T, relay *EventStreamRelay, id int64) {
	t.Helper()
	if published := relayPublished(relay); published >= id {
		t.Fatalf("the ordered feed published through event %d, want below %d: nothing held the horizon back", published, id)
	}
}

func openHorizonEvent(t *testing.T, database *store.Store) (id int64, commit func()) {
	t.Helper()
	open, _ := openEventWriter(t.Context(), t, database)
	id = insertHorizonEvent(t.Context(), t, open)
	return id, func() {
		t.Helper()
		if err := open.Commit(t.Context()); err != nil {
			t.Fatalf("commit the open event %d: %v", id, err)
		}
	}
}

func commitHorizonEvents(t *testing.T, database *store.Store, count int) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		select 0, 'horizon.test', '{"kind":"user","id":"alice"}', '{}', false from generate_series(1, $1::int)
		returning id
	`, count)
	if err != nil {
		t.Fatalf("commit %d events: %v", count, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("commit %d events: %v", count, err)
	}
	return ids
}

func openEmptyLog(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	resetEventLog(t.Context(), t, database)
	return database
}

func refillEventLog(t *testing.T, database *store.Store, first int64, count int) []int64 {
	t.Helper()
	resetEventLog(t.Context(), t, database)
	sequenceSQL(t, database, `select setval('public.events_id_seq', $1, false)`, first)
	ids := commitHorizonEvents(t, database, count)
	if ids[0] != first {
		t.Fatalf("the new log starts at event %d, want the old log's %d", ids[0], first)
	}
	return ids
}

func lockEventLog(t *testing.T, database *store.Store) (unlock func()) {
	t.Helper()
	holder, _ := openEventWriter(t.Context(), t, database)
	if _, err := holder.Exec(t.Context(), `lock table events in row exclusive mode`); err != nil {
		t.Fatalf("hold the horizon back: %v", err)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatalf("let the horizon go: %v", err)
		}
	}
}

func holdHorizon(t *testing.T, database *store.Store) (release func() int64) {
	t.Helper()
	unlock := lockEventLog(t, database)
	return func() int64 {
		t.Helper()
		unlock()
		return commitHorizonEvent(t.Context(), t, database)
	}
}

func TestACommittedEventComesWhileAnOlderWriteStaysOpen(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)

	low, high, commitLow := appendOutOfOrder(t, database)
	log.await(t, fake, database, "while an older write is open", high)
	requireOrderedBelow(t, relay, low)

	commitLow()
	log.await(t, fake, database, "once the older write commits", low)
	awaitPublished(t, fake, database, relay, high)
	log.requireOnce(t, low, high)
}

func TestACommitLargerThanAReadAheadPageComesWholeWhileTheHorizonIsHeld(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	deps.PageLimit = 3
	relay, fake, _ := newReadAheadRelay(t, deps)
	log := logCommitted(t, relay)

	release := holdHorizon(t, database)
	ids := commitHorizonEvents(t, database, 8)
	log.await(t, fake, database, "of one commit larger than a page", ids...)
	requireOrderedBelow(t, relay, ids[0])

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, append(ids, last)...)
}

func TestReadAheadCountersCountOneStatementPerTurnAndOrderedEventsOnce(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	deps.PageLimit = 3
	relay, fake, registry := newReadAheadRelay(t, deps)
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)
	before := map[string]int64{}
	requireRise := func(when string, rises map[string]int64) {
		t.Helper()
		for name, want := range rises {
			if got := readAheadCount(t, registry, name) - before[name]; got != want {
				t.Errorf("%s, %s rose by %d, want %d", when, name, got, want)
			}
		}
	}
	for _, name := range []string{readAheadTurnsMetric, readAheadStatementsMetric} {
		before[name] = readAheadCount(t, registry, name)
	}

	low, commitLow := openHorizonEvent(t, database)
	ids := commitHorizonEvents(t, database, 8)
	log.await(t, fake, database, "above one open write", ids...)
	awaitReadAhead(t, relay)
	requireRise("after three pages read ahead", map[string]int64{
		readAheadTurnsMetric: 3, readAheadStatementsMetric: 3, readAheadRowsMetric: 8, readAheadEventsMetric: 8,
		orderedEventsMetric: 0, readAheadGapsDroppedMetric: 0, readAheadHeldMetric: 0, readAheadTimeoutsMetric: 0,
	})

	commitLow()
	awaitPublished(t, fake, database, relay, ids[len(ids)-1])
	untilOn(t, fake, database, "the read ahead of the turn the last commit woke", func() bool {
		return readAheadCount(t, registry, readAheadTurnsMetric)-before[readAheadTurnsMetric] >= 4
	})
	awaitReadAhead(t, relay)
	log.requireOnce(t, append(ids, low)...)
	requireRise("once the ordered feed passed them", map[string]int64{
		readAheadTurnsMetric: 4, readAheadStatementsMetric: 4, readAheadRowsMetric: 8, readAheadEventsMetric: 8, orderedEventsMetric: 1,
	})
}

func TestEachCommittedEventComesToEachSubscriberOnce(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	relay.gapLimit = 1
	logs := []*committedLog{logCommitted(t, relay), logCommitted(t, relay)}
	start := eventHead(t, database)

	rolledBack, _ := openEventWriter(t.Context(), t, database)
	never := insertHorizonEvent(t.Context(), t, rolledBack)
	low, commitLow := openHorizonEvent(t, database)
	high, commitHigh := openHorizonEvent(t, database)
	for range 3 {
		id := commitHorizonEvent(t.Context(), t, database)
		for _, log := range logs {
			log.await(t, fake, database, "while three writes are open", id)
		}
	}
	commitHigh()
	for _, log := range logs {
		log.await(t, fake, database, "the newest open write, whose gap the limit keeps", high)
	}
	commitLow()
	if err := rolledBack.Rollback(t.Context()); err != nil {
		t.Fatalf("roll the write of event %d back: %v", never, err)
	}
	last := commitHorizonEvent(t.Context(), t, database)
	awaitPublished(t, fake, database, relay, last)

	rows, err := database.Pool.Query(t.Context(), `select id from events where id > $1 order by id`, start)
	if err != nil {
		t.Fatalf("read the log's ids: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the log's ids: %v", err)
	}
	if !slices.Contains(ids, low) || !slices.Contains(ids, high) || slices.Contains(ids, never) {
		t.Fatalf("the log above %d holds %v, want %d and %d and not %d", start, ids, low, high, never)
	}
	for _, log := range logs {
		log.requireOnce(t, ids...)
		for id := range log.counts {
			if !slices.Contains(ids, id) {
				t.Errorf("a subscriber was handed event %d, which the log does not hold above %d", id, start)
			}
		}
	}
}

func TestAGapPastTheLimitComesWhenTheHorizonPassesIt(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	relay.gapLimit = 1
	log := logCommitted(t, relay)

	release := holdHorizon(t, database)
	low, commitLow := openHorizonEvent(t, database)
	high, commitHigh := openHorizonEvent(t, database)
	above := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "above two open writes", above)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Fatalf("%d gaps dropped after two opened past a limit of 1, want 1", got)
	}

	commitHigh()
	log.await(t, fake, database, "the kept gap's, as it commits", high)
	commitLow()
	fence := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "after the dropped gap's write", fence)
	log.requireNone(t, "its gap was dropped and the horizon stands below it", low)
	requireOrderedBelow(t, relay, low)

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, low, high, above, fence, last)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Errorf("%d gaps dropped at the end, want 1", got)
	}
}

func TestTheOpenGapLimitForTestHoldsUntilItsReset(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)

	relay.SetOpenGapLimitForTest(1)
	low, commitLow := openHorizonEvent(t, database)
	high, commitHigh := openHorizonEvent(t, database)
	above := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "above two open writes", above)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Fatalf("%d gaps dropped after two opened past a limit of 1, want 1", got)
	}
	commitHigh()
	commitLow()
	fence := commitHorizonEvent(t.Context(), t, database)
	awaitPublished(t, fake, database, relay, fence)
	log.requireOnce(t, low, high, above, fence)

	relay.SetOpenGapLimitForTest(0)
	release := holdHorizon(t, database)
	sequenceSQL(t, database, `select nextval('public.events_id_seq') from generate_series(1, $1::int)`, readAheadGapLimit+3)
	next := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "above three more missing ids than production's limit", next)
	requireOrderedBelow(t, relay, next)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1+3 {
		t.Errorf("%d gaps dropped once three opened past production's limit, want 4", got)
	}
	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, next, last)
}

func TestTheReadAheadTakesNoNewRowsPastItsLimit(t *testing.T) {
	t.Parallel()
	if readAheadGapLimit != 1_000 || readAheadKeptLimit != 10_000 {
		t.Fatalf("the read ahead keeps %d gaps and %d ids and gaps together, want 1000 and 10000", readAheadGapLimit, readAheadKeptLimit)
	}
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	relay.keptLimit = 3
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)
	held := readAheadCount(t, registry, readAheadHeldMetric)

	release := holdHorizon(t, database)
	ids := commitHorizonEvents(t, database, 5)
	log.await(t, fake, database, "the three the limit leaves room for", ids[:3]...)
	awaitReadAhead(t, relay)
	log.requireNone(t, "the limit leaves room for three", ids[3:]...)
	requireOrderedBelow(t, relay, ids[0])
	if got := readAheadCount(t, registry, readAheadHeldMetric) - held; got != 1 {
		t.Errorf("the limit cut %d turns short, want 1", got)
	}

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, append(ids, last)...)
}

func TestAFullReadAheadStillFillsItsOldestGap(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommittedInto(t, relay, readAheadKeptLimit+readAheadGapLimit)

	release := holdHorizon(t, database)
	low, commitLow := openHorizonEvent(t, database)
	ids := commitHorizonEvents(t, database, readAheadKeptLimit-1)
	log.await(t, fake, database, "the newest of one fewer than the limit, above one open write", ids[len(ids)-1])
	above := commitHorizonEvent(t.Context(), t, database)

	commitLow()
	log.await(t, fake, database, "the gap's, with no room for a new event", low)
	log.requireNone(t, "the ids and the gap fill the limit", above)
	requireOrderedBelow(t, relay, low)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 0 {
		t.Errorf("%d gaps dropped with one open, want none", got)
	}

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, append(ids, low, above, last)...)
}

func TestTheReadAheadLeavesARowWhoseGapsPassItsLimit(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	deps.PageLimit = 1
	relay, fake, registry := newReadAheadRelay(t, deps)
	relay.keptLimit = 3
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)
	statements := readAheadCount(t, registry, readAheadStatementsMetric)
	held := readAheadCount(t, registry, readAheadHeldMetric)

	release := holdHorizon(t, database)
	sequenceSQL(t, database, `select nextval('public.events_id_seq') from generate_series(1, 3)`)
	above := commitHorizonEvent(t.Context(), t, database)
	awaitHeldTurn(t, fake, database, reads, above)
	awaitReadAhead(t, relay)
	log.requireNone(t, "its id and the three missing below it pass the limit of 3", above)
	if got := readAheadCount(t, registry, readAheadStatementsMetric) - statements; got != 1 {
		t.Errorf("%d read-ahead statements for a page it leaves whole, want 1", got)
	}
	if got := readAheadCount(t, registry, readAheadHeldMetric) - held; got != 1 {
		t.Errorf("the limit cut %d turns short, want 1", got)
	}
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 0 {
		t.Errorf("%d gaps dropped for an event the read ahead left, want none", got)
	}

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, above, last)
}

func TestALowerOpenGapLimitForTestDropsTheOldestGapsAlreadyOpen(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)

	release := holdHorizon(t, database)
	low, commitLow := openHorizonEvent(t, database)
	high, commitHigh := openHorizonEvent(t, database)
	above := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "above two open writes", above)
	relay.SetOpenGapLimitForTest(1)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Fatalf("%d gaps dropped as the limit fell to 1 with two open, want 1", got)
	}

	commitLow()
	commitHigh()
	log.await(t, fake, database, "the gap the lower limit keeps", high)
	fence := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "after both writes", fence)
	log.requireNone(t, "the lower limit dropped its gap and the horizon stands below it", low)
	requireOrderedBelow(t, relay, low)

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, low, high, above, fence, last)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Errorf("%d gaps dropped at the end, want 1", got)
	}
}

func TestTheReadAheadCountsOpenGapsAgainstItsLimit(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	relay.keptLimit = 3
	log := logCommitted(t, relay)

	release := holdHorizon(t, database)
	open, commitOpen := openHorizonEvent(t, database)
	first := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "above the open write", first)
	pair := commitHorizonEvents(t, database, 2)
	log.await(t, fake, database, "the one the limit leaves room for", pair[0])
	log.requireNone(t, "two ids and one gap fill the limit of 3", pair[1])

	commitOpen()
	log.await(t, fake, database, "the open write's, as it commits", open)
	log.requireNone(t, "a gap that is found stays in the count as an id", pair[1])
	requireOrderedBelow(t, relay, open)

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, open, first, pair[0], pair[1], last)
}

func TestEventsTheReadAheadPutOffComeOnceTheCursorFreesRoom(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		duringRead bool
	}{
		{"after the read that put one off", false},
		{"during the read that puts one off", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openRelayLog(t)
			deps := newReadAheadDeps(t, database)
			found := stopAfterReadAhead(&deps)
			relay, fake, _ := newReadAheadRelay(t, deps)
			relay.keptLimit = 3
			reads := reportRelayReads(relay)
			log := logCommitted(t, relay)
			awaitCatchUp(t, fake, database, relay, reads)

			releaseFirst := lockEventLog(t, database)
			kept := commitHorizonEvents(t, database, 2)
			log.await(t, fake, database, "with room for a third", kept...)
			awaitHeldTurn(t, fake, database, reads, kept[0])
			awaitReadAhead(t, relay)
			releaseSecond := lockEventLog(t, database)
			found.armed.Store(row.duringRead)
			pair := commitHorizonEvents(t, database, 2)
			awaitHeldTurn(t, fake, database, reads, pair[0])
			if row.duringRead {
				found.await(t, fake, database, "the read ahead with room for one of the two")
			} else {
				awaitReadAhead(t, relay)
				log.requireNone(t, "the limit leaves room for one of the two", pair[1])
			}

			releaseFirst()
			const what = "the relay's gap re-read timer"
			fake.MoveTo(t, what, fake.AwaitOneTimer(t, what))
			awaitRelayTurn(t, fake, database, reads, "a turn that passed the two kept and left the gap above them held", func(read relayRead) bool {
				return read.gap == GapHeld && read.safe == kept[1]
			})
			if row.duringRead {
				found.letGo()
			}
			log.await(t, fake, database, "once the ordered feed passed the two kept, with no commit after them", pair...)
			requireOrderedBelow(t, relay, pair[0])

			releaseSecond()
			last := commitHorizonEvent(t.Context(), t, database)
			awaitPublished(t, fake, database, relay, last)
			log.requireOnce(t, append(append(kept, pair...), last)...)
		})
	}
}

func TestTheReadAheadReadsOnlyTheRowsAboveItsMarkAndItsOpenGaps(t *testing.T) {
	t.Parallel()
	const commits = 10
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)

	openHorizonEvent(t, database)
	for range commits {
		log.await(t, fake, database, "while a write is open", commitHorizonEvent(t.Context(), t, database))
	}
	for _, name := range []string{readAheadRowsMetric, readAheadEventsMetric} {
		if got := readAheadCount(t, registry, name); got != commits {
			t.Errorf("%s = %d after %d commits of one event each, want %d", name, got, commits, commits)
		}
	}
}

func TestAnOwnerlessEventComesAsAnOwnedEventDoes(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	seedEventOwners(t, database)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)

	release := holdHorizon(t, database)
	ownerless := commitHorizonEvent(t.Context(), t, database)
	owned := appendEvent(t, database, NewBroker(), issueUpdated("PP-1")).ID
	log.await(t, fake, database, "while the horizon is held", ownerless, owned)
	requireOrderedBelow(t, relay, ownerless)

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, ownerless, owned, last)
}

func TestTheOrderedFeedIsTheSameWithACommittedSubscriber(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	plain, _, plainFake := newCountedRelay(t, newRelayDeps(t, database))
	beside, _, _ := subscribeRelay(t, relay)
	log := logCommitted(t, relay)
	alone, _, _ := subscribeRelay(t, plain)

	low, high, commitLow := appendOutOfOrder(t, database)
	log.await(t, fake, database, "while an older write is open", high)
	commitLow()
	last := commitHorizonEvent(t.Context(), t, database)
	for index, id := range []int64{low, high, last} {
		got, want := receiveRelayedOn(t, fake, database, beside), receiveRelayedOn(t, plainFake, database, alone)
		if got.Event.ID != id || want.Event.ID != id || string(got.Encoded) != string(want.Encoded) {
			t.Errorf("event %d of the ordered feed is %s beside a committed subscriber and %s without one, want event %d on both",
				index+1, got.Encoded, want.Encoded, id)
		}
	}
}

func TestABlockedReadAheadDoesNotDelayTheOrderedFeed(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	stop := stopBeforeReadAhead(&deps)
	relay, fake, _ := newReadAheadRelay(t, deps)
	reads := reportRelayReads(relay)
	ordered, _, head := subscribeRelay(t, relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	stop.armed.Store(true)
	first := commitHorizonEvent(t.Context(), t, database)
	stop.await(t, fake, database, "a read ahead to block")
	receiveRelayedThroughOn(t, fake, database, ordered, head, first)

	from := fake.Now()
	next := commitHorizonEvent(t.Context(), t, database)
	receiveRelayedThroughOn(t, fake, database, ordered, first, next)
	if waited := fake.Now().Sub(from); waited > relay.window() {
		t.Errorf("the ordered feed handed event %d on after %s beside a blocked read ahead, want its coalescing window of %s at most", next, waited, relay.window())
	}
	if !readingAhead(relay) {
		t.Fatal("the read ahead ended before the ordered feed handed the event on, so this test proves nothing")
	}
	stop.letGo()
	awaitReadAhead(t, relay)
	log.requireOnce(t, first, next)
}

func TestALateReadAheadIsReadAgainAfterAShortWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		stop func(*RelayDeps) *relayStop
	}{
		{"with no answer", stopBeforeReadAhead},
		{"with an answer past its bound", stopAfterReadAhead},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openRelayLog(t)
			deps := newReadAheadDeps(t, database)
			stop := row.stop(&deps)
			relay, fake, registry := newReadAheadRelay(t, deps)
			relay.gapFallback = time.Hour
			reads := reportRelayReads(relay)
			log := logCommitted(t, relay)
			awaitCatchUp(t, fake, database, relay, reads)
			statements := readAheadCount(t, registry, readAheadStatementsMetric)

			release := holdHorizon(t, database)
			stop.armed.Store(true)
			id := commitHorizonEvent(t.Context(), t, database)
			stop.await(t, fake, database, "a read ahead to block")
			awaitHeldTurn(t, fake, database, reads, id)
			bound := fake.Now().Add(500 * time.Millisecond)
			fake.MoveTo(t, "the bound of the blocked read ahead", bound)
			again := bound.Add(10 * time.Millisecond)
			fake.AwaitArmedAt(t, "the wait before the late read ahead is tried again", again)
			if got := readAheadCount(t, registry, readAheadTimeoutsMetric); got != 1 {
				t.Errorf("%d read aheads timed out, want 1", got)
			}
			if got := readAheadCount(t, registry, readAheadStatementsMetric) - statements; got != 1 {
				t.Errorf("%d read-ahead statements before the wait ends, want the late one alone", got)
			}
			log.requireNone(t, "its read ahead was late", id)

			fake.MoveTo(t, "the end of the wait", again)
			log.await(t, fake, database, "once the late read ahead is tried again", id)
			awaitReadAhead(t, relay)
			if got := readAheadCount(t, registry, readAheadStatementsMetric) - statements; got != 2 {
				t.Errorf("%d read-ahead statements for one event whose first read was late, want 2", got)
			}
			requireOrderedBelow(t, relay, id)

			last := release()
			awaitPublished(t, fake, database, relay, last)
			log.requireOnce(t, id, last)
		})
	}
}

func TestTheReadAheadLeavesTheLastSpareConnectionToTheOrderedFeed(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	small := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
	})
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, small))
	reads := reportRelayReads(relay)
	ordered, _, head := subscribeRelay(t, relay)
	log := logCommitted(t, relay)
	awaitRelayTurn(t, fake, database, reads, "the relay's catch-up after its LISTEN", anyRelayTurn)
	untilOn(t, fake, database, "the catch-up's read ahead to end", func() bool { return !readingAhead(relay) })
	statements := readAheadCount(t, registry, readAheadStatementsMetric)

	conn, err := small.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take one of the pool's two connections: %v", err)
	}
	defer conn.Release()
	first := commitHorizonEvent(t.Context(), t, database)
	receiveRelayedThroughOn(t, fake, database, ordered, head, first)
	release := holdHorizon(t, database)
	next := commitHorizonEvent(t.Context(), t, database)
	awaitHeldTurn(t, fake, database, reads, next)
	from := fake.Now()
	untilOn(t, fake, database, "the read ahead to look for a spare connection for a second", func() bool {
		return fake.Now().Sub(from) >= time.Second
	})
	if got := readAheadCount(t, registry, readAheadStatementsMetric) - statements; got != 0 {
		t.Errorf("%d read-ahead statements with one connection left in the pool, want none", got)
	}
	log.requireNone(t, "the read ahead has no connection to spare", next)

	conn.Release()
	log.await(t, fake, database, "once a connection is spare", next)
	requireOrderedBelow(t, relay, next)
	last := release()
	receiveRelayedThroughOn(t, fake, database, ordered, first, last)
	log.requireOnce(t, first, next, last)
}

func TestACommitDuringAReadAheadIsReadByTheNext(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	stop := stopAfterReadAhead(&deps)
	relay, fake, registry := newReadAheadRelay(t, deps)
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)
	statements := readAheadCount(t, registry, readAheadStatementsMetric)

	release := holdHorizon(t, database)
	stop.armed.Store(true)
	first := commitHorizonEvent(t.Context(), t, database)
	stop.await(t, fake, database, "a read ahead that found the first event")
	second := commitHorizonEvent(t.Context(), t, database)
	untilOn(t, fake, database, "the second event's turn to ask for a read ahead", func() bool {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		return relay.generation.ahead.owed
	})
	stop.letGo()
	log.await(t, fake, database, "while the horizon is held", first, second)
	awaitReadAhead(t, relay)
	if got := readAheadCount(t, registry, readAheadStatementsMetric) - statements; got != 2 {
		t.Errorf("two commits, the second during the first's read ahead, took %d statements, want 2", got)
	}
	requireOrderedBelow(t, relay, first)

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, first, second, last)
}

func TestAReadAheadOfManyPagesTakesNoTurnOfTheOrderedFeed(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	deps.PageLimit = 3
	relay, fake, _ := newReadAheadRelay(t, deps)
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	holdHorizon(t, database)
	ids := commitHorizonEvents(t, database, 8)
	log.await(t, fake, database, "of one commit larger than a page", ids...)
	awaitReadAhead(t, relay)
	awaitHeldTurn(t, fake, database, reads, ids[0])
	if wait := fake.AwaitOneTimer(t, "the relay's gap re-read timer").Sub(fake.Now()); wait != eventRelayGapMin {
		t.Errorf("the ordered feed looks at its gap again in %s after three pages read ahead, want its first wait of %s", wait, eventRelayGapMin)
	}
	if turns := len(reads); turns != 0 {
		t.Errorf("the ordered feed took %d turns more for three pages read ahead, want none", turns)
	}
}

func TestALostNotificationsEventComesOnceTheRelayListensAgain(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	relay, fake, _ := newReadAheadRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	release := holdHorizon(t, database)
	pids := dials.PIDs()
	var terminated bool
	if err := database.Pool.QueryRow(t.Context(), `select pg_terminate_backend($1)`, pids[len(pids)-1]).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the relay's LISTEN backend: terminated %t (%v), want true", terminated, err)
	}
	const what = "the backoff the relay's listener waits after its connection was terminated"
	backoff := fake.AwaitOneTimer(t, what)
	lost := commitHorizonEvent(t.Context(), t, database)
	log.requireNone(t, "no connection of the relay listens", lost)
	fake.MoveTo(t, what, backoff)
	log.await(t, fake, database, "once the relay listens again", lost)
	requireOrderedBelow(t, relay, lost)

	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, lost, last)
}

func TestALogResetStartsTheReadAheadAgainFromTheNewCursor(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)
	release := holdHorizon(t, database)
	log.await(t, fake, database, "of the old log, while the horizon is held", commitHorizonEvents(t, database, 5)...)
	old := release()
	log.await(t, fake, database, "the old log's newest", old)

	resetEventLog(t.Context(), t, database)
	commitHorizonEvent(t.Context(), t, database)
	log.awaitResetEnd(t, fake, database)

	log = logCommitted(t, relay)
	release = holdHorizon(t, database)
	next := commitHorizonEvent(t.Context(), t, database)
	if next >= old {
		t.Fatalf("event %d of the new log is not below the old log's %d, so this test proves nothing", next, old)
	}
	log.await(t, fake, database, "of the new log, while the horizon is held", next)
	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, next, last)
}

func TestAReadAheadOfALogThatWasResetHandsNothingOn(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	ahead := stopBeforeReadAhead(&deps)
	relay, fake, _ := newReadAheadRelay(t, deps)
	turn := stopBeforeTurn(t, relay)
	reads := reportRelayReads(relay)
	ordered, _, head := subscribeRelay(t, relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	ahead.armed.Store(true)
	old := commitHorizonEvent(t.Context(), t, database)
	ahead.await(t, fake, database, "a read ahead to stop before its statement")
	receiveRelayedThroughOn(t, fake, database, ordered, head, old)
	log.requireOnce(t, old)
	turn.holdTurn(t, fake, database, relay)
	refillEventLog(t, database, old, 2)
	ahead.letGo()
	log.awaitResetEnd(t, fake, database)
	requireOrderedEnd(t, ordered)
	turn.letGo()
}

func requireOrderedEnd(t *testing.T, ordered <-chan RelayedEvent) {
	t.Helper()
	select {
	case event, open := <-ordered:
		if open {
			t.Errorf("the ordered feed was handed event %d of %s after the reset", event.Event.ID, event.Event.CreatedAt)
		}
	default:
		t.Error("the ordered feed is open once the committed feed of its generation ended")
	}
}

func TestAResetOfALogOnlyReadAheadEndsTheGeneration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		atPage bool
	}{
		{"before a turn checks for a reset", false},
		{"between a turn's check and its page", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openEmptyLog(t)
			deps := newReadAheadDeps(t, database)
			page := stopBeforePage(&deps)
			relay, fake, _ := newReadAheadRelay(t, deps)
			turn := stopBeforeTurn(t, relay)
			reads := reportRelayReads(relay)
			log := logCommitted(t, relay)
			awaitCatchUp(t, fake, database, relay, reads)

			unlock := lockEventLog(t, database)
			old := commitHorizonEvent(t.Context(), t, database)
			log.await(t, fake, database, "while the ordered feed has handed none on", old)
			awaitHeldTurn(t, fake, database, reads, old)
			requireOrderedBelow(t, relay, old)
			unlock()
			stop := turn
			if row.atPage {
				stop = page
			}
			stop.holdTurn(t, fake, database, relay)
			refillEventLog(t, database, old, 2)
			stop.letGo()
			log.awaitResetEnd(t, fake, database)
		})
	}
}

func TestAReadAheadThatFindsEventsOfANewLogHandsNoneOn(t *testing.T) {
	t.Parallel()
	overEachReset(t, func(t *testing.T, reset string) {
		database := openEmptyLog(t)
		deps := newReadAheadDeps(t, database)
		ahead := stopBeforeReadAhead(&deps)
		relay, fake, _ := newReadAheadRelay(t, deps)
		turn := stopBeforeTurn(t, relay)
		reads := reportRelayReads(relay)
		log := logCommitted(t, relay)
		awaitCatchUp(t, fake, database, relay, reads)

		ahead.holdTurn(t, fake, database, relay)
		turn.holdTurn(t, fake, database, relay)
		commitHorizonEvents(t, database, 3)
		sequenceSQL(t, database, reset)
		commitHorizonEvent(t.Context(), t, database)
		ahead.letGo()
		log.awaitResetEnd(t, fake, database)
		turn.letGo()
	})
}

func TestAnOrderedPageOfANewLogReachesNeitherFeed(t *testing.T) {
	t.Parallel()
	overEachReset(t, func(t *testing.T, reset string) {
		database := openEmptyLog(t)
		deps := newReadAheadDeps(t, database)
		page := stopBeforePage(&deps)
		relay, fake, _ := newReadAheadRelay(t, deps)
		reads := reportRelayReads(relay)
		ordered, _, _ := subscribeRelay(t, relay)
		log := logCommitted(t, relay)
		awaitCatchUp(t, fake, database, relay, reads)

		page.armed.Store(true)
		old := commitHorizonEvents(t, database, 2)
		page.await(t, fake, database, "the ordered feed to stop before its page, with the old log's horizon")
		sequenceSQL(t, database, reset)
		if ids := commitHorizonEvents(t, database, 2); !slices.Equal(ids, old) {
			t.Fatalf("the new log holds events %v, want the old log's ids %v", ids, old)
		}
		page.letGo()
		log.awaitResetEnd(t, fake, database)
		requireOrderedEnd(t, ordered)
	})
}

func TestANewLogThatSkipsTheFirstEventReadAheadReachesNeitherFeed(t *testing.T) {
	t.Parallel()
	overEachReset(t, func(t *testing.T, reset string) {
		database := openEmptyLog(t)
		relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
		turn := stopBeforeTurn(t, relay)
		reads := reportRelayReads(relay)
		ordered, _, _ := subscribeRelay(t, relay)
		log := logCommitted(t, relay)
		awaitCatchUp(t, fake, database, relay, reads)

		unlock := lockEventLog(t, database)
		old := commitHorizonEvents(t, database, 2)
		log.await(t, fake, database, "while the ordered feed has handed none on", old...)
		awaitHeldTurn(t, fake, database, reads, old[0])
		awaitReadAhead(t, relay)
		requireOrderedBelow(t, relay, old[0])
		unlock()
		turn.holdTurn(t, fake, database, relay)
		sequenceSQL(t, database, reset)
		sequenceSQL(t, database, `select nextval('public.events_id_seq')`)
		if ids := commitHorizonEvents(t, database, 2); ids[0] != old[1] {
			t.Fatalf("the new log starts at event %d, want the old log's second, %d", ids[0], old[1])
		}
		turn.letGo()
		log.awaitResetEnd(t, fake, database)
		requireOrderedEnd(t, ordered)
	})
}

func TestAResetFoundAsTheLastSubscriberLeavesHidesNoEventFromTheNext(t *testing.T) {
	t.Parallel()
	overEachReset(t, func(t *testing.T, reset string) {
		database := openEmptyLog(t)
		old := commitHorizonEvents(t, database, 2)
		between := storetest.NewCommitBetweenReads("(select created_at from events where id = $1)")
		relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, storetest.TracedStore(t, database, between)))
		reads := reportRelayReads(relay)
		log := logCommitted(t, relay)
		awaitCatchUp(t, fake, database, relay, reads)
		if published := relayPublished(relay); published != old[1] {
			t.Fatalf("the relay began at event %d, want the old log's newest %d", published, old[1])
		}

		check := newRelayStop()
		check.armed.Store(true)
		between.Arm(func() { check.pass(t.Context()) })
		sequenceSQL(t, database, reset)
		low, high, commitLow := appendOutOfOrder(t, database)
		if low != old[0] || high != old[1] {
			t.Fatalf("the new log holds event %d open and %d committed, want the old log's ids %v", low, high, old)
		}
		check.await(t, fake, database, "a turn to stop once its check has read the new log")
		log.feed.Cancel()
		check.letGo()
		testwait.Returns(t, "every goroutine of the old log's generation to return", relay.running.Wait)

		horizon := relay.deps.Horizon()
		_, oldLog := horizon.ProvenLog()
		type answer struct {
			feed CommittedSubscription
			err  error
		}
		answered := make(chan answer, 1)
		go func() {
			feed, err := relay.SubscribeCommitted(t.Context(), 16)
			answered <- answer{feed, err}
		}()
		safe := testwait.Until(t, "the next start to observe the new log (the horizon it finds)", func() (int64, bool) {
			safe, seen := horizon.ProvenLog()
			return safe, seen != oldLog
		})
		if safe >= low {
			t.Fatalf("the horizon stands at event %d while event %d of the new log is open", safe, low)
		}
		commitLow()
		next := testwait.Receive(t, "the subscription made while the new log's first event was open", answered)
		if next.err != nil {
			t.Fatalf("subscribe on the new log: %v", next.err)
		}
		testcleanup.Add(t, next.feed.Cancel)
		ordered, _, head := subscribeRelay(t, relay)
		if head >= low {
			t.Fatalf("the generation on the new log starts at event %d, past event %d, which was open as it subscribed", head, low)
		}
		for _, id := range []int64{low, high} {
			if got := receiveRelayedOn(t, fake, database, ordered).Event.ID; got != id {
				t.Errorf("the ordered feed handed on event %d of the new log, want %d", got, id)
			}
		}
		log = &committedLog{relay: relay, feed: next.feed, counts: map[int64]int{}}
		log.await(t, fake, database, "of the new log", low, high)
		log.requireOnce(t, low, high)
	})
}

func TestAStartOvertakenByAResetBeginsAgainOnTheNewLog(t *testing.T) {
	t.Parallel()
	overEachReset(t, func(t *testing.T, reset string) {
		database := openEmptyLog(t)
		commitHorizonEvent(t.Context(), t, database)
		between := storetest.NewCommitBetweenReads("with ids as (")
		relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, storetest.TracedStore(t, database, between)))
		var refilled []int64
		between.Arm(func() {
			sequenceSQL(t, database, reset)
			refilled = commitHorizonEvents(t, database, 3)
		})
		ordered, _, head := subscribeRelay(t, relay)
		if !between.Fired() || head != refilled[2] {
			t.Fatalf("the start began at event %d, with the reset run during it %t; want the new log's newest of %v", head, between.Fired(), refilled)
		}
		next := commitHorizonEvent(t.Context(), t, database)
		if got := receiveRelayedOn(t, fake, database, ordered).Event.ID; got != next {
			t.Errorf("the ordered feed handed on event %d, want %d", got, next)
		}
	})
}

func hideLogIdentity(t *testing.T, database *store.Store) (show func()) {
	t.Helper()
	sequenceSQL(t, database, `alter sequence public.events_id_seq rename to hidden_events_id_seq`)
	return func() {
		t.Helper()
		sequenceSQL(t, database, `alter sequence public.hidden_events_id_seq rename to events_id_seq`)
	}
}

func TestATurnOnALogWithNoKnownIdentityHandsNothingOnAndEndsNoFeed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		atPage bool
	}{
		{"before it observes the horizon", false},
		{"between its horizon and its page", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openRelayLog(t)
			deps := newReadAheadDeps(t, database)
			page := stopBeforePage(&deps)
			relay, fake, _ := newReadAheadRelay(t, deps)
			stop := stopBeforeTurn(t, relay)
			if row.atPage {
				stop = page
			}
			reads := reportRelayReads(relay)
			ordered, _, _ := subscribeRelay(t, relay)
			log := logCommitted(t, relay)
			awaitCatchUp(t, fake, database, relay, reads)

			stop.armed.Store(true)
			id := commitHorizonEvent(t.Context(), t, database)
			stop.await(t, fake, database, "the commit's turn to stop "+row.name)
			show := hideLogIdentity(t, database)
			from := fake.Now()
			stop.letGo()
			untilOn(t, fake, database, "the turn to try its read again twice", func() bool {
				return fake.Now().Sub(from) >= 2*EventRelayRetry
			})
			log.requireNone(t, "nothing names the log it is of", id)
			select {
			case event, open := <-ordered:
				t.Fatalf("the ordered feed handed on event %d (open %t) of a log that nothing names", event.Event.ID, open)
			default:
			}

			show()
			if got := receiveRelayedOn(t, fake, database, ordered).Event.ID; got != id {
				t.Errorf("the ordered feed handed on event %d once the log has its identity again, want %d", got, id)
			}
			log.await(t, fake, database, "once the log has its identity again", id)
			log.requireOnce(t, id)
		})
	}
}

func TestAReadAheadOfALogWithNoKnownIdentityIsTriedAgain(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	ahead := stopBeforeReadAhead(&deps)
	relay, fake, _ := newReadAheadRelay(t, deps)
	relay.gapFallback = time.Hour
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	release := holdHorizon(t, database)
	ahead.armed.Store(true)
	id := commitHorizonEvent(t.Context(), t, database)
	ahead.await(t, fake, database, "a read ahead to stop before its statement")
	awaitHeldTurn(t, fake, database, reads, id)
	show := hideLogIdentity(t, database)
	from := fake.Now()
	ahead.letGo()
	untilOn(t, fake, database, "a second of new tries of the read ahead", func() bool {
		return fake.Now().Sub(from) >= time.Second
	})
	log.requireNone(t, "nothing names the log it is of", id)

	show()
	log.await(t, fake, database, "once the log has its identity again", id)
	requireOrderedBelow(t, relay, id)
	last := release()
	awaitPublished(t, fake, database, relay, last)
	log.requireOnce(t, id, last)
}

func TestAnEndedGenerationClosesTheCommittedFeedAtOnce(t *testing.T) {
	t.Parallel()
	relay, _, _ := newReadAheadRelay(t, newReadAheadDeps(t, openRelayLog(t)))
	log := logCommitted(t, relay)
	letGo := relay.HoldForTest()
	defer letGo()
	if !relay.EndHeldForTest() {
		t.Fatal("the relay runs no generation while a committed subscriber stands")
	}
	select {
	case event, open := <-log.feed.Events:
		if open {
			t.Fatalf("the feed was handed event %d, want it closed", event.ID)
		}
	default:
		t.Fatal("the feed is open once its generation ended, and waits for the relay's read to return")
	}
}

// The committed subscriber joins a running generation above whose cursor an event stands, and the
// next turn hands it that event too: the read ahead starts at the cursor.
func TestARelayReadsAheadOnlyForACommittedSubscriberAndFromTheCursor(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	reads := reportRelayReads(relay)
	subscribeRelay(t, relay)
	low, high, commitLow := appendOutOfOrder(t, database)
	awaitRelayTurn(t, fake, database, reads, "a turn that left an event above the horizon", func(read relayRead) bool {
		return read.gap != GapNone && read.safe < low
	})
	for _, name := range []string{readAheadTurnsMetric, readAheadStatementsMetric} {
		if got := readAheadCount(t, registry, name); got != 0 {
			t.Errorf("%s = %d with no committed subscriber, want 0", name, got)
		}
	}

	log := logCommitted(t, relay)
	next := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "both above the cursor the subscriber joined at", high, next)
	requireOrderedBelow(t, relay, low)
	commitLow()
	awaitPublished(t, fake, database, relay, next)
	log.requireOnce(t, low, high, next)
}

func TestAFailedReadAheadIsTriedAgainAtABoundedPaceBesideTheOrderedFeed(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	pace := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms}
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	var failing atomic.Bool
	var fake *relaytest.Clock
	failed := make(chan time.Time, 1024)
	readAhead := deps.ReadAhead
	deps.ReadAhead = func(ctx context.Context, after int64, ids []int64, limit int) ([]model.Event, string, error) {
		if failing.Load() {
			select {
			case failed <- fake.Now():
			default:
			}
			return nil, "", errors.New("the read ahead fails")
		}
		return readAhead(ctx, after, ids, limit)
	}
	relay, clock, _ := newReadAheadRelay(t, deps)
	fake = clock
	relay.gapFallback = time.Hour
	reads := reportRelayReads(relay)
	ordered, _, head := subscribeRelay(t, relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	failing.Store(true)
	low, high, commitLow := appendOutOfOrder(t, database)
	var tries []time.Time
	untilOn(t, fake, database, fmt.Sprintf("%d read aheads to fail after one commit", len(pace)+1), func() bool {
		for len(failed) > 0 && len(tries) <= len(pace) {
			tries = append(tries, <-failed)
		}
		return len(tries) > len(pace)
	})
	for index, want := range pace {
		if waited := tries[index+1].Sub(tries[index]); waited != want {
			t.Errorf("failed read ahead %d was tried again after %s, want %s", index+1, waited, want)
		}
	}
	log.requireNone(t, "each of its read aheads failed", high)
	commitLow()
	receiveRelayedThroughOn(t, fake, database, ordered, head, high)
	log.requireOnce(t, low, high)

	release := holdHorizon(t, database)
	drainRelayReads(reads)
	next := commitHorizonEvent(t.Context(), t, database)
	awaitHeldTurn(t, fake, database, reads, next)
	log.requireNone(t, "each of its read aheads failed", next)
	failing.Store(false)
	log.await(t, fake, database, "once a read ahead works again, with no other commit", next)
	last := release()
	receiveRelayedThroughOn(t, fake, database, ordered, high, last)
	log.requireOnce(t, next, last)
}

func TestACommittedSubscriberGetsTheStoredPayloadOfAnEventTheOrderedFeedHandsOn(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	readLog := deps.ReadLog
	deps.ReadLog = func(ctx context.Context, after, through int64, limit int) (page, stored []model.Event, log string, err error) {
		_, stored, log, err = readLog(ctx, after, through, limit)
		page = slices.Clone(stored)
		for index := range stored {
			page[index].Payload, stored[index].Payload = "filled in", "stored"
		}
		return page, stored, log, err
	}
	relay, fake, _ := newReadAheadRelay(t, deps)
	relay.keptLimit = -1
	ordered, _, _ := subscribeRelay(t, relay)
	log := logCommitted(t, relay)

	id := commitHorizonEvent(t.Context(), t, database)
	if got := receiveRelayedOn(t, fake, database, ordered).Event; got.ID != id || got.Payload != "filled in" {
		t.Errorf("the ordered feed handed on event %d with payload %v, want %d filled in", got.ID, got.Payload, id)
	}
	if got := testwait.Receive(t, "the committed feed's event", log.feed.Events); got.ID != id || got.Payload != "stored" {
		t.Errorf("the committed feed handed on event %d with payload %v, want %d as stored", got.ID, got.Payload, id)
	}
}

func TestTheOrderedFeedLooksAgainForAnEventProvenWhileItReadItsPage(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newRelayDeps(t, database)
	page := stopAfterPage(&deps)
	relay, _, fake := newCountedRelay(t, deps)
	turn := stopBeforeTurn(t, relay)
	reads := reportRelayReads(relay)
	ordered, _, _ := subscribeRelay(t, relay)
	awaitRelayTurn(t, fake, database, reads, "the relay's catch-up after its LISTEN", anyRelayTurn)
	proveAsAnotherReader := func(id int64) {
		t.Helper()
		if safe, err := deps.Horizon().Await(t.Context()); err != nil || safe != id {
			t.Fatalf("another reader proves the horizon at %d (%v), want %d", safe, err, id)
		}
	}
	relay.mu.Lock()
	wake := relay.generation.wake
	relay.mu.Unlock()

	turn.holdTurn(t, fake, database, relay)
	first := commitHorizonEvent(t.Context(), t, database)
	testwait.Receive(t, "the notification of the first event", wake)
	proveAsAnotherReader(first)
	older, _ := openEventWriter(t.Context(), t, database)
	insertHorizonEvent(t.Context(), t, older)
	second := commitHorizonEvent(t.Context(), t, database)
	testwait.Receive(t, "the notification of the second event", wake)
	page.armed.Store(true)
	turn.letGo()
	page.await(t, fake, database, "the ordered feed to read its page below the open write")
	if err := older.Rollback(t.Context()); err != nil {
		t.Fatalf("roll the older write back: %v", err)
	}
	proveAsAnotherReader(second)
	page.letGo()

	const what = "the relay's timer for the event above its page"
	at := fake.AwaitOneTimer(t, what)
	if wait := at.Sub(fake.Now()); wait != 10*time.Millisecond {
		t.Errorf("the ordered feed looks again in %s, want 10ms", wait)
	}
	fake.MoveTo(t, what, at)
	for _, want := range []int64{first, second} {
		if got := receiveRelayedOn(t, fake, database, ordered).Event.ID; got != want {
			t.Errorf("the ordered feed handed on event %d, want %d", got, want)
		}
	}
}

func TestTheReadAheadsTimeIsNotInTheRelaysReadTime(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	logged := &storetest.LockedLog{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	deps.Log = func() *slog.Logger { return logger }
	stop := stopBeforeReadAhead(&deps)
	relay, fake, _ := newReadAheadRelay(t, deps)
	relay.lagEvery = time.Nanosecond
	relay.gapFallback = time.Second
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	stop.armed.Store(true)
	low, high, _ := appendOutOfOrder(t, database)
	stop.await(t, fake, database, "a read ahead to begin")
	awaitHeldTurn(t, fake, database, reads, low)
	fake.Advance(100 * time.Millisecond)
	stop.letGo()
	log.await(t, fake, database, "from a read ahead that took 100 ms", high)
	waitForRelayLine(t, logged, 0, fmt.Sprintf("the lag line of the turn that saw event %d", high), func(line relayLagLine) bool {
		return line.newest >= high
	})
	for _, line := range relayLagLines(logged) {
		if line.readMs != 0 {
			t.Errorf("a turn logged read_ms=%d, want 0: the ordered read took no time on this clock", line.readMs)
		}
	}
}

func TestTheLastSubscriberOfEitherFeedEndsTheGeneration(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	_, cancelOrdered, _ := subscribeRelay(t, relay)
	log := logCommitted(t, relay)
	cancelOrdered()
	log.await(t, fake, database, "with the ordered subscriber gone", commitHorizonEvent(t.Context(), t, database))

	ordered, cancelOrdered, head := subscribeRelay(t, relay)
	log.feed.Cancel()
	receiveRelayedThroughOn(t, fake, database, ordered, head, commitHorizonEvent(t.Context(), t, database))
	cancelOrdered()
	testwait.Returns(t, "every goroutine of the relay to return after its last subscriber, an ordered one, left", relay.running.Wait)

	logCommitted(t, relay).feed.Cancel()
	testwait.Returns(t, "every goroutine of the relay to return after its last subscriber, a committed one, left", relay.running.Wait)
	if relay.StateForTest().Running {
		t.Error("the relay runs a generation with no subscriber left")
	}
}

func TestAFullCommittedSubscriberIsClosedAndTheNextStartsAtTheCursor(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	full, err := relay.SubscribeCommitted(testwait.Context(t), 1)
	if err != nil {
		t.Fatalf("subscribe with a buffer of one event: %v", err)
	}
	testcleanup.Add(t, full.Cancel)
	log := logCommitted(t, relay)

	release := holdHorizon(t, database)
	ids := commitHorizonEvents(t, database, 3)
	log.await(t, fake, database, "more than the other subscriber's buffer holds", ids...)
	if event, open := <-full.Events; !open || event.ID != ids[0] {
		t.Fatalf("the full subscriber was handed event %d (open %t), want %d", event.ID, open, ids[0])
	}
	if event, open := <-full.Events; open {
		t.Fatalf("the full subscriber was handed event %d past its buffer, want its feed closed", event.ID)
	}
	select {
	case <-full.Ended:
		t.Fatal("an overflow ended the generation")
	default:
	}

	log.feed.Cancel()
	again := logCommitted(t, relay)
	full.Cancel()
	last := release()
	again.await(t, fake, database, "from the cursor on", append(ids, last)...)
	awaitPublished(t, fake, database, relay, last)
	again.requireOnce(t, append(ids, last)...)
}

func TestAShutdownClosesTheCommittedFeed(t *testing.T) {
	t.Parallel()
	deps := newReadAheadDeps(t, openRelayLog(t))
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	relay := NewEventStreamRelay(deps, lifetime)
	relay.clock = relaytest.NewClock()
	log := logCommitted(t, relay)

	stop()
	testwait.Returns(t, "every goroutine of the relay to return after its lifetime ended", relay.Wait)
	select {
	case event, open := <-log.feed.Events:
		if open {
			t.Fatalf("the feed was handed event %d, want it closed", event.ID)
		}
	default:
		t.Fatal("the feed is open after the relay's lifetime ended")
	}
	select {
	case <-log.feed.Ended:
	default:
		t.Error("the feed closed at the shutdown with its generation not ended, which reads as an overflow")
	}
	if _, err := relay.SubscribeCommitted(testwait.Context(t), 1); !errors.Is(err, deps.ShuttingDown) {
		t.Errorf("a subscription after the shutdown answered %v, want %v", err, deps.ShuttingDown)
	}
}

func TestAReadAheadInFlightIsNotHandedToTheNextFirstSubscriber(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	stop := stopAfterReadAhead(&deps)
	relay, fake, registry := newReadAheadRelay(t, deps)
	relay.gapLimit = 1
	reads := reportRelayReads(relay)
	subscribeRelay(t, relay)
	first := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)

	release := holdHorizon(t, database)
	sequenceSQL(t, database, `select nextval('public.events_id_seq') from generate_series(1, 2)`)
	stop.armed.Store(true)
	before := commitHorizonEvent(t.Context(), t, database)
	stop.await(t, fake, database, fmt.Sprintf("a read ahead that found event %d", before))
	first.feed.Cancel()
	second := logCommitted(t, relay)
	stop.letGo()
	after := commitHorizonEvent(t.Context(), t, database)
	second.await(t, fake, database, "from the cursor on", before, after)
	last := release()
	awaitPublished(t, fake, database, relay, last)
	second.requireOnce(t, before, after, last)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Errorf("%d gaps dropped, want the 1 of the second subscriber's own read: the first's is not handed on", got)
	}
}

func TestAGapRereadReadsNothingAheadAndForgetsWhatTheHorizonPassed(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	awaitCatchUp(t, fake, database, relay, reads)
	open, _ := openEventWriter(t.Context(), t, database)
	low := insertHorizonEvent(t.Context(), t, open)
	high := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, database, "above a write that rolls back", high)
	awaitHeldTurn(t, fake, database, reads, low)
	awaitReadAhead(t, relay)
	statements := readAheadCount(t, registry, readAheadStatementsMetric)

	if err := open.Rollback(t.Context()); err != nil {
		t.Fatalf("roll the write of event %d back: %v", low, err)
	}
	const what = "the relay's gap re-read timer"
	fake.MoveTo(t, what, fake.AwaitOneTimer(t, what))
	testwait.Until(t, fmt.Sprintf("the gap re-read to move the horizon to event %d", high), func() (relayRead, bool) {
		select {
		case read := <-reads:
			return read, read.safe >= high
		default:
			return relayRead{}, false
		}
	})
	awaitReadAhead(t, relay)
	if got := readAheadCount(t, registry, readAheadStatementsMetric); got != statements {
		t.Errorf("the gap re-read sent %d read-ahead statements, want none", got-statements)
	}
	relay.mu.Lock()
	kept := *relay.generation.ahead
	relay.mu.Unlock()
	if kept.through < high || len(kept.gaps) != 0 || len(kept.kept) != 0 {
		t.Errorf("the read ahead keeps %+v once the horizon passed %d, want nothing at or below it", kept, high)
	}
	log.requireOnce(t, high)
}

func TestTheReadAheadKeepsNoMoreThanItsLimits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		start    readAheadState
		found    []int64
		gapLimit int
		kept     int
		want     readAheadState
		taken    []int64
		dropped  int64
	}{
		{
			"a long run of missing ids keeps its newest", readAheadState{through: 10}, []int64{20}, 3, 100,
			readAheadState{through: 20, gaps: []int64{17, 18, 19}, kept: []int64{20}}, []int64{20}, 6,
		},
		{
			"new gaps drop the oldest one", readAheadState{through: 10, gaps: []int64{4, 9}}, []int64{11, 13}, 2, 100,
			readAheadState{through: 13, gaps: []int64{9, 12}, kept: []int64{11, 13}}, []int64{11, 13}, 1,
		},
		{
			"gaps inside their own limit all stay", readAheadState{through: 10}, []int64{13}, 5, 100,
			readAheadState{through: 13, gaps: []int64{11, 12}, kept: []int64{13}}, []int64{13}, 0,
		},
		{
			"a found gap joins the ids in order", readAheadState{through: 10, gaps: []int64{4, 6}, kept: []int64{5, 10}}, []int64{4, 11}, 5, 100,
			readAheadState{through: 11, gaps: []int64{6}, kept: []int64{4, 5, 10, 11}}, []int64{4, 11}, 0,
		},
		{
			"an id the ordered feed passed during the read is not taken", readAheadState{through: 12, gaps: []int64{9}}, []int64{9, 11, 13}, 5, 100,
			readAheadState{through: 13, kept: []int64{9, 13}}, []int64{9, 13}, 0,
		},
		{
			"an id and its new gaps fill the limit", readAheadState{through: 10, kept: []int64{10}}, []int64{13}, 5, 4,
			readAheadState{through: 13, gaps: []int64{11, 12}, kept: []int64{10, 13}}, []int64{13}, 0,
		},
		{
			"an id whose new gaps pass the limit stays with those above it", readAheadState{through: 10, gaps: []int64{4}, kept: []int64{10}}, []int64{4, 11, 14, 15}, 5, 5,
			readAheadState{through: 11, kept: []int64{4, 10, 11}}, []int64{4, 11}, 0,
		},
		{
			"gaps past their own limit do not count against the other", readAheadState{through: 10, gaps: []int64{9}}, []int64{20}, 2, 3,
			readAheadState{through: 20, gaps: []int64{18, 19}, kept: []int64{20}}, []int64{20}, 8,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			found := make([]model.Event, len(row.found))
			for index, id := range row.found {
				found[index].ID = id
			}
			state := row.start
			took, dropped := state.take(found, row.gapLimit, row.kept)
			if state.through != row.want.through || !slices.Equal(state.gaps, row.want.gaps) || !slices.Equal(state.kept, row.want.kept) {
				t.Errorf("the read ahead keeps %+v, want %+v", state, row.want)
			}
			taken := make([]int64, len(took))
			for index, event := range took {
				taken[index] = event.ID
			}
			if !slices.Equal(taken, row.taken) || dropped != row.dropped {
				t.Errorf("took %v and dropped %d gaps, want %v and %d", taken, dropped, row.taken, row.dropped)
			}
		})
	}
}

func TestAThousandFilledGapsJoinTheIdsKeptInOrder(t *testing.T) {
	t.Parallel()
	state := readAheadState{through: readAheadKeptLimit}
	var all []int64
	var filled []model.Event
	for id := int64(1); id <= readAheadKeptLimit; id++ {
		all = append(all, id)
		if id%10 == 0 {
			state.gaps = append(state.gaps, id)
			filled = append(filled, model.Event{ID: id})
		} else {
			state.kept = append(state.kept, id)
		}
	}
	taken, dropped := state.take(filled, readAheadGapLimit, readAheadKeptLimit)
	if len(taken) != len(filled) || dropped != 0 || len(state.gaps) != 0 {
		t.Errorf("%d of %d filled gaps taken, %d dropped, %d left open, want all taken", len(taken), len(filled), dropped, len(state.gaps))
	}
	if !slices.Equal(state.kept, all) {
		t.Errorf("the %d ids kept are not the %d in order", len(state.kept), len(all))
	}
}

func TestAShutdownEndsAStartUnderWayAndWaitsForIt(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	_, commitOpen := openHorizonEvent(t, database)
	commitHorizonEvent(t.Context(), t, database)
	deps := newReadAheadDeps(t, database)
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	relay := NewEventStreamRelay(deps, lifetime)
	relay.clock = relaytest.NewClock()
	answered := make(chan error, 1)
	go func() {
		_, err := relay.SubscribeCommitted(t.Context(), 1)
		answered <- err
	}()
	testwait.Until(t, "a start to read the log and wait for the horizon", func() (RelayStateForTest, bool) {
		state := relay.StateForTest()
		return state, state.Starting && state.StartsRead == 1
	})
	over, cancel := context.WithCancel(t.Context())
	cancel()
	if err := relay.running.WaitContext(over); err == nil {
		t.Error("the relay counts no work while a start is under way, so Wait would not wait for it")
	}

	stop()
	testwait.Returns(t, "the relay's wait to return after its lifetime ended during a start", relay.Wait)
	if err := testwait.Receive(t, "the answer of the subscription whose start was under way", answered); !errors.Is(err, deps.ShuttingDown) {
		t.Errorf("the subscription whose start was under way answered %v, want %v", err, deps.ShuttingDown)
	}
	// PostgreSQL ends the open write once it has sat idle long enough, and that would end the start too.
	commitOpen()
}
