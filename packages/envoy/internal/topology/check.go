package topology

import (
	"bytes"
	"cmp"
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

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/topology"
)

type Difference struct {
	Stream             string
	Consumer           string
	Field              string
	Declared, Deployed string
	Owed               string
	// Owing is which kind of step Owed leaves the difference to; it is set exactly where Owed is.
	Owing Owing
}

func (d Difference) String() string {
	line := fmt.Sprintf("%s: %s is %s, declared %s", named(d.Stream, d.Consumer), showField(d.Field), d.Deployed, d.Declared)
	if d.Field == "" {
		line = named(d.Stream, d.Consumer) + " is missing"
	}
	if d.Owed != "" {
		line += ": owed, " + d.Owed
	}
	return line
}

func named(stream, consumer string) string {
	if consumer == "" {
		return "stream " + stream
	}
	return "consumer " + consumer + " on stream " + stream
}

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

func Check(ctx context.Context, conn Requester, stores []topology.Store, withheld Withholding) ([]Difference, error) {
	var differences []Difference
	for _, store := range stores {
		name := store.Name()
		held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
		if err != nil {
			return differences, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		if !found {
			owed, owing := "", Owing(0)
			if store.Unresolved() {
				owed, owing = unresolvedReason(store), OwedUnresolved
			} else if why := withheld.reason(store.CreateConfig().Subjects); why != "" {
				for _, change := range withheldAbsent(store, why) {
					differences = append(differences, Difference{Stream: name, Consumer: change.Consumer, Owed: change.Owed, Owing: change.Owing})
				}
				continue
			}
			differences = append(differences, Difference{Stream: name, Owed: owed, Owing: owing})
			for _, consumer := range store.Consumers {
				differences = append(differences, Difference{Stream: name, Consumer: consumer.Config.Durable, Owed: owed, Owing: owing})
			}
			continue
		}
		stream, err := compareStream(store, held, withheld)
		if err != nil {
			return differences, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		differences = append(differences, stream.differences(name, "")...)
		for _, consumer := range store.Consumers {
			durable := consumer.Config.Durable
			held, found, err := readConfig(ctx, conn, consumerInfoSubject(name, durable), errCodeConsumerNotFound)
			if err != nil {
				return differences, fmt.Errorf("read %s: %w", named(name, durable), err)
			}
			if !found {
				differences = append(differences, Difference{Stream: name, Consumer: durable})
				continue
			}
			compared, err := compareConsumer(consumer, held, stream.deployed.Replicas)
			if err != nil {
				return differences, fmt.Errorf("read %s: %w", named(name, durable), err)
			}
			differences = append(differences, compared.differences(name, durable)...)
		}
	}
	return differences, nil
}

type comparison[C any] struct {
	held     rawConfig
	deployed C
	fields   fields[C]
	keys     []keyDifference
	owed     []Difference
	withheld string
}

func (c comparison[C]) differences(stream, consumer string) []Difference {
	var differences []Difference
	for _, field := range c.fields {
		differences = append(differences, field.difference(stream, consumer))
	}
	for _, key := range c.keys {
		differences = append(differences, key.difference(stream, consumer))
	}
	return append(differences, c.owed...)
}

func (c comparison[C]) owedDifferences(stream, consumer string) []Difference {
	var owed []Difference
	for _, key := range c.keys {
		if key.owed != "" {
			owed = append(owed, key.difference(stream, consumer))
		}
	}
	return append(owed, c.owed...)
}

func (c comparison[C]) heldRefusals(stream, consumer string) []error {
	var refusals []error
	for _, field := range c.fields {
		refusals = append(refusals, &Refusal{Difference: field.difference(stream, consumer), Reason: cmp.Or(field.refused, reservedHeld)})
	}
	for _, key := range c.keys {
		if key.owed == "" {
			refusals = append(refusals, &Refusal{Difference: key.difference(stream, consumer), Reason: cmp.Or(key.refused, reservedHeld)})
		}
	}
	return refusals
}

const (
	heldSubjectOwed   = "only the held streams update adds this keyed lane, with the stack's lane key set"
	batchedOwed       = "the held streams update turns fast batch publishes on, since a listener build that updates the stream with nats.go's StreamConfig turns them off"
	createOnlyRefused = "a create of the stream carries this capture, but only the held streams update adds it to a stream that exists"
)

func heldSubjectDifference(stream, subject string) Difference {
	return Difference{Stream: stream, Field: "subjects", Declared: show(subject), Deployed: "absent", Owed: heldSubjectOwed, Owing: OwedLane}
}

func createdOwed(store topology.Store) []Difference {
	var owed []Difference
	if store.AllowBatched {
		owed = append(owed, Difference{Stream: store.Name(), Field: "allow_batched", Declared: "true", Deployed: "absent", Owed: batchedOwed, Owing: OwedHeldUpdate})
	}
	for _, subject := range store.HeldSubjects {
		owed = append(owed, heldSubjectDifference(store.Name(), subject))
	}
	return owed
}

func declaredSubjects(store topology.Store, deployed []string) (subjects, lanes, createOnly []string) {
	subjects = store.Config().Subjects
	for _, subject := range store.HeldSubjects {
		if !slices.Contains(deployed, subject) {
			subjects = slices.DeleteFunc(subjects, func(s string) bool { return s == subject })
			lanes = append(lanes, subject)
		}
	}
	for _, subject := range store.CreateOnlySubjects {
		if !slices.Contains(deployed, subject) {
			subjects = slices.DeleteFunc(subjects, func(s string) bool { return s == subject })
			createOnly = append(createOnly, subject)
		}
	}
	return subjects, lanes, createOnly
}

func unresolvedReason(store topology.Store) string {
	var waits []string
	if store.Config().MaxBytes <= 0 {
		waits = append(waits, "its byte limit waits for "+owing(store.OwedBy(), "capacity bound"))
	}
	if owed := store.MaxMsgSizeOwed; owed != nil {
		waits = append(waits, maxMsgSizeWaits(owed))
	}
	return strings.Join(waits, ", and ") + ", so no apply makes it"
}

func maxMsgSizeWaits(owed *topology.OwedLimit) string {
	return "its max_msg_size waits for " + owing(owed.OwedBy(), "input")
}

func owing(owners []string, what string) string {
	each := make([]string, 0, len(owners))
	for _, owner := range owners {
		each = append(each, owner+"'s "+what)
	}
	return strings.Join(each, " and ")
}

type shown string

func (s shown) String() string { return string(s) }

func compareStream(store topology.Store, held rawConfig, withheld Withholding) (comparison[nats.StreamConfig], error) {
	declared := store.Config()
	deployed, err := legacyConfig[nats.StreamConfig](held)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	if declared.MaxBytes <= 0 {
		declared.MaxBytes = deployed.MaxBytes
	}
	var owed []Difference
	subjects, lanes, createOnly := declaredSubjects(store, deployed.Subjects)
	declared.Subjects = subjects
	lacks := func(subject string) bool { return !slices.Contains(deployed.Subjects, subject) }
	why := withheld.reason(slices.Concat(slices.DeleteFunc(slices.Clone(subjects), func(s string) bool { return !lacks(s) }), createOnly))
	if why != "" {
		owed = append(owed, Difference{Stream: store.Name(), Field: "subjects", Declared: show(slices.Concat(subjects, createOnly)), Deployed: show(deployed.Subjects),
			Owed: why, Owing: OwedWithheld})
		declared.Subjects, createOnly = deployed.Subjects, nil
	}
	for _, subject := range lanes {
		owed = append(owed, heldSubjectDifference(store.Name(), subject))
	}
	if size := store.MaxMsgSizeOwed; size != nil {
		declared.MaxMsgSize = deployed.MaxMsgSize
		owed = append(owed, Difference{Stream: store.Name(), Field: "max_msg_size", Declared: fmt.Sprintf("at least %d", size.Floor), Deployed: show(deployed.MaxMsgSize),
			Owed: maxMsgSizeWaits(size) + ", so apply keeps the hub's", Owing: OwedUnresolved})
	}
	rules := streamRules
	if store.AllowAtomic || store.AllowBatched {
		rules = maps.Clone(rules)
	}
	if store.AllowAtomic {
		rules["allow_atomic"] = serverDefault(`true`)
	}
	if store.AllowBatched {
		rules["allow_batched"] = Rule{Kind: RuleServerDefault, Default: json.RawMessage(`true`), owed: batchedOwed}
	}
	keys, err := keyDifferences(rules, held, declared.Metadata, keptStreamMetadata)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	f := streamFields(declared, deployed)
	if store.CarriesStreamID() && deployed.Metadata[topology.StreamIDMetadataKey] == "" {
		f.add(metadataPrefix+topology.StreamIDMetadataKey, shown("a fresh identity"), shown("absent"), "", func(c *nats.StreamConfig) {
			c.Metadata = maps.Clone(c.Metadata)
			if c.Metadata == nil {
				c.Metadata = map[string]string{}
			}
			c.Metadata[topology.StreamIDMetadataKey] = id.New()
		})
	}
	for _, subject := range createOnly {
		f.add("subjects", subject, shown("absent"), createOnlyRefused, nil)
	}
	return comparison[nats.StreamConfig]{held: held, deployed: deployed, fields: f, keys: keys, owed: owed, withheld: why}, nil
}

func keptStreamMetadata(key string) bool {
	return strings.HasPrefix(key, topology.ServerMetadataPrefix) || key == topology.StreamIDMetadataKey || key == topology.StreamGenerationMetadataKey ||
		strings.HasPrefix(key, topology.RecoveryMetadataPrefix) && len(key) > len(topology.RecoveryMetadataPrefix)
}

func serverMetadata(key string) bool {
	return strings.HasPrefix(key, topology.ServerMetadataPrefix)
}

func compareConsumer(consumer topology.Consumer, held rawConfig, streamReplicas int) (comparison[nats.ConsumerConfig], error) {
	deployed, err := legacyConfig[nats.ConsumerConfig](held)
	if err != nil {
		return comparison[nats.ConsumerConfig]{}, err
	}
	keys, err := keyDifferences(consumerRules, held, consumer.Config.Metadata, serverMetadata)
	if err != nil {
		return comparison[nats.ConsumerConfig]{}, err
	}
	return comparison[nats.ConsumerConfig]{held: held, deployed: deployed, fields: consumerFields(consumer.Config, deployed, streamReplicas), keys: keys}, nil
}

type field[C any] struct {
	name               string
	declared, deployed string
	refused            string
	set                func(*C)
}

func (f field[C]) difference(stream, consumer string) Difference {
	return Difference{Stream: stream, Consumer: consumer, Field: f.name, Declared: f.declared, Deployed: f.deployed}
}

type fields[C any] []field[C]

func (f *fields[C]) add(name string, declared, deployed any, refused string, set func(*C)) {
	*f = append(*f, field[C]{name: name, declared: show(declared), deployed: show(deployed), refused: refused, set: set})
}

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

type number interface{ ~int | ~int32 | ~int64 }

func sameLimit[N number](declared, deployed N) bool {
	return declared == deployed || (declared <= 0 && deployed <= 0)
}

func lowers[N number](declared, deployed N) bool {
	return declared > 0 && (deployed <= 0 || deployed > declared)
}

const (
	loweredBytes           = "Apply never lowers a byte limit: past a lower one a store that discards new messages refuses every write, and one that discards old messages deletes them"
	loweredMessages        = "Apply never lowers a message limit: past a lower one a store that discards new messages refuses every write, and one that discards old messages deletes them"
	loweredPerSubject      = "Apply never lowers a per-subject message limit, a bucket's history: the server deletes the stored messages past a lower one at once"
	loweredAge             = "Apply never lowers an age: the server deletes the stored messages older than a lower one"
	loweredReplicas        = "Apply never lowers a replica count: the hub would keep fewer copies of what it stores"
	changedRetention       = "Apply never changes retention: a change from limits to interest deletes the stored messages no consumer wants"
	changedStorage         = "nats-server changes no stream's storage in place"
	deleteAllowed          = "nats-server turns no stream's deny delete off in place"
	purgeAllowed           = "nats-server turns no stream's deny purge off in place"
	msgTTLDisallowed       = "nats-server turns no stream's per-message TTLs off in place: \"message TTL status can not be disabled\""
	notDurable             = "nats-server makes no consumer of another name or durability in place"
	pushOrPull             = "nats-server turns no pull consumer into a push consumer, or back, and changes no push consumer's deliver subject, in place"
	changedAckPolicy       = "nats-server changes no consumer's ack policy in place"
	changedConsumerStorage = "nats-server changes no consumer's storage in place"
	loweredAckPending      = "Apply never lowers a consumer's limit of deliveries not yet acknowledged: the consumer would deliver fewer messages at once"
)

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
	metadataFields(&f, declared.Metadata, deployed.Metadata, func(c *nats.StreamConfig) *map[string]string { return &c.Metadata })
	if len(deployed.Sources) > 0 {
		f.add("sources", none{}, sourceNames(deployed.Sources), "", func(c *nats.StreamConfig) { c.Sources = nil })
	}
	if deployed.Mirror != nil {
		f.add("mirror", none{}, deployed.Mirror.Name, "", func(c *nats.StreamConfig) { c.Mirror = nil })
	}
	if !sameRepublish(declared.RePublish, deployed.RePublish) {
		f.add("republish", republishShown(declared.RePublish), republishShown(deployed.RePublish), "", func(c *nats.StreamConfig) {
			c.RePublish = nil
			if declared.RePublish != nil {
				republish := *declared.RePublish
				c.RePublish = &republish
			}
		})
	}
	if deployed.SubjectTransform != nil {
		f.add("subject_transform", none{}, deployed.SubjectTransform.Source+" to "+deployed.SubjectTransform.Destination, "", func(c *nats.StreamConfig) { c.SubjectTransform = nil })
	}
	return f
}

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

func sameRepublish(declared, deployed *nats.RePublish) bool {
	if declared == nil || deployed == nil {
		return declared == deployed
	}
	return *declared == *deployed
}

func republishShown(republish *nats.RePublish) any {
	if republish == nil {
		return none{}
	}
	shown := republish.Source + " to " + republish.Destination
	if republish.HeadersOnly {
		shown += ", headers only"
	}
	return shown
}

func refusedIf(refuse bool, reason string) string {
	if refuse {
		return reason
	}
	return ""
}

func sameSubjects(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func sourceNames(sources []*nats.StreamSource) []string {
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		if source != nil {
			names = append(names, source.Name)
		}
	}
	return names
}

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
	metadataFields(&f, declared.Metadata, deployed.Metadata, func(c *nats.ConsumerConfig) *map[string]string { return &c.Metadata })
	return f
}

const jsAckWaitDefault = 30 * time.Second

const jsMaxAckPendingDefault = 1000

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

func filters(config nats.ConsumerConfig) []string {
	if len(config.FilterSubjects) > 0 {
		return config.FilterSubjects
	}
	if config.FilterSubject == "" {
		return nil
	}
	return []string{config.FilterSubject}
}

func replicasOf(config nats.ConsumerConfig, streamReplicas int) int {
	if config.Replicas == 0 {
		return streamReplicas
	}
	return config.Replicas
}

func show(value any) string {
	switch value := value.(type) {
	case string:
		return strconv.Quote(value)
	case []string:
		return fmt.Sprintf("%q", value)
	}
	return fmt.Sprint(value)
}

type none struct{}

func (none) String() string { return "none" }

type RuleKind int

const (
	RuleDeclared RuleKind = iota + 1
	RuleServerDefault
)

type Rule struct {
	Kind    RuleKind
	Default json.RawMessage
	refused func(held json.RawMessage) string
	owed    string
}

var declaredKey = Rule{Kind: RuleDeclared}

func serverDefault(value string) Rule {
	rule := Rule{Kind: RuleServerDefault}
	if value != "" {
		rule.Default = json.RawMessage(value)
	}
	return rule
}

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

func (rule Rule) refusedAlways(refusal string) Rule {
	rule.refused = func(json.RawMessage) string { return serverRefuses(refusal) }
	return rule
}

func serverRefuses(refusal string) string {
	return "nats-server makes no such change in place: " + strconv.Quote(refusal)
}

const (
	noRule        = "no rule"
	refusedNoRule = "Check holds no rule for this key, so Apply leaves it as the hub holds it"
)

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

func StreamRules() map[string]Rule { return maps.Clone(streamRules) }

func ConsumerRules() map[string]Rule { return maps.Clone(consumerRules) }

type keyDifference struct {
	key                string
	declared, deployed string
	refused            string
	owed               string
	value              json.RawMessage
}

func (k keyDifference) difference(stream, consumer string) Difference {
	difference := Difference{Stream: stream, Consumer: consumer, Field: k.key, Declared: k.declared, Deployed: k.deployed, Owed: k.owed}
	if k.owed != "" {
		difference.Owing = OwedHeldUpdate
	}
	return difference
}

const metadataPrefix = "metadata."

func keyDifferences(rules map[string]Rule, held rawConfig, declaredMetadata map[string]string, kept func(string) bool) ([]keyDifference, error) {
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
				if _, declared := declaredMetadata[name]; !declared && !kept(name) {
					differences = append(differences, keyDifference{key: metadataPrefix + name, declared: showJSON(nil), deployed: show(metadata[name])})
				}
			}
		case rule.Kind == RuleServerDefault && !sameJSON(held[key], rule.Default):
			refused := ""
			if rule.refused != nil {
				refused = rule.refused(held[key])
			}
			differences = append(differences, keyDifference{key: key, declared: showJSON(rule.Default), deployed: showJSON(held[key]), refused: refused, owed: rule.owed, value: rule.Default})
		}
	}
	return differences, nil
}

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

func decodeJSON(value json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var decoded any
	err := decoder.Decode(&decoded)
	return decoded, err
}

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

func appendEscape(b []byte, unit rune) []byte {
	const hex = "0123456789abcdef"
	return append(b, '\\', 'u', hex[unit>>12&0xF], hex[unit>>8&0xF], hex[unit>>4&0xF], hex[unit&0xF])
}
