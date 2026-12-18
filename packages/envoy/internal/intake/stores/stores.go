// Package stores declares webhook intake's provisioned streams, durables, buckets and body
// stores. Each program checks only the stores it uses, without creating or changing topology.
// Missing stores refuse startup; differing settings are logged at ERROR and counted.
package stores

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// ErrAbsent is wrapped by Check's refusal for each store or durable the program uses that the
// account does not hold. A store Check could not read is refused with the read's error instead.
var ErrAbsent = errors.New("absent")

// Copies is the copy count of every store in production and on the three-server clusters of the
// proof and the harness, the one both programs pass to Declared. Only a test on a one-server NATS
// passes 1.
const Copies = 3

// The limits of the spec's table, each ⌈input ÷ 0.7⌉ so the use at ten times stays at most 70%.
const (
	// DeliveriesBytes and DeliveriesMessages are the delivery stream's byte and message limits.
	DeliveriesBytes    = 27 << 30
	DeliveriesMessages = 1_600_000
	// PendingBytes and PendingMessages are the pending stream's byte and message limits.
	PendingBytes    = 27 << 30
	PendingMessages = 1_600_000
	// LargestMessage is the streams' maximum message size and the held bucket's largest value, the
	// most a stored delivery's message takes (delivery.Message refuses a larger one).
	LargestMessage = delivery.LargestMessage
	// DuplicateWindow bounds stream-level deduplication.
	DuplicateWindow = 2 * time.Minute
	// The route and pending durables' bounds and acknowledgement wait.
	GitHubUnacknowledged  = 1000
	SlackUnacknowledged   = 100
	PendingUnacknowledged = 1000
	AckWait               = 30 * time.Second
	// The body stores', held bucket's and state bucket's byte limits.
	BodiesBytes        = 3181 << 20
	PendingBodiesBytes = 3181 << 20
	HeldBytes          = 2500 << 20
	StateBytes         = 64 << 20
	// RedeliveryTTL is envoy_webhook_redelivery's key age limit, as Dispatch keeps it.
	RedeliveryTTL = 72 * time.Hour
)

// PendingFilter takes every pending GitHub copy and not the stream's reclaim fence subject.
const PendingFilter = bus.IntakeCIPendingSubjects + "." + string(delivery.GitHub) + ".>"

// Store is one store of the declaration: a stream with its durables, a key-value bucket or an
// object store, exactly one of the three set.
type Store struct {
	// Name is the store's name as an operator reads it: the stream's or the bucket's.
	Name string
	// Stream is a stream's configuration, and Consumers its durables.
	Stream    *nats.StreamConfig
	Consumers []nats.ConsumerConfig
	// KeyValue is a key-value bucket's configuration.
	KeyValue *nats.KeyValueConfig
	// Object is an object store's configuration.
	Object *nats.ObjectStoreConfig
}

// Declared returns every store intake uses, with the requested replica count: the receiver's
// delivery stream, route durables and body store, and the processor's held, pending, state and
// redelivery stores. Provisioning, not either program, creates them.
func Declared(copies int) []Store {
	durable := func(name, filter string, unacknowledged int) nats.ConsumerConfig {
		return nats.ConsumerConfig{
			Durable:       name,
			FilterSubject: filter,
			AckPolicy:     nats.AckExplicitPolicy,
			DeliverPolicy: nats.DeliverAllPolicy,
			MaxDeliver:    -1,
			AckWait:       AckWait,
			MaxAckPending: unacknowledged,
			Replicas:      copies,
		}
	}
	return []Store{
		{
			Name: bus.IntakeDeliveriesStream,
			Stream: &nats.StreamConfig{
				Name:       bus.IntakeDeliveriesStream,
				Subjects:   []string{delivery.Filter(delivery.GitHub), delivery.Filter(delivery.Slack), bus.IntakeDeliveryFenceSubject},
				Retention:  nats.InterestPolicy,
				Storage:    nats.FileStorage,
				Replicas:   copies,
				Discard:    nats.DiscardNew,
				MaxBytes:   DeliveriesBytes,
				MaxMsgs:    DeliveriesMessages,
				MaxMsgSize: LargestMessage,
				Duplicates: DuplicateWindow,
			},
			Consumers: []nats.ConsumerConfig{
				durable(delivery.Durable(delivery.GitHub), delivery.Filter(delivery.GitHub), GitHubUnacknowledged),
				durable(delivery.Durable(delivery.Slack), delivery.Filter(delivery.Slack), SlackUnacknowledged),
			},
		},
		{
			Name:   bus.IntakeBodiesBucket,
			Object: &nats.ObjectStoreConfig{Bucket: bus.IntakeBodiesBucket, Storage: nats.FileStorage, Replicas: copies, MaxBytes: BodiesBytes},
		},
		{
			Name: bus.IntakeHeldBucket,
			KeyValue: &nats.KeyValueConfig{
				Bucket: bus.IntakeHeldBucket, History: 1, Storage: nats.FileStorage, Replicas: copies,
				MaxBytes: HeldBytes, MaxValueSize: LargestMessage,
			},
		},
		{
			Name: bus.IntakeCIPendingStream,
			Stream: &nats.StreamConfig{
				Name:       bus.IntakeCIPendingStream,
				Subjects:   []string{PendingFilter, bus.IntakeCIPendingFenceSubject},
				Retention:  nats.InterestPolicy,
				Storage:    nats.FileStorage,
				Replicas:   copies,
				Discard:    nats.DiscardNew,
				MaxBytes:   PendingBytes,
				MaxMsgs:    PendingMessages,
				MaxMsgSize: LargestMessage,
				Duplicates: DuplicateWindow,
			},
			Consumers: []nats.ConsumerConfig{durable(bus.IntakeCIPendingDurable, PendingFilter, PendingUnacknowledged)},
		},
		{
			Name:   bus.IntakeCIPendingBodiesBucket,
			Object: &nats.ObjectStoreConfig{Bucket: bus.IntakeCIPendingBodiesBucket, Storage: nats.FileStorage, Replicas: copies, MaxBytes: PendingBodiesBytes},
		},
		{
			Name:     bus.IntakeStateBucket,
			KeyValue: &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, History: 1, Storage: nats.FileStorage, Replicas: copies, MaxBytes: StateBytes},
		},
		{
			Name:     bus.WebhookRedeliveryBucket,
			KeyValue: &nats.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, TTL: RedeliveryTTL, Storage: nats.FileStorage, Replicas: copies},
		},
	}
}

// Program identifies the program whose startup is checked.
type Program int

// The two intake programs.
const (
	Receiver Program = iota + 1
	Processor
)

// String is the program's name as its refusal and its lines give it.
func (p Program) String() string {
	switch p {
	case Receiver:
		return "receiver"
	case Processor:
		return "processor"
	}
	return "program " + strconv.Itoa(int(p))
}

// uses reports whether program uses store. The receiver needs only the delivery stream,
// including both provisioned route durables, and the body store; the processor needs them all.
func (p Program) uses(store Store) bool {
	return p == Processor || store.Name == bus.IntakeDeliveriesStream || store.Name == bus.IntakeBodiesBucket
}

// The check's count and line of a setting that differs from the declaration.
const (
	// DifferencesMetric counts each setting of a store or a durable that differs from the
	// declaration at a program's start, by store and setting.
	DifferencesMetric = "envoy_intake_store_differences_total"
	// DifferenceLine is written at ERROR for each such setting, with the program, the store, the
	// setting, its declared value and the value the store holds.
	DifferenceLine = "intake store setting differs"
)

// storeFailed is nats-server's code for a write the stream did not store (JSStreamStoreFailedF),
// and maxBytesExceeded and maxMsgsExceeded its descriptions when the stream, of discard new, holds
// its byte limit or its message limit (nats-server v2.15.1 server/store.go, ErrMaxBytes and
// ErrMaxMsgs). nats.go v1.55.0 names none of the three.
const (
	storeFailed      = 10077
	maxBytesExceeded = "maximum bytes exceeded"
	maxMsgsExceeded  = "maximum messages exceeded"
)

// Full reports a stream or object-store refusal caused by its byte or message limit.
func Full(err error) bool {
	var refusal *nats.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == storeFailed &&
		(refusal.Description == maxBytesExceeded || refusal.Description == maxMsgsExceeded)
}

// Check reads every store and durable program uses, creates and changes nothing,
// refuses absent resources, and logs and counts each differing setting.
func Check(ctx context.Context, js nats.JetStreamContext, program Program, logger *slog.Logger, differences *metrics.Counter) error {
	if program != Receiver && program != Processor {
		return fmt.Errorf("intake stores: no %s to check the stores of", program)
	}
	differ := func(name string, differing []difference) {
		for _, s := range differing {
			logger.Error(DifferenceLine, "program", program.String(), "store", name, "setting", s.name, "declared", s.declared, "actual", s.actual)
			differences.Inc([2]string{"store", name}, [2]string{"setting", s.name})
		}
	}
	var refusals []error
	for _, store := range Declared(Copies) {
		if !program.uses(store) {
			continue
		}
		info, err := js.StreamInfo(store.stream(), nats.Context(ctx))
		if err != nil {
			refusals = append(refusals, unread(store.Name, err))
			continue
		}
		differ(store.Name, store.differences(info.Config))
		for _, declared := range store.Consumers {
			consumer, err := js.ConsumerInfo(info.Config.Name, declared.Durable, nats.Context(ctx))
			if err != nil {
				refusals = append(refusals, unread(declared.Durable, err))
				continue
			}
			differ(declared.Durable, durableDifferences(declared, consumer.Config, info.Config))
		}
	}
	if len(refusals) > 0 {
		return fmt.Errorf("intake stores: the %s does not start: %w", program, errors.Join(refusals...))
	}
	return nil
}

// unread is the refusal of a start for want of the store or the durable name, whose read answered
// err: ErrAbsent where the account holds no such stream or consumer, and the read's error where
// the read failed.
func unread(name string, err error) error {
	if errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, nats.ErrConsumerNotFound) {
		return fmt.Errorf("%s is %w", name, ErrAbsent)
	}
	return fmt.Errorf("read %s: %w", name, err)
}

// stream is the name of the stream s keeps its messages in: a stream's own, or nats.go's KV_ or
// OBJ_ stream of a bucket or an object store.
func (s Store) stream() string {
	switch {
	case s.KeyValue != nil:
		return "KV_" + s.KeyValue.Bucket
	case s.Object != nil:
		return "OBJ_" + s.Object.Bucket
	}
	return s.Stream.Name
}

// difference is one setting of a store or a durable that differs from the declaration: its name as
// the JetStream API names it in JSON, and its declared value and the value the store holds, each
// as that API writes it but for a limit or a span that holds none, which reads "none".
type difference struct{ name, declared, actual string }

// differences gathers the differences a check finds.
type differences []difference

// compare adds the setting name where its declared and its actual value differ.
func (d *differences) compare(name, declared, actual string) {
	if declared != actual {
		*d = append(*d, difference{name: name, declared: declared, actual: actual})
	}
}

// differences compares each declared limit, retention, storage and replica setting.
func (s Store) differences(held nats.StreamConfig) []difference {
	var d differences
	switch {
	case s.Stream != nil:
		want := s.Stream
		d.compare("subjects", subjects(want.Subjects), subjects(held.Subjects))
		d.compare("retention", named(want.Retention), named(held.Retention))
		d.compare("storage", named(want.Storage), named(held.Storage))
		d.compare("num_replicas", strconv.Itoa(want.Replicas), strconv.Itoa(held.Replicas))
		d.compare("discard", named(want.Discard), named(held.Discard))
		d.compare("max_bytes", limit(want.MaxBytes), limit(held.MaxBytes))
		d.compare("max_msgs", limit(want.MaxMsgs), limit(held.MaxMsgs))
		d.compare("max_msg_size", limit(int64(want.MaxMsgSize)), limit(int64(held.MaxMsgSize)))
		d.compare("duplicate_window", span(want.Duplicates), span(held.Duplicates))
		d.compare("max_age", span(want.MaxAge), span(held.MaxAge))
	case s.KeyValue != nil:
		want := s.KeyValue
		d.compare("storage", named(want.Storage), named(held.Storage))
		d.compare("num_replicas", strconv.Itoa(want.Replicas), strconv.Itoa(held.Replicas))
		d.compare("max_age", span(want.TTL), span(held.MaxAge))
		if want.History > 0 {
			d.compare("max_msgs_per_subject", limit(int64(want.History)), limit(held.MaxMsgsPerSubject))
		}
		if want.MaxBytes > 0 {
			d.compare("max_bytes", limit(want.MaxBytes), limit(held.MaxBytes))
		}
		if want.MaxValueSize > 0 {
			d.compare("max_msg_size", limit(int64(want.MaxValueSize)), limit(int64(held.MaxMsgSize)))
		}
	case s.Object != nil:
		want := s.Object
		d.compare("retention", named(nats.LimitsPolicy), named(held.Retention))
		d.compare("storage", named(want.Storage), named(held.Storage))
		d.compare("num_replicas", strconv.Itoa(want.Replicas), strconv.Itoa(held.Replicas))
		d.compare("discard", named(nats.DiscardNew), named(held.Discard))
		d.compare("max_age", span(want.TTL), span(held.MaxAge))
		if want.MaxBytes > 0 {
			d.compare("max_bytes", limit(want.MaxBytes), limit(held.MaxBytes))
		}
	}
	return d
}

// durableDifferences is each setting of held, a durable's configuration as the server holds it on
// stream, that differs from want, its declaration: each setting the spec's table gives it, and no
// inactivity limit, past which the server would remove it. A copy count of 0 is the stream's, as
// nats-server reads it.
func durableDifferences(want, held nats.ConsumerConfig, stream nats.StreamConfig) []difference {
	copies := held.Replicas
	if copies == 0 {
		copies = stream.Replicas
	}
	var d differences
	d.compare("filter_subject", subjects(filters(want)), subjects(filters(held)))
	d.compare("ack_policy", named(want.AckPolicy), named(held.AckPolicy))
	d.compare("deliver_policy", named(want.DeliverPolicy), named(held.DeliverPolicy))
	d.compare("max_deliver", limit(int64(want.MaxDeliver)), limit(int64(held.MaxDeliver)))
	d.compare("ack_wait", span(want.AckWait), span(held.AckWait))
	d.compare("max_ack_pending", limit(int64(want.MaxAckPending)), limit(int64(held.MaxAckPending)))
	d.compare("num_replicas", strconv.Itoa(want.Replicas), strconv.Itoa(copies))
	d.compare("inactive_threshold", span(want.InactiveThreshold), span(held.InactiveThreshold))
	return d
}

// filters is each subject c filters on, in FilterSubject or FilterSubjects.
func filters(c nats.ConsumerConfig) []string {
	if len(c.FilterSubjects) > 0 {
		return c.FilterSubjects
	}
	if c.FilterSubject == "" {
		return nil
	}
	return []string{c.FilterSubject}
}

// subjects is a list of subjects in order, separated by commas.
func subjects(list []string) string {
	return strings.Join(slices.Sorted(slices.Values(list)), ",")
}

// named is v as the JetStream API writes it in JSON: "interest", "file", "new", "explicit", "all".
func named(v json.Marshaler) string {
	data, err := v.MarshalJSON()
	var name string
	if err != nil || json.Unmarshal(data, &name) != nil {
		return fmt.Sprint(v)
	}
	return name
}

// limit is a count or a size limit, "none" where it holds none (0 or -1).
func limit(n int64) string {
	if n <= 0 {
		return "none"
	}
	return strconv.FormatInt(n, 10)
}

// span is a span, "none" where it holds none.
func span(d time.Duration) string {
	if d <= 0 {
		return "none"
	}
	return d.String()
}
