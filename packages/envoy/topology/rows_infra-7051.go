package topology

import "github.com/nats-io/nats.go"

// rowsINFRA7051 are INFRA-7051's rows: the role-claim bucket, whose marker purge is that issue's.
func rowsINFRA7051() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   RoleClaimBucket,
				History:  1,
				MaxBytes: 85 << 20, // ⌈10 × 6,170,137 B ÷ 0.7⌉ = 84.06 MiB
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7051",
			Writer:    "every listener's role lane (internal/store)",
			WriteRule: "one key per role holding its claim, the holder session, replaced on a takeover; the role's marker is purged (INFRA-7051)",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 6_170_137, Subjects: 36_067, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json",
		},
	}
}
