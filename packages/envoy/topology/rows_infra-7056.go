package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// ciRevisionsSubjects is the one subject of CIRevisionsStream, and the filter of its durable.
const ciRevisionsSubjects = CIRevisionsSubjectPrefix + ">"

// revisionsMaxBytes is CIRevisionsStream's byte limit, ⌈3,600 × 10 × r × s ÷ 0.7⌉ rounded up to a
// whole MiB (ciRevisionsSizing): r = 84.73025210084033 writes a second and s =
// 11,652.436880503144 B give 50,776,144,172.96 B, 48,423.90 MiB, so 48,424 MiB, which is
// 50,776,244,224 bytes.
const revisionsMaxBytes = 48_424 << 20

// ciStateMaxBytes is CIStateBucket's byte limit: ten times its measured bytes alone,
// ⌈10 × 1,191,336,906 B ÷ 0.7⌉ = 17,019,098,658 B, 16,230.68 MiB, so 16,231 MiB. The owed revisions
// of ciStateOwed add to it once the revision publisher's pull request states the largest encoded
// revision; until then TestTheCIStateLimitHoldsTwoOwedRevisionsForEachHead fails, naming it.
const ciStateMaxBytes = 16_231 << 20

// intakeQueueMaxBytes and intakeQueueMaxMsgs are the byte and count limits INFRA-8421's spec
// version 79 states for each of its two queue streams: 27 GiB and 1,600,000 messages.
const (
	intakeQueueMaxBytes = 27 << 30
	intakeQueueMaxMsgs  = 1_600_000
)

// intakeBodiesMaxBytes is the limit INFRA-8421's spec version 79 states for each of its two body
// object stores: 3,181 MiB.
const intakeBodiesMaxBytes = 3_181 << 20

// intakeSource is the source of every intake row.
const intakeSource = `dispatch://INFRA-8421 spec version 79, Design, "The stores and their limits" (testdata/intake-stores.md)`

// readingsTakenAt is the evaluation time of the readings ciRevisionsSizing takes:
// 2026-12-09T19:46:38Z.
var readingsTakenAt = time.Unix(1796845598, 0).UTC()

// revisionsReadings is the fixture of the readings ciRevisionsSizing takes.
const revisionsReadings = "topology/testdata/revisions-measured.json"

// ciRevisionsSizing is how CIRevisionsStream's byte limit, revisionsMaxBytes, is sized: the
// revisions Dispatch has not acknowledged in 1 hour, at ten times the busiest hour's rate, fill 70%
// of the limit. The stream has no age limit, so the hour is a capacity budget, not an expiry. Size
// and Rate are the readings of revisionsReadings named "size" and "rate".
func ciRevisionsSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "revisions",
			Size: Number{
				Value:       "11652.436880503144",
				Source:      revisionsReadings,
				Query:       `max by (stream_name) (max_over_time((nats_stream_total_bytes{namespace="envoy",stream_name="KV_envoy_ci_state"} / nats_stream_total_messages{namespace="envoy",stream_name="KV_envoy_ci_state"})[7d:1h]))`,
				EvaluatedAt: readingsTakenAt,
			},
			Rate: &Rate{
				Number: Number{
					Value:       "84.73025210084033",
					Source:      revisionsReadings,
					Query:       `max by (stream_name) (max_over_time(rate(nats_stream_last_seq{namespace="envoy",stream_name="KV_envoy_ci_state"}[1h])[7d:1h]))`,
					EvaluatedAt: readingsTakenAt,
				},
				Basis: Today,
			},
			Hold: &Number{Value: "3600", Source: "dispatch://INFRA-8492/spec#b-rev-limit: 1 hour of revisions that Dispatch has not acknowledged, a capacity budget"},
		}},
		Source: "dispatch://INFRA-8492/spec#b-rev-limit, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// ciStateOwed is CIStateBucket's input beside its measured bytes, as
// topology/testdata/ci-state-sizing.json records it: the revision publisher's issue states the head
// count, its pull request has stated neither the largest nor the p99 encoded revision, and its
// evidence writer has no rollout in production, so the measured window starts before it.
func ciStateOwed() *OwedRevisions {
	return &OwedRevisions{
		Largest: Number{
			Owed: "INFRA-8376: its pull request states the largest encoded revision from its measurement (its spec's R4); cybermonklabs/legion#8560 at 9c659d18 stated none on 2026-12-10",
		},
		Typical: Number{
			Owed: "INFRA-8376: its pull request states the p99 encoded revision beside the largest (its spec's R4); cybermonklabs/legion#8560 at 9c659d18 stated none on 2026-12-10",
		},
		TypicalIs:     "p99",
		Heads:         Number{Value: "87691", Source: "dispatch://INFRA-8376/spec version 22, Problem: 87,691 records of envoy_ci_state, read on 2026-12-01; its pull request states no head count"},
		WindowStart:   measuredAt.Add(-7 * 24 * time.Hour),
		WindowEnd:     measuredAt,
		ReleaseSource: "no rollout record: the evidence writer is in INFRA-8376's pull request cybermonklabs/legion#8560, open at 9c659d18 on 2026-12-10, so no deployment image or rollout of it exists",
		Source:        "dispatch://INFRA-7052/artifact/plan-md, s-limits step 2 (decision 30), over dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// intakeNumber is a number of intake's stated inputs, which INFRA-8421's table states
// (intakeSource).
func intakeNumber(value string) Number { return Number{Value: value, Source: intakeSource} }

// intakeHour is a queue's hold time, in seconds: the hour that a stopped processor leaves its
// deliveries waiting.
const intakeHour = "3600"

// githubDeliveries are an hour of GitHub deliveries at ten times the peak hour, 306 a second, of
// 18,313 bytes each with their headers (a body above 512 KiB leaves only its name here).
func githubDeliveries() Term {
	return Term{
		What: "GitHub deliveries",
		Size: intakeNumber("18313"),
		Rate: &Rate{Number: intakeNumber("306"), Basis: TenTimes},
		Hold: new(intakeNumber(intakeHour)),
	}
}

// intakeQueueCount is the count limit of intake's two queue streams, with its source.
func intakeQueueCount() *Number { return new(intakeNumber(strconv.Itoa(intakeQueueMaxMsgs))) }

// intakeDeliveriesSizing is IntakeDeliveriesStream's input: an hour of GitHub deliveries and of
// the harness's one Slack event a second, of at most 13,262 bytes; and its count limit.
func intakeDeliveriesSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			githubDeliveries(),
			{
				What: "Slack events",
				Size: intakeNumber("13262"),
				Rate: &Rate{Number: intakeNumber("1"), Basis: TenTimes},
				Hold: new(intakeNumber(intakeHour)),
			},
		},
		MaxMsgs: intakeQueueCount(),
		Source:  intakeSource,
	}
}

// intakeCIPendingSizing is IntakeCIPendingStream's input: an hour of a CI lane that takes nothing,
// a copy of every GitHub delivery at most; and its count limit.
func intakeCIPendingSizing() *Sizing {
	return &Sizing{Terms: []Term{githubDeliveries()}, MaxMsgs: intakeQueueCount(), Source: intakeSource}
}

// intakeBodySizing is the input of an object store of intake's bodies above 512 KiB, which holds
// 61 minutes of them, an hour and the minute around it: ten times the largest hour of bodies in 7
// days, 59,469,265 bytes an hour today; the harness's ten-times run's one 2 MiB and one 25 MiB body
// each minute; and the records nats.go stores them in, one of chunkRecord bytes for each chunk of
// 128 KiB, its subject among them, and a meta record of at most 1,024 bytes for each object.
func intakeBodySizing(chunkRecord string) *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "the largest hour of bodies above 512 KiB",
				Size: intakeNumber("59469265"),
				Rate: &Rate{Number: intakeNumber("1/3600"), Basis: Today},
				Hold: new(intakeNumber("3660")),
			},
			{
				What: "the harness's 2 MiB bodies",
				Size: intakeNumber("2097152"),
				Rate: &Rate{Number: intakeNumber("1/60"), Basis: TenTimes},
				Hold: new(intakeNumber("3660")),
			},
			{
				What: "the harness's 25 MiB bodies",
				Size: intakeNumber("26214400"),
				Rate: &Rate{Number: intakeNumber("1/60"), Basis: TenTimes},
				Hold: new(intakeNumber("3660")),
			},
			{What: "chunk records", Size: intakeNumber(chunkRecord), Count: new(intakeNumber("18942"))},
			{What: "object meta records", Size: intakeNumber("1024"), Count: new(intakeNumber("1276"))},
		},
		Source: intakeSource,
	}
}

// intakeHeldSizing is IntakeHeldBucket's input: an hour of a grant or size rule that refuses every
// delivery that publishes, the 9% of 306 deliveries a second at ten times that publish, 27.54 a
// second, of 18,313 bytes each.
func intakeHeldSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "held deliveries",
			Size: intakeNumber("18313"),
			Rate: &Rate{Number: intakeNumber("27.54"), Basis: TenTimes},
			Hold: new(intakeNumber(intakeHour)),
		}},
		Source: intakeSource,
	}
}

// intakeStateSizing is IntakeStateBucket's input: at most 10,000 keys of at most 4 KiB.
func intakeStateSizing() *Sizing {
	return &Sizing{
		Terms:  []Term{{What: "processor records", Size: intakeNumber("4096"), Count: new(intakeNumber("10000"))}},
		Source: intakeSource,
	}
}

// intakeDurable is one of the processor's durables on an intake queue stream: explicit
// acknowledgement, deliver all, no delivery limit, an acknowledgement wait of 30 seconds, at most
// pending unacknowledged, three copies.
func intakeDurable(durable, filter string, pending int) nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:       durable,
		DeliverPolicy: nats.DeliverAllPolicy,
		AckPolicy:     nats.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		FilterSubject: filter,
		MaxAckPending: pending,
		Replicas:      3,
	}
}

// rowsINFRA7056 are INFRA-7056's rows: the CI revisions stream, the CI state and webhook
// redelivery buckets, and intake's stores, as INFRA-8421's spec version 79 states them.
func rowsINFRA7056() []Store {
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:       CIRevisionsStream,
				Subjects:   []string{ciRevisionsSubjects},
				Retention:  nats.InterestPolicy,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Discard:    nats.DiscardNew,
				MaxAge:     0,
				Duplicates: 2 * time.Minute,
				MaxBytes:   revisionsMaxBytes,
			},
			Consumers: []Consumer{{
				Config: nats.ConsumerConfig{
					Durable:       DispatchCIRevisionsDurable,
					AckPolicy:     nats.AckExplicitPolicy,
					FilterSubject: ciRevisionsSubjects,
					AckWait:       2 * time.Minute,
					Replicas:      3,
				},
				Owner:  "INFRA-7399",
				Source: `dispatch://INFRA-7399/spec, Design, "The consumer", item 2`,
			}},
			Owner:     "INFRA-7056",
			Writer:    "the CI revision publisher",
			WriteRule: "one message per revision under envoy.ci.revisions.>, kept until Dispatch's durable acknowledges it; a full stream refuses a new revision and the publisher keeps it owed",
			Source:    "dispatch://INFRA-8492/spec#b-rev-table, from dispatch://INFRA-7052/spec#b-storage-provisioning; the byte limit is Sizing's",
			Sizing:    ciRevisionsSizing(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   CIStateBucket,
				History:  1,
				TTL:      7 * 24 * time.Hour,
				MaxBytes: ciStateMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7056",
			Writer:    "the listener with the GitHub webhook route (internal/cistore), and intake's processor from its deploy on",
			WriteRule: "one record per commit of a pull request, expiring a week after its last change",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 1_191_336_906, Subjects: 105_716, EvaluatedAt: measuredAt},
			Owed:      ciStateOwed(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json, and the owed revisions of INFRA-8376 (Owed)",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   WebhookRedeliveryBucket,
				History:  1,
				TTL:      72 * time.Hour,
				MaxBytes: 82 << 20, // ⌈10 × 6,002,879 B ÷ 0.7⌉ = 81.78 MiB
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7056",
			Writer:    "Dispatch's sweep of the GitHub App webhook's failed deliveries (internal/dispatch/redeliver) until the hand-over, then intake's processor; the stopped marker by Dispatch",
			WriteRule: "the sweep's cursor and records, each expiring after 72 hours (bus.WebhookRedeliveryRetention), and the key stopped, the stopped marker of INFRA-8421's R11",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 6_002_879, Subjects: 18_889, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; " + intakeSource,
		},
		{
			Stream: &nats.StreamConfig{
				Name: IntakeDeliveriesStream,
				Subjects: []string{
					"envoy.intake.deliveries.github.*.*",
					"envoy.intake.deliveries.slack.*.*",
					"envoy.intake.deliveries.fence",
				},
				Retention:  nats.InterestPolicy,
				MaxMsgs:    intakeQueueMaxMsgs,
				MaxBytes:   intakeQueueMaxBytes,
				Discard:    nats.DiscardNew,
				MaxMsgSize: 1 << 20,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Duplicates: 2 * time.Minute,
			},
			Consumers: []Consumer{
				{Config: intakeDurable(IntakeGitHubDurable, "envoy.intake.deliveries.github.>", 1_000), Owner: "INFRA-7056", Source: intakeSource},
				{Config: intakeDurable(IntakeSlackDurable, "envoy.intake.deliveries.slack.>", 100), Owner: "INFRA-7056", Source: intakeSource},
			},
			Owner:     "INFRA-7056",
			Writer:    "intake's receiver; the processor reads",
			WriteRule: "one message per stored attempt, envoy.intake.deliveries.<github|slack>.<sender token>.<attempt>, removed once its durable acknowledges it; the reclaim's fence subject, which no durable takes",
			Source:    intakeSource,
			Sizing:    intakeDeliveriesSizing(),
		},
		{
			ObjectStore: &nats.ObjectStoreConfig{
				Bucket:   IntakeBodiesObjectStore,
				MaxBytes: intakeBodiesMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7056",
			Writer:    "intake's receiver puts and deletes its own attempt's object; the processor reads, lists and deletes",
			WriteRule: "one object per attempt of a body above 512 KiB, named by its route, its sender's token, its sha256 digest and the attempt's id",
			Source:    intakeSource,
			Sizing:    intakeBodySizing("77"),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:       IntakeHeldBucket,
				History:      1,
				MaxValueSize: 1 << 20,
				MaxBytes:     2_500 << 20,
				Storage:      nats.FileStorage,
				Replicas:     3,
			},
			Owner:     "INFRA-7056",
			Writer:    "intake's processor",
			WriteRule: "keys github.<token> and slack.<token>, each a whole delivery NATS refused an envelope of for good, and the reclaim's key fence",
			Source:    intakeSource,
			Sizing:    intakeHeldSizing(),
		},
		{
			Stream: &nats.StreamConfig{
				Name: IntakeCIPendingStream,
				Subjects: []string{
					"envoy.intake.ci-pending.github.*.*.*",
					"envoy.intake.ci-pending.fence",
				},
				Retention:  nats.InterestPolicy,
				MaxMsgs:    intakeQueueMaxMsgs,
				MaxBytes:   intakeQueueMaxBytes,
				Discard:    nats.DiscardNew,
				MaxMsgSize: 1 << 20,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Duplicates: 2 * time.Minute,
			},
			Consumers: []Consumer{
				{Config: intakeDurable(IntakeCIPendingDurable, "envoy.intake.ci-pending.github.>", 1_000), Owner: "INFRA-7056", Source: intakeSource},
			},
			Owner:     "INFRA-7056",
			Writer:    "intake's processor writes and reads",
			WriteRule: "one copy per stored GitHub delivery whose CI-lane publications the lane did not take, envoy.intake.ci-pending.github.<token>.<attempt>.<copy>; the reclaim's fence subject, which the durable does not take",
			Source:    intakeSource,
			Sizing:    intakeCIPendingSizing(),
		},
		{
			ObjectStore: &nats.ObjectStoreConfig{
				Bucket:   IntakeCIPendingBodiesObjectStore,
				MaxBytes: intakeBodiesMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7056",
			Writer:    "intake's processor puts, reads, lists and deletes",
			WriteRule: "one object per pending copy of a body above 512 KiB, named as the body store names its objects with the copy's own id added",
			Source:    intakeSource,
			Sizing:    intakeBodySizing("88"),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   IntakeStateBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7056",
			Writer:    "intake's processor",
			WriteRule: "keys handover.taken, handover.cursor.<bucket>, lease.<loop> (lease.reads among them), backoff.<installation>, backoff.app, pace.<installation>, calls.<installation>.<loop> and reconcile.<owner>.<repository>; no covered key",
			Source:    intakeSource,
			Sizing:    intakeStateSizing(),
		},
	}
}
