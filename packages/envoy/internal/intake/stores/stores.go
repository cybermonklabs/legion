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

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

var ErrAbsent = errors.New("absent")

const (
	Copies          = topology.IntakeCopies
	DeliveriesBytes = topology.IntakeDeliveriesBytes
	BodiesBytes     = topology.IntakeBodiesBytes
)

type Store struct {
	Name      string
	Stream    *nats.StreamConfig
	Consumers []nats.ConsumerConfig
	KeyValue  *nats.KeyValueConfig
	Object    *nats.ObjectStoreConfig
}

func Declared(copies int) []Store {
	rows := topology.Intake(copies)
	stores := make([]Store, len(rows))
	for i, row := range rows {
		store := Store{Stream: row.Stream, KeyValue: row.Bucket, Object: row.Object}
		switch {
		case row.Object != nil:
			store.Name = row.Object.Bucket
		case row.Bucket != nil:
			store.Name = row.Bucket.Bucket
		default:
			store.Name = row.Stream.Name
		}
		if len(row.Consumers) > 0 {
			store.Consumers = make([]nats.ConsumerConfig, len(row.Consumers))
			for j, consumer := range row.Consumers {
				store.Consumers[j] = consumer.Config
			}
		}
		stores[i] = store
	}
	return stores
}

type Program int

const Receiver Program = 1

func (p Program) String() string {
	switch p {
	case Receiver:
		return "receiver"
	}
	return "program " + strconv.Itoa(int(p))
}

const (
	DifferencesMetric = "envoy_intake_store_differences_total"
	DifferenceLine    = "intake store setting differs"
)

const (
	storeFailed      = 10077
	maxBytesExceeded = "maximum bytes exceeded"
	maxMsgsExceeded  = "maximum messages exceeded"
)

func Full(err error) bool {
	var refusal *nats.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == storeFailed &&
		(refusal.Description == maxBytesExceeded || refusal.Description == maxMsgsExceeded)
}

func Check(ctx context.Context, js nats.JetStreamContext, program Program, logger *slog.Logger, differences *metrics.Counter) error {
	if program != Receiver {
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
		info, err := js.StreamInfo(store.stream(), nats.Context(ctx))
		eventline.APIError("Check", "STREAM.INFO", err)
		if err != nil {
			refusals = append(refusals, unread(store.Name, err))
			continue
		}
		differ(store.Name, store.differences(info.Config))
		for _, declared := range store.Consumers {
			consumer, err := js.ConsumerInfo(info.Config.Name, declared.Durable, nats.Context(ctx))
			eventline.APIError("Check", "CONSUMER.INFO", err)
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

func unread(name string, err error) error {
	if errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, nats.ErrConsumerNotFound) {
		return fmt.Errorf("%s is %w", name, ErrAbsent)
	}
	return fmt.Errorf("read %s: %w", name, err)
}

func (s Store) stream() string {
	switch {
	case s.KeyValue != nil:
		return "KV_" + s.KeyValue.Bucket
	case s.Object != nil:
		return "OBJ_" + s.Object.Bucket
	}
	return s.Stream.Name
}

type difference struct{ name, declared, actual string }

type differences []difference

func (d *differences) compare(name, declared, actual string) {
	if declared != actual {
		*d = append(*d, difference{name: name, declared: declared, actual: actual})
	}
}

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

func filters(c nats.ConsumerConfig) []string {
	if len(c.FilterSubjects) > 0 {
		return c.FilterSubjects
	}
	if c.FilterSubject == "" {
		return nil
	}
	return []string{c.FilterSubject}
}

func subjects(list []string) string {
	return strings.Join(slices.Sorted(slices.Values(list)), ",")
}

func named(v json.Marshaler) string {
	data, err := v.MarshalJSON()
	var name string
	if err != nil || json.Unmarshal(data, &name) != nil {
		return fmt.Sprint(v)
	}
	return name
}

func limit(n int64) string {
	if n <= 0 {
		return "none"
	}
	return strconv.FormatInt(n, 10)
}

func span(d time.Duration) string {
	if d <= 0 {
		return "none"
	}
	return d.String()
}
