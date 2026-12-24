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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Owed is a declared consumer the hub lacks that Check counts as no difference: in the fresh
// consumer-name mode (FreshNames) its creator makes it, under a fresh name, and Apply never does.
// Such a consumer is one the table marks topology.Consumer.FreshlyNamed, and Dispatch is the
// creator of every one the table declares.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Owed is a declared consumer the hub lacks that Check counts as no difference: in the fresh
// consumer-name mode (FreshNames) its creator makes it, under a fresh name, and Apply never does.
// Dispatch is the creator of every consumer the table declares.
=======
// Owed is Dispatch's declared durable when fresh-name mode leaves its creation to Dispatch.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// Check reads, through conn, the raw configuration of the stream of each of stores and of each of
// its declared consumers, as nats-server returns it in the config object of $JS.API.STREAM.INFO
// and $JS.API.CONSUMER.INFO, and compares every key of it. It returns one difference for each key
// that differs, named by its JSON key, and one for each stream and consumer the hub lacks; a
// missing stream's consumers are missing too. A key the row declares is compared with the row
// (streamFields, consumerFields); every other key with the value nats-server gives a create that
// omits it (StreamRules, ConsumerRules), absent counting as a value. Server-owned metadata,
// every stream's identity and its recovery records are preserved. Every other undeclared
// metadata key is compared with absence (metadata.<key>) and refused by Apply. A key the rule
// tables hold no rule for is a difference too, whose Declared reads that it has no rule, and which
// Apply refuses to change.
// It sends each stream's and consumer's info request alone and no create, update or delete.
// ctx bounds each read.
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// In the fresh consumer-name mode (FreshNames) it compares a declared consumer the hub holds under
// its declared name exactly as in the fixed mode, and returns each declared consumer the hub lacks
// that the table marks FreshlyNamed, also where it lacks the consumer's stream, as Owed to its
// fresh-mode creator, which makes it under a fresh name, and not as a difference. Every other
// declared consumer keeps its declared name in either mode, so the hub's lack of it is a
// difference. In the fixed mode (FixedNames) nothing is owed.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// In the fresh consumer-name mode (FreshNames) it compares a declared consumer the hub holds under
// its declared name exactly as in the fixed mode, and returns each declared consumer the hub lacks,
// also where it lacks the consumer's stream, as Owed to its fresh-mode creator, which makes it
// under a fresh name, and not as a difference. In the fixed mode (FixedNames) nothing is owed.
=======
// The sources of a row that declares a consumer source (topology.Store.ConsumerSource) are judged
// against it, not against the none every other row declares (judgeSource): the declared source at
// the epoch it names and that epoch's consumer in the declared shape are no difference; every
// other source, a stream with none, and that consumer in another shape or missing are. Check reads
// that epoch's consumer by its name alone. The topology service's grant names the first epoch's
// alone (natsgrant.Topology), so on a source of a later epoch that read is refused, and Check fails
// rather than pass. A leftover of an earlier epoch is never read, and a consumer above the
// source's epoch is the census's to find. A table whose consumer sources topology.ValidateSources
// refuses is refused before any request.
//
// In fresh-name mode only a missing Dispatch revisions durable is Owed to its creator.
// Every other missing declared consumer remains a difference in either mode.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func Check(ctx context.Context, conn Requester, stores []topology.Store, names ConsumerNames) ([]Difference, []Owed, error) {
	if err := topology.ValidateSources(stores); err != nil {
		return nil, nil, err
	}
	var differences []Difference
	var owed []Owed
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	lacks := func(stream string, consumer topology.Consumer) {
		if names == FreshNames && consumer.FreshlyNamed {
			owed = append(owed, Owed{Stream: stream, Consumer: consumer.Config.Durable})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	lacks := func(stream, consumer string) {
		if names == FreshNames {
			owed = append(owed, Owed{Stream: stream, Consumer: consumer})
=======
	lacks := func(stream string, consumer topology.Consumer) {
		durable := consumer.Config.Durable
		if names == FreshNames && freshNamed(stream, consumer) {
			owed = append(owed, Owed{Stream: stream, Consumer: durable})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			return
		}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		differences = append(differences, Difference{Stream: stream, Consumer: consumer.Config.Durable})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		differences = append(differences, Difference{Stream: stream, Consumer: consumer})
=======
		differences = append(differences, Difference{Stream: stream, Consumer: durable})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	for _, store := range stores {
		name := store.Name()
		held, stored, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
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
		stream, err := compareStream(store, held, stored)
		if err != nil {
			return differences, owed, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		differences = append(differences, stream.differences(name, "")...)
		for _, consumer := range store.Consumers {
			durable := consumer.Config.Durable
			held, _, found, err := readConfig(ctx, conn, consumerInfoSubject(name, durable), errCodeConsumerNotFound)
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
	for _, store := range stores {
		if store.ConsumerSource == nil {
			continue
		}
		judged, err := judgeSource(ctx, conn, store)
		if err != nil {
			return differences, owed, err
		}
		for _, refusal := range judged.differences {
			differences = append(differences, refusal.Difference)
		}
	}
	return differences, owed, nil
}

// The reasons Apply gives for a difference of a consumer source that it leaves as the hub holds it.
const (
	sourceKept      = "Apply never removes or replaces a declared consumer source, nor adds one beside another: the stream would lose, or take twice, what its origin delivers"
	consumerKept    = "Apply never changes, removes or makes again a consumer source's epoch consumer: one made again would deliver its epoch from its start sequence once more"
	consumerNotMade = "Apply makes an epoch consumer only with the source it adds to a stream that holds none, the first epoch's at sequence 1: every later epoch's start sequence is its own"
)

// sourceJudgment is how the hub holds a row's consumer source: whether the row's stream is there,
// its raw configuration, whether it holds no source at all, and each difference with the reason
// Apply leaves it.
type sourceJudgment struct {
	found, missing bool
	held           rawConfig
	differences    []Refusal
}

// judgeSource reads, through conn, the raw configuration of store's stream, whose row declares a
// consumer source, and judges its sources against it (topology.ConsumerSource.JudgeSources), each
// difference of the stream's sources (sourceKept); where they name an epoch, it reads the origin's
// stream and that epoch's consumer by its name, and judges that consumer's shape
// (topology.ConsumerSource.JudgeConsumers), each difference of it (consumerKept) and a missing one
// (consumerNotMade). A stream or an origin the hub lacks is judged no further: Check names it
// missing. It sends info requests alone.
func judgeSource(ctx context.Context, conn Requester, store topology.Store) (sourceJudgment, error) {
	source, name := store.ConsumerSource, store.Name()
	held, _, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil || !found {
		return sourceJudgment{}, wrapRead(name, "", err)
	}
	var sources []topology.WireSource
	if raw := held[topology.SettingSources]; raw != nil {
		if err := json.Unmarshal(raw, &sources); err != nil {
			return sourceJudgment{}, fmt.Errorf("read %s: decode its sources: %w", named(name, ""), err)
		}
	}
	judged := sourceJudgment{found: true, held: held}
	epoch, findings := source.JudgeSources(sources)
	for _, finding := range findings {
		judged.missing = judged.missing || finding.Missing
		judged.differences = append(judged.differences, Refusal{
			Difference: Difference{Stream: name, Field: finding.Setting, Declared: finding.Declared, Deployed: finding.Deployed},
			Reason:     sourceKept,
		})
	}
	if epoch == 0 {
		return judged, nil
	}
	originHeld, _, found, err := readConfig(ctx, conn, streamInfoSubject(source.Origin), errCodeStreamNotFound)
	if err != nil || !found {
		return judged, wrapRead(source.Origin, "", err)
	}
	origin, err := legacyConfig[nats.StreamConfig](originHeld)
	if err != nil {
		return judged, wrapRead(source.Origin, "", err)
	}
	durable := source.ConsumerName(epoch)
	consumers := map[string]nats.ConsumerConfig{}
	consumerHeld, _, found, err := readConfig(ctx, conn, consumerInfoSubject(source.Origin, durable), errCodeConsumerNotFound)
	if err != nil {
		return judged, wrapRead(source.Origin, durable, err)
	}
	if found {
		if consumers[durable], err = legacyConfig[nats.ConsumerConfig](consumerHeld); err != nil {
			return judged, wrapRead(source.Origin, durable, err)
		}
	}
	for _, finding := range source.JudgeConsumers(epoch, consumers, origin.Replicas) {
		reason := consumerKept
		if finding.MissingConsumer() {
			reason = consumerNotMade
		}
		judged.differences = append(judged.differences, Refusal{
			Difference: Difference{Stream: source.Origin, Consumer: finding.Consumer, Field: finding.Setting, Declared: finding.Declared, Deployed: finding.Deployed},
			Reason:     reason,
		})
	}
	return judged, nil
}

// wrapRead is err, a read of stream's or of its consumer's info, naming what it read, or nil.
func wrapRead(stream, consumer string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("read %s: %w", named(stream, consumer), err)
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
// row. A row that declares atomic batch publishes (topology.Store.AllowAtomic), which its create
// sends (makeStream) and nats.go's StreamConfig cannot hold, holds allow_atomic at true in place of
// the server's default, absent: Check names its stream where it lacks the key, Apply sets it there,
// and Apply never sets it back to absent on such a row's stream.
func compareStream(store topology.Store, held rawConfig, stored uint64) (comparison[nats.StreamConfig], error) {
	declared := store.Config()
	deployed, err := legacyConfig[nats.StreamConfig](held)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	rules := streamRules
	if store.AllowAtomic {
		rules = maps.Clone(rules)
		rules["allow_atomic"] = serverDefault(`true`)
	}
	keys, err := keyDifferences(rules, held, declared.Metadata, topology.StreamIDMetadataKey)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	f := streamFields(declared, deployed, stored)
	if store.ConsumerSource != nil {
		// The row's own source is judgeSource's to compare, and no other source is removed.
		f = slices.DeleteFunc(f, func(field field[nats.StreamConfig]) bool { return field.name == topology.SettingSources })
	}
	return comparison[nats.StreamConfig]{held: held, deployed: deployed, fields: f, keys: keys}, nil
}

// compareConsumer compares held, the raw configuration of consumer on the hub, with its row, on a
// stream of streamReplicas copies.
func compareConsumer(consumer topology.Consumer, held rawConfig, streamReplicas int) (comparison[nats.ConsumerConfig], error) {
	deployed, err := legacyConfig[nats.ConsumerConfig](held)
	if err != nil {
		return comparison[nats.ConsumerConfig]{}, err
	}
	rules := consumerRules
	if consumer.Config.MaxAckPending != 0 {
		rules = maps.Clone(rules)
		rules["max_ack_pending"] = serverDefault(strconv.Itoa(consumer.Config.MaxAckPending)).refusedLower(loweredAckPending)
	}
	keys, err := keyDifferences(rules, held, consumer.Config.Metadata, "")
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
	msgTTLDisallowed       = "nats-server makes no such change in place: \"message TTL status can not be disabled\""
	stampsHeld             = "Apply refuses another difference of this stream, so it keeps the stream's topology stamps: a stamp of inputs it did not apply would say the stream holds them"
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
	changedConsumerStorage = "nats-server changes no consumer's storage in place"
	loweredAckPending      = "Apply never lowers a consumer's limit of deliveries not yet acknowledged: the consumer would deliver fewer messages at once"
)

// streamFields are the declared fields in which deployed, a stream's configuration on the hub,
// differs from declared, its row's, in this order: subjects (as a set),
// retention, storage, replicas, discard, age, byte limit, message limit, per-subject message limit,
// message size, consumer limit, duplicate window, roll-ups, deny delete, deny purge, direct gets, mirror direct
// gets, each metadata key the row declares, and any source, mirror, republish or subject transform,
// which no row declares. Every other key, and every metadata key the row does not declare, is the
// rule table's (streamRules, keyDifferences). declared is first given the server's defaults
// (withServerDefaults), so that a field a row leaves at Go's zero value equals the value the
// server stores for it.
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
	if !sameLimit(declared.MaxConsumers, deployed.MaxConsumers) {
		f.add("max_consumers", declared.MaxConsumers, deployed.MaxConsumers, "", func(c *nats.StreamConfig) { c.MaxConsumers = declared.MaxConsumers })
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
	metadataFields(&f, declared.Metadata, deployed.Metadata, topology.StreamIDMetadataKey, func(c *nats.StreamConfig) *map[string]string { return &c.Metadata })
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
	if slices.ContainsFunc(f, func(field field[nats.StreamConfig]) bool { return field.refused != "" }) {
		return holdStamps(f)
	}
	return f
}

// holdStamps keeps topology stamps unchanged while a declared stream-field change is refused.
func holdStamps(f fields[nats.StreamConfig]) fields[nats.StreamConfig] {
	stamps := []string{"metadata." + topology.VersionMetadataKey, "metadata." + topology.InputsMetadataKey, "metadata." + topology.StreamGenerationMetadataKey}
	for i := range f {
		if slices.Contains(stamps, f[i].name) && f[i].refused == "" {
			f[i].refused = stampsHeld
		}
	}
	return f
}

// belowStored refuses only a byte limit that would discard stored data.
func belowStored(declared int64, stored uint64) string {
	if declared <= 0 || stored <= uint64(declared) {
		return ""
	}
	return fmt.Sprintf("the stream stores %d bytes, more than the declared limit of %d: Apply sets no byte limit below the stored bytes, since the server deletes the stored messages past it", stored, declared)
}

// withServerDefaults is config with each field the server fills in on a create, where config
// leaves it at Go's zero value, at the value it fills in, as nats-server v2.15.1's
// checkStreamCfgLocked does (server/stream.go:1915): one replica; -1, no limit, for the message,
// per-subject, byte and message-size limits (:1959-1991) and the consumer limit (:1992-1997); and, for a stream that mirrors and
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
	if config.MaxConsumers <= 0 {
		config.MaxConsumers = -1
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

// preservedMetadata reports whether reconciliation leaves key to its runtime owner. Only streams
// (preservedKey nonempty) have an identity and a recovery chain; consumer metadata has neither
// exemption. An empty recovery suffix is no stream identity.
func preservedMetadata(key, preservedKey string) bool {
	return strings.HasPrefix(key, topology.ServerMetadataPrefix) ||
		(preservedKey != "" && (key == preservedKey ||
			(strings.HasPrefix(key, RecoveryMetadataPrefix) && len(key) > len(RecoveryMetadataPrefix))))
}

// metadataFields adds to f, in key order, each metadata key that declared holds and deployed holds
// at another value or lacks, absent metadata included, as the field metadata.<key>. Apply sets the
// key in the metadata that metadataOf points to in the configuration it updates, and keeps the
// metadata's other keys. Runtime-owned keys (preservedMetadata) are ignored.
func metadataFields[C any](f *fields[C], declared, deployed map[string]string, preservedKey string, metadataOf func(*C) *map[string]string) {
	for _, key := range slices.Sorted(maps.Keys(declared)) {
		if preservedMetadata(key, preservedKey) {
			continue
		}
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
// differs from declared, its row's, in this order: durable name,
// deliver subject (a pull consumer has none), ack policy, filter subjects, ack wait, limit of
// deliveries not yet acknowledged, redelivery limit, replicas, storage and each metadata key the
// row declares. Every other key, and every metadata key the row does not declare, is the rule
// table's (consumerRules, keyDifferences). declared is first given the server's defaults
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
	limit(&f, "max_ack_pending", declared.MaxAckPending, deployed.MaxAckPending, loweredAckPending, func(c *nats.ConsumerConfig) { c.MaxAckPending = declared.MaxAckPending })
	if !sameLimit(declared.MaxDeliver, deployed.MaxDeliver) {
		f.add("max_deliver", declared.MaxDeliver, deployed.MaxDeliver, "", func(c *nats.ConsumerConfig) { c.MaxDeliver = declared.MaxDeliver })
	}
	limit(&f, "num_replicas", replicasOf(declared, streamReplicas), replicasOf(deployed, streamReplicas), loweredReplicas, func(c *nats.ConsumerConfig) { c.Replicas = declared.Replicas })
	if declared.MemoryStorage != deployed.MemoryStorage {
		f.add("mem_storage", declared.MemoryStorage, deployed.MemoryStorage, changedConsumerStorage, nil)
	}
	metadataFields(&f, declared.Metadata, deployed.Metadata, "", func(c *nats.ConsumerConfig) *map[string]string { return &c.Metadata })
	return f
}

// jsAckWaitDefault is nats-server's ack wait for a consumer of explicit or all acknowledgement that
// sets none (JsAckWaitDefault, server/consumer.go).
const jsAckWaitDefault = 30 * time.Second

// jsMaxAckPendingDefault is nats-server's limit of deliveries not yet acknowledged for a consumer
// of explicit or all acknowledgement that sets none, where no JetStream limit is lower
// (JsDefaultMaxAckPending, server/consumer.go:697-706).
const jsMaxAckPendingDefault = 1000

// withConsumerDefaults is config with each declared field the server fills in on a create, where
// config leaves it at Go's zero value, at the value it fills in, as nats-server v2.15.1's
// setConsumerConfigDefaults does (server/consumer.go:611): -1, no limit, for the redelivery limit,
// and the default ack wait and limit of deliveries not yet acknowledged for explicit or all
// acknowledgement. The server's MaxWaiting, which it fills in too, is a key no row declares, whose
// default consumerRules holds.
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
	// Of the metadata, server-owned keys and stream identities are ignored, declared keys are
	// compared with the row, and every other key differs (metadata.<key>) and is refused.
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	noRule        = "no rule"
	refusedNoRule = "Check holds no rule for this key, so Apply leaves it as the hub holds it"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	loweredAckPending = "Apply never lowers a consumer's limit of deliveries not yet acknowledged: the consumer would deliver fewer messages at once"
	noRule            = "no rule"
	refusedNoRule     = "Check holds no rule for this key, so Apply leaves it as the hub holds it"
=======
	undeclaredMetadata = "Apply changes only declared metadata keys"
	loweredAckPending  = "Apply never lowers a consumer's limit of deliveries not yet acknowledged: the consumer would deliver fewer messages at once"
	noRule             = "no rule"
	refusedNoRule      = "Check holds no rule for this key, so Apply leaves it as the hub holds it"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
)

// streamRules is the rule of each JSON key of a stream's configuration as nats-server v2.15.1
// returns it (server.StreamConfig, server/stream.go:52-130). Declared keys, including the consumer
// limit, are compared with the row (streamFields). Every other key defaults to the zero value,
// which the server reports where the key's field is not omitempty, but allow_atomic, which is true
// on the stream of a row that declares it (compareStream). A refusal quotes
// configUpdateCheckLocked (server/stream.go:2554), which
// refuses to unseal a stream (:2579-2581), to turn per-message TTLs (:2607-2609) or message
// schedules (:2617-2619) off, and to change the message counter (:2612-2614) or the persist mode
// (:2621-2623). A stream's other keys an update sets back in place.
var streamRules = map[string]Rule{
	"name":                      declaredKey,
	"description":               serverDefault(""),
	"subjects":                  declaredKey,
	"retention":                 declaredKey,
	"max_consumers":             declaredKey,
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
	"allow_msg_ttl":             declaredKey,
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
// (server/consumer.go:2537), which refuses a change of the deliver policy (:2542-2544), direct
// (:2550-2552) or sourcing (:2553-2555), the start sequence (:2556-2558) or time (:2559-2567), the
// replay policy (:2571-2573), heartbeats (:2574-2576), flow control (:2577-2579) or the waiting
// requests (:2594-2596). A consumer's other keys an update sets back in place.
var consumerRules = map[string]Rule{
	"durable_name":       declaredKey,
	"name":               declaredKey,
	"description":        serverDefault(""),
	"deliver_policy":     serverDefault(`"all"`).refusedAlways("deliver policy can not be updated"),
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
// that is not runtime-owned (preservedMetadata), whose default is absence and which Apply refuses
// to change. A RuleDeclared key other than metadata is streamFields' or consumerFields' to
// compare.
func keyDifferences(rules map[string]Rule, held rawConfig, declaredMetadata map[string]string, preservedKey string) ([]keyDifference, error) {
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
			for _, name := range slices.Sorted(maps.Keys(metadata)) {
				if preservedMetadata(name, preservedKey) {
					continue
				}
				if _, declared := declaredMetadata[name]; !declared {
					differences = append(differences, keyDifference{key: metadataPrefix + name, declared: showJSON(nil), deployed: show(metadata[name]), refused: undeclaredMetadata})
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
