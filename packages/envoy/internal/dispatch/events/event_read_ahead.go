package events

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	readAheadGapLimit  = 1_000
	readAheadKeptLimit = 10_000
	readAheadTimeout   = 500 * time.Millisecond
)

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
// An event handed on ahead of the horizon carries the payload its writer stored. The fields that the
// ordered feed reads from other rows are absent from it, or hold what they held at the write: on an
// ask's event opened_event_id, referenced_by_count, revision, anchor_artifact, approval_artifact and
// the ids of the options and of the answer, and on a comment's or a message's edited_at, deleted_at
// and deleted_by, so the event of a post deleted since still carries its body. An event the horizon
// passed first carries them as the ordered feed read them. Which of the two an event is depends on
// timing, so a consumer reads these fields from their own rows.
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
}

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

func (a *readAheadState) take(found []model.Event, gapLimit int) (taken []model.Event, dropped int64) {
	gaps, kept := a.gaps, a.kept
	a.gaps, a.kept = make([]int64, 0, len(gaps)), make([]int64, 0, len(kept)+len(found))
	for _, event := range found {
		a.gaps, gaps = moveBelow(a.gaps, gaps, event.ID)
		a.kept, kept = moveBelow(a.kept, kept, event.ID)
		switch {
		case event.ID > a.through:
			missing := a.through + 1
			first := max(missing, event.ID-int64(gapLimit))
			dropped += first - missing
			for id := first; id < event.ID; id++ {
				a.gaps = append(a.gaps, id)
			}
			dropped += a.trimGaps(gapLimit)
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

func (r *EventStreamRelay) readAhead(ctx context.Context, g *relayGeneration, safe int64, woken bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g.committed.SubscriberCount() == 0 {
		g.ahead = nil
		return
	}
	g.ahead.pass(max(g.cursor, safe))
	g.ahead.owed = g.ahead.owed || woken
	if g.ahead.owed && !g.readingAhead {
		g.readingAhead = r.running.Go(func() { r.readAheadWhileOwed(ctx, g) })
	}
}

func (r *EventStreamRelay) readAheadWhileOwed(ctx context.Context, g *relayGeneration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	timedOut := false
	for !timedOut && g.committed.SubscriberCount() > 0 && g.ahead.owed {
		timedOut = r.readPageAheadLocked(ctx, g)
	}
	g.readingAhead = false
}

func (r *EventStreamRelay) readPageAheadLocked(ctx context.Context, g *relayGeneration) (timedOut bool) {
	ahead := g.ahead
	ahead.owed = false
	r.counts.turns.Inc()
	room := max(0, min(r.deps.PageLimit, cmp.Or(r.keptLimit, readAheadKeptLimit)-len(ahead.kept)-len(ahead.gaps)))
	if room == 0 && len(ahead.gaps) == 0 {
		r.counts.held.Inc()
		return false
	}
	r.counts.statements.Inc()
	after, gaps, anchor, anchorAt := ahead.through, slices.Clone(ahead.gaps), g.anchor, g.anchorAt

	r.mu.Unlock()
	readCtx, cancel := cmp.Or[clock.Clock](r.clock, clock.Real()).WithTimeout(poolguard.WithTransactionTracking(ctx), readAheadTimeout)
	found, err := r.deps.ReadAhead(readCtx, after, gaps, room, anchor, anchorAt)
	timedOut = err != nil && errors.Is(readCtx.Err(), context.DeadlineExceeded)
	cancel()
	if err != nil && !timedOut && ctx.Err() == nil {
		slog.Warn("dispatch: the event stream relay could not read ahead of the event log's safe horizon; its next notification reads ahead again", "error", err)
	}
	r.mu.Lock()

	if timedOut {
		r.counts.timeouts.Inc()
		ahead.owed = true
		return true
	}
	if err != nil {
		return false
	}
	r.counts.rows.Add(int64(len(found)))
	if g.ahead != ahead {
		return false
	}
	if anchor == 0 && g.anchor != 0 {
		ahead.owed = true
		return false
	}
	switch above := rowsAbove(found, after); above {
	case r.deps.PageLimit:
		ahead.owed = true
	case room:
		r.counts.held.Inc()
	}
	ahead.pass(g.cursor)
	taken, dropped := ahead.take(found, cmp.Or(r.gapLimit, readAheadGapLimit))
	if g.anchor == 0 && len(taken) > 0 {
		g.anchor, g.anchorAt = taken[0].ID, taken[0].CreatedAt
	}
	r.counts.gapsDropped.Add(dropped)
	r.counts.ahead.Add(int64(len(taken)))
	for _, event := range taken {
		g.committed.Publish(event)
	}
	return false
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
			"Turns of the event stream relay's read ahead of the safe horizon, which runs beside its ordered read while a list feed subscribes: one after a notification and one more after each full page"),
		statements: registry.NewCounter(readAheadStatementsMetric,
			"Statements the event stream relay began to read ahead of the safe horizon, at most one a turn, failed and timed-out ones included"),
		timeouts: registry.NewCounter(readAheadTimeoutsMetric,
			"Statements the event stream relay began to read ahead of the safe horizon that had no answer in 500 ms, the wait for a connection included; its next turn reads ahead again"),
		rows: registry.NewCounter(readAheadRowsMetric,
			"Rows of the event log the event stream relay read ahead of the safe horizon"),
		ahead: registry.NewCounter(readAheadEventsMetric,
			"Events the event stream relay handed to the list feeds ahead of the safe horizon, as they committed"),
		ordered: registry.NewCounter(orderedEventsMetric,
			"Events the event stream relay handed to the list feeds once the safe horizon passed them, having handed none of them on ahead"),
		gapsDropped: registry.NewCounter(readAheadGapsDroppedMetric,
			"Event ids the relay's read ahead found missing and stopped looking for past its limit; one that commits reaches the list feeds once the safe horizon passes it"),
		held: registry.NewCounter(readAheadHeldMetric,
			"Turns in which the limit on the ids the relay's read ahead keeps cut its page of new rows short or left it empty; the rows it left reach the list feeds later"),
	}
}
