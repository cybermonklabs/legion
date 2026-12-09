package topology

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

// Change is one change Apply made to the hub: a stream or a consumer it made (Field ""), or a field
// of one that it set.
type Change struct {
	// Stream is the stream's name: a stream's own, or KV_<bucket> for a bucket.
	Stream string
	// Consumer is the consumer's name, "" for the stream itself.
	Consumer string
	// Field is the field set, by its name in the JetStream API, as Difference names it, or "" for
	// a stream or a consumer Apply made.
	Field string
	// From and To are the field's value on the hub before and after, as a person reads them.
	From, To string
}

// String is the line that names the change.
func (c Change) String() string {
	if c.Field == "" {
		return "made " + named(c.Stream, c.Consumer)
	}
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), c.Field, c.From, c.To)
}

// Refusal is a difference Apply leaves as the hub holds it, sending no request for it, and the
// reason: a byte limit, a message limit, a per-subject message limit, an age or a replica count
// above the declared one, which a lower value would cut; a change of retention, which could delete
// stored messages; a change nats-server makes on no update; or, in the fresh consumer-name mode,
// any field of a declared consumer, to which Apply then sends no create or update.
type Refusal struct {
	Difference
	// Reason is why Apply leaves the difference.
	Reason string
}

// Error names the store, the field, both values and the reason.
func (r *Refusal) Error() string {
	return r.Difference.String() + ": " + r.Reason
}

// Apply makes, through js, each stream of stores and each declared consumer that the hub lacks, a
// stream before its consumers, and returns one change for each it made. For a stream or consumer
// the hub holds, it compares the fields Check compares (streamFields, consumerFields), and where
// some field differs that Apply may set, it sends one update: the hub's configuration, which keeps
// every field the server sets, with the declared value of each such field, one change for each.
// It raises a limit or a replica count below the declared one, sets the subjects, the discard
// rule, the duplicate window, the message size, roll-ups, direct gets and the declared metadata,
// and removes a source, a republish, a subject transform or a mirror. nats-server v2.15.1 promotes
// a mirror to a normal stream with its stored messages when an update removes it
// (configUpdateCheckLocked, server/stream.go:2591-2592).
//
// It never lowers a byte limit, a message limit, a per-subject message limit (a bucket's history),
// an age or a replica count, where a limit of 0 or less, no limit, is the highest: a lower
// per-subject limit deletes stored messages at once (fileStore.UpdateConfig,
// server/filestore.go:792-797). It never changes retention, since a change from limits to interest
// deletes the stored messages no consumer wants, nor a field nats-server changes on no update: a
// stream's storage (server/stream.go:2569-2571) or deny delete or deny purge turned off, and a
// consumer's durability, deliver subject, ack policy or storage. For each such difference it sends
// no request and returns a Refusal, all of them joined in its error, beside the changes it made. It
// deletes nothing, and where nothing differs it sends no request but the reads. Any other error
// ends it at once, with the changes it made so far. ctx bounds each request.
//
// In the fixed consumer-name mode (FixedNames) it works on consumers as above. In the fresh mode
// (FreshNames) it makes no declared consumer and sends no consumer request but the reads: it never
// makes one under its declared name, whether it just made the consumer's stream or the hub held
// it, since a creator in that mode never makes a consumer again under its old name, and Dispatch
// makes its durable under a fresh name. A declared consumer the hub holds under its declared name
// it compares as above, and returns each field that differs as a Refusal, sending no update:
// nats.go v1.55.0's JetStreamContext.UpdateConsumer sends no update action
// (createConsumerRequest, jsm.go:432-435), so nats-server takes it as a create-or-update, which
// would make the consumer again under its declared name were it deleted between the read and the
// update.
func Apply(ctx context.Context, js nats.JetStreamContext, stores []Store, names ConsumerNames) ([]Change, error) {
	var changes []Change
	var refusals []error
	for _, store := range stores {
		made, refused, err := applyStore(ctx, js, store, names)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, errors.Join(append(refusals, err)...)
		}
	}
	return changes, errors.Join(refusals...)
}

// applyStore is Apply's work on one store in the consumer-name mode names: the changes it made,
// the differences it refused, and the error that ended it.
func applyStore(ctx context.Context, js nats.JetStreamContext, store Store, names ConsumerNames) ([]Change, []error, error) {
	name := store.Name()
	declared := store.Config()
	info, err := js.StreamInfo(name, nats.Context(ctx))
	if errors.Is(err, nats.ErrStreamNotFound) {
		if _, err := js.AddStream(&declared, nats.Context(ctx)); err != nil {
			return nil, nil, fmt.Errorf("make %s: %w", named(name, ""), err)
		}
		changes := []Change{{Stream: name}}
		if names == FreshNames {
			return changes, nil, nil
		}
		for _, consumer := range store.Consumers {
			config := consumer.Config
			if _, err := js.AddConsumer(name, &config, nats.Context(ctx)); err != nil {
				return changes, nil, fmt.Errorf("make %s: %w", named(name, config.Durable), err)
			}
			changes = append(changes, Change{Stream: name, Consumer: config.Durable})
		}
		return changes, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	update := info.Config
	changes, refusals := setFields(streamFields(declared, info.Config), name, "", &update)
	if len(changes) > 0 {
		if _, err := js.UpdateStream(&update, nats.Context(ctx)); err != nil {
			return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
		}
	}
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, js, name, update.Replicas, consumer, names)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, refusals, err
		}
	}
	return changes, refusals, nil
}

// applyConsumer is Apply's work on one declared consumer of the stream named stream, which holds
// streamReplicas copies, in the consumer-name mode names.
func applyConsumer(ctx context.Context, js nats.JetStreamContext, stream string, streamReplicas int, consumer Consumer, names ConsumerNames) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	info, err := js.ConsumerInfo(stream, durable, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		if names == FreshNames {
			return nil, nil, nil
		}
		config := consumer.Config
		if _, err := js.AddConsumer(stream, &config, nats.Context(ctx)); err != nil {
			return nil, nil, fmt.Errorf("make %s: %w", named(stream, durable), err)
		}
		return []Change{{Stream: stream, Consumer: durable}}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	f := consumerFields(consumer.Config, info.Config, streamReplicas)
	if names == FreshNames {
		f.refuseAll(freshNamesUpdate)
	}
	update := info.Config
	changes, refusals := setFields(f, stream, durable, &update)
	if len(changes) > 0 {
		if _, err := js.UpdateConsumer(stream, &update, nats.Context(ctx)); err != nil {
			return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
		}
	}
	return changes, refusals, nil
}

// refuseAll refuses each field of f that Apply would set, for the reason refused, so that Apply
// sends no update for any of them; a field already refused keeps its own reason.
func (f fields[C]) refuseAll(refused string) {
	for i := range f {
		if f[i].refused == "" {
			f[i].refused = refused
		}
	}
}

// setFields writes into config the declared value of each field of f that Apply sets, and returns
// a change for each, and a Refusal for each field Apply leaves as the hub holds it.
func setFields[C any](f fields[C], stream, consumer string, config *C) ([]Change, []error) {
	var changes []Change
	var refusals []error
	for _, field := range f {
		if field.refused != "" {
			refusals = append(refusals, &Refusal{Difference: field.difference(stream, consumer), Reason: field.refused})
			continue
		}
		field.set(config)
		changes = append(changes, Change{Stream: stream, Consumer: consumer, Field: field.name, From: field.deployed, To: field.declared})
	}
	return changes, refusals
}
