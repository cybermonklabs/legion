package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/nats-io/nats.go"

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
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To)
}

// Refusal is a difference Apply leaves as the hub holds it, sending no request for it, and the
// reason: a byte limit, a message limit, a per-subject message limit, an age, a replica count or a
// consumer's limit of unacknowledged deliveries above the one Apply would set, which a lower value
// would cut; a change of retention, which could delete stored messages; a change nats-server makes
// on no update; or a key Check holds no rule for.
type Refusal struct {
	Difference
	// Reason is why Apply leaves the difference.
	Reason string
}

// Error names the store, the field, both values and the reason.
func (r *Refusal) Error() string {
	return r.Difference.String() + ": " + r.Reason
}

// UnansweredWrite is a create or an update that the hub answered ErrCodeTemporarilyUnavailable,
// with the changes it carried. A member gives that answer while it knows no leader, and the leader
// the hub chooses next can still take the same request (jsStreamCreateRequest,
// server/jetstream_api.go:1560-1567 of v2.15.4), so the write may have been made, and a later read
// that finds the store as declared cannot tell it from one the hub held.
type UnansweredWrite struct {
	Changes []Change
	Err     error
}

func (e *UnansweredWrite) Error() string { return e.Err.Error() }

func (e *UnansweredWrite) Unwrap() error { return e.Err }

// unansweredWrite returns err as an UnansweredWrite carrying changes where the hub answered it
// ErrCodeTemporarilyUnavailable, and err itself otherwise.
func unansweredWrite(err error, changes ...Change) error {
	if isAPIError(err, ErrCodeTemporarilyUnavailable) {
		return &UnansweredWrite{Changes: changes, Err: err}
	}
	return err
}

// Apply makes, through conn, each stream of stores and, in fixed mode, each declared consumer the
// hub lacks, a stream before its consumers, and returns one change for each it made. For a stream
// or consumer the hub holds, it reads the raw configuration nats-server returns and compares every
// key of it as Check does. Where some key differs that Apply may set, it sends one update: the
// hub's raw configuration with each declared field at its row's value and each other differing
// key at the value nats-server gives a create that omits it, removed where the server omits it,
// one change for each; every key it does not set goes back to the hub as the hub holds it, those
// nats.go's configuration types do not decode among them. It raises a limit or a replica count
// below the declared one, sets the subjects, the discard rule, the duplicate window, the message
// size, roll-ups, direct gets and the declared metadata, and removes a source, a republish, a
// subject transform, a mirror and each metadata key the row does not declare but the server's own.
// nats-server v2.15.1 promotes a mirror to a normal stream with its stored messages when an update
// removes it (configUpdateCheckLocked, server/stream.go:2591-2592).
// A row that declares atomic batch publishes (topology.Store.AllowAtomic) has its stream made with
// allow_atomic on, which nats.go's StreamConfig cannot carry (createConfig), and a row whose stream
// takes per-message TTLs (topology.Store.AllowMsgTTL for a bucket) has it made with allow_msg_ttl
// on, which its Config carries; a stream of such a row that lacks either gets it, and Apply never
// turns it off there (compareStream).
//
// It never lowers a byte limit, a message limit, a per-subject message limit (a bucket's history),
// an age, a replica count or a consumer's limit of unacknowledged deliveries, where a limit of 0 or
// less, no limit, is the highest: a lower per-subject limit deletes stored messages at once
// (fileStore.UpdateConfig, server/filestore.go:792-797). It never changes retention, since a change
// from limits to interest deletes the stored messages no consumer wants, nor a key nats-server
// changes on no update: a stream's storage (server/stream.go:2569-2571), deny delete or deny purge
// turned off, and each key StreamRules and ConsumerRules give a refusal of the server's, among them
// a stream's per-message TTLs turned off and a consumer's durability, deliver subject, ack policy,
// storage, deliver policy and waiting requests. Nor does it change a key Check holds no rule for.
// For each such difference it sends no request and returns a Refusal, all of them joined in its
// error, beside the changes it made. It deletes nothing, and where nothing differs it sends no
// request but the reads. Any other error ends it at once, with the changes it made so far. Each
// read is bounded by requestTimeout within ctx (readConfig), and each create and update by ctx
// alone.
//
// It updates an existing consumer with the update action alone, in both naming modes, which
// nats-server refuses for a consumer the hub lacks: one that vanished after the read is not made
// again, and Apply reports that outcome; the next Check reports the durable missing, or owed (Check).
// In the fresh consumer-name mode (FreshNames), Apply never creates a declared consumer the
// table marks topology.Consumer.FreshlyNamed, whether it just made the consumer's stream or the hub
// held it already: Dispatch makes its durable under a fresh name. It creates every other declared
// consumer that the read found missing, in either mode, and in fixed mode (FixedNames) every one,
// with the create action, which nats-server refuses where a consumer of another configuration took
// the name meanwhile.
//
// A create or an update the hub answers ErrCodeTemporarilyUnavailable ends Apply with an
// UnansweredWrite naming the changes that write carried, since the hub may have made it.
func Apply(ctx context.Context, conn Requester, stores []topology.Store, names ConsumerNames) ([]Change, error) {
	var changes []Change
	var refusals []error
	for _, store := range stores {
		made, refused, err := applyStore(ctx, conn, store, names)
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
func applyStore(ctx context.Context, conn Requester, store topology.Store, names ConsumerNames) ([]Change, []error, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found {
		if err := makeStream(ctx, conn, createConfig{StreamConfig: store.Config(), AllowAtomicPublish: store.AllowAtomic}); err != nil {
			return nil, nil, unansweredWrite(err, Change{Stream: name})
		}
		changes := []Change{{Stream: name}}
		for _, consumer := range store.Consumers {
			if names == FreshNames && consumer.FreshlyNamed {
				continue
			}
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
			err = request(ctx, conn, streamUpdateSubject(name), body, nil)
		}
		if err != nil {
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(name, ""), err), changes...)
		}
	}
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, update.legacy.Replicas, consumer, names)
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
func applyConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer, names ConsumerNames) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	held, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	if !found {
		if names == FreshNames && consumer.FreshlyNamed {
			return nil, nil, nil
		}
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
			err = request(ctx, conn, consumerCreateSubject(stream, durable, update.legacy), body, nil)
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

// createConfig is the configuration a create of a store's stream sends: the row's Config, with the
// allow_atomic its row declares (topology.Store.AllowAtomic), which nats.go v1.55.0's StreamConfig
// cannot carry.
type createConfig struct {
	nats.StreamConfig
	// AllowAtomicPublish is allow_atomic: atomic batch publishes.
	AllowAtomicPublish bool `json:"allow_atomic,omitempty"`
}

// makeStream creates the stream config declares.
func makeStream(ctx context.Context, conn Requester, config createConfig) error {
	body, err := json.Marshal(config)
	if err == nil {
		err = request(ctx, conn, streamCreateSubject(config.Name), body, nil)
	}
	if err != nil {
		return fmt.Errorf("make %s: %w", named(config.Name, ""), err)
	}
	return nil
}

// makeConsumer creates consumer on stream and returns the change naming it.
func makeConsumer(ctx context.Context, conn Requester, stream string, consumer topology.Consumer) (Change, error) {
	config := consumer.Config
	body, err := json.Marshal(consumerRequest{Stream: stream, Config: config, Action: "create"})
	if err == nil {
		err = request(ctx, conn, consumerCreateSubject(stream, config.Durable, config), body, nil)
	}
	if err != nil {
		return Change{}, fmt.Errorf("make %s: %w", named(stream, config.Durable), err)
	}
	return Change{Stream: stream, Consumer: config.Durable}, nil
}

// update is the configuration an update of a stream or a consumer sends, held, a raw
// configuration, and legacy, its legacy decode with the declared values set.
type update[C any] struct {
	held   rawConfig
	legacy C
}

// updated is the update Apply sends for compared, with a change for each declared field and each
// key Apply sets and a Refusal for each it leaves as the hub holds it: compared's raw configuration
// with each declared field Apply sets at the value setFields writes, each other key Apply sets back
// at its default, removed where the default is absent, and every other key as the hub holds it.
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

// fieldKeys are the JSON keys a change of the declared field named field sets: the metadata for a
// metadata key, both filter keys for the filter subjects, and its own name otherwise.
func fieldKeys(field string) []string {
	switch {
	case strings.HasPrefix(field, metadataPrefix):
		return []string{"metadata"}
	case field == "filter_subject":
		return []string{"filter_subject", "filter_subjects"}
	}
	return []string{field}
}

// removeMetadata removes each of names from config's metadata, and the metadata where none is
// left.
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
