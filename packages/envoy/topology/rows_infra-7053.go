package topology

import (
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const knownSessionRetention = 30 * 24 * time.Hour

const presenceRetention = time.Hour

// TransfersFixedSettings declares envoy_transfers without byte or value-size capacity. It stays
// outside Declared and DeclaredFor until its owner supplies capacity in a row derived from it.
// Each call returns independently mutable settings.
func TransfersFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:   "envoy_transfers",
			History:  1,
			Storage:  nats.FileStorage,
			Replicas: Replicas,
		},
		Owner:     "INFRA-7053",
		Writer:    "the session move tool",
		WriteRule: "one key per moved session holding its transfer state, with no age limit",
		BackedUp:  true,
		Source:    "dispatch://INFRA-7053/spec v39 (Cohorts and rollback); dispatch://INFRA-7052/artifact/plan-md@v129 Decision 76; backup from dispatch://INFRA-7053/comment/1b2b81a3-51de-4b23-91b5-35a44c74c8a8",
	}
}

func rowsINFRA7053(inputs Inputs) []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   InterestBucket,
				History:  1,
				MaxBytes: 90 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/store)",
			WriteRule: "one key per session id holding its interests; a stopped row keeps its topics for the next registration",
			BackedUp:  true,
			Copied:    true,
			Measured:  &MeasuredStore{Bytes: 4_694_895, Subjects: 15_079, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   SessionBucket,
				History:  1,
				TTL:      inputs.SessionMaxAge,
				MaxBytes: 45 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session)",
			WriteRule: "one key per live session id holding its registration, expiring with the deployment's session age (Inputs.SessionMaxAge)",
			BackedUp:  true,
			Copied:    true,
			Measured:  &MeasuredStore{Bytes: 2_052_652, Subjects: 3_155, EvaluatedAt: measuredAt},
			Sizing:    sessionRegistrySizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is the input --session-max-age, 2 hours when unset (internal/bus.SessionBucketMaxAge); each record also holds admission_token and written_at, which the measured records lacked",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   KnownSessionBucket,
				History:  1,
				TTL:      knownSessionRetention,
				MaxBytes: 290 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session)",
			WriteRule: "one key per session id that registered in the last 30 days, expiring with the bucket's TTL",
			BackedUp:  true,
			Copied:    true,
			Measured:  &MeasuredStore{Bytes: 15_202_377, Subjects: 35_413, EvaluatedAt: measuredAt},
			Sizing:    knownSessionSizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is internal/bus.KnownSessionBucketMaxAge",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   PresenceBucket,
				History:  1,
				TTL:      presenceRetention,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			NoRollup:  true,
			Owner:     "INFRA-7053",
			Writer:    "no program of this build; INFRA-7053's session delivery writes it",
			WriteRule: "one key <sid>.<instance> per session instance holding its presence (listenerwire/native.PresenceKey), removed at the one-hour gone horizon by the bucket's age",
			Source:    `dispatch://INFRA-7053/spec@v74, R9 ("The bucket removes presence at the one-hour gone horizon") and "Presence, positions and the legacy bridge": the bucket's name, its key form <sid>.<instance>, and its refusal of rollup headers and subject delete markers; the row's place here, dispatch://INFRA-7055/comment/03a97980-779e-4722-a9ec-273edaee8370; the byte limit is Sizing's 64 MiB floor while its count is owed`,
			Sizing:    presenceSizing(),
		},
	}
}

func sessionRegistrySizing() *Sizing {
	growth := len(`,"admission_token":"`+strings.Repeat("f", 32)+`"`) + len(`,"written_at":`+strings.Repeat("9", 19))
	return &Sizing{
		Terms: []Term{
			{
				What: "session registrations",
				Size: Number{
					Value:       strconv.Itoa(2_052_652+growth*3_155) + "/3155",
					Source:      "testdata/measured-2026-12-10.json: the bucket's 7-day maximum of 2,052,652 bytes over its 3,155 subjects, the mean stored record, plus admission_token (internal/id New: 32 lowercase hex) and written_at (a positive int64 of at most 19 digits) in each record (internal/session registry.go SessionEntry)",
					Query:       `max by (stream_name) (max_over_time(nats_stream_total_bytes{namespace="envoy"}[7d:1h]))`,
					EvaluatedAt: measuredAt,
				},
				Count: &Number{
					Value:       "31550",
					Source:      "testdata/measured-2026-12-10.json: KV_envoy_sessions held at most 3,155 subjects in the 7 days, at ten times",
					Query:       `max by (stream_name) (max_over_time(nats_stream_subject_count{namespace="envoy"}[7d]))`,
					EvaluatedAt: subjectsReadAt,
				},
				History: oneRecordPerKey(),
			},
		},
		Source: "dispatch://INFRA-7052/comment/5fc7578f-7fa4-4a34-869b-5a9bef27574c: this row's records gained admission_token and written_at after the measurement, so the row states its measured records and that growth together",
	}
}

func knownSessionSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "known-session records",
				Size: Number{
					Value:       "15202377/35413",
					Source:      "testdata/measured-2026-12-10.json: the bucket's 7-day maximum of 15,202,377 bytes over its 35,413 subjects, the mean stored record",
					Query:       `max by (stream_name) (max_over_time(nats_stream_total_bytes{namespace="envoy"}[7d:1h]))`,
					EvaluatedAt: measuredAt,
				},
				Count: &Number{
					Value:       "354130",
					Source:      "testdata/measured-2026-12-10.json: KV_envoy_known_sessions held at most 35,413 subjects in the 7 days, at ten times; the subjects count chunk keys too, so this bounds the known sessions from above",
					Query:       `max by (stream_name) (max_over_time(nats_stream_subject_count{namespace="envoy"}[7d]))`,
					EvaluatedAt: subjectsReadAt,
				},
				History: oneRecordPerKey(),
			},
		},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): the measured known-session term at ten times, ÷ 0.5, rounded up to a MiB",
	}
}

func presenceSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What:    "presence records",
				Size:    Number{Value: strconv.Itoa(native.PresenceMaxBytes), Source: "listenerwire/native.PresenceMaxBytes, the largest presence's encoding, by which native.PresenceBucketBytes sizes the bucket"},
				Count:   &Number{Owed: "INFRA-7053: ten times the live sessions × the connections of each, the two inputs of listenerwire/native.PresenceBucketBytes"},
				History: oneRecordPerKey(),
			},
		},
		Source: "listenerwire/native.PresenceBucketBytes over dispatch://INFRA-7052/spec#b-storage-bytes (R1): 10 × live sessions × connections per session × the largest presence, ÷ 0.5, rounded up to a MiB, and the 64 MiB floor while a number of it is owed",
	}
}
