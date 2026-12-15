package topology

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/topology"
)

// Difference is one way the hub differs from the table: a stream or a consumer the hub lacks
// (Field ""), or a key of one's configuration that the hub holds at another value than its row
// declares or, for a key no row declares, than nats-server gives a create that omits it.
type Difference struct {
	// Stream is the stream's name: a stream's own, or KV_<bucket> for a bucket.
	Stream string
	// Consumer is the consumer's name, "" for the stream itself.
	Consumer string
	// Field is the key by its name in the JetStream API (max_bytes; metadata.<key> for a
	// metadata key, the name raw as the hub holds it, which String shows through showField), ""
	// for a stream or a consumer the hub lacks.
	Field string
	// Declared and Deployed are the row's value, or the server's default, and the hub's, as a
	// person reads them.
	Declared, Deployed string
}

// String is the line that names the difference.
func (d Difference) String() string {
	if d.Field == "" {
		return named(d.Stream, d.Consumer) + " is missing"
	}
	return fmt.Sprintf("%s: %s is %s, declared %s", named(d.Stream, d.Consumer), showField(d.Field), d.Deployed, d.Declared)
}

// named names a stream, or a consumer on it, as a line names it.
func named(stream, consumer string) string {
	if consumer == "" {
		return "stream " + stream
	}
	return "consumer " + consumer + " on stream " + stream
}

// showField is field as a line shows it. A metadata key's name, which the hub may hold with any
// byte, follows "metadata." quoted (strconv.QuoteToASCII) where it holds a byte outside printable
// ASCII, a space, a quote or a backslash, so that no byte of it reaches the line unescaped and no
// name can make the line two; every other field, and every other name, shows as it is.
func showField(field string) string {
	name, ok := strings.CutPrefix(field, metadataPrefix)
	if !ok {
		return field
	}
	for i := range len(name) {
		if b := name[i]; b < '!' || b > '~' || b == '"' || b == '\\' {
			return metadataPrefix + strconv.QuoteToASCII(name)
		}
	}
	return field
}

// Owed is a declared consumer the hub lacks that the topology leaves to another creator in the
// fresh consumer-name mode (FreshNames), where Apply makes no consumer: Dispatch owes each, which
// it makes under a fresh name, but one its reader binds by its fixed name
// (topology.Consumer.FixedName), which the hub's operator owes. Apply returns each one it found
// missing. Check counts one Dispatch owes as no difference, and reports one the operator owes
// missing, a difference, as nothing makes it.
type Owed struct {
	// Stream is the stream's name.
	Stream string
	// Consumer is the consumer's declared name.
	Consumer string
	// FixedName marks a consumer its reader binds by its fixed name, which the hub's operator owes
	// rather than Dispatch.
	FixedName bool
}

// fixedNameOwed is what the hub's operator does for a fixed-name consumer the fresh mode leaves
// missing. A fixed-mode apply on a hub whose creators run fresh names would also make Dispatch's
// revisions durable under its retired fixed name, which no reader binds.
const fixedNameOwed = "its reader binds it by this name, which the fresh consumer-name mode never creates; " +
	"a fixed-mode apply makes it before the hub's consumer creators move to fresh names, and never after " +
	`(packages/envoy/infra/README.md, "envoy-infra topology")`

// String is the line that names the consumer and the creator it is owed to, with the operator's
// step for one the operator owes.
func (o Owed) String() string {
	if o.FixedName {
		return named(o.Stream, o.Consumer) + " is owed to the hub's operator: " + fixedNameOwed
	}
	return named(o.Stream, o.Consumer) + " is owed to its fresh-mode creator, Dispatch"
}

// Check reads, through conn, the raw configuration of the stream of each of stores and of each of
// its declared consumers, as nats-server returns it in the config object of $JS.API.STREAM.INFO
// and $JS.API.CONSUMER.INFO, and compares every key of it. It returns one difference for each key
// that differs, named by its JSON key, and one for each stream and consumer the hub lacks; a
// missing stream's consumers are missing too. A key the row declares is compared with the row
// (streamFields, consumerFields); every other key with the value nats-server gives a create that
// omits it (StreamRules, ConsumerRules), absent counting as a value; and each metadata key the row
// does not declare, but those that start "_nats.", which the server sets itself, with absence
// (metadata.<key>). A key the hub holds that the rule tables hold no rule for is a difference too,
// whose Declared reads that it has no rule, and which Apply refuses to change. It sends each
// stream's and consumer's info request alone and no create, update or delete. ctx bounds each
// read.
//
// In the fresh consumer-name mode (FreshNames) it compares a declared consumer the hub holds under
// its declared name exactly as in the fixed mode, and returns each declared consumer the hub lacks,
// also where it lacks the consumer's stream, as Owed to its fresh-mode creator, which makes it
// under a fresh name, and not as a difference; a fixed-name consumer the hub lacks, which nothing
// makes in that mode, is a difference in both modes. In the fixed mode (FixedNames) nothing is
// owed.
func Check(ctx context.Context, conn Requester, stores []topology.Store, names ConsumerNames) ([]Difference, []Owed, error) {
	var differences []Difference
	var owed []Owed
	lacks := func(stream string, consumer topology.Consumer) {
		if names == FreshNames && !consumer.FixedName {
			owed = append(owed, Owed{Stream: stream, Consumer: consumer.Config.Durable})
			return
		}
		differences = append(differences, Difference{Stream: stream, Consumer: consumer.Config.Durable})
	}
	for _, store := range stores {
		name := store.Name()
		held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
		if err != nil {
			return differences, owed, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		if !found {
			differences = append(differences, Difference{Stream: name})
			for _, consumer := range store.Consumers {
				lacks(name, consumer)
			}
			continue
		}
		stream, err := compareStream(store, held)
		if err != nil {
			return differences, owed, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		differences = append(differences, stream.differences(name, "")...)
		for _, consumer := range store.Consumers {
			durable := consumer.Config.Durable
			held, found, err := readConfig(ctx, conn, consumerInfoSubject(name, durable), errCodeConsumerNotFound)
			if err != nil {
				return differences, owed, fmt.Errorf("read %s: %w", named(name, durable), err)
			}
			if !found {
				lacks(name, consumer)
				continue
			}
			compared, err := compareConsumer(consumer, held, stream.deployed.Replicas)
			if err != nil {
				return differences, owed, fmt.Errorf("read %s: %w", named(name, durable), err)
			}
			differences = append(differences, compared.differences(name, durable)...)
		}
	}
	return differences, owed, nil
}

// comparison is how a stream's or a consumer's configuration on the hub, held, compares with its
// row: held decoded as nats.go's legacy type C (deployed), the declared fields that differ
// (streamFields, consumerFields), and every other key that differs (keyDifferences).
type comparison[C any] struct {
	held     rawConfig
	deployed C
	fields   fields[C]
	keys     []keyDifference
}

// differences are the comparison's differences, the declared fields first, of the stream, or of
// its consumer, it compares.
func (c comparison[C]) differences(stream, consumer string) []Difference {
	var differences []Difference
	for _, field := range c.fields {
		differences = append(differences, field.difference(stream, consumer))
	}
	for _, key := range c.keys {
		differences = append(differences, key.difference(stream, consumer))
	}
	return differences
}

// compareStream compares held, the raw configuration of store's stream on the hub, with store's
// row, the row's identity key (Store.Identity) at the value held carries (identified).
func compareStream(store topology.Store, held rawConfig) (comparison[nats.StreamConfig], error) {
	deployed, err := legacyConfig[nats.StreamConfig](held)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	declared := identified(store, deployed.Metadata[store.Identity])
	keys, err := keyDifferences(streamRules, held, declared.Metadata)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	return comparison[nats.StreamConfig]{held: held, deployed: deployed, fields: streamFields(declared, deployed), keys: keys}, nil
}

// identified is store's declared stream configuration with its identity key (Store.Identity), for
// a row that has one, at identity, the value the hub holds, so a held stream's identity is never a
// difference and no update changes it. Where identity is "" (a stream Apply is about to make, or a
// held one that carries none), the key holds a new identity (id.New): Apply writes it, and Check
// reports the held stream's missing identity as a difference of that key.
func identified(store topology.Store, identity string) nats.StreamConfig {
	declared := store.Config()
	if store.Identity == "" {
		return declared
	}
	if identity == "" {
		identity = id.New()
	}
	declared.Metadata = maps.Clone(declared.Metadata)
	if declared.Metadata == nil {
		declared.Metadata = map[string]string{}
	}
	declared.Metadata[store.Identity] = identity
	return declared
}

// compareConsumer compares held, the raw configuration of consumer on the hub, with its row, on a
// stream of streamReplicas copies.
func compareConsumer(consumer topology.Consumer, held rawConfig, streamReplicas int) (comparison[nats.ConsumerConfig], error) {
	deployed, err := legacyConfig[nats.ConsumerConfig](held)
	if err != nil {
		return comparison[nats.ConsumerConfig]{}, err
	}
	keys, err := keyDifferences(consumerRules, held, consumer.Config.Metadata)
	if err != nil {
		return comparison[nats.ConsumerConfig]{}, err
	}
	return comparison[nats.ConsumerConfig]{held: held, deployed: deployed, fields: consumerFields(consumer.Config, deployed, streamReplicas), keys: keys}, nil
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
	loweredBytes           = "Apply never lowers a byte limit: the server deletes the stored messages past a lower one"
	loweredMessages        = "Apply never lowers a message limit: the server deletes the stored messages past a lower one"
	loweredPerSubject      = "Apply never lowers a per-subject message limit, a bucket's history: the server deletes the stored messages past a lower one at once"
	loweredAge             = "Apply never lowers an age: the server deletes the stored messages older than a lower one"
	loweredReplicas        = "Apply never lowers a replica count: the hub would keep fewer copies of what it stores"
	changedRetention       = "Apply never changes retention: a change from limits to interest deletes the stored messages no consumer wants"
	changedStorage         = "nats-server changes no stream's storage in place"
	deleteAllowed          = "nats-server turns no stream's deny delete off in place"
	purgeAllowed           = "nats-server turns no stream's deny purge off in place"
	notDurable             = "nats-server makes no consumer of another name or durability in place"
	pushOrPull             = "nats-server turns no pull consumer into a push consumer, or back, and changes no push consumer's deliver subject, in place"
	changedAckPolicy       = "nats-server changes no consumer's ack policy in place"
	loweredAckPending      = "Apply never lowers a consumer's limit of deliveries not yet acknowledged: the consumer would deliver fewer messages at once"
	changedConsumerStorage = "nats-server changes no consumer's storage in place"
)

// streamFields are the declared fields in which deployed, a stream's configuration on the hub,
// differs from declared, its row's, in this order: subjects (as a set),
// retention, storage, replicas, discard, age, byte limit, message limit, per-subject message limit,
// message size, duplicate window, roll-ups, deny delete, deny purge, direct gets, mirror direct
// gets, each metadata key the row declares, and any source, mirror, republish or subject transform,
// which no row declares. Every other key, and every metadata key the row does not declare, is the
// rule table's (streamRules, keyDifferences). declared is first given the server's defaults
// (withServerDefaults), so that a field a row leaves at Go's zero value equals the value the
// server stores for it.
func streamFields(declared, deployed nats.StreamConfig) fields[nats.StreamConfig] {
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
	limit(&f, "max_bytes", declared.MaxBytes, deployed.MaxBytes, loweredBytes, func(c *nats.StreamConfig) { c.MaxBytes = declared.MaxBytes })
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
	metadataFields(&f, declared.Metadata, deployed.Metadata, func(c *nats.StreamConfig) *map[string]string { return &c.Metadata })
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

// metadataFields adds to f, in key order, each metadata key that declared holds and deployed holds
// at another value or lacks, absent metadata included, as the field metadata.<key>. Apply sets the
// key in the metadata that metadataOf points to in the configuration it updates, and keeps the
// metadata's other keys.
func metadataFields[C any](f *fields[C], declared, deployed map[string]string, metadataOf func(*C) *map[string]string) {
	for _, key := range slices.Sorted(maps.Keys(declared)) {
		value, held := declared[key], deployed[key]
		if value == held {
			continue
		}
		f.add(metadataPrefix+key, value, held, "", func(c *C) {
			metadata := metadataOf(c)
			*metadata = maps.Clone(*metadata)
			if *metadata == nil {
				*metadata = map[string]string{}
			}
			(*metadata)[key] = value
		})
	}
}

// consumerFields are the declared fields in which deployed, a consumer's configuration on the hub,
// differs from declared, its row's, in this order: durable name, deliver subject (a pull consumer
// has none), deliver policy, ack policy, filter subjects, ack wait, redelivery limit, limit of
// deliveries awaiting acknowledgement, replicas, storage and each metadata key the row declares.
// Every other key, and every metadata key the row does not declare, is the rule table's
// (consumerRules, keyDifferences). declared is first given the server's defaults
// (withConsumerDefaults), and a replica count of 0 on either side is the stream's, streamReplicas,
// which such a consumer follows.
func consumerFields(declared, deployed nats.ConsumerConfig, streamReplicas int) fields[nats.ConsumerConfig] {
	declared = withConsumerDefaults(declared)
	var f fields[nats.ConsumerConfig]
	if declared.Durable != deployed.Durable {
		f.add("durable_name", declared.Durable, deployed.Durable, notDurable, nil)
	}
	if declared.DeliverSubject != deployed.DeliverSubject {
		f.add("deliver_subject", declared.DeliverSubject, deployed.DeliverSubject, pushOrPull, nil)
	}
	if declared.DeliverPolicy != deployed.DeliverPolicy {
		f.add("deliver_policy", deliverPolicy(declared.DeliverPolicy), deliverPolicy(deployed.DeliverPolicy), serverRefuses("deliver policy can not be updated"), nil)
	}
	if declared.AckPolicy != deployed.AckPolicy {
		f.add("ack_policy", declared.AckPolicy, deployed.AckPolicy, changedAckPolicy, nil)
	}
	if !slices.Equal(filters(declared), filters(deployed)) {
		f.add(filterKey(declared), strings.Join(filters(declared), ", "), strings.Join(filters(deployed), ", "), "", func(c *nats.ConsumerConfig) {
			c.FilterSubject, c.FilterSubjects = declared.FilterSubject, slices.Clone(declared.FilterSubjects)
		})
	}
	if declared.AckWait != deployed.AckWait {
		f.add("ack_wait", declared.AckWait, deployed.AckWait, "", func(c *nats.ConsumerConfig) { c.AckWait = declared.AckWait })
	}
	if !sameLimit(declared.MaxDeliver, deployed.MaxDeliver) {
		f.add("max_deliver", declared.MaxDeliver, deployed.MaxDeliver, "", func(c *nats.ConsumerConfig) { c.MaxDeliver = declared.MaxDeliver })
	}
	limit(&f, "max_ack_pending", declared.MaxAckPending, deployed.MaxAckPending, loweredAckPending, func(c *nats.ConsumerConfig) { c.MaxAckPending = declared.MaxAckPending })
	limit(&f, "num_replicas", replicasOf(declared, streamReplicas), replicasOf(deployed, streamReplicas), loweredReplicas, func(c *nats.ConsumerConfig) { c.Replicas = declared.Replicas })
	if declared.MemoryStorage != deployed.MemoryStorage {
		f.add("mem_storage", declared.MemoryStorage, deployed.MemoryStorage, changedConsumerStorage, nil)
	}
	metadataFields(&f, declared.Metadata, deployed.Metadata, func(c *nats.ConsumerConfig) *map[string]string { return &c.Metadata })
	return f
}

// deliverPolicy is policy as the JetStream API names it ("all", "new" and so on), or its number
// for one nats.go names none.
func deliverPolicy(policy nats.DeliverPolicy) string {
	name, err := json.Marshal(policy)
	if err != nil {
		return strconv.Itoa(int(policy))
	}
	return strings.Trim(string(name), `"`)
}

// jsAckWaitDefault is nats-server's ack wait for a consumer of explicit or all acknowledgement that
// sets none (JsAckWaitDefault, server/consumer.go).
const jsAckWaitDefault = 30 * time.Second

// jsMaxAckPendingDefault is nats-server's limit of deliveries awaiting acknowledgement for a
// consumer of explicit or all acknowledgement that sets none, where no JetStream limit is lower
// (JsDefaultMaxAckPending, server/consumer.go:697-706).
const jsMaxAckPendingDefault = 1000

// withConsumerDefaults is config with each declared field the server fills in on a create, where
// config leaves it at Go's zero value, at the value it fills in, as nats-server v2.15.1's
// setConsumerConfigDefaults does (server/consumer.go:611): -1, no limit, for the redelivery limit,
// and the default ack wait and limit of deliveries awaiting acknowledgement for explicit or all
// acknowledgement. Go's zero deliver policy is the server's default, all. The server's MaxWaiting,
// which it fills in too, is a key no row declares, whose default consumerRules holds.
func withConsumerDefaults(config nats.ConsumerConfig) nats.ConsumerConfig {
	if config.MaxDeliver <= 0 {
		config.MaxDeliver = -1
	}
	if config.AckPolicy == nats.AckExplicitPolicy || config.AckPolicy == nats.AckAllPolicy {
		if config.AckWait == 0 {
			config.AckWait = jsAckWaitDefault
		}
		if config.MaxAckPending == 0 {
			config.MaxAckPending = jsMaxAckPendingDefault
		}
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

// filterKey is the JSON name of the filter key config declares: filter_subjects for a list, and
// filter_subject otherwise.
func filterKey(config nats.ConsumerConfig) string {
	if len(config.FilterSubjects) > 0 {
		return "filter_subjects"
	}
	return "filter_subject"
}

// replicasOf is config's replica count, or streamReplicas for a consumer that sets none and follows
// its stream's.
func replicasOf(config nats.ConsumerConfig, streamReplicas int) int {
	if config.Replicas == 0 {
		return streamReplicas
	}
	return config.Replicas
}

// show is value as a line shows it: a string quoted, so that an empty one shows, a list of strings
// with each element quoted, so that no byte of one reaches the line unescaped, and every other
// value as fmt prints it.
func show(value any) string {
	switch value := value.(type) {
	case string:
		return strconv.Quote(value)
	case []string:
		return fmt.Sprintf("%q", value)
	}
	return fmt.Sprint(value)
}

// none is the declared value of a setting no row declares: a source, a mirror, a republish or a
// subject transform.
type none struct{}

func (none) String() string { return "none" }

// RuleKind is how Check compares one JSON key of a stream's or a consumer's configuration as
// nats-server returns it.
type RuleKind int

const (
	// RuleDeclared is a key a row declares, compared with the row (streamFields, consumerFields),
	// or the name Check reads the stream or the consumer by, which the server's answer carries.
	// Of the metadata, the keys the row declares are compared with the row, the keys that start
	// "_nats." are the server's own (bus.OwnMetadata) and compared with nothing, and every other
	// key differs (metadata.<key>).
	RuleDeclared RuleKind = iota + 1
	// RuleServerDefault is a key no row declares, which differs where the hub holds another value
	// than the one nats-server gives a create that omits it.
	RuleServerDefault
)

// Rule is the rule of one JSON key of a configuration.
type Rule struct {
	Kind RuleKind
	// Default is, for RuleServerDefault, the JSON value nats-server v2.15.1 gives a create of the
	// row's configuration that omits the key, or nil where the server omits the key itself.
	Default json.RawMessage
	// refused is why Apply leaves held, the hub's value of a RuleServerDefault key, rather than set
	// the key back to Default: nats-server refuses that change in place. It is "" where Apply sets
	// the key back, and nil for a key Apply always sets back.
	refused func(held json.RawMessage) string
}

// declaredKey is the rule of a key a row declares.
var declaredKey = Rule{Kind: RuleDeclared}

// serverDefault is the rule of a key no row declares whose default is the JSON value, or absent
// where value is "".
func serverDefault(value string) Rule {
	rule := Rule{Kind: RuleServerDefault}
	if value != "" {
		rule.Default = json.RawMessage(value)
	}
	return rule
}

// refusedOff is rule for a flag nats-server v2.15.1 turns on in place but never off: Apply refuses
// a hub that holds it true, quoting the server's refusal.
func (rule Rule) refusedOff(refusal string) Rule {
	rule.refused = func(held json.RawMessage) string {
		var on bool
		if json.Unmarshal(held, &on) == nil && on {
			return serverRefuses(refusal)
		}
		return ""
	}
	return rule
}

// refusedAlways is rule for a key nats-server v2.15.1 changes on no update: Apply refuses every
// difference, quoting the server's refusal.
func (rule Rule) refusedAlways(refusal string) Rule {
	rule.refused = func(json.RawMessage) string { return serverRefuses(refusal) }
	return rule
}

// serverRefuses is the reason Apply gives for a change nats-server refuses in place, with the
// server's refusal quoted.
func serverRefuses(refusal string) string {
	return "nats-server makes no such change in place: " + strconv.Quote(refusal)
}

// The reasons Apply gives for a key no row declares that it leaves as the hub holds it.
const (
	noRule        = "no rule"
	refusedNoRule = "Check holds no rule for this key, so Apply leaves it as the hub holds it"
)

// streamRules is the rule of each JSON key of a stream's configuration as nats-server v2.15.1
// returns it (server.StreamConfig, server/stream.go:52-130). A default is the value
// checkStreamCfgLocked (server/stream.go:1915) gives a create that omits the key: no consumer
// limit, -1 (:1992-1997), and otherwise the zero value, which the server reports where the key's
// field is not omitempty. A refusal quotes configUpdateCheckLocked (server/stream.go:2554), which
// refuses to unseal a stream (:2579-2581), to turn per-message TTLs (:2607-2609) or message
// schedules (:2617-2619) off, and to change the message counter (:2612-2614) or the persist mode
// (:2621-2623). A stream's other keys an update sets back in place.
var streamRules = map[string]Rule{
	"name":                      declaredKey,
	"description":               serverDefault(""),
	"subjects":                  declaredKey,
	"retention":                 declaredKey,
	"max_consumers":             serverDefault(`-1`),
	"max_msgs":                  declaredKey,
	"max_bytes":                 declaredKey,
	"max_age":                   declaredKey,
	"max_msgs_per_subject":      declaredKey,
	"max_msg_size":              declaredKey,
	"discard":                   declaredKey,
	"storage":                   declaredKey,
	"num_replicas":              declaredKey,
	"no_ack":                    serverDefault(""),
	"duplicate_window":          declaredKey,
	"placement":                 serverDefault(""),
	"mirror":                    declaredKey,
	"sources":                   declaredKey,
	"compression":               serverDefault(`"none"`),
	"first_seq":                 serverDefault(""),
	"subject_transform":         declaredKey,
	"republish":                 declaredKey,
	"allow_direct":              declaredKey,
	"mirror_direct":             declaredKey,
	"discard_new_per_subject":   serverDefault(""),
	"sealed":                    serverDefault(`false`).refusedOff("stream configuration update can not unseal a sealed stream"),
	"deny_delete":               declaredKey,
	"deny_purge":                declaredKey,
	"allow_rollup_hdrs":         declaredKey,
	"consumer_limits":           serverDefault(`{}`),
	"allow_msg_ttl":             serverDefault(`false`).refusedOff("message TTL status can not be disabled"),
	"subject_delete_marker_ttl": serverDefault(""),
	"allow_msg_counter":         serverDefault("").refusedAlways("stream configuration update can not change message counter setting"),
	"allow_atomic":              serverDefault(""),
	"allow_msg_schedules":       serverDefault("").refusedOff("message schedules can not be disabled"),
	"persist_mode":              serverDefault("").refusedAlways("stream configuration update can not change persist mode"),
	"allow_batched":             serverDefault(""),
	"metadata":                  declaredKey,
}

// consumerRules is the rule of each JSON key of a consumer's configuration as nats-server v2.15.1
// returns it (server.ConsumerConfig, server/consumer.go:89-142). A default is the value
// setConsumerConfigDefaults (server/consumer.go:611) gives a create of the declared pull durable of
// explicit acknowledgement that omits the key: a pull consumer waits for 512 requests at most
// (:670-672, JSWaitQueueDefaultMax); and otherwise the zero value, which the server reports where
// the key's field is not omitempty. A refusal quotes checkNewConsumerConfig
// (server/consumer.go:2537), which refuses a change of direct (:2550-2552) or sourcing
// (:2553-2555), the start sequence (:2556-2558) or time (:2559-2567), the replay policy
// (:2571-2573), heartbeats (:2574-2576), flow control (:2577-2579) or the waiting requests
// (:2594-2596), as it refuses one of the declared deliver policy (:2542-2544). A consumer's other
// keys an update sets back in place.
var consumerRules = map[string]Rule{
	"durable_name":       declaredKey,
	"name":               declaredKey,
	"description":        serverDefault(""),
	"deliver_policy":     declaredKey,
	"opt_start_seq":      serverDefault("").refusedAlways("start sequence can not be updated"),
	"opt_start_time":     serverDefault("").refusedAlways("start time can not be updated"),
	"ack_policy":         declaredKey,
	"ack_wait":           declaredKey,
	"max_deliver":        declaredKey,
	"backoff":            serverDefault(""),
	"filter_subject":     declaredKey,
	"filter_subjects":    declaredKey,
	"replay_policy":      serverDefault(`"instant"`).refusedAlways("replay policy can not be updated"),
	"rate_limit_bps":     serverDefault(""),
	"sample_freq":        serverDefault(""),
	"max_waiting":        serverDefault(`512`).refusedAlways("max waiting can not be updated"),
	"max_ack_pending":    declaredKey,
	"flow_control":       serverDefault("").refusedAlways("flow control can not be updated"),
	"headers_only":       serverDefault(""),
	"max_batch":          serverDefault(""),
	"max_expires":        serverDefault(""),
	"max_bytes":          serverDefault(""),
	"deliver_subject":    declaredKey,
	"deliver_group":      serverDefault(""),
	"idle_heartbeat":     serverDefault("").refusedAlways("heart beats can not be updated"),
	"inactive_threshold": serverDefault(""),
	"num_replicas":       declaredKey,
	"mem_storage":        declaredKey,
	"direct":             serverDefault("").refusedAlways("direct can not be updated"),
	"sourcing":           serverDefault("").refusedAlways("sourcing can not be updated"),
	"metadata":           declaredKey,
	"pause_until":        serverDefault(""),
	"priority_groups":    serverDefault(""),
	"priority_policy":    serverDefault(""),
	"priority_timeout":   serverDefault(""),
}

// StreamRules is a copy of the rule of each JSON key of a stream's configuration (streamRules).
func StreamRules() map[string]Rule { return maps.Clone(streamRules) }

// ConsumerRules is a copy of the rule of each JSON key of a consumer's configuration
// (consumerRules).
func ConsumerRules() map[string]Rule { return maps.Clone(consumerRules) }

// keyDifference is one key of a configuration on the hub that differs from its rule, other than a
// declared field, with what Apply does about it.
type keyDifference struct {
	// key is the JSON key, or metadata.<key> for a metadata key.
	key                string
	declared, deployed string
	// refused is why Apply leaves the key as the hub holds it, "" for a key Apply sets back.
	refused string
	// value is the JSON Apply sets the key to, nil where Apply removes the key.
	value json.RawMessage
}

// difference is k as a difference of the stream, or of its consumer, that it is a key of.
func (k keyDifference) difference(stream, consumer string) Difference {
	return Difference{Stream: stream, Consumer: consumer, Field: k.key, Declared: k.declared, Deployed: k.deployed}
}

// metadataPrefix is the prefix of a metadata key's name in a difference.
const metadataPrefix = "metadata."

// keyDifferences are the keys in which held, a configuration as nats-server returns it, differs
// from rules, ordered by key: each key whose rule is RuleServerDefault and that held holds at
// another value than the default (sameJSON), absence counting as a value; each key held holds that
// rules has no rule for; and each key of held's metadata that declaredMetadata does not hold and
// that is not the server's own (bus.OwnMetadata), whose default is absence. A RuleDeclared key
// other than the metadata is streamFields' or consumerFields' to compare.
func keyDifferences(rules map[string]Rule, held rawConfig, declaredMetadata map[string]string) ([]keyDifference, error) {
	keys := slices.Collect(maps.Keys(held))
	for key, rule := range rules {
		if rule.Kind == RuleServerDefault && held[key] == nil {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var differences []keyDifference
	for _, key := range keys {
		rule, ok := rules[key]
		switch {
		case !ok:
			differences = append(differences, keyDifference{key: key, declared: noRule, deployed: showJSON(held[key]), refused: refusedNoRule})
		case rule.Kind == RuleDeclared && key == "metadata":
			var metadata map[string]string
			if err := json.Unmarshal(held[key], &metadata); err != nil {
				return nil, fmt.Errorf("decode its metadata: %w", err)
			}
			own := bus.OwnMetadata(metadata, 0)
			for _, name := range slices.Sorted(maps.Keys(own)) {
				if _, declared := declaredMetadata[name]; !declared {
					differences = append(differences, keyDifference{key: metadataPrefix + name, declared: showJSON(nil), deployed: show(own[name])})
				}
			}
		case rule.Kind == RuleServerDefault && !sameJSON(held[key], rule.Default):
			refused := ""
			if rule.refused != nil {
				refused = rule.refused(held[key])
			}
			differences = append(differences, keyDifference{key: key, declared: showJSON(rule.Default), deployed: showJSON(held[key]), refused: refused, value: rule.Default})
		}
	}
	return differences, nil
}

// sameJSON reports whether a and b, two JSON values or nil for an absent one, are the same value:
// numbers compared as numbers, objects and arrays element by element.
func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	va, errA := decodeJSON(a)
	vb, errB := decodeJSON(b)
	if errA != nil || errB != nil {
		return bytes.Equal(a, b)
	}
	return sameValue(va, vb)
}

// decodeJSON is value decoded with each number kept as its text.
func decodeJSON(value json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var decoded any
	err := decoder.Decode(&decoded)
	return decoded, err
}

// sameValue reports whether a and b, two decoded JSON values (decodeJSON), are the same value.
func sameValue(a, b any) bool {
	switch a := a.(type) {
	case json.Number:
		b, ok := b.(json.Number)
		if !ok {
			return false
		}
		ra, okA := new(big.Rat).SetString(a.String())
		rb, okB := new(big.Rat).SetString(b.String())
		return okA && okB && ra.Cmp(rb) == 0
	case map[string]any:
		b, ok := b.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for key, value := range a {
			other, held := b[key]
			if !held || !sameValue(value, other) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, sameValue)
	default:
		return a == b
	}
}

// showJSON is value, a JSON value, as a line shows it: compact, with each character escaped that
// JSON requires or that strconv.IsPrint refuses (escapeUnprintable), and no other, or "absent" for
// nil. A value it cannot decode or encode again shows as it is held, with the same escapes of
// escapeUnprintable, so no path prints a refused rune raw.
func showJSON(value json.RawMessage) string {
	if value == nil {
		return "absent"
	}
	decoded, err := decodeJSON(value)
	if err != nil {
		return escapeUnprintable(string(value))
	}
	var shown bytes.Buffer
	encoder := json.NewEncoder(&shown)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(decoded) != nil {
		return escapeUnprintable(string(value))
	}
	return escapeUnprintable(strings.TrimSuffix(shown.String(), "\n"))
}

// escapeUnprintable is shown, a compact JSON encoding or a value as the hub holds it, with each
// rune strconv.IsPrint refuses written as JSON's \u escape of it, or of its UTF-16 surrogate pair
// for a rune above U+FFFF. encoding/json escapes the bytes below 0x20, U+2028, U+2029 and invalid
// UTF-8, but writes DEL, the C1 controls and the bidi controls as they are, and a value the hub
// holds may hold any of them. A compact encoding holds such a rune only inside a string, where the
// escape stands for the same rune, so the result is the same JSON value; one of printable runes
// alone is shown as it is.
func escapeUnprintable(shown string) string {
	first := strings.IndexFunc(shown, func(r rune) bool { return !strconv.IsPrint(r) })
	if first < 0 {
		return shown
	}
	escaped := []byte(shown[:first])
	for _, r := range shown[first:] {
		switch {
		case strconv.IsPrint(r):
			escaped = utf8.AppendRune(escaped, r)
		case r > 0xFFFF:
			high, low := utf16.EncodeRune(r)
			escaped = appendEscape(appendEscape(escaped, high), low)
		default:
			escaped = appendEscape(escaped, r)
		}
	}
	return string(escaped)
}

// appendEscape is b with JSON's escape of unit, a UTF-16 code unit, appended: \u and four
// lowercase hex digits, as encoding/json writes one.
func appendEscape(b []byte, unit rune) []byte {
	const hex = "0123456789abcdef"
	return append(b, '\\', 'u', hex[unit>>12&0xF], hex[unit>>8&0xF], hex[unit>>4&0xF], hex[unit&0xF])
}
