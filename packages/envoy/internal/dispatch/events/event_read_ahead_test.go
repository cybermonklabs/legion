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
	deps.ReadAhead = func(ctx context.Context, after int64, gaps []int64, limit int) ([]model.Event, error) {
		rows, err := database.Pool.Query(ctx, `
			(select e.id, e.type, e.created_at from events e where e.id > $1 order by e.id limit $2)
			union all
			select e.id, e.type, e.created_at from events e where e.id = any($3::bigint[])
			order by id
		`, after, limit, gaps)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
			var event model.Event
			err := row.Scan(&event.ID, &event.Type, &event.CreatedAt)
			return event, err
		})
	}
	return deps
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
	feed, err := relay.SubscribeCommitted(testwait.Context(t), 1024)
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

func (log *committedLog) await(t *testing.T, fake *relaytest.Clock, what string, ids ...int64) {
	t.Helper()
	untilOn(t, fake, fmt.Sprintf("the committed events %v, %s", ids, what), func() bool {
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

func awaitRelayTurn(t *testing.T, fake *relaytest.Clock, reads <-chan relayRead, what string, holds func(relayRead) bool) {
	t.Helper()
	untilOn(t, fake, what, func() bool {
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

func awaitPublished(t *testing.T, fake *relaytest.Clock, relay *EventStreamRelay, id int64) {
	t.Helper()
	untilOn(t, fake, fmt.Sprintf("the ordered feed to publish through event %d", id), func() bool {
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
	tx, _ := openEventWriter(t.Context(), t, database)
	ids := make([]int64, count)
	for index := range ids {
		ids[index] = insertHorizonEvent(t.Context(), t, tx)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit %d events: %v", count, err)
	}
	return ids
}

func holdHorizon(t *testing.T, database *store.Store) (release func() int64) {
	t.Helper()
	holder, _ := openEventWriter(t.Context(), t, database)
	if _, err := holder.Exec(t.Context(), `lock table events in row exclusive mode`); err != nil {
		t.Fatalf("hold the horizon back: %v", err)
	}
	return func() int64 {
		t.Helper()
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatalf("let the horizon go: %v", err)
		}
		return commitHorizonEvent(t.Context(), t, database)
	}
}

func TestACommittedEventComesWhileAnOlderWriteStaysOpen(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)

	low, high, commitLow := appendOutOfOrder(t, database)
	log.await(t, fake, "while an older write is open", high)
	requireOrderedBelow(t, relay, low)

	commitLow()
	log.await(t, fake, "once the older write commits", low)
	awaitPublished(t, fake, relay, high)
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
	log.await(t, fake, "of one commit larger than a page", ids...)
	requireOrderedBelow(t, relay, ids[0])

	last := release()
	awaitPublished(t, fake, relay, last)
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
	awaitRelayTurn(t, fake, reads, "the relay's catch-up after its LISTEN", anyRelayTurn)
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
	log.await(t, fake, "above one open write", ids...)
	requireRise("after three pages read ahead", map[string]int64{
		readAheadTurnsMetric: 3, readAheadStatementsMetric: 3, readAheadRowsMetric: 8, readAheadEventsMetric: 8,
		orderedEventsMetric: 0, readAheadGapsDroppedMetric: 0, readAheadHeldMetric: 0,
	})

	commitLow()
	awaitPublished(t, fake, relay, ids[len(ids)-1])
	log.requireOnce(t, append(ids, low)...)
	requireRise("once the ordered feed passed them", map[string]int64{readAheadEventsMetric: 8, orderedEventsMetric: 1})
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
			log.await(t, fake, "while three writes are open", id)
		}
	}
	commitHigh()
	for _, log := range logs {
		log.await(t, fake, "the newest open write, whose gap the limit keeps", high)
	}
	commitLow()
	if err := rolledBack.Rollback(t.Context()); err != nil {
		t.Fatalf("roll the write of event %d back: %v", never, err)
	}
	last := commitHorizonEvent(t.Context(), t, database)
	awaitPublished(t, fake, relay, last)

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
	log.await(t, fake, "above two open writes", above)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Fatalf("%d gaps dropped after two opened past a limit of 1, want 1", got)
	}

	commitHigh()
	log.await(t, fake, "the kept gap's, as it commits", high)
	commitLow()
	fence := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, "after the dropped gap's write", fence)
	log.requireNone(t, "its gap was dropped and the horizon stands below it", low)
	requireOrderedBelow(t, relay, low)

	last := release()
	awaitPublished(t, fake, relay, last)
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
	log.await(t, fake, "above two open writes", above)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1 {
		t.Fatalf("%d gaps dropped after two opened past a limit of 1, want 1", got)
	}
	commitHigh()
	commitLow()
	fence := commitHorizonEvent(t.Context(), t, database)
	awaitPublished(t, fake, relay, fence)
	log.requireOnce(t, low, high, above, fence)

	relay.SetOpenGapLimitForTest(0)
	release := holdHorizon(t, database)
	sequenceSQL(t, database, `select nextval('public.events_id_seq') from generate_series(1, $1::int)`, readAheadGapLimit+3)
	next := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, "above three more missing ids than production's limit", next)
	requireOrderedBelow(t, relay, next)
	if got := readAheadCount(t, registry, readAheadGapsDroppedMetric); got != 1+3 {
		t.Errorf("%d gaps dropped once three opened past production's limit, want 4", got)
	}
	last := release()
	awaitPublished(t, fake, relay, last)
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
	log := logCommitted(t, relay)

	release := holdHorizon(t, database)
	ids := commitHorizonEvents(t, database, 5)
	log.await(t, fake, "the three the limit leaves room for", ids[:3]...)
	log.requireNone(t, "the limit leaves room for three", ids[3:]...)
	requireOrderedBelow(t, relay, ids[0])
	if got := readAheadCount(t, registry, readAheadHeldMetric); got != 1 {
		t.Errorf("the limit cut %d turns short, want 1", got)
	}

	last := release()
	awaitPublished(t, fake, relay, last)
	log.requireOnce(t, append(ids, last)...)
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
	log.await(t, fake, "above the open write", first)
	pair := commitHorizonEvents(t, database, 2)
	log.await(t, fake, "the one the limit leaves room for", pair[0])
	log.requireNone(t, "two ids and one gap fill the limit of 3", pair[1])

	commitOpen()
	log.await(t, fake, "the open write's, as it commits", open)
	log.requireNone(t, "a gap that is found stays in the count as an id", pair[1])
	requireOrderedBelow(t, relay, open)

	last := release()
	awaitPublished(t, fake, relay, last)
	log.requireOnce(t, open, first, pair[0], pair[1], last)
}

func TestTheReadAheadReadsOnlyTheRowsAboveItsMarkAndItsOpenGaps(t *testing.T) {
	t.Parallel()
	const commits = 10
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)

	openHorizonEvent(t, database)
	for range commits {
		log.await(t, fake, "while a write is open", commitHorizonEvent(t.Context(), t, database))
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
	log.await(t, fake, "while the horizon is held", ownerless, owned)
	requireOrderedBelow(t, relay, ownerless)

	last := release()
	awaitPublished(t, fake, relay, last)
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
	log.await(t, fake, "while an older write is open", high)
	commitLow()
	last := commitHorizonEvent(t.Context(), t, database)
	for index, id := range []int64{low, high, last} {
		got, want := receiveRelayedOn(t, fake, beside), receiveRelayedOn(t, plainFake, alone)
		if got.Event.ID != id || want.Event.ID != id || string(got.Encoded) != string(want.Encoded) {
			t.Errorf("event %d of the ordered feed is %s beside a committed subscriber and %s without one, want event %d on both",
				index+1, got.Encoded, want.Encoded, id)
		}
	}
}

func TestALogResetStartsTheReadAheadAgainFromTheNewCursor(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, _ := newReadAheadRelay(t, newReadAheadDeps(t, database))
	log := logCommitted(t, relay)
	release := holdHorizon(t, database)
	log.await(t, fake, "of the old log, while the horizon is held", commitHorizonEvents(t, database, 5)...)
	old := release()
	log.await(t, fake, "the old log's newest", old)

	resetEventLog(t.Context(), t, database)
	commitHorizonEvent(t.Context(), t, database)
	untilOn(t, fake, "the feed of committed events to close after the reset", func() bool {
		for {
			select {
			case _, open := <-log.feed.Events:
				if !open {
					return true
				}
			default:
				return false
			}
		}
	})
	select {
	case <-log.feed.Ended:
	default:
		t.Error("the feed closed at the reset with its generation not ended, which reads as an overflow")
	}

	log = logCommitted(t, relay)
	release = holdHorizon(t, database)
	next := commitHorizonEvent(t.Context(), t, database)
	if next >= old {
		t.Fatalf("event %d of the new log is not below the old log's %d, so this test proves nothing", next, old)
	}
	log.await(t, fake, "of the new log, while the horizon is held", next)
	last := release()
	awaitPublished(t, fake, relay, last)
	log.requireOnce(t, next, last)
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
	awaitRelayTurn(t, fake, reads, "a turn that left an event above the horizon", func(read relayRead) bool {
		return read.gap != GapNone && read.safe < low
	})
	for _, name := range []string{readAheadTurnsMetric, readAheadStatementsMetric} {
		if got := readAheadCount(t, registry, name); got != 0 {
			t.Errorf("%s = %d with no committed subscriber, want 0", name, got)
		}
	}

	log := logCommitted(t, relay)
	next := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, "both above the cursor the subscriber joined at", high, next)
	requireOrderedBelow(t, relay, low)
	commitLow()
	awaitPublished(t, fake, relay, next)
	log.requireOnce(t, low, high, next)
}

func TestAFailedReadAheadNeitherHoldsNorRepeatsTheOrderedFeed(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	var failing atomic.Bool
	var failed atomic.Int32
	readAhead := deps.ReadAhead
	deps.ReadAhead = func(ctx context.Context, after int64, gaps []int64, limit int) ([]model.Event, error) {
		if failing.Load() {
			failed.Add(1)
			return nil, errors.New("the read ahead fails")
		}
		return readAhead(ctx, after, gaps, limit)
	}
	relay, fake, _ := newReadAheadRelay(t, deps)
	reads := reportRelayReads(relay)
	ordered, _, head := subscribeRelay(t, relay)
	log := logCommitted(t, relay)
	awaitRelayTurn(t, fake, reads, "the relay's catch-up after its LISTEN", anyRelayTurn)

	failing.Store(true)
	low, high, commitLow := appendOutOfOrder(t, database)
	awaitRelayTurn(t, fake, reads, "a turn after the one whose read ahead failed", func(read relayRead) bool {
		return read.gap == GapHeld && read.safe < low
	})
	if got := failed.Load(); got != 1 {
		t.Fatalf("one commit had %d read aheads fail, want 1: a failed one waits for the next notification", got)
	}
	log.requireNone(t, "its read ahead failed", high)
	commitLow()
	receiveRelayedThroughOn(t, fake, ordered, head, high)
	log.requireOnce(t, low, high)

	failing.Store(false)
	release := holdHorizon(t, database)
	next := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, "once a read ahead works again", next)
	last := release()
	receiveRelayedThroughOn(t, fake, ordered, high, last)
	log.requireOnce(t, next, last)
}

func TestTheReadAheadsTimeIsNotInTheRelaysReadTime(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newReadAheadDeps(t, database)
	logged := &storetest.LockedLog{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	deps.Log = func() *slog.Logger { return logger }
	var clock *relaytest.Clock
	readAhead := deps.ReadAhead
	deps.ReadAhead = func(ctx context.Context, after int64, gaps []int64, limit int) ([]model.Event, error) {
		clock.Advance(100 * time.Millisecond)
		return readAhead(ctx, after, gaps, limit)
	}
	relay, fake, _ := newReadAheadRelay(t, deps)
	clock = fake
	relay.lagEvery = time.Nanosecond
	log := logCommitted(t, relay)

	_, high, _ := appendOutOfOrder(t, database)
	log.await(t, fake, "from a read ahead that took 100 ms", high)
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
	log.await(t, fake, "with the ordered subscriber gone", commitHorizonEvent(t.Context(), t, database))

	ordered, cancelOrdered, head := subscribeRelay(t, relay)
	log.feed.Cancel()
	receiveRelayedThroughOn(t, fake, ordered, head, commitHorizonEvent(t.Context(), t, database))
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
	log.await(t, fake, "more than the other subscriber's buffer holds", ids...)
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
	again.await(t, fake, "from the cursor on", append(ids, last)...)
	awaitPublished(t, fake, relay, last)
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
	var hold atomic.Bool
	read, resume := make(chan struct{}), make(chan struct{})
	readAhead := deps.ReadAhead
	deps.ReadAhead = func(ctx context.Context, after int64, gaps []int64, limit int) ([]model.Event, error) {
		found, err := readAhead(ctx, after, gaps, limit)
		if hold.CompareAndSwap(true, false) {
			close(read)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
		return found, err
	}
	relay, fake, _ := newReadAheadRelay(t, deps)
	reads := reportRelayReads(relay)
	subscribeRelay(t, relay)
	first := logCommitted(t, relay)
	awaitRelayTurn(t, fake, reads, "the relay's catch-up after its LISTEN", anyRelayTurn)

	release := holdHorizon(t, database)
	hold.Store(true)
	before := commitHorizonEvent(t.Context(), t, database)
	untilOn(t, fake, fmt.Sprintf("a read ahead that found event %d", before), func() bool {
		select {
		case <-read:
			return true
		default:
			return false
		}
	})
	first.feed.Cancel()
	second := logCommitted(t, relay)
	close(resume)
	after := commitHorizonEvent(t.Context(), t, database)
	second.await(t, fake, "from the cursor on", before, after)
	last := release()
	awaitPublished(t, fake, relay, last)
	second.requireOnce(t, before, after, last)
}

func TestAGapRereadReadsNothingAheadAndForgetsWhatTheHorizonPassed(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, fake, registry := newReadAheadRelay(t, newReadAheadDeps(t, database))
	reads := reportRelayReads(relay)
	log := logCommitted(t, relay)
	open, _ := openEventWriter(t.Context(), t, database)
	low := insertHorizonEvent(t.Context(), t, open)
	high := commitHorizonEvent(t.Context(), t, database)
	log.await(t, fake, "above a write that rolls back", high)
	awaitRelayTurn(t, fake, reads, "a turn that left the gap held", func(read relayRead) bool {
		return read.gap == GapHeld && read.safe < low
	})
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
		name                string
		start               readAheadState
		found               []int64
		gapLimit, keptLimit int
		want                readAheadState
		above               int
		dropped             int64
	}{
		{
			"a long run of missing ids keeps its newest", readAheadState{through: 10}, []int64{20}, 3, 100,
			readAheadState{through: 20, gaps: []int64{17, 18, 19}, kept: []int64{20}}, 1, 6,
		},
		{
			"new gaps drop the oldest one", readAheadState{through: 10, gaps: []int64{4, 9}}, []int64{11, 13}, 2, 100,
			readAheadState{through: 13, gaps: []int64{9, 12}, kept: []int64{11, 13}}, 2, 1,
		},
		{
			"new gaps stay inside the limit of ids and gaps together", readAheadState{through: 10}, []int64{13}, 5, 2,
			readAheadState{through: 13, gaps: []int64{12}, kept: []int64{13}}, 1, 1,
		},
		{
			"a found gap joins the ids in order", readAheadState{through: 10, gaps: []int64{4, 6}, kept: []int64{5, 10}}, []int64{4, 11}, 5, 5,
			readAheadState{through: 11, gaps: []int64{6}, kept: []int64{4, 5, 10, 11}}, 1, 0,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			found := make([]model.Event, len(row.found))
			for index, id := range row.found {
				found[index].ID = id
			}
			state := row.start
			above, dropped := state.take(found, row.gapLimit, row.keptLimit)
			if state.through != row.want.through || !slices.Equal(state.gaps, row.want.gaps) || !slices.Equal(state.kept, row.want.kept) {
				t.Errorf("the read ahead keeps %+v, want %+v", state, row.want)
			}
			if above != row.above || dropped != row.dropped {
				t.Errorf("%d rows were new and %d gaps dropped, want %d and %d", above, dropped, row.above, row.dropped)
			}
		})
	}
}
