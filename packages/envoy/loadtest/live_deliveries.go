package main

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

type liveDeliveries struct {
	Socket *deliveryTimes `json:"socket,omitempty"`
	Bus    *deliveryTimes `json:"bus,omitempty"`
}

type deliveryTimes struct {
	Count       int64    `json:"count"`
	WithinLimit int64    `json:"within_limit"`
	P99S        *float64 `json:"p99_s"`
	Unpublished int64    `json:"unpublished,omitempty"`
	Unmeasured  string   `json:"unmeasured,omitempty"`
}

const (
	socketDeliverySource = "the window's scrapes hold no " + liveDeliveryMetric + ", so the driver's own live sockets time it: from an event's created_at, the start of the transaction that wrote it, " +
		"to the arrival of its frame, which is never less than from its commit to the frame's write"
	busDeliverySource = "the window's scrapes hold no " + liveDeliveryMetric + ", so the events' rows time it: from an event's created_at, the start of the transaction that wrote it, " +
		"to its published_at, which the outbox writes after the bus acknowledged it, so never less than from its commit to that acknowledgement"
)

func busDeliveriesQuery(relation string) string {
	return `
	select count(*),
	       count(*) filter (where published_at is null),
	       count(*) filter (where published_at - created_at <= make_interval(secs => $3)),
	       nullif(percentile_disc(0.99) within group (order by coalesce(extract(epoch from published_at - created_at)::float8, 'infinity')), 'infinity')
	from ` + relation + `
	where created_at >= $1 and created_at < $2
	  and type <> 'message.withdrawn' and (payload ->> 'pending') is distinct from 'true'
	  and (published_at is not null or clock_timestamp() - created_at > make_interval(secs => $3))`
}

func readBusDeliveries(ctx context.Context, pg string, from, to time.Time) *deliveryTimes {
	unread := func(err error) *deliveryTimes {
		return &deliveryTimes{Unmeasured: fmt.Sprintf("the window's events could not be read from the copy's database at the run's end: %v", err)}
	}
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return unread(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	relation, err := byEventDelivery(ctx, conn, eventsRelation, deliveryRelation)
	if err != nil {
		return unread(err)
	}
	var d deliveryTimes
	if err := conn.QueryRow(ctx, busDeliveriesQuery(relation), from, to, liveDeliveryLimit).Scan(&d.Count, &d.Unpublished, &d.WithinLimit, &d.P99S); err != nil {
		return unread(err)
	}
	return &d
}

func liveDeliveriesOf(s liveSummary) *liveDeliveries {
	out := &liveDeliveries{Bus: s.Bus}
	if s.FrameMsFromCreatedAt.N > 0 {
		out.Socket = &deliveryTimes{Count: int64(s.FrameMsFromCreatedAt.N), WithinLimit: s.FramesWithinLimit, P99S: new(s.FrameMsFromCreatedAt.P99 / 1000)}
	}
	return out
}

func (d *liveDeliveries) of(path events.DeliveryPath) (times *deliveryTimes, source string) {
	switch {
	case d == nil:
		return nil, ""
	case path == events.DeliveredSocket:
		return d.Socket, socketDeliverySource
	case path == events.DeliveredBus:
		return d.Bus, busDeliverySource
	}
	return nil, ""
}

func (in judgeInput) liveDeliveryMeasure(path events.DeliveryPath) measure {
	id := fmt.Sprintf(measureLiveP99Format, path)
	if in.Window.exports(liveDeliveryMetric) {
		if in.Window.Unmeasured {
			return unmeasuredDelivery(id, in.Window.Reason)
		}
		return percentileMeasure(id, aggregateHistogram(in.Window.Delta, liveDeliveryMetric, keepDeliveryPath(path)), 0.99, liveDeliveryLimit)
	}
	times, source := in.LiveDeliveries.of(path)
	switch {
	case times == nil:
		return unmeasuredDelivery(id, cmp.Or(in.Window.Reason, "the window's scrapes hold no "+liveDeliveryMetric+", and the run timed no delivery on this path"))
	case times.Unmeasured != "":
		return unmeasuredDelivery(id, times.Unmeasured)
	case times.Count == 0:
		return unmeasuredDelivery(id, "no event of the window was delivered on this path; "+source)
	}
	limit := liveDeliveryLimit
	m := measure{ID: id, Value: times.P99S, Unit: unitSeconds, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureFail,
		Basis: &measureBasis{AtOrBelow: times.WithinLimit, Total: times.Count}, Reason: source}
	if times.P99S != nil && *times.P99S <= limit {
		m.State = measurePass
	}
	if times.Unpublished > 0 {
		m.Reason += fmt.Sprintf("; %d of them were not published when the run ended, and count as over the limit", times.Unpublished)
	}
	return m
}

func unmeasuredDelivery(id, reason string) measure {
	limit := liveDeliveryLimit
	return measure{ID: id, Unit: unitSeconds, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
}
