// Package stores is webhook intake's stores as the intake spec declares them (Design, "The
// stores and their limits"), each with its settings and its limit, and the check each program
// runs at its start (R3). Neither program makes a store: the hub's topology provisioning makes
// each from this declaration, and tests make them from it too. Check refuses a start, naming the
// store, while a store the program uses is absent, and in the receiver while either of the
// processor's durables is absent; it logs at ERROR and counts each setting that differs from the
// declaration, and creates and changes nothing. Full tells a store's refusal for want of room from
// its other refusals.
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
	"github.com/sjawhar/envoy/natsgrant"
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
	// LargestMessage is the largest message of the delivery stream and the largest value of the
	// held bucket: NATS's own largest message.
	LargestMessage = 1 << 20
	// DuplicateWindow is the delivery stream's duplicate window.
	DuplicateWindow = 2 * time.Minute
	// GitHubUnacknowledged and SlackUnacknowledged are the two durables' bounds of unacknowledged
	// deliveries, and AckWait their acknowledgement wait.
	GitHubUnacknowledged = 1000
	SlackUnacknowledged  = 100
	AckWait              = 30 * time.Second
	// BodiesBytes, HeldBytes and StateBytes are the body store's, the held bucket's and the
	// state bucket's byte limits.
	BodiesBytes = 3125 << 20
	HeldBytes   = 2500 << 20
	StateBytes  = 64 << 20
	// RedeliveryTTL is the age limit of envoy_webhook_redelivery's keys, as Dispatch keeps the
	// bucket today (internal/dispatch/redeliver, OpenState).
	RedeliveryTTL = 72 * time.Hour
)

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

// Declared is every store intake uses, each with copies copies, with the settings and the limit
// the spec's table gives: ENVOY_INTAKE_DELIVERIES with its two durables, each filtered to its
// route's subjects (delivery.Filter), envoy_intake_bodies, envoy_intake_held, envoy_intake_state
// and envoy_webhook_redelivery as Dispatch keeps it today. Each call builds lists of its own.
func Declared(copies int) []Store {
	durable := func(route delivery.Route, unacknowledged int) nats.ConsumerConfig {
		return nats.ConsumerConfig{
			Durable:       delivery.Durable(route),
			FilterSubject: delivery.Filter(route),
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
			Name: natsgrant.IntakeDeliveriesStream,
			Stream: &nats.StreamConfig{
				Name:       natsgrant.IntakeDeliveriesStream,
				Subjects:   []string{delivery.Filter(delivery.GitHub), delivery.Filter(delivery.Slack)},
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
				durable(delivery.GitHub, GitHubUnacknowledged),
				durable(delivery.Slack, SlackUnacknowledged),
			},
		},
		{
			Name:   natsgrant.IntakeBodiesBucket,
			Object: &nats.ObjectStoreConfig{Bucket: natsgrant.IntakeBodiesBucket, Storage: nats.FileStorage, Replicas: copies, MaxBytes: BodiesBytes},
		},
		{
			Name: natsgrant.IntakeHeldBucket,
			KeyValue: &nats.KeyValueConfig{
				Bucket: natsgrant.IntakeHeldBucket, History: 1, Storage: nats.FileStorage, Replicas: copies,
				MaxBytes: HeldBytes, MaxValueSize: LargestMessage,
			},
		},
		{
			Name:     natsgrant.IntakeStateBucket,
			KeyValue: &nats.KeyValueConfig{Bucket: natsgrant.IntakeStateBucket, History: 1, Storage: nats.FileStorage, Replicas: copies, MaxBytes: StateBytes},
		},
		{
			Name:     bus.WebhookRedeliveryBucket,
			KeyValue: &nats.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, TTL: RedeliveryTTL, Storage: nats.FileStorage, Replicas: copies},
		},
	}
}

// Program is which of the two programs a check is run for.
type Program int

// The two programs.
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

// uses reports whether p uses store: the receiver stores each delivery in the delivery stream,
// whose durables it needs because an interest stream keeps nothing for a route with no consumer,
// and each large body in the body store; the processor uses every store.
func (p Program) uses(store Store) bool {
	return p == Processor || store.Name == natsgrant.IntakeDeliveriesStream || store.Name == natsgrant.IntakeBodiesBucket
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

// Full reports whether err is a store's refusal of a write for want of room: the delivery stream,
// the body store or a bucket at its byte limit or its message limit. Each is of discard new, so it
// keeps every message it holds and takes the write once it has room. nats-server gives that answer
// to a stream's publish, to each chunk of an object's put and to a bucket's put alike, and nats.go
// returns it as a *nats.APIError, which an object's put joins with a failed clean-up of its chunks
// where there is one. Any other refusal is no full store's: a message above the store's largest,
// the account's or the server's own limits, a timeout, a closed connection.
func Full(err error) bool {
	var refusal *nats.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == storeFailed &&
		(refusal.Description == maxBytesExceeded || refusal.Description == maxMsgsExceeded)
}

// Check reads each store and durable program uses on js, with JetStream's stream and consumer
// reads alone (STREAM.INFO and CONSUMER.INFO, which both programs' grants hold), so it creates and
// changes nothing. It refuses the start, naming each store and durable that is absent (ErrAbsent)
// or that it could not read, with that read's error: so the receiver refuses while either of the
// processor's durables is absent. It logs each setting of a store or a durable it read that
// differs from Declared(Copies), a copy count below Copies or a missing limit among them, at ERROR
// to logger (DifferenceLine) and counts it in differences (DifferencesMetric), by store and
// setting, and starts all the same.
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

// differences is each setting of held, the configuration of the stream s keeps its messages in as
// the server holds it, that differs from the declaration: of the delivery stream each setting the
// spec's table gives it, and of a bucket or the body store its storage, its copy count, its age
// limit and each limit the declaration gives it. A limit it gives none, as envoy_webhook_redelivery's
// bytes, which its provisioning sets, is no setting the check reads.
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
		d.compare("storage", named(want.Storage), named(held.Storage))
		d.compare("num_replicas", strconv.Itoa(want.Replicas), strconv.Itoa(held.Replicas))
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
