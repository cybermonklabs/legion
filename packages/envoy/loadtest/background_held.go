package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

type heldCount struct {
	owed       int64
	where      string
	unmeasured string
}

const heldMergeGroupFilter = contracts.GithubTopicPrefix + "*.*.merge_group"

func parseMergeGroupCancels(raw string) ([]cancel.Entry, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var entries []cancel.Entry
	for _, value := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(value)
		owner, rest, _ := strings.Cut(entry, "/")
		name, workflow, ok := strings.Cut(rest, "/")
		if !ok || owner == "" || name == "" || workflow == "" || strings.Contains(workflow, "/") {
			return nil, fmt.Errorf("-merge-group-cancels: entry %q is not owner/name/workflow file, the form of the copy's DISPATCH_MERGE_GROUP_CANCELS", entry)
		}
		parsed := cancel.Entry{Repo: strings.ToLower(owner + "/" + name), Workflow: workflow}
		if !slices.Contains(entries, parsed) {
			entries = append(entries, parsed)
		}
	}
	return entries, nil
}

func heldMergeGroupEvents(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, cancels []cancel.Entry) (heldCount, error) {
	if len(cancels) == 0 {
		return heldCount{where: "the copy's Dispatch names no merge-group cancel (-merge-group-cancels), so its delivery intake opens no event"}, nil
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
		return heldCount{}, fmt.Errorf("consumer %s of %s: %w", bus.DispatchDeliveryDurable, bus.Stream, err)
	}
	floor := info.AckFloor.Stream
	keys, workflows, deliveries, err := readHeldMergeGroups(read, js, floor+1, cancels)
	if err != nil {
		return heldCount{}, err
	}
	var owed int64
	if err := conn.QueryRow(ctx, `select count(*) from unnest($1::text[], $2::text[]) held (key, workflow)
		where not exists (select 1 from merge_group_cancel_events e where e.delivery_key = held.key and e.workflow = held.workflow)`,
		keys, workflows).Scan(&owed); err != nil {
		return heldCount{}, fmt.Errorf("read which held merge_group deliveries merge_group_cancel_events holds already: %w", err)
	}
	return heldCount{owed: owed, where: fmt.Sprintf("%d of its count the delivery intake owes it: of the %d merge_group deliveries consumer %s of %s holds past its ack floor "+
		"(stream sequence %d), one event for each cancel entry of a delivery's repository it would open, %d, less those merge_group_cancel_events holds already",
		owed, deliveries, bus.DispatchDeliveryDurable, bus.Stream, floor, len(keys))}, nil
}

func readHeldMergeGroups(ctx context.Context, js nats.JetStreamContext, from uint64, cancels []cancel.Entry) (keys, workflows []string, deliveries int, err error) {
	sub, err := js.SubscribeSync(heldMergeGroupFilter, nats.BindStream(bus.Stream), nats.OrderedConsumer(), nats.StartSequence(from))
	if err != nil {
		return nil, nil, 0, fmt.Errorf("read %s of %s from stream sequence %d: %w", heldMergeGroupFilter, bus.Stream, from, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	info, err := sub.ConsumerInfo()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("read %s of %s from stream sequence %d: %w", heldMergeGroupFilter, bus.Stream, from, err)
	}
	if info.NumPending == 0 && info.Delivered.Consumer == 0 {
		return nil, nil, 0, nil
	}
	seen := map[cancel.Entry]bool{}
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("read %s of %s from stream sequence %d after %d messages: %w", heldMergeGroupFilter, bus.Stream, from, deliveries, err)
		}
		deliveries++
		key, owed := heldMergeGroupWorkflows(msg, cancels)
		for _, workflow := range owed {
			if event := (cancel.Entry{Repo: key, Workflow: workflow}); !seen[event] {
				seen[event] = true
				keys, workflows = append(keys, key), append(workflows, workflow)
			}
		}
		meta, err := msg.Metadata()
		if err != nil {
			return nil, nil, 0, fmt.Errorf("read %s of %s: %w", heldMergeGroupFilter, bus.Stream, err)
		}
		if meta.NumPending == 0 {
			return keys, workflows, deliveries, nil
		}
	}
}

func heldMergeGroupWorkflows(msg *nats.Msg, cancels []cancel.Entry) (key string, workflows []string) {
	tokens := strings.Split(msg.Subject, ".")
	var envelope contracts.Envelope
	if len(tokens) != 5 || json.Unmarshal(msg.Data, &envelope) != nil || envelope.DedupeKey == "" || envelope.SourceEventID == "" {
		return "", nil
	}
	var fields map[string]any
	if json.Unmarshal([]byte(envelope.Payload), &fields) != nil {
		return "", nil
	}
	field := func(name string) string {
		value, _ := fields[name].(string)
		return value
	}
	repo := field("repo")
	owner, name, ok := strings.Cut(repo, "/")
	switch {
	case field("kind") != "merge_group" || !ok:
		return "", nil
	case !strings.EqualFold(contracts.SanitizeSubjectSegment(owner), tokens[2]) || !strings.EqualFold(contracts.SanitizeSubjectSegment(name), tokens[3]):
		return "", nil
	case !slices.Contains(cancel.Actions, cancel.Action(field("action"))) || !strings.HasPrefix(field("head_ref"), cancel.QueueRefPrefix) || field("head_sha") == "":
		return "", nil
	}
	for _, entry := range cancels {
		if strings.EqualFold(entry.Repo, repo) {
			workflows = append(workflows, entry.Workflow)
		}
	}
	return envelope.DedupeKey, workflows
}
