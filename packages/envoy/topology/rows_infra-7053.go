package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

// knownSessionRetention is KnownSessionBucket's TTL, a known session's 30-day record
// (internal/bus.KnownSessionBucketMaxAge).
const knownSessionRetention = 30 * 24 * time.Hour

// rowsINFRA7053 are INFRA-7053's rows, the delivery state's buckets, the session bucket's age
// from inputs. Each byte limit is ⌈10 × the 7-day maximum ÷ 0.7⌉, rounded up to a MiB.
func rowsINFRA7053(inputs Inputs) []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   InterestBucket,
				History:  1,
				MaxBytes: 64 << 20, // ⌈10 × 4,694,895 B ÷ 0.7⌉ = 63.96 MiB
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/store)",
			WriteRule: "one key per session id holding its interests; a stopped row keeps its topics for the next registration",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 4_694_895, Subjects: 15_079, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   SessionBucket,
				History:  1,
				TTL:      inputs.SessionMaxAge,
				MaxBytes: 28 << 20, // ⌈10 × 2,052,652 B ÷ 0.7⌉ = 27.97 MiB
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session)",
			WriteRule: "one key per live session id holding its registration, expiring with the deployment's session age (Inputs.SessionMaxAge)",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 2_052_652, Subjects: 3_155, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is the input --session-max-age, 2 hours when unset",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   KnownSessionBucket,
				History:  1,
				TTL:      knownSessionRetention,
				MaxBytes: 208 << 20, // ⌈10 × 15,202,377 B ÷ 0.7⌉ = 207.12 MiB
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session)",
			WriteRule: "one key per session id that registered in the last 30 days, expiring with the bucket's TTL",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 15_202_377, Subjects: 35_413, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is internal/bus.KnownSessionBucketMaxAge",
		},
	}
}
