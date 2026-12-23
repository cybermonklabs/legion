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
	"github.com/sjawhar/envoy/topology"
)

// Difference is one way the hub differs from the table: a stream or a consumer the hub lacks
// (Field ""), or a key of one's configuration that the hub holds at another value than its row
// declares or, for a key no row declares, than nats-server gives a create that omits it.
type Difference struct {
	Stream             string
	Consumer           string
	Field              string
	Declared, Deployed string
}

// String is the line that names the difference.
func (d Difference) String() string {
	if d.Field == "" {
		return named(d.Stream, d.Consumer) + " is missing"
	}
	return fmt.Sprintf("%s: %s is %s, declared %s", named(d.Stream, d.Consumer), showField(d.Field), d.Deployed, d.Declared)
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

// Owed is a declared consumer the hub lacks that Check counts as no difference: in the fresh
// consumer-name mode (FreshNames) its creator makes it, under a fresh name, and Apply never does.
// Such a consumer is one the table marks topology.Consumer.FreshlyNamed, and Dispatch is the
// creator of every one the table declares.
type Owed struct {
	Stream   string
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
// omits it (StreamRules, ConsumerRules), absent counting as a value; and each metadata key the row
// does not declare, but those that start "_nats.", which the server sets itself, with absence
// (metadata.<key>). A key the hub holds that the rule tables hold no rule for is a difference too,
// whose Declared reads that it has no rule, and which Apply refuses to change. It sends each
// stream's and consumer's info request alone and no create, update or delete. ctx bounds each
// read.
//
// In the fresh consumer-name mode (FreshNames) it compares a declared consumer the hub holds under
// its declared name exactly as in the fixed mode, and returns each declared consumer the hub lacks
// that the table marks FreshlyNamed, also where it lacks the consumer's stream, as Owed to its
// fresh-mode creator, which makes it under a fresh name, and not as a difference. Every other
// declared consumer keeps its declared name in either mode, so the hub's lack of it is a
// difference. In the fixed mode (FixedNames) nothing is owed.
func Check(ctx context.Context, conn Requester, stores []topology.Store, names ConsumerNames) ([]Difference, []Owed, error) {
	var differences []Difference
	var owed []Owed
	lacks := func(stream string, consumer topology.Consumer) {
		if names == FreshNames && consumer.FreshlyNamed {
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

type comparison[C any] struct {
	held     rawConfig
	deployed C
	fields   fields[C]
	keys     []keyDifference
}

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

func compareStream(store topology.Store, held rawConfig) (comparison[nats.StreamConfig], error) {
	declared := store.Config()
	deployed, err := legacyConfig[nats.StreamConfig](held)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	keys, err := keyDifferences(streamRules, held, declared.Metadata)
	if err != nil {
		return comparison[nats.StreamConfig]{}, err
	}
	return comparison[nats.StreamConfig]{held: held, deployed: deployed, fields: streamFields(declared, deployed), keys: keys}, nil
}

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
	Kind    RuleKind
	Default json.RawMessage
	refused func(held json.RawMessage) string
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

type keyDifference struct {
	key                string
	declared, deployed string
	refused            string
	value              json.RawMessage
}

func (k keyDifference) difference(stream, consumer string) Difference {
	return Difference{Stream: stream, Consumer: consumer, Field: k.key, Declared: k.declared, Deployed: k.deployed}
}

const metadataPrefix = "metadata."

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
