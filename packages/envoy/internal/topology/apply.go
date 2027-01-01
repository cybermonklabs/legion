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
	// OwedUnresolved is a store whose byte limit waits for a number that is not known yet.
	OwedUnresolved Owing = iota + 1
	// OwedLane is a keyed lane its stream lacks (topology.Store.HeldSubjects).
	OwedLane
	// OwedSmaller is a setting whose row would make something smaller: a limit, an age, a count of
	// copies. Apply names it and never sends it.
	OwedSmaller
	// OwedFirstLimit is a first byte or message limit of a stream that holds too much of it already
	// (firstLimitFill). Apply sets none: the row's limit is too small for what the hub holds.
	OwedFirstLimit
	// OwedFirstAge is the first age of a store that has none. Apply sets none: the server deletes the stored
	// messages older than a new age at once.
	OwedFirstAge
	// OwedNewerRelease is what only a later release's table can have set: a captured subject, or a deny of
	// deletes or purges, that the row does not declare. Apply leaves both as the hub holds them.
	OwedNewerRelease
	// OwedWithheld is what a row lacks while the auth service has to deny it first (Withholding): one subject
	// of its stream, or the stream itself where the hub holds none and each of its subjects waits.
	OwedWithheld
	// OwedStoreUnmade is a declared consumer of a withheld row's stream that the hub lacks: only the
	// topology Job makes it, once the stream stands.
	OwedStoreUnmade
)

// madeStream is the change of a stream made with limit as its byte limit, which a cap can put below its row's.
func madeStream(store topology.Store, limit int64) Change {
	change := Change{Stream: store.Name()}
	if declared := store.Config().MaxBytes; limit != declared {
		change.From, change.To = show(declared), show(limit)
	}
	return change
}

func (c Change) String() string {
	switch {
	case c.Held:
		return "held " + named(c.Stream, c.Consumer) + ": " + reservedHeld
	case c.Owed != "" && c.Field == "":
		return "left " + named(c.Stream, c.Consumer) + " unmade: " + c.Owed
	case c.Owed != "":
		return fmt.Sprintf("left %s: %s is %s, declared %s: owed, %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To, c.Owed)
	case c.Field == "" && c.To != "":
		return fmt.Sprintf("made %s with max_bytes %s, below the declared %s", named(c.Stream, c.Consumer), c.To, c.From)
	case c.Field == "":
		return "made " + named(c.Stream, c.Consumer)
	}
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To)
}

const reservedHeld = "the row is reserved, and the hold (ENVOY_TOPOLOGY_HOLD) leaves it as the hub holds it"

// ConsumerOfUnmadeStream is the Owed of a declared consumer of a withheld row's absent stream
// (OwedStoreUnmade).
const ConsumerOfUnmadeStream = "its stream is withheld, and only the topology Job makes this consumer, once the stream stands"

// Withholding says why captures wait, and "" where they do not. captures are the subjects a create of a
// stream would take, or one subject alone.
type Withholding func(captures []string) string

func (w Withholding) reason(captures []string) string {
	if w == nil || len(captures) == 0 {
		return ""
	}
	return w(slices.Clone(captures))
}

// Options are how Apply treats the table's rows beyond their settings.
type Options struct {
	// Hold holds each reserved row (topology.Store.Reserved) whose stream the hub holds: Apply sends
	// no create or update of its stream or of its consumers, makes each declared consumer of it that
	// the hub lacks, and refuses every other difference of it, each raise it would make without the
	// hold included.
	Hold bool
	// MakeMissing is whether Apply makes a store whose loss an empty one would hide: a bucket a listener
	// copies (topology.Store.Copied) and a reserved row's stream, under the hold and without it. Without
	// MakeMissing Apply sends no create of one the hub lacks and returns a MissingStore for it.
	MakeMissing bool
	// Restoring is whether a person restores the hub's stores before a run makes one again. Apply then
	// makes no store that stands in $G either (topology.Store.Global): it returns a MissingStore for each
	// one the hub lacks, a withheld row's included. No run sets it with MakeMissing.
	Restoring bool
	// Lost, where set, is the stores and consumers that somebody has called lost for good: Apply makes each
	// again, empty, whatever Restoring and MakeMissing say.
	Lost *Lost
	// Withheld, where set, is asked for each subject that Apply would add to a stream. One that waits is
	// left out and returned owed (OwedWithheld), and a later run adds it in place; each other subject and
	// setting of the row applies. Where every subject of a stream that the hub lacks waits, Apply sends no
	// create, whatever the other options say, and returns the stream owed (OwedWithheld) with its declared
	// consumers (OwedStoreUnmade).
	Withheld Withholding
	// LowerEmpty is whether Apply gives a stream that holds no message the smaller byte limit of its row,
	// where the row allows it (topology.Store.LowersWhenEmpty).
	LowerEmpty bool
	// Lowered, where set, is whether an Apply under these options has lowered a byte limit. Apply sets it. A
	// caller that applies again shares one, since the hub can still refuse a later Apply's raise for the room
	// that an earlier one made (updateStream).
	Lowered *bool
}

// Lost is the stores and consumers that somebody has called lost for good.
type Lost struct {
	// Covers reports whether the stream is one of them, or with a consumer whether that consumer is one or
	// is made again with its stream.
	Covers func(stream, consumer string) bool
	// Making is called before the create of each one. Its error ends Apply, with that one not made.
	Making func(ctx context.Context, stream, consumer string) error
	// Stands is called for each of the streams that the hub holds, or once Apply has made it, before its
	// consumers. Its error ends Apply.
	Stands func(ctx context.Context, stream string) error
}

func (l *Lost) covers(stream, consumer string) bool { return l != nil && l.Covers(stream, consumer) }

func (l *Lost) making(ctx context.Context, stream, consumer string) error {
	if !l.covers(stream, consumer) {
		return nil
	}
	return l.Making(ctx, stream, consumer)
}

func (l *Lost) stands(ctx context.Context, stream string) error {
	if !l.covers(stream, "") {
		return nil
	}
	return l.Stands(ctx, stream)
}

func (o Options) lowers(store topology.Store, stored storedState) bool {
	return o.LowerEmpty && store.LowersWhenEmpty && stored.Messages == 0 && stored.Bytes == 0
}

// order is the indexes of stores in the order Apply takes them. A stream whose limit it may lower comes
// first: nats-server refuses a raise for which the other streams' limits leave no room.
func (o Options) order(stores []topology.Store) []int {
	var first, rest []int
	for i, store := range stores {
		if o.LowerEmpty && store.LowersWhenEmpty {
			first = append(first, i)
		} else {
			rest = append(rest, i)
		}
	}
	return append(first, rest...)
}

func (o Options) makes(store topology.Store) bool {
	if o.restores(store) {
		return false
	}
	return o.MakeMissing || o.Lost.covers(store.Name(), "") || !store.Copied && !store.Reserved
}

func (o Options) restores(store topology.Store) bool {
	return o.Restoring && store.Global && !o.Lost.covers(store.Name(), "")
}

// absent is what Apply does about a store the hub lacks: the subjects it makes the store with, or the
// store with its declared consumers as owed, or the store named missing.
func (o Options) absent(store topology.Store) (subjects []string, owed []Change, missing *MissingStore) {
	subjects = store.CreateConfig().Subjects
	if !o.restores(store) {
		if why := o.Withheld.reason(subjects); why != "" {
			subjects = slices.DeleteFunc(subjects, func(subject string) bool { return o.Withheld.reason([]string{subject}) != "" })
			if len(subjects) == 0 {
				return nil, withheldAbsent(store, why), nil
			}
		}
	}
	if o.makes(store) {
		return subjects, nil, nil
	}
	missing = &MissingStore{Stream: store.Name()}
	if store.Copied {
		missing.Bucket = store.Bucket.Bucket
	}
	return nil, nil, missing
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

// MissingStore is a store the hub lacks and Options do not let Apply make. Made again it is empty: an
// empty list of private projects, for one, would send private text out as public.
type MissingStore struct {
	Stream string
	// Bucket is the bucket the stream holds where a listener copies it, and empty for any other store.
	Bucket string
}

func (m *MissingStore) Error() string {
	what := "an empty one would hide the loss of what it held"
	if m.Bucket != "" {
		what = "it holds " + m.Bucket + ", a bucket a listener copies"
	}
	return fmt.Sprintf("%s is missing: %s, and this run may not make it again, empty", named(m.Stream, ""), what)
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
	var answer *APIError
	if errors.As(err, &answer) && answer.momentary() {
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
// nats.go's configuration types do not decode among them. After each create and each update it reads
// the stream or the consumer back, and a setting other than it meant ends it with an error
// (confirmStream, confirmConsumer). It raises a limit or a replica count
// below the declared one, sets the first byte or message limit of a stream that refuses a new message
// when it is full and holds at most 70% of the limit, sets the subjects, the discard rule, the duplicate window, the message
// size, the consumer limit, roll-ups, direct gets, the declared republish and the declared
// metadata, and removes a source, a republish the row does not declare, a subject transform, a
// mirror and each metadata key the row does not declare but the
// server's own, a stream's identity (topology.StreamIDMetadataKey), its recovery records
// (topology.RecoveryMetadataPrefix) and the listener builds' generation stamp
// (topology.StreamGenerationMetadataKey), which it keeps. nats-server v2.15.1 promotes a mirror to
// a normal stream with its stored messages when an update removes it (configUpdateCheckLocked,
// server/stream.go:2591-2592).
//
// Each store is made with a fresh stream identity, a random one: one derived from the store could be the
// one an operator's recovery replaced. An existing store
// whose readers need one (topology.Store.AdoptsStreamID) and that holds none, such as a
// KV_envoy_presence another table made, is given a fresh one in its update, once, in place, its other
// settings and its stored keys kept, and before its declared consumers are made. Where two calls give one
// at the same time, the later update stands. Where another call made a store after the read, Apply reads it again and keeps the
// identity it holds. A store whose byte limit is unresolved
// (topology.Store.Unresolved) is never made: Apply returns a change that names it and its owed
// inputs (Change.Owed), and makes none of its consumers; such a store the hub holds keeps its byte
// limit. A bucket a listener copies and a reserved row's stream that the hub lacks are made under
// Options.MakeMissing alone: without it Apply returns a MissingStore for each and goes on to the next
// store. Under Options.Restoring that holds for each store that stands in $G. A stream is made without its keyed lanes (topology.Store.HeldSubjects), and an existing one
// keeps each it holds; for each the stream lacks Apply returns a change that names it as owed
// (Change.Owed). ENVOY_NOTIFICATIONS' fast batches (allow_batched) stay as the hub has them. A table
// whose subjects overlap is refused before any request. A stream is made, or updated, without the subjects
// that Options.Withheld holds back, and not made at all where it holds back each. A store or a consumer
// that Options.Lost covers is made again, empty.
//
// Apply gives a store that stands an identity (topology.Store.AdoptsStreamID) only where the stream's leader
// answers that it holds none (bus.AnsweredByLeader): any other member can answer with the configuration from
// before the identity was given, and the update would put a second one in its place. A member that has just
// come back can lead the stream before it knows what the cluster decided meanwhile, so that leader must have
// led for settledTerm, by the time in the same answer. Until then the error is momentary (IsMomentary). Where
// topology.Store.CarriesStreamID is true, both rules hold for every update of the store, since the answer can
// also hold an identity that was replaced. Where nothing differs, Apply doesn't wait.
//
// A store with a cap below its declared byte limit (topology.Store.MaxBytesCap) is made with the cap as its
// limit, and the change says so. Where it stands with a limit between the two, Apply leaves that limit.
//
// A store with a cap below its declared byte limit (topology.Store.MaxBytesCap) is made with the cap as its
// limit, and the change says so. Where it stands with a limit between the two, Apply leaves that limit.
//
// It never lowers a byte limit, a message limit, a per-subject message limit (a bucket's history),
// an age, a replica count or a consumer's limit of unacknowledged deliveries, where a limit of 0 or
// less, no limit, is the highest: a lower per-subject limit deletes stored messages at once
// (fileStore.UpdateConfig, server/filestore.go:792-797). For each it leaves the hub's value, returns a
// change that names both values as owed (OwedSmaller), and refuses nothing. The one exception is the byte
// limit of an empty stream under Options.LowerEmpty. It refuses a first byte or
// message limit on a stream that discards old messages, and per-message TTLs turned on in a stream that
// holds a message. A first limit of which a stream holds more than 70% it leaves unset and returns as owed
// (OwedFirstLimit), and so it does the first age of a stream that has none (OwedFirstAge). A subject that
// the stream captures and the row does not declare, and a deny of deletes or purges that the row does not
// declare, stay and are returned as owed (OwedNewerRelease): a later release set them, and this one runs
// after it only where somebody took the release back. It never changes retention, since a
// change from limits to interest deletes the stored messages no consumer wants, nor a key nats-server
// changes on no update: a stream's storage (server/stream.go:2569-2571), and each key StreamRules and
// ConsumerRules give a refusal of the server's, among them
// a stream's per-message TTLs turned off and a consumer's durability, deliver subject, ack policy,
// storage, deliver policy and waiting requests. Nor does it change a key Check holds no rule for.
// For each refused difference it leaves the key as the hub holds it and returns a Refusal, all of
// them joined in its error, beside the changes it made; the update it sends for the store's other
// keys, its topology stamps among them, still applies.
// It deletes nothing, and where nothing differs it sends no request but the reads. A stream update
// or create the hub refuses for want of file-store room is a RoomRefusal, an update after this Apply, or one
// before it (Options.Lowered), lowered a limit only once roomWait has passed (updateStream): Apply goes on to an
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
// A create or an update the hub answers ErrCodeTemporarilyUnavailable, or ErrCodeNoSuitablePeers
// for a peer offline, ends Apply with an UnansweredWrite naming the changes that write carried,
// since the hub may have made it: each member keeps the requests it takes in a queue with no age
// limit and checks that it leads the meta group only when it handles one, so a member that leads
// by then can make the request after another member answered it (nats-server v2.15.4,
// server/jetstream_api.go: processJSAPIRoutedRequests, and each create and update handler).
func Apply(ctx context.Context, conn Requester, stores []topology.Store, options Options) ([]Change, error) {
	if err := overlaps(stores); err != nil {
		return nil, err
	}
	changes, refusals := make([][]Change, len(stores)), make([][]error, len(stores))
	var ended error
	lowered := options.Lowered
	if lowered == nil {
		lowered = new(bool)
	}
	for _, i := range options.order(stores) {
		changes[i], refusals[i], ended = applyStore(ctx, conn, stores[i], options, lowered)
		if ended != nil {
			break
		}
	}
	return slices.Concat(changes...), errors.Join(append(slices.Concat(refusals...), ended)...)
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

// applyStore sets lowered once it has lowered the stream's limit, or may have.
func applyStore(ctx context.Context, conn Requester, store topology.Store, options Options, lowered *bool) ([]Change, []error, error) {
	name := store.Name()
	held, found, code, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	eventline.APIErrorCode("applyStore", "STREAM.INFO", code)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found && store.Unresolved() {
		return []Change{{Stream: name, Owed: unresolvedReason(store), Owing: OwedUnresolved}}, nil, nil
	}
	if !found {
		subjects, owed, missing := options.absent(store)
		if missing != nil {
			return nil, []error{missing}, nil
		}
		if owed != nil {
			return owed, nil, nil
		}
		return makeStore(ctx, conn, store, subjects, options, lowered)
	}
	if err := options.Lost.stands(ctx, name); err != nil {
		return nil, nil, err
	}
	return applyHeld(ctx, conn, store, held, options, lowered)
}

func applyHeld(ctx context.Context, conn Requester, store topology.Store, held heldConfig, options Options, lowered *bool) ([]Change, []error, error) {
	name := store.Name()
	if store.Reserved && options.Hold {
		return holdStore(ctx, conn, store, held, options)
	}
	compared, err := compareStream(store, held, options)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	update, changes, refusals, err := updated(compared, name, "")
	if err != nil {
		return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
	}
	replicas := update.legacy.Replicas
	if len(changes) > 0 {
		if (compared.identifies || store.CarriesStreamID()) && !held.fromSettledLeader() {
			return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), errUnsettledLeader)
		}
		body, err := json.Marshal(update.held)
		if err == nil {
			err = updateStream(ctx, conn, name, body, *lowered)
		}
		switch {
		case isRoomRefusal(err):
			refusals = append(refusals, &RoomRefusal{Stream: name, Changes: changes, Err: err})
			changes, replicas = nil, compared.deployed.Replicas
		case err != nil:
			// The hub may have applied it all the same (UnansweredWrite), and then the next Apply lowers nothing.
			*lowered = *lowered || compared.lowers
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(name, ""), err), changes...)
		default:
			*lowered = *lowered || compared.lowers
			if _, err := confirmStream(ctx, conn, store, options, compared); err != nil {
				return changes, refusals, err
			}
		}
	}
	changes = append(changes, owedChanges(compared.owedDifferences(name, ""))...)
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, replicas, consumer, options.Lost, false)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, refusals, err
		}
	}
	return changes, refusals, nil
}

const (
	roomWait     = 5 * time.Second
	roomInterval = 100 * time.Millisecond
)

// updateStream sends a stream's update. Once a limit was lowered, it sends one that the hub
// refuses for want of file-store room again until roomWait has passed: the metadata leader judges a raise by
// the limits that it has applied itself (nats-server's jsClusteredStreamUpdateRequestLocked), while the
// lowering is answered by its stream's leader, which may be another server and apply it first.
func updateStream(ctx context.Context, conn Requester, name string, body []byte, lowered bool) error {
	end := time.Now().Add(roomWait)
	for {
		err := write(ctx, conn, streamUpdateSubject(name), body)
		eventline.APIErrorCode("updateStream", "STREAM.UPDATE", answerCode(err))
		if !lowered || !isRoomRefusal(err) || !time.Now().Before(end) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(roomInterval):
		}
	}
}

func withheldAbsent(store topology.Store, why string) []Change {
	owed := []Change{{Stream: store.Name(), Owed: why, Owing: OwedWithheld}}
	for _, consumer := range store.Consumers {
		owed = append(owed, Change{Stream: store.Name(), Consumer: consumer.Config.Durable, Owed: ConsumerOfUnmadeStream, Owing: OwedStoreUnmade})
	}
	return owed
}

func makeStore(ctx context.Context, conn Requester, store topology.Store, subjects []string, options Options, lowered *bool) ([]Change, []error, error) {
	name := store.Name()
	if err := options.Lost.making(ctx, name, ""); err != nil {
		return nil, nil, err
	}
	config := createConfig(store)
	config.Subjects = subjects
	created := madeStream(store, config.MaxBytes)
	if err := makeStream(ctx, conn, config); err != nil {
		if refusal := createRefusedForRoom(name, err); refusal != nil {
			return nil, []error{refusal}, nil
		}
		if !isAPIError(err, errCodeStreamNameExists) {
			return nil, nil, unansweredWrite(err, created)
		}
		held, _, code, err := heldAfterCreate(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound, named(name, ""), err)
		eventline.APIErrorCode("makeStore", "STREAM.INFO", code)
		if err == nil {
			err = options.Lost.stands(ctx, name)
		}
		if err != nil {
			return nil, nil, err
		}
		return applyHeld(ctx, conn, store, held, options, lowered)
	}
	changes := []Change{created}
	_, owed := subjectsToward(store, subjects, options.Withheld)
	made, err := confirmStream(ctx, conn, store, options, comparison[nats.StreamConfig]{owed: owed})
	if err == nil {
		err = options.Lost.stands(ctx, name)
	}
	if err != nil {
		return changes, nil, err
	}
	changes = append(changes, owedChanges(made.owed)...)
	for _, consumer := range store.Consumers {
		more, refused, err := applyConsumer(ctx, conn, name, made.deployed.Replicas, consumer, options.Lost, false)
		changes = append(changes, more...)
		if err != nil || len(refused) > 0 {
			return changes, refused, err
		}
	}
	return changes, nil, nil
}

// confirmStream reads the store's stream back after a write composed from before, and returns an error
// where the hub holds a setting other than the write meant.
func confirmStream(ctx context.Context, conn Requester, store topology.Store, options Options, before comparison[nats.StreamConfig]) (comparison[nats.StreamConfig], error) {
	name := store.Name()
	held, err := readBack(ctx, conn, "confirmStream", "STREAM.INFO", streamInfoSubject(name), errCodeStreamNotFound, named(name, ""))
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	after, err := compareStream(store, held, options)
	if err != nil {
		return after, fmt.Errorf("read %s back after its write: %w", named(name, ""), err)
	}
	return after, unmeant(before, after, name, "")
}

func confirmConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer, before comparison[nats.ConsumerConfig]) error {
	durable := consumer.Config.Durable
	held, err := readBack(ctx, conn, "confirmConsumer", "CONSUMER.INFO", consumerInfoSubject(stream, durable), errCodeConsumerNotFound, named(stream, durable))
	if err != nil {
		return err
	}
	after, err := compareConsumer(consumer, held, streamReplicas)
	if err != nil {
		return fmt.Errorf("read %s back after its write: %w", named(stream, durable), err)
	}
	return unmeant(before, after, stream, durable)
}

func readBack(ctx context.Context, conn Requester, caller, family, subject string, missing uint16, what string) (heldConfig, error) {
	held, found, code, err := readConfig(ctx, conn, subject, missing)
	eventline.APIErrorCode(caller, family, code)
	switch {
	case err != nil:
		return heldConfig{}, fmt.Errorf("read %s back after its write: %w", what, err)
	case !found:
		return heldConfig{}, fmt.Errorf("read %s back after its write: the hub holds none", what)
	}
	return held, nil
}

// unmeant compares what the hub holds after a write with what the write meant: each difference after it
// must be one the write left, at the value the hub held before, and each kept setting must stand.
func unmeant[C any](before, after comparison[C], stream, consumer string) error {
	left := map[Difference]bool{}
	for _, difference := range before.left(stream, consumer) {
		left[difference.plain()] = true
	}
	var found []string
	for _, difference := range after.differences(stream, consumer) {
		if plain := difference.plain(); !left[plain] {
			found = append(found, fmt.Sprintf("%s is %s and not %s", showField(plain.Field), plain.Deployed, plain.Declared))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(before.kept)) {
		held, stands := after.kept[key]
		if !stands {
			held = "absent"
		}
		if meant := before.kept[key]; held != meant || !stands {
			found = append(found, fmt.Sprintf("%s is %s and not %s", showField(key), held, meant))
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("after the write of %s the hub holds other settings than this run meant: %s", named(stream, consumer), strings.Join(found, ", "))
}

func holdStore(ctx context.Context, conn Requester, store topology.Store, held heldConfig, options Options) ([]Change, []error, error) {
	name := store.Name()
	changes := []Change{{Stream: name, Held: true}}
	compared, err := compareStream(store, held, options)
	if err != nil {
		return changes, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	refusals := compared.heldRefusals(name, "")
	changes = append(changes, owedChanges(compared.owedDifferences(name, ""))...)
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, compared.deployed.Replicas, consumer, options.Lost, true)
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

func applyConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer, lost *Lost, hold bool) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	existed, assigned := false, false
	for {
		held, found, code, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
		eventline.APIErrorCode("applyConsumer", "CONSUMER.INFO", code)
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
			if err := lost.making(ctx, stream, durable); err != nil {
				return nil, nil, err
			}
			change, err := makeConsumer(ctx, conn, stream, consumer)
			if err != nil {
				return nil, nil, unansweredWrite(err, Change{Stream: stream, Consumer: durable})
			}
			return []Change{change}, nil, confirmConsumer(ctx, conn, stream, streamReplicas, consumer, comparison[nats.ConsumerConfig]{})
		}
		existed = true
		compared, err := compareConsumer(consumer, held, streamReplicas)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
		}
		owed := owedChanges(compared.owedDifferences(stream, durable))
		if hold {
			return owed, compared.heldRefusals(stream, durable), nil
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
				eventline.APIErrorCode("applyConsumer", "CONSUMER.CREATE", answerCode(err))
			}
			if isAPIError(err, errCodeConsumerDoesNotExist) {
				return nil, refusals, fmt.Errorf("update %s: it vanished after the read; nothing was made under its name: %w", named(stream, durable), err)
			}
			if err != nil {
				return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(stream, durable), err), changes...)
			}
			if err := confirmConsumer(ctx, conn, stream, streamReplicas, consumer, compared); err != nil {
				return changes, refusals, err
			}
		}
		return append(changes, owed...), refusals, nil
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
		err := request(ctx, conn, streamInfoSubject(stream), nil, &info)
		eventline.APIErrorCode("awaitStreamAssignment", "STREAM.INFO", answerCode(err))
		if err != nil {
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
		if field.owed != "" {
			continue
		}
		if field.refused != "" {
			refusals = append(refusals, &Refusal{Difference: field.difference(stream, consumer), Reason: field.refused})
			continue
		}
		field.set(config)
		changes = append(changes, Change{Stream: stream, Consumer: consumer, Field: field.name, From: field.deployed, To: field.declared})
	}
	return changes, refusals
}
