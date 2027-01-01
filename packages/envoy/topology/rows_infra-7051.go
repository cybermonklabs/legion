package topology

import "github.com/nats-io/nats.go"

func rowsINFRA7051() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   RoleClaimBucket,
				History:  1,
				MaxBytes: 118 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-7051",
			Writer:    "every listener's role lane (internal/store)",
			WriteRule: "one key per role holding its claim, the holder session, replaced on a takeover; the role's marker is purged (INFRA-7051)",
			BackedUp:  true,
			Copied:    true,
			Measured:  &MeasuredStore{Bytes: 6_170_137, Subjects: 36_067, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json: ⌈10 × 6,170,137 B ÷ 0.5⌉ = 117.69 MiB, so 118 MiB",
		},
	}
}
