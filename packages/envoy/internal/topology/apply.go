package topology

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/topology"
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
// stored messages; or a change nats-server makes on no update.
type Refusal struct {
	Difference
	// Reason is why Apply leaves the difference.
	Reason string
}

// Error names the store, the field, both values and the reason.
func (r *Refusal) Error() string {
	return r.Difference.String() + ": " + r.Reason
}

// ConsumerUpdater updates an existing consumer and never creates a missing one.
// jetstream.JetStream supplies the server-enforced update action.
type ConsumerUpdater interface {
	UpdateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error)
}

// Apply makes, through js, each stream of stores and, in fixed mode, each declared consumer the hub
// lacks, a stream before its consumers, and returns one change for each it made. For a stream or
// consumer the hub holds, it compares the fields Check compares (streamFields, consumerFields), and where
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
// Existing consumers are updated only through updater, in both naming modes. Its update-only
// action cannot recreate a consumer that vanished after the read: Apply reports that outcome and
// makes nothing under its name. The next fresh-mode Check reports the missing durable as owed.
// In the fresh consumer-name mode (FreshNames), Apply never creates a declared consumer, whether
// it just made the consumer's stream or the hub held it already: Dispatch makes its durable under
// a fresh name. In fixed mode (FixedNames), js creates a declared consumer that the read found
// missing.
func Apply(ctx context.Context, js nats.JetStreamContext, updater ConsumerUpdater, stores []topology.Store, names ConsumerNames) ([]Change, error) {
	var changes []Change
	var refusals []error
	for _, store := range stores {
		made, refused, err := applyStore(ctx, js, updater, store, names)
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
func applyStore(ctx context.Context, js nats.JetStreamContext, updater ConsumerUpdater, store topology.Store, names ConsumerNames) ([]Change, []error, error) {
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
		made, refused, err := applyConsumer(ctx, js, updater, name, update.Replicas, consumer, names)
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
func applyConsumer(ctx context.Context, js nats.JetStreamContext, updater ConsumerUpdater, stream string, streamReplicas int, consumer topology.Consumer, names ConsumerNames) ([]Change, []error, error) {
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
	update := info.Config
	changes, refusals := setFields(f, stream, durable, &update)
	if len(changes) > 0 {
		if _, err := updater.UpdateConsumer(ctx, stream, consumerUpdate(update)); err != nil {
			if errors.Is(err, jetstream.ErrConsumerDoesNotExist) {
				return nil, refusals, fmt.Errorf("update %s: it vanished after the read; nothing was made under its name: %w", named(stream, durable), err)
			}
			return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
		}
	}
	return changes, refusals, nil
}

// consumerUpdate maps every field of nats.go v1.55.0's legacy ConsumerConfig to the same wire field
// in jetstream.ConsumerConfig, including the fields Check ignores and the defaults the hub filled
// in. The synchronous update can reuse the configuration's slices, map and start-time pointer.
// DeliverPolicy and ReplayPolicy have the same numeric values in both APIs; AckPolicy's explicit
// and none values are reversed, while all and flow-control keep their values.
func consumerUpdate(c nats.ConsumerConfig) jetstream.ConsumerConfig {
	ack := jetstream.AckPolicy(c.AckPolicy)
	switch c.AckPolicy {
	case nats.AckNonePolicy:
		ack = jetstream.AckNonePolicy
	case nats.AckExplicitPolicy:
		ack = jetstream.AckExplicitPolicy
	}
	return jetstream.ConsumerConfig{
		Durable: c.Durable, Name: c.Name, Description: c.Description,
		DeliverPolicy: jetstream.DeliverPolicy(c.DeliverPolicy),
		OptStartSeq:   c.OptStartSeq, OptStartTime: c.OptStartTime,
		AckPolicy: ack, AckWait: c.AckWait,
		MaxDeliver: c.MaxDeliver, BackOff: c.BackOff,
		FilterSubject: c.FilterSubject, FilterSubjects: c.FilterSubjects,
		ReplayPolicy: jetstream.ReplayPolicy(c.ReplayPolicy), RateLimit: c.RateLimit,
		SampleFrequency: c.SampleFrequency, MaxWaiting: c.MaxWaiting, MaxAckPending: c.MaxAckPending,
		FlowControl: c.FlowControl, IdleHeartbeat: c.Heartbeat, HeadersOnly: c.HeadersOnly,
		MaxRequestBatch: c.MaxRequestBatch, MaxRequestExpires: c.MaxRequestExpires, MaxRequestMaxBytes: c.MaxRequestMaxBytes,
		DeliverSubject: c.DeliverSubject, DeliverGroup: c.DeliverGroup,
		InactiveThreshold: c.InactiveThreshold, Replicas: c.Replicas, MemoryStorage: c.MemoryStorage,
		Metadata: c.Metadata,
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
