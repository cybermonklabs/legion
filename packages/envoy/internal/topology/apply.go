package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/topology"
)

// Change is one change Apply made to the hub: a stream or a consumer it made (Field ""), or a field
// of one that it set.
type Change struct {
	// Stream is the stream's name, KV_<bucket> for a bucket, or OBJ_<store> for an object store.
	Stream string
	// Consumer is the consumer's name, "" for the stream itself.
	Consumer string
	// Field is the field set, by its name in the JetStream API, as Difference names it.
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

// Refusal is a difference Apply leaves as the hub holds it, with its reason.
type Refusal struct {
	Difference
	Reason string
}

// Error names the store, the field, both values and the reason.
func (r *Refusal) Error() string {
	return r.Difference.String() + ": " + r.Reason
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
// Overlap is two streams whose subjects overlap (topology.SubjectsOverlap).
type Overlap struct {
	Stream, Subject     string
	Other, OtherSubject string
}

// Error names both streams and both subjects.
func (o *Overlap) Error() string {
	return fmt.Sprintf("stream %s's subject %s overlaps stream %s's subject %s: Apply makes and updates no store of a table whose streams overlap",
		o.Stream, o.Subject, o.Other, o.OtherSubject)
}

// Apply makes missing stores and their declared consumers through conn and updates existing
// configurations in place. It compares every raw configuration key as Check does, preserving keys
// it refuses to change and returning a Refusal for each. It deletes nothing, sets no byte limit
// below the stored bytes, and lowers no other limit or replica count. A table whose subjects
// overlap is refused before any request. A refused declared stream-field change keeps the
// stream's old topology stamps; an undeclared metadata refusal does not prevent stamp updates.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
// request but the reads. Any other error ends it at once, with the changes it made so far. ctx
// bounds each request.
=======
// A new notification stream gets a fresh identity; every existing stream keeps its identity.
// Undeclared custom metadata is reported and refused, never removed. An existing consumer is
// updated with the update action alone, so one that vanishes after its read is never
// recreated under that name. In fresh mode Dispatch alone creates its durable; other declared
// consumers keep their fixed names in both modes. A dependent consumer write waits for the
// parent's actual replica assignment, then reads the consumer again. This wait uses ctx's
// deadline, or requestTimeout when ctx has none. Each request retains its own requestTimeout.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// It updates an existing consumer with the update action alone, in both naming modes, which
// nats-server refuses for a consumer the hub lacks: one that vanished after the read is not made
// again, and Apply reports that outcome. The next fresh-mode Check reports the missing durable as
// owed. In the fresh consumer-name mode (FreshNames), Apply never creates a declared consumer,
// whether it just made the consumer's stream or the hub held it already: Dispatch makes its durable
// under a fresh name. In fixed mode (FixedNames), it creates a declared consumer that the read
// found missing, with the create action, which nats-server refuses where a consumer of another
// configuration took the name meanwhile.
=======
// Once every store is made or updated, each row's consumer source (topology.Store.ConsumerSource)
// is judged as Check judges it (judgeSource). On a stream that holds no source, Apply makes the
// first epoch's consumer on the origin, at sequence 1 and in the declared shape, then adds the
// source through it to the stream with one update of its configuration as read (applySource):
// both on a hub with neither stream, and on one whose stream was there before its origin. Every
// other difference of a consumer source it leaves and refuses: it never removes, replaces or adds
// a second source, and never changes, removes or makes again an epoch's consumer, so a source of a
// later epoch whose consumer is missing is refused and nothing is made. A table whose consumer
// sources topology.ValidateSources refuses is refused before any request.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func Apply(ctx context.Context, conn Requester, stores []topology.Store, names ConsumerNames) ([]Change, error) {
	if err := overlaps(stores); err != nil {
		return nil, err
	}
	if err := topology.ValidateSources(stores); err != nil {
		return nil, err
	}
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
	for _, store := range stores {
		if store.ConsumerSource == nil {
			continue
		}
		made, refused, err := applySource(ctx, conn, store)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, errors.Join(append(refusals, err)...)
		}
	}
	return changes, errors.Join(refusals...)
}

// applySource is Apply's work on store's consumer source, once every store is made: on a stream
// that holds no source it waits for the origin's assignment at its copies, makes the first epoch's
// consumer on it at sequence 1 (topology.ConsumerSource.Consumer) with the create action, which
// the server refuses where a consumer of that name holds another configuration, and then sends
// one update of the stream's configuration as read with the first epoch's source set
// (topology.ConsumerSource.Source); every other difference judgeSource finds it returns as a
// refusal, and changes nothing.
func applySource(ctx context.Context, conn Requester, store topology.Store) ([]Change, []error, error) {
	judged, err := judgeSource(ctx, conn, store)
	if err != nil || !judged.found {
		return nil, nil, err
	}
	if !judged.missing {
		refusals := make([]error, len(judged.differences))
		for i := range judged.differences {
			refusals[i] = &judged.differences[i]
		}
		return nil, refusals, nil
	}
	source, name := store.ConsumerSource, store.Name()
	originHeld, _, found, err := readConfig(ctx, conn, streamInfoSubject(source.Origin), errCodeStreamNotFound)
	if err == nil && !found {
		err = errors.New("the origin is missing")
	}
	var origin nats.StreamConfig
	if err == nil {
		origin, err = legacyConfig[nats.StreamConfig](originHeld)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("make the source of %s: read %s: %w", named(name, ""), named(source.Origin, ""), err)
	}
	if origin.Replicas > 1 {
		if err := AwaitStreamAssignment(ctx, conn, source.Origin, origin.Replicas); err != nil {
			return nil, nil, fmt.Errorf("make %s: %w", named(source.Origin, source.ConsumerName(1)), err)
		}
	}
	made, err := makeConsumer(ctx, conn, source.Origin, topology.Consumer{Config: source.Consumer(1, 1, origin.Replicas)})
	if err != nil {
		return nil, nil, err
	}
	changes := []Change{made}
	declared := judged.differences[0].Declared
	sources, err := json.Marshal([]topology.WireSource{source.Source(1)})
	if err == nil {
		held := maps.Clone(judged.held)
		held[topology.SettingSources] = sources
		var body []byte
		if body, err = json.Marshal(held); err == nil {
			err = request(ctx, conn, streamUpdateSubject(name), body, nil)
		}
	}
	if err != nil {
		return changes, nil, fmt.Errorf("add the source of %s: %w", named(name, ""), err)
	}
	return append(changes, Change{Stream: name, Field: topology.SettingSources, From: "none", To: declared}), nil, nil
}

// overlaps reports every overlapping pair before Apply sends any request.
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

// applyStore is Apply's work on one store.
func applyStore(ctx context.Context, conn Requester, store topology.Store, names ConsumerNames) ([]Change, []error, error) {
	name := store.Name()
	held, stored, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		if err := makeStream(ctx, conn, store.Config()); err != nil {
			return nil, nil, unansweredWrite(err, Change{Stream: name})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		if err := makeStream(ctx, conn, store.Config()); err != nil {
			return nil, nil, err
=======
		config := store.CreateConfig()
		if name == topology.Stream {
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[topology.StreamIDMetadataKey] = nuid.Next()
		}
		if err := makeStream(ctx, conn, config); err != nil {
			return nil, nil, err
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		}
		changes := []Change{{Stream: name}}
		for _, consumer := range store.Consumers {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			if names == FreshNames && consumer.FreshlyNamed {
				continue
			}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
			if names == FreshNames && freshNamed(name, consumer) {
				continue
			}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			change, err := makeConsumer(ctx, conn, name, consumer)
			if err != nil {
				return changes, nil, unansweredWrite(err, Change{Stream: name, Consumer: consumer.Config.Durable})
			}
			changes = append(changes, change)
		}
		return changes, nil, nil
	}
	compared, err := compareStream(store, held, stored)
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

// applyConsumer updates only an existing consumer, or creates one the naming mode permits.
func applyConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer, names ConsumerNames) ([]Change, []error, error) {
	durable := consumer.Config.Durable
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	held, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	if !found {
		if names == FreshNames && consumer.FreshlyNamed {
			return nil, nil, nil
		}
		change, err := makeConsumer(ctx, conn, stream, consumer)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	held, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	if !found {
		if names == FreshNames {
			return nil, nil, nil
		}
		change, err := makeConsumer(ctx, conn, stream, consumer)
=======
	existed, assignmentChecked := false, false
	var refusals []error
	for {
		held, _, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		if err != nil {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			return nil, nil, unansweredWrite(err, Change{Stream: stream, Consumer: durable})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			return nil, nil, err
=======
			return nil, refusals, fmt.Errorf("read %s: %w", named(stream, durable), err)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		}
		if !found {
			if existed {
				return nil, refusals, fmt.Errorf("update %s: it vanished while waiting for the parent assignment; nothing was made under its name", named(stream, durable))
			}
			if names == FreshNames && freshNamed(stream, consumer) {
				return nil, nil, nil
			}
			copies := replicasOf(consumer.Config, streamReplicas)
			if !assignmentChecked && copies > 1 && copies <= streamReplicas {
				if err := AwaitStreamAssignment(ctx, conn, stream, copies); err != nil {
					return nil, nil, fmt.Errorf("make %s: %w", named(stream, durable), err)
				}
				assignmentChecked = true
				continue
			}
			change, err := makeConsumer(ctx, conn, stream, consumer)
			if err != nil {
				return nil, nil, err
			}
			return []Change{change}, nil, nil
		}
		existed = true
		compared, err := compareConsumer(consumer, held, streamReplicas)
		if err != nil {
			return nil, refusals, fmt.Errorf("read %s: %w", named(stream, durable), err)
		}
		update, changes, refused, err := updated(compared, stream, durable)
		refusals = refused
		if err != nil {
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(stream, durable), err), changes...)
		}
		copies := replicasOf(update.legacy, streamReplicas)
		if len(changes) > 0 && !assignmentChecked && copies > replicasOf(compared.deployed, streamReplicas) && copies <= streamReplicas {
			if err := AwaitStreamAssignment(ctx, conn, stream, copies); err != nil {
				return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
			}
			assignmentChecked = true
			continue
		}
		if len(changes) > 0 {
			body, err := json.Marshal(ConsumerRequest{Stream: stream, Config: update.held, Action: "update"})
			if err == nil {
				err = request(ctx, conn, consumerCreateSubject(stream, durable, update.legacy), body, nil)
			}
			if isAPIError(err, errCodeConsumerDoesNotExist) {
				return nil, refusals, fmt.Errorf("update %s: it vanished after the read; nothing was made under its name: %w", named(stream, durable), err)
			}
			if err != nil {
				return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
			}
		}
		return changes, refusals, nil
	}
}

// assignmentInterval follows streamset's pause between STREAM.INFO lookups of accepted changes.
const assignmentInterval = 25 * time.Millisecond

// AwaitStreamAssignment waits, through conn, until stream's assignment holds copies peers, the one a
// consumer of that many copies on it needs before its create: Apply's before a dependent consumer
// write, and envoy-infra streams update's before the first epoch's consumer of a consumer source
// on an origin it may have just made. Config.Replicas reports the accepted count before the
// assignment reaches it. Cluster.Replicas can include desired peers too (nats-server's
// clusterInfo), so the wait also requires no Cluster.Desired. Cluster.Replicas lists followers, so
// len(cluster.Replicas)+1 includes the named leader. Offline or non-current peers still count: this
// is not an all-replicas-online barrier. The wait uses ctx's deadline, or requestTimeout when ctx
// has none.
func AwaitStreamAssignment(ctx context.Context, conn Requester, stream string, copies int) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for stream %s's %d-copy assignment: %w", stream, copies, err)
		}
		var info struct {
			Config *struct {
				Replicas int `json:"num_replicas"`
			} `json:"config"`
			Cluster *nats.ClusterInfo `json:"cluster"`
		}
		if err := request(ctx, conn, streamInfoSubject(stream), nil, &info); err != nil {
			return fmt.Errorf("wait for stream %s's %d-copy assignment: %w", stream, copies, err)
		}
		if info.Config == nil {
			return fmt.Errorf("wait for stream %s's %d-copy assignment: the answer holds no config", stream, copies)
		}
		cluster := info.Cluster
		if info.Config.Replicas >= copies && cluster != nil && cluster.Leader != "" && cluster.Desired == nil && len(cluster.Replicas)+1 >= copies {
			return nil
		}
		if timer == nil {
			timer = time.NewTimer(assignmentInterval)
		} else {
			timer.Reset(assignmentInterval)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for stream %s's %d-copy assignment: %w", stream, copies, ctx.Err())
		case <-timer.C:
		}
	}
}

// makeStream creates the stream config declares, with the allow_atomic its row declares
// (topology.Store.CreateConfig), which nats.go's StreamConfig cannot carry.
func makeStream(ctx context.Context, conn Requester, config topology.WireConfig) error {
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
	body, err := json.Marshal(ConsumerRequest{Stream: stream, Config: config, Action: "create"})
	if err == nil {
		err = request(ctx, conn, consumerCreateSubject(stream, config.Durable, config), body, nil)
	}
	if err != nil {
		return Change{}, fmt.Errorf("make %s: %w", named(stream, config.Durable), err)
	}
	return Change{Stream: stream, Consumer: config.Durable}, nil
}

// update holds the raw configuration sent by an update and its legacy decode.
type update[C any] struct {
	held   rawConfig
	legacy C
}

// updated sets each permitted difference and keeps every refused value in the raw configuration.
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
	for _, key := range compared.keys {
		if key.refused != "" {
			refusals = append(refusals, &Refusal{Difference: key.difference(stream, consumer), Reason: key.refused})
			continue
		}
		changes = append(changes, Change{Stream: stream, Consumer: consumer, Field: key.key, From: key.deployed, To: key.declared})
		if key.value == nil {
			delete(config, key.key)
		} else {
			config[key.key] = key.value
		}
	}
	return update[C]{held: config, legacy: legacy}, changes, refusals, nil
}

// fieldKeys are the JSON keys a change of the declared field sets.
func fieldKeys(field string) []string {
	switch {
	case strings.HasPrefix(field, metadataPrefix):
		return []string{"metadata"}
	case field == "filter_subject":
		return []string{"filter_subject", "filter_subjects"}
	}
	return []string{field}
}

// setFields writes permitted declared values and reports every refused field.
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
