package topology

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// ConsumerSource is a row's one JetStream source: the stream of another declared row, Origin, read
// through a durable consumer of Origin that the source names, one consumer for each epoch. The
// consumer of epoch n, 1 or more, is ConsumerPrefix followed by n in decimal (ConsumerName), and
// delivers to DeliverPrefix, a dot and n (DeliverSubject), so each epoch's deliver subject names its
// epoch and no source of a later epoch subscribes to an earlier epoch's consumer. The source's only
// filters are its Transforms, each a subject of Origin and the subject the row's stream stores it
// under, in order; the consumer's filter subjects are their sources (Filters). Every other setting
// of the consumer is the one nats-server 2.15.3 requires of a durable source's consumer
// (server/consumer.go:787-807, server/stream.go:4683): push to the deliver subject, AckFlowControl
// with flow control, a heartbeat of SourceHeartbeat, no ack wait and no backoff, no positive
// redelivery limit, delivery from a start sequence each epoch sets, at the origin's copies
// (Consumer). A row's Config renders no source, since the source names the epoch the hub holds:
// internal/topology's Apply and envoy-infra streams update add it once its stream and the
// first epoch's consumer are made, and every reader of a deployed source judges it against this
// declaration (JudgeSources, JudgeConsumers, JudgeLeftover).
type ConsumerSource struct {
	// Origin is the name of the stream the source reads, a declared row's (Store.Name).
	Origin string
	// ConsumerPrefix begins the name of each epoch's consumer on Origin.
	ConsumerPrefix string
	// DeliverPrefix begins the deliver subject of each epoch's consumer.
	DeliverPrefix string
	// Transforms are the source's subject transforms, each from a subject of Origin to one inside
	// the row's subjects, in order.
	Transforms []nats.SubjectTransformConfig
	// MaxAckPending is each epoch consumer's limit of deliveries not yet acknowledged, which
	// AckFlowControl requires positive.
	MaxAckPending int
}

// SourceHeartbeat is the heartbeat nats-server 2.15.3 requires of a consumer of AckFlowControl
// (server/consumer.go:787-807, "flow control ack policy heartbeat needs to be 1s").
const SourceHeartbeat = time.Second

// WireSource is one source of a stream's configuration as nats-server 2.15.3 holds it
// (server/stream.go:494-504): nats.go's StreamSource and the durable consumer it reads through,
// which nats.go v1.55.0's StreamSource lacks. A typed nats.StreamInfo read drops that consumer, so
// every read that judges or keeps a deployed source reads it this way.
type WireSource struct {
	nats.StreamSource
	// Consumer is the durable consumer the source reads through, nil for a source the server makes
	// its own consumer for.
	Consumer *SourceConsumer `json:"consumer,omitempty"`
}

// SourceConsumer is the durable consumer a source reads through: its name on the origin and the
// subject it delivers to.
type SourceConsumer struct {
	Name           string `json:"name,omitempty"`
	DeliverSubject string `json:"deliver_subject,omitempty"`
}

// ConsumerName is the name of epoch's consumer: ConsumerPrefix followed by epoch in decimal.
func (c ConsumerSource) ConsumerName(epoch uint64) string {
	return c.ConsumerPrefix + strconv.FormatUint(epoch, 10)
}

// DeliverSubject is the deliver subject of epoch's consumer: DeliverPrefix, a dot and epoch.
func (c ConsumerSource) DeliverSubject(epoch uint64) string {
	return c.DeliverPrefix + "." + strconv.FormatUint(epoch, 10)
}

// Filters are the filter subjects of each epoch's consumer: the sources of Transforms, in order.
func (c ConsumerSource) Filters() []string {
	filters := make([]string, len(c.Transforms))
	for i, transform := range c.Transforms {
		filters[i] = transform.Source
	}
	return filters
}

// Source is the declared source at epoch: Origin, read through epoch's consumer and its deliver
// subject, with Transforms and no filter subject, start or external of its own.
func (c ConsumerSource) Source(epoch uint64) WireSource {
	return c.source(c.ConsumerName(epoch), c.DeliverSubject(epoch))
}

// source is the declared source read through the consumer named consumer, delivering to deliver.
func (c ConsumerSource) source(consumer, deliver string) WireSource {
	return WireSource{
		StreamSource: nats.StreamSource{Name: c.Origin, SubjectTransforms: slices.Clone(c.Transforms)},
		Consumer:     &SourceConsumer{Name: consumer, DeliverSubject: deliver},
	}
}

// Consumer is epoch's consumer on Origin, starting at the sequence start, at originReplicas copies:
// the fixed shape ConsumerSource names, with Filters and MaxAckPending.
func (c ConsumerSource) Consumer(epoch, start uint64, originReplicas int) nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        c.ConsumerName(epoch),
		DeliverSubject: c.DeliverSubject(epoch),
		DeliverPolicy:  nats.DeliverByStartSequencePolicy,
		OptStartSeq:    start,
		AckPolicy:      nats.AckFlowControlPolicy,
		MaxDeliver:     -1,
		FilterSubjects: c.Filters(),
		ReplayPolicy:   nats.ReplayInstantPolicy,
		MaxAckPending:  c.MaxAckPending,
		FlowControl:    true,
		Heartbeat:      SourceHeartbeat,
		Replicas:       originReplicas,
	}
}

// Epoch is the epoch consumer names, and false for a name that is no epoch's consumer: one that
// is ConsumerPrefix followed by a decimal number of 1 or more, written without a leading zero.
func (c ConsumerSource) Epoch(consumer string) (uint64, bool) {
	digits, found := strings.CutPrefix(consumer, c.ConsumerPrefix)
	if !found || digits == "" {
		return 0, false
	}
	epoch, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || epoch == 0 || strconv.FormatUint(epoch, 10) != digits {
		return 0, false
	}
	return epoch, true
}

// SettingSources is the name of a stream's sources in nats-server's stream configuration, the
// setting a SourceFinding of the destination names.
const SettingSources = "sources"

// SettingEpoch is the setting a SourceFinding of a consumer above the source's epoch names.
const SettingEpoch = "epoch"

// SettingDeliverSubject is the deliver subject of a consumer's configuration, by its JSON key: the
// setting a SourceFinding of a leftover that delivers elsewhere than its own epoch's subject, or
// onto a stream's subject, names.
const SettingDeliverSubject = "deliver_subject"

// SourceFinding is one way the hub differs from a row's consumer source: a source of the row's
// stream (Consumer "", Setting SettingSources), a setting of the origin's consumer of the source's
// epoch, by its JSON key, or that consumer missing (Setting ""), a consumer of a later epoch
// (Setting SettingEpoch), or what keeps a leftover (Leftover) from being proved safe: a key of its
// configuration, or SettingSources for a source of the row's stream that names its epoch. Deployed
// and Declared are the hub's value and the declaration's, as a person reads them: a source as
// nats-server holds it, in JSON, and a consumer's setting as its JSON value.
type SourceFinding struct {
	// Consumer is the origin's consumer the finding names, "" for the row's own stream.
	Consumer string
	Setting  string
	// Deployed and Declared are the hub's value and the declaration's.
	Deployed, Declared string
	// Missing is a stream that holds no source at all, whose source Apply and envoy-infra streams
	// update make with the first epoch's consumer.
	Missing bool
	// Leftover is the epoch of the leftover Consumer the finding is of (ConsumerSource.Leftover), 0
	// for a finding of no leftover.
	Leftover uint64
}

// MissingConsumer reports whether f is the origin holding no consumer of the epoch the source
// names: a finding of a consumer with no setting.
func (f SourceFinding) MissingConsumer() bool {
	return f.Consumer != "" && f.Setting == ""
}

// String is the finding as a line names it, after the stream and the consumer it is of: a
// leftover's names its epoch first.
func (f SourceFinding) String() string {
	if f.MissingConsumer() {
		return "missing: the origin holds no consumer of the epoch the source names"
	}
	line := fmt.Sprintf("%s is %s, declared %s", f.Setting, f.Deployed, f.Declared)
	if f.Leftover > 0 {
		return fmt.Sprintf("leftover of epoch %d: %s", f.Leftover, line)
	}
	return line
}

// JudgeSources is how sources, a destination's sources as nats-server holds them, compare with c:
// the epoch they name, that of the first source read through a consumer of c's (Epoch), 0 where
// none is, and each way they differ. A stream with no source is one finding, Missing, whose
// declared value is the first epoch's source. The source that names the epoch differs where it is
// not c's source at that epoch (Source): another origin, consumer, deliver subject or transform, or
// a filter subject, start or external of its own. With no such source the first source is another
// source, and every other source a second one.
func (c ConsumerSource) JudgeSources(sources []WireSource) (uint64, []SourceFinding) {
	if len(sources) == 0 {
		return 0, []SourceFinding{{Setting: SettingSources, Deployed: "none", Declared: showSource(c.Source(1)), Missing: true}}
	}
	current := -1
	var epoch uint64
	for i, source := range sources {
		if source.Consumer == nil {
			continue
		}
		if n, ok := c.Epoch(source.Consumer.Name); ok {
			current, epoch = i, n
			break
		}
	}
	var findings []SourceFinding
	for i, source := range sources {
		finding := SourceFinding{Setting: SettingSources, Deployed: showSource(source)}
		switch {
		case i == current:
			declared := showSource(c.Source(epoch))
			if finding.Deployed == declared {
				continue
			}
			finding.Declared = declared
		case current < 0 && i == 0:
			finding.Declared = showSource(c.source(c.ConsumerPrefix+"<epoch>", c.DeliverPrefix+".<epoch>"))
		default:
			finding.Declared = "none beside the declared source"
		}
		findings = append(findings, finding)
	}
	return epoch, findings
}

// JudgeConsumers is how consumers, the origin's consumers as the hub holds them by name, compare
// with c's consumers at epoch, the epoch the destination's source names, on an origin of
// originReplicas copies: a consumer of no epoch of c's is not c's, and is not judged; a consumer of
// an earlier epoch is a leftover, which a restore of the destination leaves and which goes only
// with the origin, kept whatever its state, and a finding only where it delivers elsewhere than to
// its own epoch's deliver subject (ownDelivery); epoch's consumer differs in each setting in which
// it is not Consumer at its own start sequence, the epoch's, which is not compared; a consumer of a
// later epoch is a finding; and so is an origin that holds no consumer of epoch. The writer hold's
// source admission reads it whole; the streams commands judge a leftover by JudgeLeftover instead,
// which holds the same delivery rule.
func (c ConsumerSource) JudgeConsumers(epoch uint64, consumers map[string]nats.ConsumerConfig, originReplicas int) []SourceFinding {
	var findings []SourceFinding
	current := false
	for _, name := range slices.Sorted(maps.Keys(consumers)) {
		n, ok := c.Epoch(name)
		switch {
		case !ok:
			continue
		case n < epoch:
			var deliver json.RawMessage
			if subject := consumers[name].DeliverSubject; subject != "" {
				deliver = jsonString(subject)
			}
			if declared, own := c.ownDelivery(n, deliver); !own {
				findings = append(findings, SourceFinding{Consumer: name, Leftover: n, Setting: SettingDeliverSubject, Deployed: showValue(deliver), Declared: declared})
			}
		case n == epoch:
			current = true
			findings = append(findings, c.consumerDifferences(epoch, name, consumers[name], originReplicas)...)
		default:
			findings = append(findings, SourceFinding{
				Consumer: name, Setting: SettingEpoch, Deployed: strconv.FormatUint(n, 10),
				Declared: "at most " + strconv.FormatUint(epoch, 10) + ", the epoch the source names",
			})
		}
	}
	if !current {
		findings = append(findings, SourceFinding{Consumer: c.ConsumerName(epoch)})
	}
	return findings
}

// Leftover is the epoch of consumer, and whether it is a leftover at epoch, the epoch a
// destination's sources name (JudgeSources): an epoch's consumer (Epoch) of an earlier epoch, or of
// any epoch where they name none, as after a restore of the destination, which leaves the origin's
// consumers.
func (c ConsumerSource) Leftover(epoch uint64, consumer string) (uint64, bool) {
	n, ok := c.Epoch(consumer)
	return n, ok && (epoch == 0 || n < epoch)
}

// JudgeLeftover is what keeps name, a leftover of epoch n (Leftover), from being proved safe, each a
// finding of n: config is its configuration as CONSUMER.LIST answers it, key by key, and sources the
// destination's sources as nats-server holds them. No declaration that governed an earlier epoch is
// kept, so a leftover is judged by a safety predicate rather than by today's shape: no source names
// its epoch, by its consumer or by its deliver subject, and its configuration holds only keys of
// leftoverRules, each as its rule admits: delivery to its own epoch's deliver subject, a durable
// name, deliveries not yet acknowledged bounded by c's MaxAckPending, no inactive threshold, and c's
// ack and flow settings. Any other key, one nats.go's ConsumerConfig does not hold among them
// (pause_until, priority_groups), is unproved. Whether a stream stores its deliver subject needs
// the account's streams, which streamset.JudgeSource judges.
func (c ConsumerSource) JudgeLeftover(n uint64, name string, config map[string]json.RawMessage, sources []WireSource) []SourceFinding {
	var findings []SourceFinding
	for _, source := range sources {
		if source.Consumer != nil && (source.Consumer.Name == c.ConsumerName(n) || source.Consumer.DeliverSubject == c.DeliverSubject(n)) {
			findings = append(findings, SourceFinding{
				Consumer: name, Leftover: n, Setting: SettingSources, Deployed: showSource(source),
				Declared: "no source of the destination through epoch " + strconv.FormatUint(n, 10) + "'s consumer or deliver subject",
			})
		}
	}
	keys := make(map[string]json.RawMessage, len(config)+len(leftoverRules))
	for key := range leftoverRules {
		keys[key] = nil
	}
	maps.Copy(keys, config)
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		value := keys[key]
		declared, ok := "absent: no rule proves a leftover that holds it safe, so it is unproved", false
		if rule, known := leftoverRules[key]; known {
			declared, ok = rule(c, n, name, value)
		}
		if !ok {
			findings = append(findings, SourceFinding{Consumer: name, Leftover: n, Setting: key, Deployed: showValue(value), Declared: declared})
		}
	}
	return findings
}

// leftoverRule is how a leftover of epoch n of c, named name, may hold a key of its configuration:
// declared is what it may hold, as a finding names it, and ok whether value, the key's JSON value
// (nil for none), is that.
type leftoverRule func(c ConsumerSource, n uint64, name string, value json.RawMessage) (declared string, ok bool)

// leftoverRules are the keys a leftover's configuration may hold (JudgeLeftover), each with its
// rule; every key nats-server 2.15.1 and 2.15.3 list for an epoch's consumer (Consumer) is one. The
// predicate's keys: its own epoch's delivery, its durable name, a bound by MaxAckPending, no
// inactive threshold, and the ack and flow settings Consumer declares and AckFlowControl requires.
// The epoch's own start, filters and copies, which neither a leftover's isolation nor its bound
// reads, at any value. And the rest the server lists for an epoch's consumer, each at the value it
// lists: name, which it sets to the durable's; replay_policy, instant, as Consumer declares it; and
// metadata, nats-server's own keys alone (ServerMetadataPrefix: the _nats.req.level it stores, and
// the _nats.ver and _nats.level its info answers add).
var leftoverRules = map[string]leftoverRule{
	SettingDeliverSubject: func(c ConsumerSource, n uint64, _ string, value json.RawMessage) (string, bool) {
		return c.ownDelivery(n, value)
	},
	"durable_name": func(_ ConsumerSource, _ uint64, name string, value json.RawMessage) (string, bool) {
		durable, ok := leftoverValue[string](value)
		return showValue(jsonString(name)) + ", its name: a consumer with no durable name goes once it is inactive", ok && durable == name
	},
	"max_ack_pending": func(c ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		pending, ok := leftoverValue[int64](value)
		return fmt.Sprintf("from 1 to %d, the declared MaxAckPending, by which sizing bounds a leftover", c.MaxAckPending), ok && pending >= 1 && pending <= int64(c.MaxAckPending)
	},
	"inactive_threshold": zeroLeftoverValue("absent: past it the server deletes the consumer"),
	"ack_policy": func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		policy, ok := leftoverValue[nats.AckPolicy](value)
		return `"flow_control"`, ok && policy == nats.AckFlowControlPolicy
	},
	"ack_wait": zeroLeftoverValue("absent"),
	"backoff": func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		backoff, ok := leftoverValue[[]int64](value)
		return "absent", ok && len(backoff) == 0
	},
	"max_deliver": func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		limit, ok := leftoverValue[int64](value)
		return "-1: no positive redelivery limit", ok && limit <= 0
	},
	"flow_control": func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		on, ok := leftoverValue[bool](value)
		return "true", ok && on
	},
	"idle_heartbeat": func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		heartbeat, ok := leftoverValue[int64](value)
		return strconv.FormatInt(int64(SourceHeartbeat), 10) + ", SourceHeartbeat", ok && heartbeat == int64(SourceHeartbeat)
	},
	"deliver_policy":  anyLeftoverValue,
	"opt_start_seq":   anyLeftoverValue,
	"opt_start_time":  anyLeftoverValue,
	"filter_subject":  anyLeftoverValue,
	"filter_subjects": anyLeftoverValue,
	"num_replicas":    anyLeftoverValue,
	"name": func(_ ConsumerSource, _ uint64, name string, value json.RawMessage) (string, bool) {
		listed, ok := leftoverValue[string](value)
		return showValue(jsonString(name)) + ", the durable's", ok && (value == nil || listed == name)
	},
	"replay_policy": func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		policy, ok := leftoverValue[nats.ReplayPolicy](value)
		return `"instant"`, ok && policy == nats.ReplayInstantPolicy
	},
	"metadata": func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		metadata, ok := leftoverValue[map[string]string](value)
		for key := range metadata {
			ok = ok && strings.HasPrefix(key, ServerMetadataPrefix)
		}
		return "nats-server's own keys (" + ServerMetadataPrefix + ") alone", ok
	},
}

// anyLeftoverValue is the rule of a key a leftover may hold at any value: its epoch's own start,
// filters or copies.
func anyLeftoverValue(ConsumerSource, uint64, string, json.RawMessage) (string, bool) {
	return "", true
}

// zeroLeftoverValue is the rule of a duration a leftover may hold only at none or 0, declared as a
// finding names it.
func zeroLeftoverValue(declared string) leftoverRule {
	return func(_ ConsumerSource, _ uint64, _ string, value json.RawMessage) (string, bool) {
		duration, ok := leftoverValue[int64](value)
		return declared, ok && duration == 0
	}
}

// leftoverValue is value, a key's JSON value in a leftover's configuration, decoded as T, T's zero
// for none; false for a value that does not decode as T.
func leftoverValue[T any](value json.RawMessage) (T, bool) {
	var decoded T
	if value == nil {
		return decoded, true
	}
	return decoded, json.Unmarshal(value, &decoded) == nil
}

// ownDelivery is the deliver subject a leftover of epoch n may deliver to, its own epoch's
// (DeliverSubject), as a finding names it, and whether value, the one it delivers to as JSON (nil
// for none), is that one. Delivering to a later epoch's subject, it would deliver into that epoch's
// source: a writer of the destination that no stream's subjects show.
func (c ConsumerSource) ownDelivery(n uint64, value json.RawMessage) (string, bool) {
	deliver, ok := leftoverValue[string](value)
	return showValue(jsonString(c.DeliverSubject(n))) + ", its own epoch's deliver subject", ok && deliver == c.DeliverSubject(n)
}

// jsonString is s's JSON encoding.
func jsonString(s string) json.RawMessage {
	data, err := json.Marshal(s)
	if err != nil {
		panic("encode a string: " + err.Error())
	}
	return data
}

// consumerDifferences are the settings in which deployed, the origin's consumer name of epoch,
// differs from Consumer at deployed's own start sequence, each by its JSON key: every setting
// nats.go's ConsumerConfig holds, its name, which the server sets to the durable's, and the
// server's own metadata keys (ServerMetadataPrefix) passed over, a replica count of 0 read as the
// origin's, a redelivery limit of 0 or less as none and the filter subjects in any order.
func (c ConsumerSource) consumerDifferences(epoch uint64, name string, deployed nats.ConsumerConfig, originReplicas int) []SourceFinding {
	declared := c.Consumer(epoch, deployed.OptStartSeq, originReplicas)
	normalize := func(config *nats.ConsumerConfig) {
		config.Name = ""
		filters := config.FilterSubjects
		if len(filters) == 0 && config.FilterSubject != "" {
			filters = []string{config.FilterSubject}
		}
		config.FilterSubject, config.FilterSubjects = "", slices.Sorted(slices.Values(filters))
		if config.Replicas == 0 {
			config.Replicas = originReplicas
		}
		if config.MaxDeliver <= 0 {
			config.MaxDeliver = -1
		}
		metadata := maps.Clone(config.Metadata)
		maps.DeleteFunc(metadata, func(key, _ string) bool { return strings.HasPrefix(key, ServerMetadataPrefix) })
		if len(metadata) == 0 {
			metadata = nil
		}
		config.Metadata = metadata
	}
	normalize(&declared)
	normalize(&deployed)
	want, got := jsonObject(declared), jsonObject(deployed)
	keys := maps.Clone(want)
	maps.Copy(keys, got)
	var findings []SourceFinding
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if !bytes.Equal(want[key], got[key]) {
			findings = append(findings, SourceFinding{Consumer: name, Setting: key, Deployed: showValue(got[key]), Declared: showValue(want[key])})
		}
	}
	return findings
}

// jsonObject is config's JSON encoding, key by key.
func jsonObject(config nats.ConsumerConfig) map[string]json.RawMessage {
	data, err := json.Marshal(config)
	if err != nil {
		panic("encode a consumer configuration: " + err.Error())
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		panic("decode a consumer configuration: " + err.Error())
	}
	return object
}

// showValue is a JSON value as a finding shows it, or "absent" for none.
func showValue(value json.RawMessage) string {
	if value == nil {
		return "absent"
	}
	return string(value)
}

// showSource is source as a finding shows it: its JSON, the consumer it reads through among it.
func showSource(source WireSource) string {
	data, err := json.Marshal(source)
	if err != nil {
		panic("encode a source: " + err.Error())
	}
	return string(data)
}

// ValidateSources refuses, naming the row, each consumer source of stores that is not a
// declaration Apply can make and every reader can judge: one whose origin is not another row of
// stores; with no transform, or a transform whose source is empty or whose destination lies outside
// the row's subjects; with a consumer prefix that is empty or holds a character no consumer name
// may hold (a dot, *, >, \, / or white space); with a deliver prefix that is empty or no literal
// subject; or with a MaxAckPending of 0 or less, which AckFlowControl refuses. A HeldSourceRestore
// marker must be on an origin bucket with exactly one destination and the reviewed head/sync
// transforms (validateHeldSourceRestore). internal/topology's Apply and Check refuse a table this
// refuses before they send any request, and TestEveryConsumerSourceTheTableDeclaresIsValid holds
// the table to it.
func ValidateSources(stores []Store) error {
	names := make(map[string]bool, len(stores))
	for _, store := range stores {
		names[store.Name()] = true
	}
	var refused []error
	for i := range stores {
		store := &stores[i]
		if store.HeldSourceRestore {
			if err := validateHeldSourceRestore(stores, store); err != nil {
				refused = append(refused, fmt.Errorf("row %s's held source restore: %w", store.Name(), err))
			}
		}
		source := store.ConsumerSource
		if source == nil {
			continue
		}
		name := store.Name()
		refuse := func(format string, args ...any) {
			refused = append(refused, fmt.Errorf("row %s's consumer source: "+format, append([]any{name}, args...)...))
		}
		if source.Origin == name || !names[source.Origin] {
			refuse("its origin %q is not another row of the table", source.Origin)
		}
		if len(source.Transforms) == 0 {
			refuse("it names no subject transform")
		}
		subjects := store.Config().Subjects
		for _, transform := range source.Transforms {
			if transform.Source == "" {
				refuse("a transform to %q has no source subject", transform.Destination)
			}
			if pattern, _ := TransformPattern(transform.Destination); !slices.ContainsFunc(subjects, func(subject string) bool { return subjectWithin(pattern, subject) }) {
				refuse("the transform of %q stores under %q, outside the row's subjects %q", transform.Source, transform.Destination, subjects)
			}
		}
		if source.ConsumerPrefix == "" || strings.ContainsAny(source.ConsumerPrefix, ".*>\\/ \t\r\n") {
			refuse("its consumer prefix %q is empty or holds a character no consumer name may hold", source.ConsumerPrefix)
		}
		if !literalSubject(source.DeliverPrefix) {
			refuse("its deliver prefix %q is no literal subject", source.DeliverPrefix)
		}
		if source.MaxAckPending <= 0 {
			refuse("its MaxAckPending %d is not positive", source.MaxAckPending)
		}
	}
	return errors.Join(refused...)
}

// validateHeldSourceRestore bounds a marked origin's payload rights to one declared bucket/stream
// pair: two transforms, from its head and sync keys to the same literal destination prefix. A
// literal prefix is a literal subject that TransformPattern leaves as written, so no token of it is
// a wildcard function, another mapping function or a $<n> reference.
func validateHeldSourceRestore(stores []Store, origin *Store) error {
	if origin.Bucket == nil || origin.Stream != nil || origin.ObjectStore != nil || origin.ConsumerSource != nil {
		return errors.New("the marker must be on an origin bucket with no source of its own")
	}
	if !literalSubject(origin.Bucket.Bucket) || strings.ContainsAny(origin.Bucket.Bucket, ".*>\\/") {
		return errors.New("the origin bucket's name must be one literal token")
	}
	destination := -1
	name := origin.Name()
	for i := range stores {
		if source := stores[i].ConsumerSource; source != nil && source.Origin == name {
			if destination >= 0 {
				return errors.New("the origin must have exactly one declared destination")
			}
			destination = i
		}
	}
	if destination < 0 {
		return errors.New("the origin must have exactly one declared destination")
	}
	row := &stores[destination]
	if row.Stream == nil || row.Bucket != nil || row.ObjectStore != nil || row.Name() == name ||
		!literalSubject(row.Name()) || strings.ContainsAny(row.Name(), ".*>\\/") {
		return errors.New("the destination must be another stream row with a one-token literal name")
	}
	transforms := row.ConsumerSource.Transforms
	if len(transforms) != 2 {
		return fmt.Errorf("destination %s must declare exactly the head and sync transforms", row.Name())
	}
	prefix, sync := strings.CutSuffix(transforms[1].Destination, ".sync")
	pattern, _ := TransformPattern(prefix)
	if !sync || !literalSubject(prefix) || pattern != prefix || strings.ContainsAny(prefix, "*>") ||
		transforms[0].Source != "$KV."+origin.Bucket.Bucket+".h.*.*" ||
		transforms[1].Source != "$KV."+origin.Bucket.Bucket+".h.sync" ||
		transforms[0].Destination != prefix+".{{wildcard(1)}}.{{wildcard(2)}}" {
		return fmt.Errorf("destination %s must declare exactly the head and sync transforms", row.Name())
	}
	return nil
}

// literalSubject reports whether subject is a literal subject: one or more tokens, none empty,
// none a wildcard and none holding white space.
func literalSubject(subject string) bool {
	if subject == "" || strings.ContainsAny(subject, " \t\r\n") {
		return false
	}
	for _, token := range strings.Split(subject, ".") {
		if token == "" || token == "*" || token == ">" {
			return false
		}
	}
	return true
}

// TransformPattern is destination, a subject transform's destination, as the subject pattern of
// what it stores under: each token that nats-server fills with one token of the source subject,
// a {{wildcard(n)}} function or a $<n> reference, read as *. Any other mapping function's token
// reads as * too, and makes bounded false: split and its kind can fill a token with several, so
// the pattern does not bound what such a destination stores under.
func TransformPattern(destination string) (pattern string, bounded bool) {
	tokens := strings.Split(destination, ".")
	bounded = true
	for i, token := range tokens {
		switch {
		case strings.HasPrefix(token, "{{wildcard(") && strings.HasSuffix(token, ")}}"),
			len(token) > 1 && token[0] == '$' && strings.Trim(token[1:], "0123456789") == "":
			tokens[i] = "*"
		case strings.Contains(token, "{{"):
			tokens[i] = "*"
			bounded = false
		}
	}
	return strings.Join(tokens, "."), bounded
}

// subjectWithin reports whether every literal subject pattern matches also matches subject, a
// subject or a subject pattern, by NATS's rule for wildcards: each token of subject equals
// pattern's or is *, where pattern's is no >, until subject ends in > with at least one token of
// pattern still to match, or both end together. It mirrors internal/bus's SubjectContains, with its
// arguments the other way round: topology imports no serving package
// (TestTopologyImportsNoServingPackage), so it cannot call that function.
func subjectWithin(pattern, subject string) bool {
	p, s := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range s {
		if token == ">" {
			return len(p) > i
		}
		if i >= len(p) || p[i] == ">" || (token != "*" && (p[i] == "*" || p[i] != token)) {
			return false
		}
	}
	return len(p) == len(s)
}
