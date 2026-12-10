package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/topology"
)

// Change is one change Apply made to the hub: a stream or a consumer it made (Field ""), or a field
// of one that it set.
type Change struct {
	// Stream is the stream's name: a stream's own, KV_<bucket> for a bucket, or OBJ_<store> for an
	// object store.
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
// reason: a byte limit below the bytes the stream stores, which the server would cut the stored
// messages to; a message limit, a per-subject message limit, an age or a replica count above the
// declared one, which a lower value would cut; a change of retention, which could delete stored
// messages; or a change nats-server makes on no update.
type Refusal struct {
	Difference
	// Reason is why Apply leaves the difference.
	Reason string
}

// Error names the store, the field, both values and the reason.
func (r *Refusal) Error() string {
	return r.Difference.String() + ": " + r.Reason
}

// Overlap is two streams of a table whose subjects overlap: some subject matches Subject, a subject
// of Stream, and OtherSubject, a subject of Other (topology.SubjectsOverlap). nats-server makes no
// stream whose subjects overlap another's, so an apply of such a table would stop between two of
// its writes; Apply refuses the table whole instead, before it sends any request.
type Overlap struct {
	// Stream and Subject are the stream earlier in the table's order and its subject.
	Stream, Subject string
	// Other and OtherSubject are the later stream and its subject.
	Other, OtherSubject string
}

// Error names both streams and both subjects.
func (o *Overlap) Error() string {
	return fmt.Sprintf("stream %s's subject %s overlaps stream %s's subject %s: Apply makes and updates no store of a table whose streams overlap",
		o.Stream, o.Subject, o.Other, o.OtherSubject)
}

// Updater reads the hub's existing streams and consumers and updates them in place, through
// nats.go's jetstream client, which jetstream.JetStream supplies: its configuration types hold
// every field the server sets, those nats.go's legacy types have no field for among them. Apply
// reads and updates each existing store and consumer through it, and makes none through it: an
// update of a stream or a consumer the hub lacks is refused, never a create.
type Updater interface {
	Stream(ctx context.Context, stream string) (jetstream.Stream, error)
	UpdateStream(ctx context.Context, cfg jetstream.StreamConfig) (jetstream.Stream, error)
	// Consumer reads a pull consumer, and refuses a push consumer with jetstream.ErrNotPullConsumer.
	Consumer(ctx context.Context, stream, consumer string) (jetstream.Consumer, error)
	// PushConsumer reads a push consumer, one with a deliver subject.
	PushConsumer(ctx context.Context, stream, consumer string) (jetstream.PushConsumer, error)
	UpdateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error)
}

// Apply makes, through js, each stream of stores and, in fixed mode, each declared consumer the hub
// lacks, a stream before its consumers, and returns one change for each it made. A stream, a
// bucket's stream and an object store's stream are made alike, each with its row's rendered
// configuration (topology.Store.Config), which carries the table's version, the inputs' digest
// and, on the notification stream, the table's generation (topology.StreamGeneration). The
// notification stream is made with a fresh identity too, a nuid under
// topology.StreamIDMetadataKey, which no later apply changes.
//
// Before any request it reads every pair of stores' subjects, and where two streams' subjects
// overlap (topology.SubjectsOverlap) it sends nothing and returns an Overlap for each such pair,
// joined: nats-server would refuse the later stream's create, after the earlier writes.
//
// For a stream or consumer the hub holds, it compares the fields Check compares (streamFields,
// consumerFields), and where some field differs that Apply may set, it sends one update: the hub's
// configuration, which keeps every field the server sets, with the declared value of each such
// field, one change for each. It sets the byte limit wherever the bytes the stream stores fit
// under the declared one, raises a message limit, a per-subject message limit, an age or a replica
// count below the declared one, sets the subjects, the discard rule, the duplicate window, the
// message size, roll-ups, direct gets and each metadata key the row declares, and removes a
// source, a republish, a subject transform or a mirror, none of which a row declares. Every
// metadata key the row does not declare, the notification stream's identity among them, keeps the
// hub's value. nats-server v2.15.1 promotes a mirror to a normal stream with its stored messages
// when an update removes it (configUpdateCheckLocked, server/stream.go:2591-2592).
//
// It reads each stream and consumer the hub holds, and sends each update, through updater, the
// jetstream client, so that the update keeps every field the server holds that Apply does not set,
// those nats.go's legacy configuration types have no field for among them (modernUpdate): a
// consumer's priority policy, groups and pinned TTL, a stream's atomic and batched publish, which
// nats-server turns off on an update that omits them. js makes only what the read found missing.
//
// It never sets a byte limit below the bytes the stream stores at its read, since the server cuts
// the stored messages to a lower limit (fileStore.UpdateConfig). It never lowers a message limit,
// a per-subject message limit (a bucket's history), an age or a replica count, where a limit of 0
// or less, no limit, is the highest: a lower per-subject limit deletes stored messages at once
// (server/filestore.go:792-797). It never changes retention, since a change from limits to
// interest deletes the stored messages no consumer wants, nor a field nats-server changes on no
// update: a stream's storage (server/stream.go:2569-2571) or deny delete or deny purge turned off,
// and a consumer's durability, deliver subject, ack policy or storage. For each such difference it
// sends no request for it and returns a Refusal, all of them joined in its error, beside the
// changes it made; the Refusal of a byte limit names the stored bytes. It deletes nothing, and
// where nothing differs it sends no request but the reads. Any other error ends it at once, with
// the changes it made so far. ctx bounds each request.
//
// Existing consumers are updated only through updater, in both naming modes. Its update-only
// action cannot recreate a consumer that vanished after the read: Apply reports that outcome and
// makes nothing under its name. The next fresh-mode Check reports the missing durable as owed.
// In the fresh consumer-name mode (FreshNames), Apply never creates Dispatch's durable
// (freshNamed), whether it just made the durable's stream or the hub held it already: Dispatch
// makes it under a fresh name. It makes every other declared consumer the read found missing in
// both modes, as js does Dispatch's too in fixed mode (FixedNames).
func Apply(ctx context.Context, js nats.JetStreamContext, updater Updater, stores []topology.Store, names ConsumerNames) ([]Change, error) {
	if err := overlaps(stores); err != nil {
		return nil, err
	}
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

// overlaps is an Overlap for each subject of one of stores that overlaps a subject of a later one,
// in the table's order, joined, and nil where no two stores' subjects overlap.
func overlaps(stores []topology.Store) error {
	subjects := make([][]string, len(stores))
	for i, store := range stores {
		subjects[i] = store.Config().Subjects
	}
	var found []error
	for i := range stores {
		for j := i + 1; j < len(stores); j++ {
			for _, subject := range subjects[i] {
				for _, other := range subjects[j] {
					if topology.SubjectsOverlap(subject, other) {
						found = append(found, &Overlap{Stream: stores[i].Name(), Subject: subject, Other: stores[j].Name(), OtherSubject: other})
					}
				}
			}
		}
	}
	return errors.Join(found...)
}

// applyStore is Apply's work on one store in the consumer-name mode names: the changes it made,
// the differences it refused, and the error that ended it.
func applyStore(ctx context.Context, js nats.JetStreamContext, updater Updater, store topology.Store, names ConsumerNames) ([]Change, []error, error) {
	name := store.Name()
	declared := store.Config()
	stream, err := updater.Stream(ctx, name)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		if name == topology.Stream {
			if declared.Metadata == nil {
				declared.Metadata = map[string]string{}
			}
			declared.Metadata[topology.StreamIDMetadataKey] = nuid.Next()
		}
		if _, err := js.AddStream(&declared, nats.Context(ctx)); err != nil {
			return nil, nil, fmt.Errorf("make %s: %w", named(name, ""), err)
		}
		changes := []Change{{Stream: name}}
		for _, consumer := range store.Consumers {
			if names == FreshNames && freshNamed(name, consumer) {
				continue
			}
			change, err := makeConsumer(ctx, js, name, consumer)
			if err != nil {
				return changes, nil, err
			}
			changes = append(changes, change)
		}
		return changes, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	info := stream.CachedInfo()
	held := info.Config
	deployed, err := legacyConfig[nats.StreamConfig](held)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	update := deployed
	changes, refusals := setFields(streamFields(declared, deployed, info.State.Bytes), name, "", &update)
	if len(changes) > 0 {
		config, err := modernUpdate(held, update, legacyStreamKeys)
		if err != nil {
			return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
		}
		if _, err := updater.UpdateStream(ctx, config); err != nil {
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
func applyConsumer(ctx context.Context, js nats.JetStreamContext, updater Updater, stream string, streamReplicas int, consumer topology.Consumer, names ConsumerNames) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	info, err := readConsumer(ctx, updater, stream, durable)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		if names == FreshNames && freshNamed(stream, consumer) {
			return nil, nil, nil
		}
		change, err := makeConsumer(ctx, js, stream, consumer)
		if err != nil {
			return nil, nil, err
		}
		return []Change{change}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	deployed, err := legacyConfig[nats.ConsumerConfig](info.Config)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	update := deployed
	changes, refusals := setFields(consumerFields(consumer.Config, deployed, streamReplicas), stream, durable, &update)
	if len(changes) > 0 {
		config, err := modernUpdate(info.Config, update, legacyConsumerKeys)
		if err != nil {
			return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
		}
		if _, err := updater.UpdateConsumer(ctx, stream, config); err != nil {
			if errors.Is(err, jetstream.ErrConsumerDoesNotExist) {
				return nil, refusals, fmt.Errorf("update %s: it vanished after the read; nothing was made under its name: %w", named(stream, durable), err)
			}
			return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
		}
	}
	return changes, refusals, nil
}

// makeConsumer creates consumer on stream and returns the change naming it.
func makeConsumer(ctx context.Context, js nats.JetStreamContext, stream string, consumer topology.Consumer) (Change, error) {
	config := consumer.Config
	if _, err := js.AddConsumer(stream, &config, nats.Context(ctx)); err != nil {
		return Change{}, fmt.Errorf("make %s: %w", named(stream, config.Durable), err)
	}
	return Change{Stream: stream, Consumer: config.Durable}, nil
}

// readConsumer reads the consumer durable on stream through updater: a pull consumer through
// Consumer, and a push consumer, which Consumer refuses, through PushConsumer. A consumer that
// vanishes between the two reads is jetstream.ErrConsumerNotFound, as one the first read missed.
func readConsumer(ctx context.Context, updater Updater, stream, durable string) (*jetstream.ConsumerInfo, error) {
	pull, err := updater.Consumer(ctx, stream, durable)
	if err == nil {
		return pull.CachedInfo(), nil
	}
	if !errors.Is(err, jetstream.ErrNotPullConsumer) {
		return nil, err
	}
	push, err := updater.PushConsumer(ctx, stream, durable)
	if err != nil {
		return nil, err
	}
	return push.CachedInfo(), nil
}

// legacyStreamKeys and legacyConsumerKeys are the JSON keys of nats.go's legacy StreamConfig and
// ConsumerConfig (jsonKeys), read once.
var (
	legacyStreamKeys   = jsonKeys(reflect.TypeFor[nats.StreamConfig]())
	legacyConsumerKeys = jsonKeys(reflect.TypeFor[nats.ConsumerConfig]())
)

// legacyConfig is held, a configuration the jetstream client decoded, as nats.go's legacy type L
// decodes the same JSON: the type streamFields, consumerFields and setFields read and write. Both
// types speak the server's wire names.
func legacyConfig[L, M any](held M) (L, error) {
	var legacy L
	data, err := json.Marshal(held)
	if err != nil {
		return legacy, err
	}
	err = json.Unmarshal(data, &legacy)
	return legacy, err
}

// modernUpdate is the configuration an update sends for held, the hub's configuration as the
// jetstream client decoded it, where update is held's legacy decode with the declared values set
// (legacyConfig, setFields) and legacyKeys are the JSON keys of update's type: each key of
// legacyKeys at update's value, absent where update omits it, and every other key at held's value.
//
// It goes through JSON, not a hand mapping of one type's fields to the other's: both types speak
// the server's wire names, so every field Apply does not set keeps the hub's value, and a field a
// later nats.go adds to the jetstream client's type alone is kept with no edit here. A field the
// legacy update omits as empty, a removed source, mirror or republish among them, is absent from
// the update too, so the update removes it. A key of legacyKeys holds update's value whole, so a
// field the jetstream client's type nests in it and the legacy type lacks, a source's consumer,
// is not kept: Apply removes every source and mirror it finds.
func modernUpdate[M, L any](held M, update L, legacyKeys []string) (M, error) {
	var config M
	object, err := jsonObject(held)
	if err != nil {
		return config, err
	}
	for _, key := range legacyKeys {
		delete(object, key)
	}
	set, err := jsonObject(update)
	if err != nil {
		return config, err
	}
	maps.Copy(object, set)
	data, err := json.Marshal(object)
	if err != nil {
		return config, err
	}
	err = json.Unmarshal(data, &config)
	return config, err
}

// jsonObject is value marshaled to a JSON object, each key with its value's JSON.
func jsonObject(value any) (map[string]json.RawMessage, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	err = json.Unmarshal(data, &object)
	return object, err
}

// jsonKeys are the JSON keys encoding/json gives the fields of the struct type t: each exported
// field's tag name, or its Go name where its tag names none, the keys of an embedded struct whose
// tag names none, and no key for a field tagged "-".
func jsonKeys(t reflect.Type) []string {
	var keys []string
	for field := range t.Fields() {
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		embedded := field.Type
		if embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		if field.Anonymous && name == "" && embedded.Kind() == reflect.Struct {
			keys = append(keys, jsonKeys(embedded)...)
			continue
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		keys = append(keys, name)
	}
	return keys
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
