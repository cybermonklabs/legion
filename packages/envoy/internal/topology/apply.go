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
	// Owed is why Apply left a creation or consumer reconciliation pending (Field ""), or a
	// field as the hub holds it (From) where its row declares To.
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
	// OwedAdmissionRefused is a creation or update, or a consumer reconciliation left pending
	// with it, because Options.Admit refused the stream's added captures.
	OwedAdmissionRefused
	// OwedAdmissionWaits is a creation, update or consumer reconciliation left pending because
	// Options.Admit answered that the stream's admission waits (ErrAdmissionWaits).
	OwedAdmissionWaits
	// OwedStoreUnmade is a declared consumer of a stream Apply left unmade for its admission: only
	// the topology Job makes it, once it makes the stream.
	OwedStoreUnmade
)

func (c Change) String() string {
	switch {
	case c.Held:
		return "held " + named(c.Stream, c.Consumer) + ": " + reservedHeld
	case c.Owed != "" && c.Field == "" && c.Consumer != "" && (c.Owing == OwedAdmissionRefused || c.Owing == OwedAdmissionWaits):
		return "left " + named(c.Stream, c.Consumer) + " pending capture admission: " + c.Owed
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
	reservedHeld       = "the row is reserved, and the hold (ENVOY_TOPOLOGY_HOLD) leaves it to its stack's Envoy operator, who makes and changes it by held provisioning"
	reservedAfterCut   = "the row is reserved, and after the stack's cut only held provisioning by its Envoy operator makes its stream"
	reservedUnadmitted = "the row is reserved, and its first creation waits for the deny read to admit its captures"
)

// ConsumerOfUnmadeStream is the Owed of a declared consumer of a stream Apply left unmade for its
// admission (OwedStoreUnmade).
const ConsumerOfUnmadeStream = "its stream waits for its admission, and only the topology Job makes this consumer, once it makes the stream"

// ErrAdmissionWaits is wrapped by an Options.Admit error that does not refuse a stream's added
// captures but cannot judge them yet: Apply owes the changes as OwedAdmissionWaits, not OwedAdmissionRefused.
var ErrAdmissionWaits = errors.New("the admission waits")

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
	// Admit, where set, is asked before Apply creates a stream or updates one to add subjects,
	// with the stream's name and only the subjects that write adds. Where it returns an error,
	// Apply writes nothing of that store and returns the creation or update and each declared
	// consumer reconciliation owed with the error's words, OwedAdmissionWaits where the error
	// wraps ErrAdmissionWaits and OwedAdmissionRefused otherwise. Consumers of a stream left
	// unmade are instead owed as OwedStoreUnmade. A reserved row's absent stream it also refuses,
	// as the hold refuses every reserved store it leaves absent.
	Admit func(ctx context.Context, stream string, captures []string) error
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
// size, the consumer limit, roll-ups, direct gets, atomic publishing, message TTLs, the declared
// republish and metadata, and removes an undeclared source, republish, subject transform or mirror.
// It keeps the server's metadata, stream identities, recovery records and listener generation stamps.
// nats-server v2.15.1 promotes a mirror to a normal stream with its stored messages when an update
// removes it (configUpdateCheckLocked, server/stream.go:2591-2592).
//
// A store that carries a stream identity (topology.Store.CarriesStreamID) is made with a fresh one,
// and an existing such store that holds none is given a fresh one in its update, in place.
// Role stores and the mailbox stream get a fresh identity only on creation and keep an existing one.
// A store whose byte limit or max_msg_size is unresolved is never made; its owed inputs are returned.
// A copied bucket is never made; a missing one is returned as MissingBucket and other stores apply.
// Keyed lanes and fast batches stay owed to the held update, and missing create-only captures are
// refused. Overlapping store subjects are refused before any request, and each stream creation
// or capture-widening update passes options.Admit before any write of that store.
//
// It never lowers a byte limit, a message limit, a per-subject message limit (a bucket's history),
// an age, a replica count or a consumer's limit of unacknowledged deliveries, where a limit of 0 or
// less, no limit, is the highest: a lower per-subject limit deletes stored messages at once
// (fileStore.UpdateConfig, server/filestore.go:792-797). It never changes retention, since a change
// from limits to interest deletes the stored messages no consumer wants, nor a key nats-server
// changes on no update: a stream's storage (server/stream.go:2569-2571), deny delete, deny purge or
// per-message TTLs turned off, and each key StreamRules and ConsumerRules give a refusal of the
// server's. Nor does it change a key Check holds no rule for.
// Each refused key stays as the hub holds it while other keys and consumers still apply.
// A stream create or update refused for file-store room is returned as RoomRefusal; a failed
// create leaves its consumers unmade, and a failed update keeps consumers at the hub's replicas.
// Other errors end Apply with changes made so far. Reads and writes are bounded by their request
// timeouts within ctx. A write whose answer was lost may have applied.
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
	switch {
	case !found && store.Unresolved():
		return []Change{{Stream: name, Owed: unresolvedReason(store), Owing: OwedUnresolved}}, nil, nil
	case store.Reserved && !found && options.Hold && options.BeforeCut:
		return firstCreation(ctx, conn, store, options)
	case store.Reserved && !found:
		return reservedAbsent(store, options.Hold)
	case store.Reserved && options.Hold:
		return holdStore(ctx, conn, store, held)
	}
	if !found {
		if store.Copied {
			return nil, []error{&MissingBucket{Stream: name, Bucket: strings.TrimPrefix(name, "KV_")}}, nil
		}
		config := createConfig(store)
		if unadmitted := admitted(ctx, store, config.Subjects, nil, options); unadmitted != nil {
			return unadmitted, nil, nil
		}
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
	compared, err := compareStream(store, held)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	update, changes, refusals, err := updated(compared, name, "")
	if err != nil {
		return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
	}
	if options.Admit != nil && len(changes) > 0 {
		captures := addedSubjects(update.legacy.Subjects, compared.deployed.Subjects)
		if len(captures) > 0 {
			if unadmitted := admitted(ctx, store, captures, changes, options); unadmitted != nil {
				return append(unadmitted, owedChanges(compared.owedDifferences(name, ""))...), refusals, nil
			}
		}
	}
	replicas := update.legacy.Replicas
	if len(changes) > 0 {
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
	changes = append(changes, owedChanges(compared.owedDifferences(name, ""))...)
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
	if store.CarriesStreamID() || streamNeedsIdentity(store.Name()) {
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		config.Metadata[topology.StreamIDMetadataKey] = id.New()
	}
	return config
}

func admitted(ctx context.Context, store topology.Store, subjects []string, changes []Change, options Options) []Change {
	if options.Admit == nil {
		return nil
	}
	creating := len(changes) == 0
	if creating {
		subjects = slices.Clone(subjects)
	}
	name := store.Name()
	err := options.Admit(ctx, name, subjects)
	if err == nil {
		return nil
	}
	reason := err.Error()
	owing := OwedAdmissionRefused
	if errors.Is(err, ErrAdmissionWaits) {
		owing = OwedAdmissionWaits
	}
	if creating {
		changes = []Change{{Stream: name}}
	}
	for i := range changes {
		changes[i].Owed, changes[i].Owing = reason, owing
	}
	for _, consumer := range store.Consumers {
		change := Change{Stream: name, Consumer: consumer.Config.Durable, Owed: reason, Owing: owing}
		if creating {
			change.Owed, change.Owing = ConsumerOfUnmadeStream, OwedStoreUnmade
		}
		changes = append(changes, change)
	}
	return changes
}

func firstCreation(ctx context.Context, conn Requester, store topology.Store, options Options) ([]Change, []error, error) {
	name := store.Name()
	config := createConfig(store)
	if unadmitted := admitted(ctx, store, config.Subjects, nil, options); unadmitted != nil {
		return unadmitted, []error{&Refusal{Difference: Difference{Stream: name}, Reason: reservedUnadmitted}}, nil
	}
	if err := makeStream(ctx, conn, config); err != nil {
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
		return holdStore(ctx, conn, store, held)
	}
	changes := []Change{{Stream: name}}
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	switch {
	case err != nil:
		return changes, nil, fmt.Errorf("read %s back after its create: %w", named(name, ""), err)
	case !found:
		return changes, nil, fmt.Errorf("read %s back after its create: the hub holds no such stream", named(name, ""))
	}
	compared, err := compareStream(store, held)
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

func holdStore(ctx context.Context, conn Requester, store topology.Store, held rawConfig) ([]Change, []error, error) {
	name := store.Name()
	changes := []Change{{Stream: name, Held: true}}
	compared, err := compareStream(store, held)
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

func streamNeedsIdentity(name string) bool {
	return name == topology.MailboxStream || name == "KV_"+topology.RoleLeaseBucket || name == "KV_"+topology.RoleSuccessionBucket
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
