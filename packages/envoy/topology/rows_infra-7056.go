package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

const ciStateMaxBytes = 22_723 << 20

const ciStateRetention = 7 * 24 * time.Hour

const webhookRedeliveryRetention = 72 * time.Hour

const webhookHandledSized = "dispatch://INFRA-7056/spec@v40, R3 and the one-hour flood"

func rowsINFRA7056() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   CIStateBucket,
				History:  1,
				TTL:      ciStateRetention,
				MaxBytes: ciStateMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-7056",
			Writer:    "the listener with the GitHub webhook route (internal/cistore)",
			WriteRule: "one record per commit of a pull request, expiring a week after its last change",
			BackedUp:  true,
			Copied:    true,
			Measured:  &MeasuredStore{Bytes: 1_191_336_906, Subjects: 105_716, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json: ⌈10 × 1,191,336,906 B ÷ 0.5⌉ = 22,722.95 MiB, so 22,723 MiB; the age is internal/bus.CIStateBucketMaxAge",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   WebhookRedeliveryBucket,
				History:  1,
				TTL:      webhookRedeliveryRetention,
				MaxBytes: 115 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-7056",
			Writer:    "Dispatch's sweep of the GitHub App webhook's failed deliveries (internal/dispatch/redeliver)",
			WriteRule: "the sweep's cursor and records, each expiring after 72 hours",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 6_002_879, Subjects: 18_889, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json: ⌈10 × 6,002,879 B ÷ 0.5⌉ = 114.50 MiB, so 115 MiB; the age is internal/dispatch/redeliver's retention, 72 hours, GitHub's own redelivery horizon",
		},
		{
			Bucket:    WebhookHandledConfig(Replicas),
			Owner:     "INFRA-7056",
			Writer:    "the webhook listener's repeat guard (internal/webhook, repeat_guard.go), for a GitHub or Slack delivery over HTTP or from the intake queue",
			WriteRule: "one record per delivery id, and one per GitHub check_run readiness claim: claimed, then handled or retryable with its CI publication ids; each expires after 72 hours, and a full bucket refuses a new one",
			Bound:     &SourcedBound{Owner: "INFRA-7056", Source: webhookHandledSized},
			Subjects: &Number{
				Value:  "63930125",
				Source: webhookHandledSized + ": 2 keys for each of 123.322 deliveries a second over 259,200 s, rounded up, the load that its byte limit is for and not ten times today's; the rate is (71 hours at 395,451 deliveries an hour across both relays plus one hour at 1,080 deliveries a second) ÷ 259,200 s, rounded up",
			},
			Source: webhookHandledSized + ": 18,603,642,222 bytes on each server at that load, 362 B for a delivery's record and 220 B for a readiness claim's, below 70% of 25 GiB",
		},
	}
}
