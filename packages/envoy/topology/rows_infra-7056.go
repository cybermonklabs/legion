package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

const ciStateMaxBytes = 22_723 << 20

const ciStateRetention = 7 * 24 * time.Hour

const webhookRedeliveryRetention = 72 * time.Hour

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
			Owner:     "INFRA-7056",
			Writer:    "Dispatch's sweep of the GitHub App webhook's failed deliveries (internal/dispatch/redeliver)",
			WriteRule: "the sweep's cursor and records, each expiring after 72 hours",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 6_002_879, Subjects: 18_889, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json: ⌈10 × 6,002,879 B ÷ 0.5⌉ = 114.50 MiB, so 115 MiB; the age is internal/dispatch/redeliver's retention, 72 hours, GitHub's own redelivery horizon",
		},
	}
}
