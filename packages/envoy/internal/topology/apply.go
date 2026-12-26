package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type Change struct {
	Stream   string
	Consumer string
	Field    string
	From, To string
}

func (c Change) String() string {
	if c.Field == "" {
		return "made " + named(c.Stream, c.Consumer)
	}
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To)
}

type Refusal struct {
	Difference
	Reason string
}

func (r *Refusal) Error() string {
	return r.String() + ": " + r.Reason
}

type UnansweredWrite struct {
	Changes []Change
	Err     error
}

func (e *UnansweredWrite) Error() string { return e.Err.Error() }

func (e *UnansweredWrite) Unwrap() error { return e.Err }

func unansweredWrite(err error, changes ...Change) error {
	if isAPIError(err, ErrCodeTemporarilyUnavailable) {
		return &UnansweredWrite{Changes: changes, Err: err}
	}
	return err
}

// CapReplicas lowers to most, in place, the replica count of each stream, bucket and object store
// of stores, and of each of their consumers, that declares more, so that Apply and Check make,
// compare and update each at the smaller of its declared count and most. A consumer that declares
// no count keeps none, and so follows its stream's.
func CapReplicas(stores []topology.Store, most int) {
	for _, store := range stores {
		if store.Stream != nil {
			store.Stream.Replicas = min(store.Stream.Replicas, most)
		}
		if store.Bucket != nil {
			store.Bucket.Replicas = min(store.Bucket.Replicas, most)
		}
		if store.Object != nil {
			store.Object.Replicas = min(store.Object.Replicas, most)
		}
		for i := range store.Consumers {
			store.Consumers[i].Config.Replicas = min(store.Consumers[i].Config.Replicas, most)
		}
	}
}

// Apply makes, through conn, each stream of stores and each declared consumer the hub lacks, a
// stream before its consumers, and returns one change for each it made. For a stream or consumer
// the hub holds, it reads the raw configuration nats-server returns and compares every key of it
// as Check does. Where some key differs that Apply may set, it sends one update: the
// hub's raw configuration with each declared field at its row's value and each other differing
// key at the value nats-server gives a create that omits it, removed where the server omits it,
// one change for each; every key it does not set goes back to the hub as the hub holds it, those
// nats.go's configuration types do not decode among them. It raises a limit or a replica count
// below the declared one, sets the subjects, the discard rule, the duplicate window, the message
// size, roll-ups, direct gets, atomic publishing, message TTLs, republishing and declared
// metadata, and removes an undeclared source, republish, subject transform, mirror or metadata
// key except the server's own and the role stores' and mailbox stream's stored identities.
// nats-server v2.15.1 promotes a mirror to a normal stream with its stored messages when an update
// removes it (configUpdateCheckLocked, server/stream.go:2591-2592).
//
// It never lowers a byte limit, a message limit, a per-subject message limit (a bucket's history),
// an age, a replica count or a consumer's limit of unacknowledged deliveries, where a limit of 0 or
// less, no limit, is the highest: a lower per-subject limit deletes stored messages at once
// (fileStore.UpdateConfig, server/filestore.go:792-797). It never changes retention, since a change
// from limits to interest deletes the stored messages no consumer wants, nor a key nats-server
// changes on no update: a stream's storage (server/stream.go:2569-2571), deny delete, deny purge or
// per-message TTLs turned off, and each key StreamRules and ConsumerRules give a refusal of the
// server's, among them a consumer's durability, deliver subject, ack policy, storage, deliver
// policy and waiting requests. Nor does it change a key Check holds no rule for.
// For each such difference it sends no request and returns a Refusal, all of them joined in its
// error, beside the changes it made. It deletes nothing, and where nothing differs it sends no
// request but the reads. Any other error ends it at once, with the changes it made so far. Each
// read is bounded by requestTimeout within ctx (readConfig), and each create and update by
// bus.RequestTimeout within ctx (write). A write whose answer was lost may have been applied.
//
// It updates an existing consumer with the update action alone, which nats-server refuses for a
// consumer the hub lacks: one that vanished after the read is not made again, and Apply reports
// that outcome; the next Check reports the durable missing. It creates each declared consumer that
// the read found missing with the create action, which nats-server refuses where a consumer of
// another configuration took the name meanwhile.
//
// A create or an update the hub answers ErrCodeTemporarilyUnavailable ends Apply with an
// UnansweredWrite naming the changes that write carried, since the hub may have made it.
func Apply(ctx context.Context, conn Requester, stores []topology.Store) ([]Change, error) {
	var changes []Change
	var refusals []error
	for _, store := range stores {
		made, refused, err := applyStore(ctx, conn, store)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, errors.Join(append(refusals, err)...)
		}
	}
	return changes, errors.Join(refusals...)
}

func applyStore(ctx context.Context, conn Requester, store topology.Store) ([]Change, []error, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found {
		if err := makeStream(ctx, conn, store); err != nil {
			return nil, nil, unansweredWrite(err, Change{Stream: name})
		}
		changes := []Change{{Stream: name}}
		for _, consumer := range store.Consumers {
			change, err := makeConsumer(ctx, conn, name, consumer)
			if err != nil {
				return changes, nil, unansweredWrite(err, Change{Stream: name, Consumer: consumer.Config.Durable})
			}
			changes = append(changes, change)
		}
		return changes, nil, nil
	}
	compared, err := compareStream(store, held)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	update, changes, refusals, err := updated(compared, name, "")
	if err != nil {
		return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
	}
	if len(changes) > 0 {
		body, err := json.Marshal(update.held)
		if err == nil {
			err = write(ctx, conn, streamUpdateSubject(name), body)
		}
		if err != nil {
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(name, ""), err), changes...)
		}
	}
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, update.legacy.Replicas, consumer)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, refusals, err
		}
	}
	return changes, refusals, nil
}

func applyConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	held, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	if !found {
		change, err := makeConsumer(ctx, conn, stream, consumer)
		if err != nil {
			return nil, nil, unansweredWrite(err, Change{Stream: stream, Consumer: durable})
		}
		return []Change{change}, nil, nil
	}
	compared, err := compareConsumer(consumer, held, streamReplicas)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	update, changes, refusals, err := updated(compared, stream, durable)
	if err != nil {
		return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
	}
	if len(changes) > 0 {
		body, err := json.Marshal(consumerRequest{Stream: stream, Config: update.held, Action: "update"})
		if err == nil {
			err = write(ctx, conn, consumerCreateSubject(stream, durable, update.legacy), body)
		}
		if isAPIError(err, errCodeConsumerDoesNotExist) {
			return nil, refusals, fmt.Errorf("update %s: it vanished after the read; nothing was made under its name: %w", named(stream, durable), err)
		}
		if err != nil {
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(stream, durable), err), changes...)
		}
	}
	return changes, refusals, nil
}

func makeStream(ctx context.Context, conn Requester, store topology.Store) error {
	config, err := store.ServedConfig()
	if err != nil {
		return fmt.Errorf("make %s: %w", named(store.Name(), ""), err)
	}
	if streamNeedsIdentity(config.Name) {
		config.Metadata = bus.OwnMetadata(config.Metadata, 1)
		config.Metadata[bus.StreamIDMetadataKey] = id.New()
	}
	body, err := json.Marshal(config)
	if err == nil {
		err = write(ctx, conn, streamCreateSubject(config.Name), body)
	}
	if err != nil {
		return fmt.Errorf("make %s: %w", named(config.Name, ""), err)
	}
	return nil
}

func streamNeedsIdentity(name string) bool {
	return name == native.MailboxStream || name == "KV_"+topology.RoleLeaseBucket || name == "KV_"+topology.RoleSuccessionBucket
}

func makeConsumer(ctx context.Context, conn Requester, stream string, consumer topology.Consumer) (Change, error) {
	config := consumer.Config
	body, err := json.Marshal(consumerRequest{Stream: stream, Config: config, Action: "create"})
	if err == nil {
		err = write(ctx, conn, consumerCreateSubject(stream, config.Durable, config), body)
	}
	if err != nil {
		return Change{}, fmt.Errorf("make %s: %w", named(stream, config.Durable), err)
	}
	return Change{Stream: stream, Consumer: config.Durable}, nil
}

type update[C any] struct {
	held   rawConfig
	legacy C
}

func updated[C any](compared comparison[C], stream, consumer string) (update[C], []Change, []error, error) {
	legacy := compared.deployed
	changes, refusals := setFields(compared.fields, stream, consumer, &legacy)
	config := maps.Clone(compared.held)
	if len(changes) > 0 {
		object, err := configObject(legacy)
		if err != nil {
			return update[C]{}, nil, refusals, err
		}
		for _, change := range changes {
			for _, key := range fieldKeys(change.Field) {
				if value, ok := object[key]; ok {
					config[key] = value
				} else {
					delete(config, key)
				}
			}
		}
	}
	var unset []string
	for _, key := range compared.keys {
		if key.refused != "" {
			refusals = append(refusals, &Refusal{Difference: key.difference(stream, consumer), Reason: key.refused})
			continue
		}
		changes = append(changes, Change{Stream: stream, Consumer: consumer, Field: key.key, From: key.deployed, To: key.declared})
		if name, ok := strings.CutPrefix(key.key, metadataPrefix); ok {
			unset = append(unset, name)
		} else if key.value == nil {
			delete(config, key.key)
		} else {
			config[key.key] = key.value
		}
	}
	if len(unset) > 0 {
		if err := removeMetadata(config, unset); err != nil {
			return update[C]{}, nil, refusals, err
		}
	}
	return update[C]{held: config, legacy: legacy}, changes, refusals, nil
}

func fieldKeys(field string) []string {
	switch {
	case strings.HasPrefix(field, metadataPrefix):
		return []string{"metadata"}
	case field == "filter_subject":
		return []string{"filter_subject", "filter_subjects"}
	}
	return []string{field}
}

func removeMetadata(config rawConfig, names []string) error {
	var metadata map[string]string
	if err := json.Unmarshal(config["metadata"], &metadata); err != nil {
		return fmt.Errorf("decode its metadata: %w", err)
	}
	for _, name := range names {
		delete(metadata, name)
	}
	if len(metadata) == 0 {
		delete(config, "metadata")
		return nil
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	config["metadata"] = data
	return nil
}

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
