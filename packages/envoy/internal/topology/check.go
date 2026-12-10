package topology

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// Difference is one way the hub differs from the table: a stream or a consumer the hub lacks
// (Field ""), or a field of one that the hub holds at another value than its row declares.
type Difference struct {
	// Stream is the stream's name: a stream's own, KV_<bucket> for a bucket, or OBJ_<store> for an
	// object store.
	Stream string
	// Consumer is the consumer's name, "" for the stream itself.
	Consumer string
	// Field is the field by its name in the JetStream API (max_bytes; metadata.<key> for a
	// metadata key), "" for a stream or a consumer the hub lacks.
	Field string
	// Declared and Deployed are the row's value and the hub's, as a person reads them.
	Declared, Deployed string
}

// String is the line that names the difference.
func (d Difference) String() string {
	if d.Field == "" {
		return named(d.Stream, d.Consumer) + " is missing"
	}
	return fmt.Sprintf("%s: %s is %s, declared %s", named(d.Stream, d.Consumer), d.Field, d.Deployed, d.Declared)
}

// named names a stream, or a consumer on it, as a line names it.
func named(stream, consumer string) string {
	if consumer == "" {
		return "stream " + stream
	}
	return "consumer " + consumer + " on stream " + stream
}

// Owed is a declared consumer the hub lacks that Check counts as no difference: in the fresh
// consumer-name mode (FreshNames) its creator makes it, under a fresh name, and Apply never does.
// Dispatch's durable is the one such consumer the table declares (freshNamed).
type Owed struct {
	// Stream is the stream's name.
	Stream string
	// Consumer is the consumer's declared name.
	Consumer string
}

// String is the line that names the consumer and the creator it is owed to.
func (o Owed) String() string {
	return named(o.Stream, o.Consumer) + " is owed to its fresh-mode creator, Dispatch"
}

// Check reads, through js, the stream of each of stores and each of its declared consumers, and
// returns one difference for each field that differs from its row (streamFields, consumerFields)
// and one for each stream and consumer the hub lacks; a missing stream's consumers are missing
// too. A bucket's and an object store's stream are read as a stream's, and the metadata each row
// declares, the table's version and the inputs' digest on every store among it, is compared key
// by key: a hub applied for other inputs, such as another session age, differs in the digest on
// every store as well as in each setting the inputs change. It reads each stream's and consumer's
// info alone and sends no create, update or delete. ctx bounds each read.
//
// In the fresh consumer-name mode (FreshNames) it compares a declared consumer the hub holds under
// its declared name exactly as in the fixed mode, and returns Dispatch's durable (freshNamed),
// where the hub lacks it, also where it lacks the durable's stream, as Owed to its fresh-mode
// creator, which makes it under a fresh name, and not as a difference. Every other declared
// consumer the hub lacks is a difference in both modes. In the fixed mode (FixedNames) nothing is
// owed.
func Check(ctx context.Context, js nats.JetStreamContext, stores []topology.Store, names ConsumerNames) ([]Difference, []Owed, error) {
	var differences []Difference
	var owed []Owed
	lacks := func(stream string, consumer topology.Consumer) {
		durable := consumer.Config.Durable
		if names == FreshNames && freshNamed(stream, consumer) {
			owed = append(owed, Owed{Stream: stream, Consumer: durable})
			return
		}
		differences = append(differences, Difference{Stream: stream, Consumer: durable})
	}
	for _, store := range stores {
		name := store.Name()
		info, err := js.StreamInfo(name, nats.Context(ctx))
		if errors.Is(err, nats.ErrStreamNotFound) {
			differences = append(differences, Difference{Stream: name})
			for _, consumer := range store.Consumers {
				lacks(name, consumer)
			}
			continue
		}
		if err != nil {
			return differences, owed, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		for _, field := range streamFields(store.Config(), info.Config, info.State.Bytes) {
			differences = append(differences, field.difference(name, ""))
		}
		for _, consumer := range store.Consumers {
			durable := consumer.Config.Durable
			deployed, err := js.ConsumerInfo(name, durable, nats.Context(ctx))
			if errors.Is(err, nats.ErrConsumerNotFound) {
				lacks(name, consumer)
				continue
			}
			if err != nil {
				return differences, owed, fmt.Errorf("read %s: %w", named(name, durable), err)
			}
			for _, field := range consumerFields(consumer.Config, deployed.Config, info.Config.Replicas) {
				differences = append(differences, field.difference(name, durable))
			}
		}
	}
	return differences, owed, nil
}

// field is one field of a stream's or a consumer's configuration C whose deployed value differs
// from its row's, with what Apply does about it.
type field[C any] struct {
	name               string
	declared, deployed string
	// refused is why Apply leaves the field as the hub holds it, "" for a field Apply sets.
	refused string
	// set writes the declared value into the configuration Apply's update sends.
	set func(*C)
}

// difference is f as a difference of the stream, or of its consumer, that it is a field of.
func (f field[C]) difference(stream, consumer string) Difference {
	return Difference{Stream: stream, Consumer: consumer, Field: f.name, Declared: f.declared, Deployed: f.deployed}
}

// fields are the fields of one configuration that differ, in the order they are compared.
type fields[C any] []field[C]

// add adds the field name, whose declared and deployed values differ, which Apply refuses to change
// for the reason refused, or sets with set where refused is "".
func (f *fields[C]) add(name string, declared, deployed any, refused string, set func(*C)) {
	*f = append(*f, field[C]{name: name, declared: show(declared), deployed: show(deployed), refused: refused, set: set})
}

// limit adds the limit name where its declared and deployed values differ (sameLimit): Apply raises
// a deployed value below the declared one with set, and refuses to lower one above it, for the
// reason lowered.
func limit[C any, N number](f *fields[C], name string, declared, deployed N, lowered string, set func(*C)) {
	if sameLimit(declared, deployed) {
		return
	}
	refused := ""
	if lowers(declared, deployed) {
		refused = lowered
	}
	f.add(name, declared, deployed, refused, set)
}

// number is a limit's type.
type number interface{ ~int | ~int32 | ~int64 }

// sameLimit reports whether declared and deployed are the same limit, where every value of 0 or
// less is no limit, as NATS reads it.
func sameLimit[N number](declared, deployed N) bool {
	return declared == deployed || (declared <= 0 && deployed <= 0)
}

// lowers reports whether setting a limit to declared would lower deployed, where no limit (0 or
// less) is the highest.
func lowers[N number](declared, deployed N) bool {
	return declared > 0 && (deployed <= 0 || deployed > declared)
}

// The reasons Apply gives for a difference it leaves as the hub holds it.
const (
	loweredMessages        = "Apply never lowers a message limit: the server deletes the stored messages past a lower one"
	loweredPerSubject      = "Apply never lowers a per-subject message limit, a bucket's history: the server deletes the stored messages past a lower one at once"
	loweredAge             = "Apply never lowers an age: the server deletes the stored messages older than a lower one"
	loweredReplicas        = "Apply never lowers a replica count: the hub would keep fewer copies of what it stores"
	changedRetention       = "Apply never changes retention: a change from limits to interest deletes the stored messages no consumer wants"
	changedStorage         = "nats-server changes no stream's storage in place"
	deleteAllowed          = "nats-server turns no stream's deny delete off in place"
	purgeAllowed           = "nats-server turns no stream's deny purge off in place"
	msgTTLDisallowed       = "nats-server turns no stream's per-message TTL off in place"
	notDurable             = "nats-server makes no consumer of another name or durability in place"
	pushOrPull             = "nats-server turns no pull consumer into a push consumer, or back, and changes no push consumer's deliver subject, in place"
	changedAckPolicy       = "nats-server changes no consumer's ack policy in place"
	changedConsumerStorage = "nats-server changes no consumer's storage in place"
	stampsHeld             = "Apply refuses another difference of this stream, so it keeps the stream's topology stamps: a stamp of inputs it did not apply would say the stream holds them"
)

// streamFields are the compared fields in which deployed, a stream's configuration on the hub,
// which stores stored bytes, differs from declared, its row's, in this order: subjects (as a set),
// retention, storage, replicas, discard, age, byte limit, message limit, per-subject message limit,
// message size, duplicate window, roll-ups, deny delete, deny purge, direct gets, mirror direct
// gets, per-message TTLs (allow_msg_ttl, which Apply turns on and never off), each metadata key
// the row declares, and any source, mirror, republish or subject transform,
// which no row declares. Every other field, and every metadata key the row does not declare, the
// server's own "_nats." keys and the notification stream's identity among them, is not compared.
// declared is first given the server's defaults (withServerDefaults), so that a field a row leaves
// at Go's zero value equals the value the server stores for it. Apply sets a differing byte limit
// wherever stored fits under the declared one (belowStored), lower than the deployed one or not.
func streamFields(declared, deployed nats.StreamConfig, stored uint64) fields[nats.StreamConfig] {
	declared = withServerDefaults(declared)
	var f fields[nats.StreamConfig]
	if !sameSubjects(declared.Subjects, deployed.Subjects) {
		f.add("subjects", declared.Subjects, deployed.Subjects, "", func(c *nats.StreamConfig) { c.Subjects = slices.Clone(declared.Subjects) })
	}
	if declared.Retention != deployed.Retention {
		f.add("retention", declared.Retention, deployed.Retention, changedRetention, nil)
	}
	if declared.Storage != deployed.Storage {
		f.add("storage", declared.Storage, deployed.Storage, changedStorage, nil)
	}
	limit(&f, "num_replicas", declared.Replicas, deployed.Replicas, loweredReplicas, func(c *nats.StreamConfig) { c.Replicas = declared.Replicas })
	if declared.Discard != deployed.Discard {
		f.add("discard", declared.Discard, deployed.Discard, "", func(c *nats.StreamConfig) { c.Discard = declared.Discard })
	}
	limit(&f, "max_age", declared.MaxAge, deployed.MaxAge, loweredAge, func(c *nats.StreamConfig) { c.MaxAge = declared.MaxAge })
	if !sameLimit(declared.MaxBytes, deployed.MaxBytes) {
		f.add("max_bytes", declared.MaxBytes, deployed.MaxBytes, belowStored(declared.MaxBytes, stored), func(c *nats.StreamConfig) { c.MaxBytes = declared.MaxBytes })
	}
	limit(&f, "max_msgs", declared.MaxMsgs, deployed.MaxMsgs, loweredMessages, func(c *nats.StreamConfig) { c.MaxMsgs = declared.MaxMsgs })
	limit(&f, "max_msgs_per_subject", declared.MaxMsgsPerSubject, deployed.MaxMsgsPerSubject, loweredPerSubject, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = declared.MaxMsgsPerSubject })
	if !sameLimit(declared.MaxMsgSize, deployed.MaxMsgSize) {
		f.add("max_msg_size", declared.MaxMsgSize, deployed.MaxMsgSize, "", func(c *nats.StreamConfig) { c.MaxMsgSize = declared.MaxMsgSize })
	}
	if declared.Duplicates != deployed.Duplicates {
		f.add("duplicate_window", declared.Duplicates, deployed.Duplicates, "", func(c *nats.StreamConfig) { c.Duplicates = declared.Duplicates })
	}
	if declared.AllowRollup != deployed.AllowRollup {
		f.add("allow_rollup_hdrs", declared.AllowRollup, deployed.AllowRollup, "", func(c *nats.StreamConfig) { c.AllowRollup = declared.AllowRollup })
	}
	if declared.DenyDelete != deployed.DenyDelete {
		f.add("deny_delete", declared.DenyDelete, deployed.DenyDelete, refusedIf(deployed.DenyDelete, deleteAllowed), func(c *nats.StreamConfig) { c.DenyDelete = declared.DenyDelete })
	}
	if declared.DenyPurge != deployed.DenyPurge {
		f.add("deny_purge", declared.DenyPurge, deployed.DenyPurge, refusedIf(deployed.DenyPurge, purgeAllowed), func(c *nats.StreamConfig) { c.DenyPurge = declared.DenyPurge })
	}
	if declared.AllowDirect != deployed.AllowDirect {
		f.add("allow_direct", declared.AllowDirect, deployed.AllowDirect, "", func(c *nats.StreamConfig) { c.AllowDirect = declared.AllowDirect })
	}
	if declared.MirrorDirect != deployed.MirrorDirect {
		f.add("mirror_direct", declared.MirrorDirect, deployed.MirrorDirect, "", func(c *nats.StreamConfig) { c.MirrorDirect = declared.MirrorDirect })
	}
	if declared.AllowMsgTTL != deployed.AllowMsgTTL {
		f.add("allow_msg_ttl", declared.AllowMsgTTL, deployed.AllowMsgTTL, refusedIf(deployed.AllowMsgTTL, msgTTLDisallowed), func(c *nats.StreamConfig) { c.AllowMsgTTL = declared.AllowMsgTTL })
	}
	for _, key := range slices.Sorted(maps.Keys(declared.Metadata)) {
		value, held := declared.Metadata[key], deployed.Metadata[key]
		if value == held {
			continue
		}
		f.add("metadata."+key, value, held, "", func(c *nats.StreamConfig) {
			c.Metadata = maps.Clone(c.Metadata)
			if c.Metadata == nil {
				c.Metadata = map[string]string{}
			}
			c.Metadata[key] = value
		})
	}
	if len(deployed.Sources) > 0 {
		f.add("sources", none{}, sourceNames(deployed.Sources), "", func(c *nats.StreamConfig) { c.Sources = nil })
	}
	if deployed.Mirror != nil {
		f.add("mirror", none{}, deployed.Mirror.Name, "", func(c *nats.StreamConfig) { c.Mirror = nil })
	}
	if deployed.RePublish != nil {
		f.add("republish", none{}, deployed.RePublish.Source+" to "+deployed.RePublish.Destination, "", func(c *nats.StreamConfig) { c.RePublish = nil })
	}
	if deployed.SubjectTransform != nil {
		f.add("subject_transform", none{}, deployed.SubjectTransform.Source+" to "+deployed.SubjectTransform.Destination, "", func(c *nats.StreamConfig) { c.SubjectTransform = nil })
	}
	return holdStampsOnRefusal(f)
}

// holdStampsOnRefusal is f with each topology stamp (topology.VersionMetadataKey,
// topology.InputsMetadataKey, topology.StreamGenerationMetadataKey) refused for stampsHeld where any
// other field of f is refused: a stream Apply leaves partly as the hub holds it keeps the stamps of
// the inputs it was last applied for, so a reader of its stamps (a serving process's topology
// report, Check) reads it as stale rather than as current.
func holdStampsOnRefusal(f fields[nats.StreamConfig]) fields[nats.StreamConfig] {
	stamps := []string{"metadata." + topology.VersionMetadataKey, "metadata." + topology.InputsMetadataKey, "metadata." + topology.StreamGenerationMetadataKey}
	if !slices.ContainsFunc(f, func(field field[nats.StreamConfig]) bool {
		return field.refused != "" && !slices.Contains(stamps, field.name)
	}) {
		return f
	}
	for i := range f {
		if slices.Contains(stamps, f[i].name) && f[i].refused == "" {
			f[i].refused = stampsHeld
		}
	}
	return f
}

// withServerDefaults is config with each field the server fills in on a create, where config
// leaves it at Go's zero value, at the value it fills in, as nats-server v2.15.1's
// checkStreamCfgLocked does (server/stream.go:1915): one replica; -1, no limit, for the message,
// per-subject, byte and message-size limits (:1959-1991); and, for a stream that mirrors and
// sources nothing, a duplicate window of 2 minutes, or the age where that is shorter
// (:2005-2021). The zero values of storage (file), retention (limits) and discard (old) are the
// server's defaults already.
func withServerDefaults(config nats.StreamConfig) nats.StreamConfig {
	if config.Replicas == 0 {
		config.Replicas = 1
	}
	if config.MaxMsgs <= 0 {
		config.MaxMsgs = -1
	}
	if config.MaxMsgsPerSubject <= 0 {
		config.MaxMsgsPerSubject = -1
	}
	if config.MaxBytes <= 0 {
		config.MaxBytes = -1
	}
	if config.MaxMsgSize <= 0 {
		config.MaxMsgSize = -1
	}
	if config.Duplicates == 0 && config.Mirror == nil && len(config.Sources) == 0 {
		config.Duplicates = 2 * time.Minute
		if config.MaxAge > 0 && config.MaxAge < config.Duplicates {
			config.Duplicates = config.MaxAge
		}
	}
	return config
}

// belowStored is why Apply leaves a byte limit as the hub holds it where declared, the declared
// limit, is below stored, the bytes the stream stores: the server would cut the stored messages to
// it. It is "" where declared is no limit (0 or less) or stored fits under it.
func belowStored(declared int64, stored uint64) string {
	if declared <= 0 || stored <= uint64(declared) {
		return ""
	}
	return fmt.Sprintf("the stream stores %d bytes, more than the declared limit of %d: Apply sets no byte limit below the stored bytes, since the server deletes the stored messages past it", stored, declared)
}

// refusedIf is reason when refuse holds, and "" otherwise.
func refusedIf(refuse bool, reason string) string {
	if refuse {
		return reason
	}
	return ""
}

// sameSubjects reports whether a and b hold the same subjects, in any order.
func sameSubjects(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// sourceNames are the names of sources, in their order.
func sourceNames(sources []*nats.StreamSource) []string {
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		if source != nil {
			names = append(names, source.Name)
		}
	}
	return names
}

// consumerFields are the compared fields in which deployed, a consumer's configuration on the hub,
// differs from declared, its row's, in this order: durable name,
// deliver subject (a pull consumer has none), ack policy, filter subjects, ack wait, redelivery
// limit, replicas and storage. Every other field is not compared. declared is first given the
// server's defaults (withConsumerDefaults), and a replica count of 0 on either side is the
// stream's, streamReplicas, which such a consumer follows.
func consumerFields(declared, deployed nats.ConsumerConfig, streamReplicas int) fields[nats.ConsumerConfig] {
	declared = withConsumerDefaults(declared)
	var f fields[nats.ConsumerConfig]
	if declared.Durable != deployed.Durable {
		f.add("durable_name", declared.Durable, deployed.Durable, notDurable, nil)
	}
	if declared.DeliverSubject != deployed.DeliverSubject {
		f.add("deliver_subject", declared.DeliverSubject, deployed.DeliverSubject, pushOrPull, nil)
	}
	if declared.AckPolicy != deployed.AckPolicy {
		f.add("ack_policy", declared.AckPolicy, deployed.AckPolicy, changedAckPolicy, nil)
	}
	if !slices.Equal(filters(declared), filters(deployed)) {
		f.add("filter_subject", strings.Join(filters(declared), ", "), strings.Join(filters(deployed), ", "), "", func(c *nats.ConsumerConfig) {
			c.FilterSubject, c.FilterSubjects = declared.FilterSubject, slices.Clone(declared.FilterSubjects)
		})
	}
	if declared.AckWait != deployed.AckWait {
		f.add("ack_wait", declared.AckWait, deployed.AckWait, "", func(c *nats.ConsumerConfig) { c.AckWait = declared.AckWait })
	}
	if !sameLimit(declared.MaxDeliver, deployed.MaxDeliver) {
		f.add("max_deliver", declared.MaxDeliver, deployed.MaxDeliver, "", func(c *nats.ConsumerConfig) { c.MaxDeliver = declared.MaxDeliver })
	}
	limit(&f, "num_replicas", replicasOf(declared, streamReplicas), replicasOf(deployed, streamReplicas), loweredReplicas, func(c *nats.ConsumerConfig) { c.Replicas = declared.Replicas })
	if declared.MemoryStorage != deployed.MemoryStorage {
		f.add("mem_storage", declared.MemoryStorage, deployed.MemoryStorage, changedConsumerStorage, nil)
	}
	return f
}

// jsAckWaitDefault is nats-server's ack wait for a consumer of explicit or all acknowledgement that
// sets none (JsAckWaitDefault, server/consumer.go).
const jsAckWaitDefault = 30 * time.Second

// withConsumerDefaults is config with each compared field the server fills in on a create, where
// config leaves it at Go's zero value, at the value it fills in, as nats-server v2.15.1's
// setConsumerConfigDefaults does (server/consumer.go:611): -1, no limit, for the redelivery limit,
// and the default ack wait for explicit or all acknowledgement. The server's MaxAckPending and
// MaxWaiting, which it fills in too, are fields Check does not compare and Apply keeps as the hub
// holds them.
func withConsumerDefaults(config nats.ConsumerConfig) nats.ConsumerConfig {
	if config.MaxDeliver <= 0 {
		config.MaxDeliver = -1
	}
	if config.AckWait == 0 && (config.AckPolicy == nats.AckExplicitPolicy || config.AckPolicy == nats.AckAllPolicy) {
		config.AckWait = jsAckWaitDefault
	}
	return config
}

// filters are config's filter subjects: FilterSubjects, or FilterSubject alone.
func filters(config nats.ConsumerConfig) []string {
	if len(config.FilterSubjects) > 0 {
		return config.FilterSubjects
	}
	if config.FilterSubject == "" {
		return nil
	}
	return []string{config.FilterSubject}
}

// replicasOf is config's replica count, or streamReplicas for a consumer that sets none and follows
// its stream's.
func replicasOf(config nats.ConsumerConfig, streamReplicas int) int {
	if config.Replicas == 0 {
		return streamReplicas
	}
	return config.Replicas
}

// show is value as a line shows it: a string quoted, so that an empty one shows, and every other
// value as fmt prints it.
func show(value any) string {
	if text, ok := value.(string); ok {
		return strconv.Quote(text)
	}
	return fmt.Sprint(value)
}

// none is the declared value of a setting no row declares: a source, a mirror, a republish or a
// subject transform.
type none struct{}

func (none) String() string { return "none" }
