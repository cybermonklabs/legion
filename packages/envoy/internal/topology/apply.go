package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/topology"
)

type Change struct {
	Stream   string
	Consumer string
	// Field is empty for a stream or consumer that was made. From and To are then empty too, but for a stream
	// made under a cap below its declared byte limit, where From is that limit and To the cap.
	Field    string
	From, To string
	// Owed is why Apply left the store, or the consumer of it, unmade.
	Owed string
}

func madeStream(store topology.Store, config nats.StreamConfig) Change {
	change := Change{Stream: config.Name}
	if declared := store.Config().MaxBytes; config.MaxBytes != declared {
		change.From, change.To = show(declared), show(config.MaxBytes)
	}
	return change
}

func (c Change) String() string {
	switch {
	case c.Owed != "":
		return "left " + named(c.Stream, c.Consumer) + " unmade: " + c.Owed
	case c.Field == "" && c.To != "":
		return fmt.Sprintf("made %s with max_bytes %s, below the declared %s", named(c.Stream, c.Consumer), c.To, c.From)
	case c.Field == "":
		return "made " + named(c.Stream, c.Consumer)
	}
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To)
}

// AwaitedAccounts is the Owed of a store that waits for the hub's accounts and of its consumers.
const AwaitedAccounts = "waiting for the hub's accounts: in $G, or where the server names no account, a run makes only the stores marked for $G and those ENVOY_NEW_STORES_IN_GLOBAL names"

// Options are how Apply and Check treat the table's rows beyond their settings.
type Options struct {
	// AwaitsAccounts, where set, is asked for each row whose stream the hub lacks. Apply sends no create of
	// one that waits for the hub's accounts, and returns it and each of its declared consumers owed. A row
	// the hub holds is not asked for: it is a row like any other.
	AwaitsAccounts func(topology.Store) bool
}

func awaitsAccounts(options []Options, store topology.Store) bool {
	return slices.ContainsFunc(options, func(o Options) bool { return o.AwaitsAccounts != nil && o.AwaitsAccounts(store) })
}

type Refusal struct {
	Difference
	Reason string
}

func (r *Refusal) Error() string {
	return r.String() + ": " + r.Reason
}

// OnlyRefusals reports whether err, an error of Apply or ApplyReaders, holds nothing but Refusals: the
// call then went through each of its stores or readers.
func OnlyRefusals(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return !slices.ContainsFunc(joined.Unwrap(), func(one error) bool { return !OnlyRefusals(one) })
	}
	var refusal *Refusal
	return err == nil || errors.As(err, &refusal)
}

type UnansweredWrite struct {
	Changes []Change
	Err     error
}

func (e *UnansweredWrite) Error() string { return e.Err.Error() }

func (e *UnansweredWrite) Unwrap() error { return e.Err }

func unansweredWrite(err error, changes ...Change) error {
	var answer *APIError
	if errors.As(err, &answer) && answer.momentary() {
		return &UnansweredWrite{Changes: changes, Err: err}
	}
	return err
}

// Apply makes, through conn, each stream of stores and each declared consumer the hub lacks, a
// stream before its consumers, and returns one change for each it made. A store the hub lacks that
// waits for the hub's accounts (Options.AwaitsAccounts) it leaves unmade, and returns one change with
// Owed for it and for each of its declared consumers. For a stream or consumer
// the hub holds, it reads the raw configuration nats-server returns and compares every key of it
// as Check does. Where some key differs that Apply may set, it sends one update: the
// hub's raw configuration with each declared field at its row's value and each other differing
// key at the value nats-server gives a create that omits it, removed where the server omits it,
// one change for each; every key it does not set goes back to the hub as the hub holds it, those
// nats.go's configuration types do not decode among them. It raises a limit or a replica count
// below the declared one, sets the subjects, the discard rule, the duplicate window, the message
// size, roll-ups, direct gets and the declared metadata, and removes a source, a republish, a
// subject transform, a mirror and each metadata key the row does not declare but the server's own.
// nats-server v2.15.1 promotes a mirror to a normal stream with its stored messages when an update
// removes it (configUpdateCheckLocked, server/stream.go:2591-2592).
//
// A store that carries an identity (topology.Store.CarriesStreamID) is made with a new random one.
// Apply keeps the identity such a store holds and its metadata keys that start
// topology.RecoveryMetadataPrefix. To such a store that holds no identity it gives a new random one, in
// place, which the change it returns calls a fresh identity: one derived from the store could be the
// one an operator's recovery replaced. Where two calls give one at the same time, the later update
// stands. Where another call made such a store after the read, Apply reads it again and keeps the
// identity it holds. No other store needs that: the server answers a second create of the same
// configuration as it answered the first, and two random identities never make the same one.
//
// Of a store that carries an identity Apply takes the configuration from the stream's leader alone
// (bus.AnsweredByLeader): any other member can answer with the configuration from before the identity
// was given or replaced, and the update would send that one back. A member that has just come back can
// lead the stream before it knows what the cluster decided meanwhile, so Apply updates such a store
// only where its leader has led for settledTerm, by the time in the same answer. Until then the error
// is momentary (IsMomentary). Where nothing differs, it doesn't wait.
//
// A store with a cap below its declared byte limit (topology.Store.MaxBytesCap) is made with the cap as its
// limit, and the change says so. Where it stands with a limit between the two, Apply leaves that limit.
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
// read is bounded by requestTimeout within ctx (readConfig), and each create and update by
// bus.RequestTimeout within ctx (write). A write whose answer was lost may have been applied.
//
// It updates an existing consumer with the update action alone, which nats-server refuses for a
// consumer the hub lacks: one that vanished after the read is not made again, and Apply reports
// that outcome; the next Check reports the durable missing. It creates each declared consumer that
// the read found missing with the create action, which nats-server refuses where a consumer of
// another configuration took the name meanwhile.
//
// A create or an update the hub answers ErrCodeTemporarilyUnavailable, or ErrCodeNoSuitablePeers
// for a peer offline, ends Apply with an UnansweredWrite naming the changes that write carried,
// since the hub may have made it: each member keeps the requests it takes in a queue with no age
// limit and checks that it leads the meta group only when it handles one, so a member that leads
// by then can make the request after another member answered it (nats-server v2.15.4,
// server/jetstream_api.go: processJSAPIRoutedRequests, and each create and update handler).
func Apply(ctx context.Context, conn Requester, stores []topology.Store, options ...Options) ([]Change, error) {
	var changes []Change
	var refusals []error
	for _, store := range stores {
		made, refused, err := applyStore(ctx, conn, store, options)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, errors.Join(append(refusals, err)...)
		}
	}
	return changes, errors.Join(refusals...)
}

func applyStore(ctx context.Context, conn Requester, store topology.Store, options []Options) ([]Change, []error, error) {
	name := store.Name()
	held, found, code, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	eventline.APIErrorCode("applyStore", "STREAM.INFO", code)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found && awaitsAccounts(options, store) {
		owed := []Change{{Stream: name, Owed: AwaitedAccounts}}
		for _, consumer := range store.Consumers {
			owed = append(owed, Change{Stream: name, Consumer: consumer.Config.Durable, Owed: AwaitedAccounts})
		}
		return owed, nil, nil
	}
	if !found {
		config := newStream(store)
		err := makeStream(ctx, conn, config)
		switch {
		case err == nil:
			changes := []Change{madeStream(store, config)}
			for _, consumer := range store.Consumers {
				change, err := makeConsumer(ctx, conn, name, consumer)
				if err != nil {
					return changes, nil, unansweredWrite(err, Change{Stream: name, Consumer: consumer.Config.Durable})
				}
				changes = append(changes, change)
			}
			return changes, nil, nil
		case store.CarriesStreamID() && isAPIError(err, errCodeStreamNameExists):
			held, _, code, err = heldAfterCreate(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound, named(name, ""), err)
			eventline.APIErrorCode("applyStore", "STREAM.INFO", code)
			if err != nil {
				return nil, nil, err
			}
		default:
			return nil, nil, unansweredWrite(err, madeStream(store, config))
		}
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
		if store.CarriesStreamID() && !held.fromSettledLeader() {
			return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), errUnsettledLeader)
		}
		body, err := json.Marshal(update.held)
		if err == nil {
			err = write(ctx, conn, streamUpdateSubject(name), body)
			eventline.APIErrorCode("applyStore", "STREAM.UPDATE", answerCode(err))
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
	held, found, code, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
	eventline.APIErrorCode("applyConsumer", "CONSUMER.INFO", code)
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
			eventline.APIErrorCode("applyConsumer", "CONSUMER.CREATE", answerCode(err))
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

func makeStream(ctx context.Context, conn Requester, config nats.StreamConfig) error {
	body, err := json.Marshal(config)
	if err == nil {
		err = write(ctx, conn, streamCreateSubject(config.Name), body)
		eventline.APIErrorCode("makeStream", "STREAM.CREATE", answerCode(err))
	}
	if err != nil {
		return fmt.Errorf("make %s: %w", named(config.Name, ""), err)
	}
	return nil
}

func makeConsumer(ctx context.Context, conn Requester, stream string, consumer topology.Consumer) (Change, error) {
	config := consumer.Config
	body, err := json.Marshal(consumerRequest{Stream: stream, Config: config, Action: "create"})
	if err == nil {
		err = write(ctx, conn, consumerCreateSubject(stream, config.Durable, config), body)
		eventline.APIErrorCode("makeConsumer", "CONSUMER.CREATE", answerCode(err))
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
