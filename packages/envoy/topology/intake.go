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
	IntakeDeliveriesBytes      = 38_570 << 20
	IntakeBodiesBytes          = 4_453 << 20
	intakeDeliveriesMessages   = 1_600_000
	intakeDuplicateWindow      = 2 * time.Minute
	intakeGitHubUnacknowledged = 1000
	intakeSlackUnacknowledged  = 100
	intakeAckWait              = 30 * time.Second
)

func Intake(copies int) [2]Store {
	const owner = "INFRA-7056"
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
			Global:    true,
			Owner:     owner,
			Source:    source,
			Writer:    "intake's receiver; the processor reads",
			WriteRule: "one message per stored attempt, envoy.intake.deliveries.<github|slack>.<sender token>.<attempt>, removed once its durable acknowledges it; the reclaim's fence subject, which no durable takes",
			Sizing:    intakeDeliveriesSizing(),
		},
		{
			Object:    &nats.ObjectStoreConfig{Bucket: IntakeBodiesBucket, Storage: nats.FileStorage, Replicas: copies, MaxBytes: IntakeBodiesBytes},
			Global:    true,
			Owner:     owner,
			Source:    source,
			Writer:    "intake's receiver puts and deletes its own attempt's object; the processor reads, lists and deletes",
			WriteRule: "one object per attempt of a body above 512 KiB, named by its route, its sender's token, its sha256 digest and the attempt's id",
			Sizing:    intakeBodySizing("77"),
		},
	}
}

const intakeSource = `dispatch://INFRA-8421 spec version 79, Design, "The stores and their limits"`

const intakeHour = "3600"

func intakeNumber(value string) *Number { return &Number{Value: value, Source: intakeSource} }

func githubDeliveries() Term {
	return Term{
		What: "GitHub deliveries",
		Size: *intakeNumber("18313"),
		Rate: &Rate{Number: *intakeNumber("306"), Basis: TenTimes},
		Hold: intakeNumber(intakeHour),
	}
}

func intakeDeliveriesSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			githubDeliveries(),
			{
				What: "Slack events",
				Size: *intakeNumber("13262"),
				Rate: &Rate{Number: *intakeNumber("1"), Basis: TenTimes},
				Hold: intakeNumber(intakeHour),
			},
		},
		Source: intakeSource,
	}
}

func intakeBodySizing(chunkRecord string) *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "the largest hour of bodies above 512 KiB",
				Size: *intakeNumber("59469265"),
				Rate: &Rate{Number: *intakeNumber("1/3600"), Basis: Today},
				Hold: intakeNumber("3660"),
			},
			{
				What: "the harness's 2 MiB bodies",
				Size: *intakeNumber("2097152"),
				Rate: &Rate{Number: *intakeNumber("1/60"), Basis: TenTimes},
				Hold: intakeNumber("3660"),
			},
			{
				What: "the harness's 25 MiB bodies",
				Size: *intakeNumber("26214400"),
				Rate: &Rate{Number: *intakeNumber("1/60"), Basis: TenTimes},
				Hold: intakeNumber("3660"),
			},
			{What: "chunk records", Size: *intakeNumber(chunkRecord), Count: intakeNumber("18942")},
			{What: "object meta records", Size: *intakeNumber("1024"), Count: intakeNumber("1276")},
		},
		Source: intakeSource,
	}
}
