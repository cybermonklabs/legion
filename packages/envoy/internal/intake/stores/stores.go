// Package stores is webhook intake's stores as the spec of dispatch://INFRA-8421 declares them
// (Design, "The stores and their limits"), each with its settings and its limit, and the check
// each program runs at its start (R3). Neither program makes a store: dispatch://INFRA-7052's
// provisioning makes each from this declaration, and tests make them from it too. Check refuses a
// start, naming the store, while a store the program uses is absent, and in the receiver while
// either of the processor's durables is absent; it logs at ERROR and counts each setting that
// differs from the declaration, and creates and changes nothing.
package stores

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsgrant"
)

// errNotBuilt is what Check answers until the check is built.
var errNotBuilt = errors.New("intake stores: not built")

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

// Check reads each store program uses on js and refuses, naming the store, while one is absent;
// it logs each setting that differs from Declared(Copies) at ERROR to logger and counts it in
// differences, by store and setting.
func Check(ctx context.Context, js nats.JetStreamContext, program Program, logger *slog.Logger, differences *metrics.Counter) error {
	return errNotBuilt
}
