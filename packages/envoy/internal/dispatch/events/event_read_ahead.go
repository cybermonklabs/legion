package events

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const (
	readAheadGapLimit  = 1_000
	readAheadKeptLimit = 10_000
	readAheadTimeout   = 500 * time.Millisecond
)

var readAheadRetry = retry.Backoff{Base: eventRelayGapMin, Cap: eventRelayGapMax}

const (
	readAheadTurnsMetric       = "envoy_dispatch_list_read_ahead_turns_total"
	readAheadStatementsMetric  = "envoy_dispatch_list_read_ahead_statements_total"
	readAheadRowsMetric        = "envoy_dispatch_list_rows_read_ahead_total"
	readAheadEventsMetric      = "envoy_dispatch_list_marks_ahead_total"
	orderedEventsMetric        = "envoy_dispatch_list_marks_ordered_total"
	readAheadGapsDroppedMetric = "envoy_dispatch_list_gaps_dropped_total"
	readAheadHeldMetric        = "envoy_dispatch_list_read_ahead_held_total"
	readAheadTimeoutsMetric    = "envoy_dispatch_list_read_ahead_timeouts_total"
)

// CommittedSubscription is one consumer's feed of events as they commit.
// Events carries each event that commits after the subscription was made, in no order and at most
// once, and can carry one that committed before. The consumers share each event and change none.
// Events closes when the consumer falls its buffer behind, with Ended still open, and when the
// relay's generation ends, with Ended closed first. After either, events may be missing: subscribe
// again, then read what they would have told. Cancel is due after a close too.
type CommittedSubscription struct {
	Events <-chan model.Event
	Ended  <-chan struct{}
	Cancel func()
}

// SubscribeCommitted answers a feed with room for buffer events that does not wait for the safe
// horizon. Where no generation runs it starts one, and that start waits for the horizon as
// Subscribe's does.
// Where no other subscriber of this kind stands, the feed starts at the relay's cursor. A read ahead
// that began before is then dropped, not handed on: the relay has no record of it for the new feed,
// so a later read would hand the same events on again.
// Each event carries the payload its writer stored, so a consumer reads what the ordered feed takes
// from other rows, such as the deletion of a post whose body the event still holds, from those rows.
// The feed checks no reader. Before a person sees anything of an event, the consumer checks that this
// person may see the event and each project that its references name. The access by which a person
// may see a recorded plan also decides what that person sees of it. The stored payload also holds
// fields for the server alone, such as result_sources, event_projects and each reference's project:
// pass no payload on, and send a page only what the API's EncodeLiveEvent makes of the event.
// A reset of the log, or a statement that rewrites its table into a new file, ends the subscription
// at the relay's next look at the log. A reset that leaves the log empty notifies nobody: the
// process's LogWaker brings that look about, and without one the subscription stands until the next
// commit.
func (r *EventStreamRelay) SubscribeCommitted(ctx context.Context, buffer int) (CommittedSubscription, error) {
	var subscription CommittedSubscription
	err := r.join(ctx, func(g *relayGeneration) {
		if g.committed.SubscriberCount() == 0 {
			g.ahead = &readAheadState{through: g.cursor}
		}
		feed, unsubscribe := g.committed.Subscribe(buffer)
		subscription = CommittedSubscription{Events: feed, Ended: g.ended, Cancel: r.countLocked(g, unsubscribe)}
	})
	return subscription, err
}

type readAheadState struct {
	through int64
	gaps    []int64
	kept    []int64
	owed    bool

	readAt   int64
	deferred bool
}

func (a *readAheadState) hasNewRoom(cursor int64) bool { return a.deferred && cursor > a.readAt }

func (a *readAheadState) pass(through int64) {
	a.through = max(a.through, through)
	a.gaps = idsAbove(a.gaps, through)
	a.kept = idsAbove(a.kept, through)
}

func idsAbove(ids []int64, through int64) []int64 {
	at, _ := slices.BinarySearch(ids, through+1)
	return slices.Delete(ids, 0, at)
}

func (a *readAheadState) has(id int64) bool {
	_, kept := slices.BinarySearch(a.kept, id)
	return kept
}

func (a *readAheadState) take(found []model.Event, gapLimit, keptLimit int) (taken []model.Event, dropped int64) {
	gaps, kept := a.gaps, a.kept
	a.gaps, a.kept = make([]int64, 0, len(gaps)), make([]int64, 0, len(kept)+len(found))
	for _, event := range found {
		a.gaps, gaps = moveBelow(a.gaps, gaps, event.ID)
		a.kept, kept = moveBelow(a.kept, kept, event.ID)
		switch {
		case event.ID > a.through:
			missing := event.ID - a.through - 1
			opened := min(missing, int64(gapLimit))
			if len(a.kept)+1+min(len(a.gaps)+int(opened), gapLimit) > keptLimit {
				return taken, dropped
			}
			for id := event.ID - opened; id < event.ID; id++ {
				a.gaps = append(a.gaps, id)
			}
			dropped += missing - opened + a.trimGaps(gapLimit)
			a.through = event.ID
		case len(gaps) > 0 && gaps[0] == event.ID:
			gaps = gaps[1:]
		default:
			continue
		}
		a.kept = append(a.kept, event.ID)
		taken = append(taken, event)
	}
	a.gaps = append(a.gaps, gaps...)
	a.kept = append(a.kept, kept...)
	return taken, dropped
}

func moveBelow(to, from []int64, id int64) (moved, rest []int64) {
	at, _ := slices.BinarySearch(from, id)
	return append(to, from[:at]...), from[at:]
}

func (a *readAheadState) trimGaps(limit int) (dropped int64) {
	over := max(0, len(a.gaps)-limit)
	a.gaps = a.gaps[over:]
	return int64(over)
}

func (r *EventStreamRelay) readAhead(ctx context.Context, g *relayGeneration, woken bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g.committed.SubscriberCount() == 0 {
		g.ahead = nil
		return
	}
	g.ahead.pass(g.cursor)
	g.ahead.owed = g.ahead.owed || woken || g.ahead.hasNewRoom(g.cursor)
	if g.ahead.owed && !r.readingAhead {
		r.readingAhead = r.running.Go(func() { r.readAheadWhileOwed(ctx, g) })
	}
}

func (r *EventStreamRelay) readAheadWhileOwed(ctx context.Context, g *relayGeneration) {
	timers := cmp.Or[clock.Clock](r.clock, clock.Real())
	var wait time.Duration
	r.mu.Lock()
	defer r.mu.Unlock()
	for ctx.Err() == nil && g.committed.SubscriberCount() > 0 && g.ahead.owed {
		if leavesAConnection(r.deps.Pool) && r.readPageAheadLocked(ctx, g, timers) {
			wait = 0
			continue
		}
		wait = readAheadRetry.Next(wait)
		r.mu.Unlock()
		_ = timers.Sleep(ctx, wait)
		r.mu.Lock()
	}
	r.readingAhead = false
}

func leavesAConnection(pool *store.Pool) bool {
	stat := pool.Stat()
	return stat.MaxConns()-stat.AcquiredConns()-stat.ConstructingConns() > 1
}

func (r *EventStreamRelay) readPageAheadLocked(ctx context.Context, g *relayGeneration, timers clock.Clock) (answered bool) {
	ahead, keptLimit := g.ahead, cmp.Or(r.keptLimit, readAheadKeptLimit)
	ahead.owed, ahead.deferred, ahead.readAt = false, false, g.cursor
	ahead.pass(g.cursor)
	r.counts.turns.Inc()
	room := max(0, min(r.deps.PageLimit, keptLimit-len(ahead.kept)-len(ahead.gaps)))
	if room == 0 && len(ahead.gaps) == 0 {
		ahead.deferred = true
		r.counts.held.Inc()
		return true
	}
	r.counts.statements.Inc()
	after, gaps := ahead.through, slices.Clone(ahead.gaps)

	r.mu.Unlock()
	readCtx, cancel := timers.WithTimeout(poolguard.WithTransactionTracking(ctx), readAheadTimeout)
	found, log, err := r.deps.ReadAhead(readCtx, after, gaps, room)
	if err == nil {
		err = knownEventLog(log)
	}
	late := errors.Is(cmp.Or(err, readCtx.Err()), context.DeadlineExceeded)
	cancel()
	if err != nil && !late && ctx.Err() == nil {
		slog.Warn("dispatch: the event stream relay could not read ahead of the event log's safe horizon; retrying", "error", err)
	}
	r.mu.Lock()

	if late {
		r.counts.timeouts.Inc()
	}
	if late || err != nil {
		ahead.owed = true
		return false
	}
	if log != g.log {
		r.endResetLocked(g)
		return true
	}
	if g.ahead != ahead {
		return true
	}
	r.counts.rows.Add(int64(len(found)))
	ahead.pass(g.cursor)
	taken, dropped := ahead.take(found, cmp.Or(r.gapLimit, readAheadGapLimit), keptLimit)
	switch above := rowsAbove(found, after); {
	case above == r.deps.PageLimit && found[len(found)-1].ID <= ahead.through:
		ahead.owed = true
	case above == room, above > 0 && found[len(found)-1].ID > ahead.through:
		ahead.deferred = true
		ahead.owed = ahead.owed || ahead.hasNewRoom(g.cursor)
		r.counts.held.Inc()
	}
	r.counts.gapsDropped.Add(dropped)
	for _, event := range taken {
		if g.committed.SubscriberCount() == 0 {
			break
		}
		r.counts.ahead.Inc()
		g.committed.Publish(event)
	}
	return true
}

func rowsAbove(found []model.Event, id int64) int {
	at := slices.IndexFunc(found, func(event model.Event) bool { return event.ID > id })
	if at < 0 {
		return 0
	}
	return len(found) - at
}

type readAheadCounts struct {
	turns, statements, timeouts, rows, ahead, ordered, gapsDropped, held *metrics.Counter
}

// Count registers the counters of the relay's committed feed on registry. Call it before the first
// subscription.
func (r *EventStreamRelay) Count(registry *metrics.Registry) {
	r.counts = readAheadCounts{
		turns: registry.NewCounter(readAheadTurnsMetric,
			"Turns of the event stream relay's read ahead of the safe horizon, which runs beside its ordered read while a list feed subscribes: one after each wake, one once the ordered feed has made room that a limit had cut off, one more after each full page and one for each new try of a statement with no answer"),
		statements: registry.NewCounter(readAheadStatementsMetric,
			"Statements the event stream relay began to read ahead of the safe horizon, at most one a turn, failed and timed-out ones included"),
		timeouts: registry.NewCounter(readAheadTimeoutsMetric,
			"Statements the event stream relay began to read ahead of the safe horizon that had no answer in 500 ms, the wait for a connection included; the relay tries each again"),
		rows: registry.NewCounter(readAheadRowsMetric,
			"Rows of the event log the event stream relay read ahead of the safe horizon"),
		ahead: registry.NewCounter(readAheadEventsMetric,
			"Events the event stream relay offered to the list feeds ahead of the safe horizon, as they committed; a feed with no room for one closes"),
		ordered: registry.NewCounter(orderedEventsMetric,
			"Events the event stream relay offered to the list feeds once the safe horizon passed them, having offered none of them ahead; a feed with no room for one closes"),
		gapsDropped: registry.NewCounter(readAheadGapsDroppedMetric,
			"Event ids the relay's read ahead found missing and stopped looking for past its limit; one that commits reaches the list feeds once the safe horizon passes it"),
		held: registry.NewCounter(readAheadHeldMetric,
			"Turns in which the limit on the ids the relay's read ahead keeps cut its page of new rows short or left it empty; the rows it left reach the list feeds later"),
	}
}
