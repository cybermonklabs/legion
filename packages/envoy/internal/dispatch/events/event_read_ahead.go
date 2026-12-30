package events

import (
	"cmp"
	"context"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	readAheadGapLimit  = 1_000
	readAheadKeptLimit = 10_000
)

const (
	readAheadTurnsMetric       = "envoy_dispatch_list_read_ahead_turns_total"
	readAheadStatementsMetric  = "envoy_dispatch_list_read_ahead_statements_total"
	readAheadRowsMetric        = "envoy_dispatch_list_rows_read_ahead_total"
	readAheadEventsMetric      = "envoy_dispatch_list_marks_ahead_total"
	orderedEventsMetric        = "envoy_dispatch_list_marks_ordered_total"
	readAheadGapsDroppedMetric = "envoy_dispatch_list_gaps_dropped_total"
	readAheadHeldMetric        = "envoy_dispatch_list_read_ahead_held_total"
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

func (a *readAheadState) take(found []model.Event, gapLimit, keptLimit int) (above int, dropped int64) {
	for _, event := range found {
		if event.ID <= a.through {
			at, _ := slices.BinarySearch(a.gaps, event.ID)
			a.gaps = slices.Delete(a.gaps, at, at+1)
			at, _ = slices.BinarySearch(a.kept, event.ID)
			a.kept = slices.Insert(a.kept, at, event.ID)
			continue
		}
		above++
		missing := a.through + 1
		first := max(missing, event.ID-int64(gapLimit))
		dropped += first - missing
		for id := first; id < event.ID; id++ {
			a.gaps = append(a.gaps, id)
		}
		a.kept = append(a.kept, event.ID)
		a.through = event.ID
		if over := len(a.gaps) - min(gapLimit, keptLimit-len(a.kept)); over > 0 {
			a.gaps = slices.Delete(a.gaps, 0, over)
			dropped += int64(over)
		}
	}
	return above, dropped
}

func (r *EventStreamRelay) readAhead(ctx context.Context, g *relayGeneration, safe int64, woken bool) {
	r.mu.Lock()
	if g.committed.SubscriberCount() == 0 {
		g.ahead = nil
	}
	ahead, passed := g.ahead, max(g.cursor, safe)
	r.mu.Unlock()
	if ahead == nil {
		return
	}
	ahead.pass(passed)
	if !woken {
		return
	}
	r.counts.turns.Inc()
	keptLimit := cmp.Or(r.keptLimit, readAheadKeptLimit)
	room := min(r.deps.PageLimit, keptLimit-len(ahead.kept)-len(ahead.gaps))
	var found []model.Event
	if room > 0 || len(ahead.gaps) > 0 {
		r.counts.statements.Inc()
		var err error
		found, err = r.deps.ReadAhead(poolguard.WithTransactionTracking(ctx), ahead.through, ahead.gaps, room)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: the event stream relay could not read ahead of the event log's safe horizon; its next notification reads ahead again", "error", err)
			}
			return
		}
		r.counts.rows.Add(int64(len(found)))
	}
	above, dropped := ahead.take(found, cmp.Or(r.gapLimit, readAheadGapLimit), keptLimit)
	r.counts.gapsDropped.Add(dropped)

	r.mu.Lock()
	defer r.mu.Unlock()
	if g.ahead != ahead {
		return
	}
	switch above {
	case r.deps.PageLimit:
		signal(g.wake)
	case room:
		r.counts.held.Inc()
	}
	r.counts.ahead.Add(int64(len(found)))
	for _, event := range found {
		g.committed.Publish(event)
	}
}

type readAheadCounts struct {
	turns, statements, rows, ahead, ordered, gapsDropped, held *metrics.Counter
}

// Count registers the counters of the relay's committed feed on registry. Call it before the first
// subscription.
func (r *EventStreamRelay) Count(registry *metrics.Registry) {
	r.counts = readAheadCounts{
		turns: registry.NewCounter(readAheadTurnsMetric,
			"Turns of the event stream relay that read ahead of the safe horizon, which it does while a list feed subscribes"),
		statements: registry.NewCounter(readAheadStatementsMetric,
			"Statements the event stream relay sent to read ahead of the safe horizon, failed ones included"),
		rows: registry.NewCounter(readAheadRowsMetric,
			"Rows of the event log the event stream relay read ahead of the safe horizon"),
		ahead: registry.NewCounter(readAheadEventsMetric,
			"Events the event stream relay handed to the list feeds ahead of the safe horizon, as they committed"),
		ordered: registry.NewCounter(orderedEventsMetric,
			"Events the event stream relay handed to the list feeds once the safe horizon passed them, having read none of them ahead"),
		gapsDropped: registry.NewCounter(readAheadGapsDroppedMetric,
			"Event ids the relay's read ahead found missing and stopped looking for past its limit; one that commits reaches the list feeds once the safe horizon passes it"),
		held: registry.NewCounter(readAheadHeldMetric,
			"Turns in which the limit on the ids the relay's read ahead keeps cut its page of new rows short or left it empty; the rows it left reach the list feeds later"),
	}
}
