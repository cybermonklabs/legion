package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

const (
	IntakeDeliveriesStream     = "ENVOY_INTAKE_DELIVERIES"
	IntakeDeliverySubjects     = "envoy.intake.deliveries"
	IntakeDeliveryFenceSubject = IntakeDeliverySubjects + ".fence"
	IntakeGitHubRoute          = "github"
	IntakeSlackRoute           = "slack"
	IntakeGitHubSubjects       = IntakeDeliverySubjects + "." + IntakeGitHubRoute + ".>"
	IntakeSlackSubjects        = IntakeDeliverySubjects + "." + IntakeSlackRoute + ".>"
	IntakeGitHubDurable        = "envoy-intake-github"
	IntakeSlackDurable         = "envoy-intake-slack"
	IntakeBodiesBucket         = "envoy_intake_bodies"

	IntakeCopies               = 3
	IntakeLargestMessage       = 1 << 20
	IntakeInlineLimit          = 512 << 10
	IntakeDeliveriesBytes      = 27 << 30
	IntakeBodiesBytes          = 3181 << 20
	intakeDeliveriesMessages   = 1_600_000
	intakeDuplicateWindow      = 2 * time.Minute
	intakeGitHubUnacknowledged = 1000
	intakeSlackUnacknowledged  = 100
	intakeAckWait              = 30 * time.Second
)

// Intake returns fresh rows for the receipt stream, its route durables and the body store.
func Intake(copies int) [2]Store {
	const owner = "Webhook intake"
	const source = "The webhook intake storage contract (cmd/intake-receiver/README.md)"
	durable := func(name, filter string, unacknowledged int) Consumer {
		return Consumer{
			Config: nats.ConsumerConfig{
				Durable: name, FilterSubject: filter, AckPolicy: nats.AckExplicitPolicy,
				DeliverPolicy: nats.DeliverAllPolicy, MaxDeliver: -1, AckWait: intakeAckWait,
				MaxAckPending: unacknowledged, Replicas: copies,
			},
			Owner: owner, Source: source,
		}
	}
	return [2]Store{
		{
			Stream: &nats.StreamConfig{
				Name: IntakeDeliveriesStream, Subjects: []string{IntakeGitHubSubjects, IntakeSlackSubjects, IntakeDeliveryFenceSubject},
				Retention: nats.InterestPolicy, Storage: nats.FileStorage, Replicas: copies, Discard: nats.DiscardNew,
				MaxBytes: IntakeDeliveriesBytes, MaxMsgs: intakeDeliveriesMessages, MaxMsgSize: IntakeLargestMessage, Duplicates: intakeDuplicateWindow,
			},
			Consumers: []Consumer{
				durable(IntakeGitHubDurable, IntakeGitHubSubjects, intakeGitHubUnacknowledged),
				durable(IntakeSlackDurable, IntakeSlackSubjects, intakeSlackUnacknowledged),
			},
			Owner: owner, Source: source,
		},
		{
			Object: &nats.ObjectStoreConfig{Bucket: IntakeBodiesBucket, Storage: nats.FileStorage, Replicas: copies, MaxBytes: IntakeBodiesBytes},
			Owner:  owner, Source: source,
		},
	}
}
