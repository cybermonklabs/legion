package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/topology"
)

type Change struct {
	Stream   string
	Consumer string
	Field    string
	From, To string
	// Owed is why Apply left the change to another step: a store it left unmade (Field ""), or a
	// field it left as the hub holds it (From) where its row declares To.
	Owed string
	// Owing is which kind of step Owed leaves the change to; it is set exactly where Owed is.
	Owing Owing
	// Held marks a reserved row the hold left as the hub holds it (Options.Hold).
	Held bool
}

// Owing is the kind of step an owed change waits for.
type Owing int

const (
	// OwedUnresolved is a store whose byte limit or max_msg_size waits for an input its owners owe,
	// or the max_msg_size of such a store the hub holds.
	OwedUnresolved Owing = iota + 1
	// OwedLane is a keyed lane, which only the held streams update adds.
	OwedLane
	// OwedHeldUpdate is a field only the held streams update sets, such as allow_batched.
	OwedHeldUpdate
	// OwedWithheld is a withheld row's stream (CapturesOwed): the stream itself where the hub lacks
	// it, else its subjects, and each other field an update of it would have set.
	OwedWithheld
	// OwedStoreUnmade is a declared consumer of a withheld row's stream that the hub lacks: only the
	// topology Job makes it, once the stream stands.
	OwedStoreUnmade
	// OwedAwaited is what OwedWithheld is, of a row that a later run can make or widen with no change
	// of a setting (CapturesAwaited).
	OwedAwaited
)

func (c Change) String() string {
	switch {
	case c.Held:
		return "held " + named(c.Stream, c.Consumer) + ": " + reservedHeld
	case c.Owed != "" && c.Field == "":
		return "left " + named(c.Stream, c.Consumer) + " unmade: " + c.Owed
	case c.Owed != "":
		return fmt.Sprintf("left %s: %s is %s, declared %s: owed, %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To, c.Owed)
	case c.Field == "":
		return "made " + named(c.Stream, c.Consumer)
	}
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To)
}

const (
	reservedHeld     = "the row is reserved, and the hold (ENVOY_TOPOLOGY_HOLD) leaves it to its stack's Envoy operator, who makes and changes it by held provisioning"
	reservedAfterCut = "the row is reserved, and after the stack's cut only held provisioning by its Envoy operator makes its stream"
)

// ConsumerOfUnmadeStream is the Owed of a declared consumer of a withheld row's absent stream
// (OwedStoreUnmade).
const ConsumerOfUnmadeStream = "its stream is withheld, and only the topology Job makes this consumer, once the stream stands"

// Withholding judges the captures a row adds to its stream. captures are the subjects a create of
// the stream would take, or those the row declares that the stream lacks, its keyed lanes left out
// of both. Apply asks it right before the create or update that adds them.
type Withholding func(ctx context.Context, captures []string) Verdict

// Verdict is what a Withholding finds. The zero Verdict withholds nothing.
type Verdict struct {
	Outcome Outcome
	// Why is what the row waits for, or what refuses its captures.
	Why string
}

// Outcome is what becomes of a row that adds captures.
type Outcome int

const (
	// CapturesAllowed withholds nothing.
	CapturesAllowed Outcome = iota
	// CapturesOwed withholds the row until what it waits for changes, such as a stack's setting.
	CapturesOwed
	// CapturesAwaited withholds the row until a later run, which can go on with no such change.
	CapturesAwaited
	// CapturesRefused withholds the row for a fault.
	CapturesRefused
)

func (v Verdict) on(left Difference) Difference {
	switch v.Outcome {
	case CapturesOwed:
		left.Owed, left.Owing = v.Why, OwedWithheld
	case CapturesAwaited:
		left.Owed, left.Owing = v.Why, OwedAwaited
	case CapturesRefused:
		left.Refused = v.Why
	}
	return left
}

func (w Withholding) judge(ctx context.Context, captures []string) Verdict {
	if w == nil || len(captures) == 0 {
		return Verdict{}
	}
	return w(ctx, slices.Clone(captures))
}

// unrefused is w for a run that adds none of the row's captures itself (Options.enables): it has no
// capture to refuse, so the rule that keeps the run from the stream answers instead.
func (w Withholding) unrefused() Withholding {
	return func(ctx context.Context, captures []string) Verdict {
		if verdict := w.judge(ctx, captures); verdict.Outcome != CapturesRefused {
			return verdict
		}
		return Verdict{}
	}
}

// Options are how Apply treats the table's rows beyond their settings.
type Options struct {
	// Hold holds each reserved row (topology.Store.Reserved) whose stream the hub holds: Apply sends
	// no create or update of its stream or of its consumers, makes each declared consumer of it that
	// the hub lacks, and refuses every other difference of it, each raise it would make without the
	// hold included.
	Hold bool
	// BeforeCut is whether the run's stack has not cut. Under the hold, and only before the cut, Apply
	// makes a reserved row's absent stream: its first creation, one create of the complete row that
	// the hub refuses where the stream exists, then a read back compared with the row, then the
	// row's declared consumers. After the cut, and without the hold, it refuses a reserved row's
	// absent stream and its declared consumers, since only held provisioning makes them then.
	BeforeCut bool
	// Withheld, where set, is asked for each row that adds captures. Apply sends no create or update
	// of a withheld row's stream, the hold and the cut aside. Where the captures are owed or awaited,
	// it returns an absent stream owed (OwedWithheld, OwedAwaited) with its declared consumers
	// (OwedStoreUnmade), and a standing one's subjects and each other field its update would have set
	// owed, and refuses none of them. Where they are refused and the run would have added them, it
	// returns a Refusal with Enable in place of each owed change but the consumers'.
	Withheld Withholding
}

// enables is whether a run under o adds a row's captures itself, by a create where found is false
// and by an update where it is true.
func (o Options) enables(store topology.Store, found bool) bool {
	switch {
	case !store.Reserved:
		return true
	case found:
		return !o.Hold
	}
	return o.Hold && o.BeforeCut
}

// RoomRefusal is a stream the hub refused to update, or with Create to make, for want of file-store
// room (nats-server's checkAllLimits: JetStream error code 10047, or 10005 naming insufficient
// storage). Changes are those the update carried, and none of them applied; a create has none.
type RoomRefusal struct {
	Stream  string
	Create  bool
	Changes []Change
	Err     error
}

func (r *RoomRefusal) Error() string {
	if r.Create {
		return fmt.Sprintf("make %s: the hub has no file-store room for it, so neither it nor a consumer of it is made: %v", named(r.Stream, ""), r.Err)
	}
	return fmt.Sprintf("update %s: the hub has no file-store room for it, so none of it applied: %v", named(r.Stream, ""), r.Err)
}

func (r *RoomRefusal) Unwrap() error { return r.Err }

func createRefusedForRoom(stream string, err error) *RoomRefusal {
	if !isRoomRefusal(err) {
		return nil
	}
	var answer *APIError
	errors.As(err, &answer)
	return &RoomRefusal{Stream: stream, Create: true, Err: answer}
}

func isRoomRefusal(err error) bool {
	var answer *APIError
	return errors.As(err, &answer) && (answer.ErrCode == errCodeStorageResourcesExceeded ||
		answer.ErrCode == ErrCodeNoSuitablePeers && strings.Contains(answer.Description, "insufficient storage"))
}

// MissingBucket is a bucket a listener copies (topology.Store.Copied) that the hub lacks. Apply
// makes none: a copied bucket made again, empty, loses each write a listener acknowledged.
type MissingBucket struct {
	Stream string
	Bucket string
}

func (m *MissingBucket) Error() string {
	return fmt.Sprintf("%s is missing: it holds %s, a bucket a listener copies, and no apply makes a copied bucket", named(m.Stream, ""), m.Bucket)
}

type Refusal struct {
	Difference
	Reason string
	// Enable marks captures the run was to add and Withheld refused (CapturesRefused), or another
	// field of the update that would have added them.
	Enable bool
}

func (r *Refusal) Error() string {
	return r.String() + ": " + r.Reason
}

// Overlap is two stores whose subjects overlap (topology.SubjectsOverlap), which Apply refuses
// before it sends any request.
type Overlap struct {
	Stream, Subject     string
	Other, OtherSubject string
}

func (o *Overlap) Error() string {
	return fmt.Sprintf("stream %s's subject %s overlaps stream %s's subject %s: Apply makes and updates no store of a table whose streams overlap",
		o.Stream, o.Subject, o.Other, o.OtherSubject)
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

// Apply makes, through conn, each stream of stores and each declared consumer the hub lacks, a
// stream before its consumers, and returns one change for each it made. For a stream or consumer
// the hub holds, it reads the raw configuration nats-server returns and compares every key of it
// as Check does. Where some key differs that Apply may set, it sends one update: the
// hub's raw configuration with each declared field at its row's value and each other differing
// key at the value nats-server gives a create that omits it, removed where the server omits it,
// one change for each; every key it does not set goes back to the hub as the hub holds it, those
// nats.go's configuration types do not decode among them. It raises a limit or a replica count
// below the declared one, sets the subjects, the discard rule, the duplicate window, the message
// size, the consumer limit, roll-ups, direct gets, the declared republish and the declared
// metadata, and removes a source, a republish the row does not declare, a subject transform, a
// mirror and each metadata key the row does not declare but the
// server's own, a stream's identity (topology.StreamIDMetadataKey), its recovery records
// (topology.RecoveryMetadataPrefix) and the listener builds' generation stamp
// (topology.StreamGenerationMetadataKey), which it keeps. nats-server v2.15.1 promotes a mirror to
// a normal stream with its stored messages when an update removes it (configUpdateCheckLocked,
// server/stream.go:2591-2592).
//
// A store that carries a stream identity (topology.Store.CarriesStreamID) is made with a fresh one,
// and an existing such store that holds none, such as a KV_envoy_presence another table made, is
// given a fresh one in its update, once, in place, its other settings and its stored keys kept, and
// before its declared consumers are made. A store whose byte limit or max_msg_size is unresolved
// (topology.Store.Unresolved) is never made: Apply returns a change that names it and its owed
// inputs (Change.Owed), and makes none of its consumers; such a store the hub holds keeps its byte
// limit, and its max_msg_size, which Apply returns as an owed change. A bucket a listener copies
// (topology.Store.Copied) is never made either: Apply returns a MissingBucket for one the hub
// lacks and goes on to the next store, and updates one the hub holds
// as any other store. A stream is made without its keyed lanes, the subjects only the held streams
// update adds (topology.Store.HeldSubjects), and an existing one keeps each it holds; for each the
// stream lacks, and for its fast batches (topology.Store.AllowBatched), which Apply neither sets
// nor clears, Apply returns a change that names the field as owed (Change.Owed). A table whose
// subjects overlap is refused before any request. It sends no create or update of a withheld row's
// stream (Options.Withheld).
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
// For each such difference it leaves the key as the hub holds it and returns a Refusal, all of
// them joined in its error, beside the changes it made; the update it sends for the store's other
// keys, its topology stamps among them, still applies.
// It deletes nothing, and where nothing differs it sends no request but the reads. A stream update
// or create the hub refuses for want of file-store room is a RoomRefusal: Apply goes on to an
// updated stream's consumers, at the copies the hub holds, makes none of an unmade stream's, and
// goes on to the next store. Any other error ends it at once,
// with the changes it made so far. Each read is bounded by requestTimeout within ctx (readConfig),
// and each create and update by bus.RequestTimeout within ctx (write). A write whose answer was
// lost may have been applied. Under options.Hold it holds each reserved row (Options).
//
// It updates an existing consumer with the update action alone, which nats-server refuses for a
// consumer the hub lacks: one that vanished after the read is not made again, and Apply reports
// that outcome; the next Check reports the durable missing. It creates each declared consumer that
// the read found missing with the create action, which nats-server refuses where a consumer of
// another configuration took the name meanwhile. Before it makes a consumer of more than one copy,
// or raises a consumer's copies, it waits until the stream's assignment holds that many peers, has
// a leader, no desired placement and every replica current (awaitStreamAssignment).
//
// A create or an update the hub answers ErrCodeTemporarilyUnavailable ends Apply with an
// UnansweredWrite naming the changes that write carried, since the hub may have made it.
func Apply(ctx context.Context, conn Requester, stores []topology.Store, options Options) ([]Change, error) {
	if err := overlaps(stores); err != nil {
		return nil, err
	}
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

func applyStore(ctx context.Context, conn Requester, store topology.Store, options Options) ([]Change, []error, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found && store.Unresolved() {
		return []Change{{Stream: name, Owed: unresolvedReason(store), Owing: OwedUnresolved}}, nil, nil
	}
	withheld := options.Withheld
	if !options.enables(store, found) {
		withheld = withheld.unrefused()
	}
	if !found {
		if verdict := withheld.judge(ctx, store.CreateConfig().Subjects); verdict.Outcome != CapturesAllowed {
			changes, refusals := leave(withheldAbsent(store, verdict))
			return changes, refusals, nil
		}
	}
	switch {
	case store.Reserved && !found && options.Hold && options.BeforeCut:
		return firstCreation(ctx, conn, store)
	case store.Reserved && !found:
		return reservedAbsent(store, options.Hold)
	case store.Reserved && options.Hold:
		return holdStore(ctx, conn, store, held, withheld)
	}
	if !found {
		if store.Copied {
			return nil, []error{&MissingBucket{Stream: name, Bucket: strings.TrimPrefix(name, "KV_")}}, nil
		}
		config := createConfig(store)
		if err := makeStream(ctx, conn, config); err != nil {
			if refusal := createRefusedForRoom(name, err); refusal != nil {
				return nil, []error{refusal}, nil
			}
			return nil, nil, unansweredWrite(err, Change{Stream: name})
		}
		changes := append([]Change{{Stream: name}}, owedChanges(createdOwed(store))...)
		for _, consumer := range store.Consumers {
			made, _, err := applyConsumer(ctx, conn, name, config.Replicas, consumer, false)
			changes = append(changes, made...)
			if err != nil {
				return changes, nil, err
			}
		}
		return changes, nil, nil
	}
	compared, err := compareStream(ctx, store, held, withheld)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	update, changes, refusals, err := updated(compared, name, "")
	if err != nil {
		return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
	}
	replicas := update.legacy.Replicas
	var left []Difference
	if compared.withheld.Outcome != CapturesAllowed {
		replicas = compared.deployed.Replicas
		for _, change := range changes {
			left = append(left, compared.withheld.on(Difference{Stream: name, Field: change.Field, Declared: change.To, Deployed: change.From}))
		}
		changes = nil
	} else if len(changes) > 0 {
		body, err := json.Marshal(update.held)
		if err == nil {
			err = write(ctx, conn, streamUpdateSubject(name), body)
		}
		switch {
		case isRoomRefusal(err):
			refusals = append(refusals, &RoomRefusal{Stream: name, Changes: changes, Err: err})
			changes, replicas = nil, compared.deployed.Replicas
		case err != nil:
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(name, ""), err), changes...)
		}
	}
	owed, refused := leave(append(left, compared.owedDifferences(name, "")...))
	changes = append(changes, owed...)
	refusals = append(refusals, refused...)
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, replicas, consumer, false)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, refusals, err
		}
	}
	return changes, refusals, nil
}

func createConfig(store topology.Store) topology.WireConfig {
	config := store.CreateConfig()
	if store.CarriesStreamID() {
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		config.Metadata[topology.StreamIDMetadataKey] = id.New()
	}
	return config
}

func withheldAbsent(store topology.Store, verdict Verdict) []Difference {
	left := []Difference{verdict.on(Difference{Stream: store.Name()})}
	for _, consumer := range store.Consumers {
		left = append(left, Difference{Stream: store.Name(), Consumer: consumer.Config.Durable, Owed: ConsumerOfUnmadeStream, Owing: OwedStoreUnmade})
	}
	return left
}

// leave is Apply's findings of what it leaves as the hub holds it.
func leave(left []Difference) ([]Change, []error) {
	var owed []Difference
	var refusals []error
	for _, difference := range left {
		if difference.Refused == "" {
			owed = append(owed, difference)
			continue
		}
		why := difference.Refused
		difference.Refused = ""
		refusals = append(refusals, &Refusal{Difference: difference, Reason: why, Enable: true})
	}
	return owedChanges(owed), refusals
}

func firstCreation(ctx context.Context, conn Requester, store topology.Store) ([]Change, []error, error) {
	name := store.Name()
	if err := makeStream(ctx, conn, createConfig(store)); err != nil {
		if refusal := createRefusedForRoom(name, err); refusal != nil {
			return nil, []error{refusal}, nil
		}
		if !isAPIError(err, errCodeStreamNameExists) {
			return nil, nil, unansweredWrite(err, Change{Stream: name})
		}
		held, _, err := heldAfterCreate(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound, named(name, ""), err)
		if err != nil {
			return nil, nil, err
		}
		return holdStore(ctx, conn, store, held, nil)
	}
	changes := []Change{{Stream: name}}
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	switch {
	case err != nil:
		return changes, nil, fmt.Errorf("read %s back after its create: %w", named(name, ""), err)
	case !found:
		return changes, nil, fmt.Errorf("read %s back after its create: the hub holds no such stream", named(name, ""))
	}
	compared, err := compareStream(ctx, store, held, nil)
	if err != nil {
		return changes, nil, fmt.Errorf("read %s back after its create: %w", named(name, ""), err)
	}
	refusals := compared.heldRefusals(name, "")
	changes = append(changes, owedChanges(compared.owedDifferences(name, ""))...)
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, compared.deployed.Replicas, consumer, true)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, refusals, err
		}
	}
	return changes, refusals, nil
}

func reservedAbsent(store topology.Store, hold bool) ([]Change, []error, error) {
	name := store.Name()
	var changes []Change
	if hold {
		changes = []Change{{Stream: name, Held: true}}
	}
	refusals := []error{&Refusal{Difference: Difference{Stream: name}, Reason: reservedAfterCut}}
	for _, consumer := range store.Consumers {
		refusals = append(refusals, &Refusal{Difference: Difference{Stream: name, Consumer: consumer.Config.Durable}, Reason: reservedAfterCut})
	}
	return changes, refusals, nil
}

func holdStore(ctx context.Context, conn Requester, store topology.Store, held rawConfig, withheld Withholding) ([]Change, []error, error) {
	name := store.Name()
	changes := []Change{{Stream: name, Held: true}}
	compared, err := compareStream(ctx, store, held, withheld)
	if err != nil {
		return changes, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	refusals := compared.heldRefusals(name, "")
	changes = append(changes, owedChanges(compared.owedDifferences(name, ""))...)
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, compared.deployed.Replicas, consumer, true)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, refusals, err
		}
	}
	return changes, refusals, nil
}

func owedChanges(owed []Difference) []Change {
	changes := make([]Change, 0, len(owed))
	for _, difference := range owed {
		changes = append(changes, Change{Stream: difference.Stream, Consumer: difference.Consumer, Field: difference.Field,
			From: difference.Deployed, To: difference.Declared, Owed: difference.Owed, Owing: difference.Owing})
	}
	return changes
}

func applyConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer, hold bool) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	existed, assigned := false, false
	for {
		held, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
		}
		if !found {
			if existed {
				return nil, nil, fmt.Errorf("update %s: it vanished while Apply waited for its stream's assignment; nothing was made under its name", named(stream, durable))
			}
			copies := replicasOf(consumer.Config, streamReplicas)
			if !assigned && copies > 1 && copies <= streamReplicas {
				if err := awaitStreamAssignment(ctx, conn, stream, copies); err != nil {
					return nil, nil, fmt.Errorf("make %s: %w", named(stream, durable), err)
				}
				assigned = true
				continue
			}
			change, err := makeConsumer(ctx, conn, stream, consumer)
			if err != nil {
				return nil, nil, unansweredWrite(err, Change{Stream: stream, Consumer: durable})
			}
			return []Change{change}, nil, nil
		}
		existed = true
		compared, err := compareConsumer(consumer, held, streamReplicas)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
		}
		if hold {
			return nil, compared.heldRefusals(stream, durable), nil
		}
		update, changes, refusals, err := updated(compared, stream, durable)
		if err != nil {
			return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
		}
		copies := replicasOf(update.legacy, streamReplicas)
		if len(changes) > 0 && !assigned && copies > replicasOf(compared.deployed, streamReplicas) && copies <= streamReplicas {
			if err := awaitStreamAssignment(ctx, conn, stream, copies); err != nil {
				return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
			}
			assigned = true
			continue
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
}

const assignmentInterval = 25 * time.Millisecond

func awaitStreamAssignment(ctx context.Context, conn Requester, stream string, copies int) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for stream %s's %d-copy assignment: %w", stream, copies, ctx.Err())
		case <-timer.C:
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
		if assignedAt(info.Config.Replicas, info.Cluster, copies) {
			return nil
		}
		timer.Reset(assignmentInterval)
	}
}

func assignedAt(replicas int, cluster *nats.ClusterInfo, copies int) bool {
	if replicas < copies || cluster == nil || cluster.Leader == "" || cluster.Desired != nil || len(cluster.Replicas)+1 < copies {
		return false
	}
	for _, peer := range cluster.Replicas {
		if peer == nil || !peer.Current {
			return false
		}
	}
	return true
}

func makeStream(ctx context.Context, conn Requester, config topology.WireConfig) error {
	body, err := json.Marshal(config)
	if err == nil {
		err = write(ctx, conn, streamCreateSubject(config.Name), body)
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
		if key.owed != "" {
			continue
		}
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
