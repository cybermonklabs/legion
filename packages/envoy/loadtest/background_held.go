package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

type heldCount struct {
	owed       int64
	where      string
	unmeasured string
}

const heldMergeGroupFilter = contracts.GithubTopicPrefix + "*.*.merge_group"

const mergeGroupCancelOpen = `select count(*) from merge_group_cancel_events where decided_at is null`

func parseMergeGroupCancels(raw string) ([]cancel.Entry, error) {
	entries, err := cancel.ParseEntries(raw)
	if err != nil {
		return nil, fmt.Errorf("-merge-group-cancels: %w, as Dispatch refuses it in DISPATCH_MERGE_GROUP_CANCELS", err)
	}
	return entries, nil
}

func heldMergeGroupEvents(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, cancels []cancel.Entry) (heldCount, error) {
	if len(cancels) == 0 {
		var open int64
		if err := conn.QueryRow(ctx, mergeGroupCancelOpen).Scan(&open); err != nil {
			return heldCount{}, fmt.Errorf("read the open merge-group cancel events: %w", err)
		}
		return heldCount{owed: open, where: "the copy's Dispatch names no merge-group cancel (-merge-group-cancels), so its delivery intake opens no event"}, nil
	}
	if js == nil {
		return heldCount{unmeasured: "no -nats was given, so the merge_group deliveries the delivery intake holds, each an event it owes the cancel, were not read"}, nil
	}
	read, stop := context.WithTimeout(ctx, backgroundNATSWait)
	defer stop()
	info, err := js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable, nats.Context(read))
	switch {
	case errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, nats.ErrConsumerNotFound):
		return heldCount{unmeasured: fmt.Sprintf("the copy's NATS holds no consumer %s of %s, which the delivery intake binds, so the merge_group deliveries it holds, "+
			"each an event it owes the cancel, cannot be read", bus.DispatchDeliveryDurable, bus.Stream)}, nil
	case err != nil:
		return heldCount{unmeasured: unreadNATS(fmt.Errorf("consumer %s of %s: %w", bus.DispatchDeliveryDurable, bus.Stream, err))}, nil
	}
	floor := bus.AckFloor(bus.ConsumerPosition{AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
		OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream, NumAckPending: info.NumAckPending})
	held, err := readHeldMergeGroups(read, js, floor+1, cancels)
	if err != nil {
		return heldCount{unmeasured: unreadNATS(err)}, nil
	}
	var open, opens int64
	if err := conn.QueryRow(ctx, `select (`+mergeGroupCancelOpen+`), (select count(*) from unnest($1::text[], $2::text[], $3::timestamptz[]) held (key, workflow, issued)
		where not exists (select 1 from merge_group_cancel_events e
			where e.delivery_key = held.key and e.workflow = held.workflow and not coalesce(`+cancel.Reopened("e", "held.issued")+`, false)))`,
		held.keys, held.workflows, held.issued).Scan(&open, &opens); err != nil {
		return heldCount{}, fmt.Errorf("read the open merge-group cancel events and the held merge_group deliveries that would open one: %w", err)
	}
	return heldCount{owed: open + opens, where: fmt.Sprintf("%d open events, and %d the delivery intake owes it: of the %d merge_group deliveries consumer %s of %s holds "+
		"past its effective ack floor (stream sequence %d), the %d events they would open (delivery.MergeGroupCancelEvents), less those whose key and workflow "+
		"merge_group_cancel_events holds in a row cancel.RecordEvent would not open again, read in one statement with the open events after the stream was read",
		open, opens, held.deliveries, bus.DispatchDeliveryDurable, bus.Stream, floor, len(held.keys))}, nil
}

type heldMergeGroups struct {
	keys, workflows []string
	issued          []time.Time
	deliveries      int
}

func readHeldMergeGroups(ctx context.Context, js nats.JetStreamContext, from uint64, cancels []cancel.Entry) (held heldMergeGroups, err error) {
	sub, err := js.SubscribeSync(heldMergeGroupFilter, nats.BindStream(bus.Stream), nats.OrderedConsumer(), nats.StartSequence(from))
	if err != nil {
		return heldMergeGroups{}, fmt.Errorf("read %s of %s from stream sequence %d: %w", heldMergeGroupFilter, bus.Stream, from, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	info, err := sub.ConsumerInfo()
	if err != nil {
		return heldMergeGroups{}, fmt.Errorf("read %s of %s from stream sequence %d: %w", heldMergeGroupFilter, bus.Stream, from, err)
	}
	if info.NumPending == 0 && info.Delivered.Consumer == 0 {
		return heldMergeGroups{}, nil
	}
	at := map[[2]string]int{}
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			return heldMergeGroups{}, fmt.Errorf("read %s of %s from stream sequence %d after %d messages: %w", heldMergeGroupFilter, bus.Stream, from, held.deliveries, err)
		}
		held.deliveries++
		for _, event := range delivery.MergeGroupCancelEvents(msg, cancels) {
			opened := [2]string{event.Key, event.Workflow}
			i, repeated := at[opened]
			if !repeated {
				at[opened] = len(held.keys)
				held.keys, held.workflows, held.issued = append(held.keys, event.Key), append(held.workflows, event.Workflow), append(held.issued, event.IssuedAt)
				continue
			}
			// A row that one issuance opens again is opened again by every later one too.
			if event.IssuedAt.After(held.issued[i]) {
				held.issued[i] = event.IssuedAt
			}
		}
		meta, err := msg.Metadata()
		if err != nil {
			return heldMergeGroups{}, fmt.Errorf("read %s of %s: %w", heldMergeGroupFilter, bus.Stream, err)
		}
		if meta.NumPending == 0 {
			return held, nil
		}
	}
}
