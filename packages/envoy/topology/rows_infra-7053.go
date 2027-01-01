package topology

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const knownSessionRetention = 30 * 24 * time.Hour

const presenceRetention = time.Hour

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
			Global:    true,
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
				MaxBytes: 96 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session)",
			WriteRule: "one key per live session id holding its registration, expiring with the deployment's session age (Inputs.SessionMaxAge)",
			BackedUp:  true,
			Copied:    true,
			Measured:  &MeasuredStore{Bytes: 2_052_652, Subjects: 3_155, EvaluatedAt: measuredAt},
			Sizing:    sessionRegistrySizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is the input --session-max-age, 2 hours when unset (internal/bus.SessionBucketMaxAge); each record also has room for eleven fields that the measured records lacked, which Sizing names",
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
			Global:    true,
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
			Global:    true,
			Owner:     "INFRA-7053",
			Writer:    "every listener (cmd/listener) and the read service of session heartbeats (cmd/catchup)",
			WriteRule: "one key <sid>.<instance> per session instance holding its presence (listenerwire/native.PresenceKey), removed at the one-hour gone horizon by the bucket's age, and the read service's record of itself under _read_service (listenerwire/native.ReadServiceKey)",
			Source:    `dispatch://INFRA-7053/spec@v74, R9 ("The bucket removes presence at the one-hour gone horizon") and "Presence, positions and the legacy bridge": the bucket's name, its key form <sid>.<instance>, and its refusal of rollup headers and subject delete markers; the row's place here, dispatch://INFRA-7055/comment/03a97980-779e-4722-a9ec-273edaee8370; the byte limit is Sizing's 64 MiB floor while its count is owed`,
			Sizing:    presenceSizing(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:       native.TransfersBucket,
				History:      1,
				MaxValueSize: int32(transferMaxBytes + kvUpdateHeader + RequestInfoHeaderMaxBytes),
				MaxBytes:     transfersMaxBytes,
				Storage:      nats.FileStorage,
				Replicas:     Replicas,
			},
			Owner:     "INFRA-7053",
			Writer:    "the move tool, and finish-recovery for a record whose outcome is unknown",
			WriteRule: "one key for each session that moves, holding its transfer state, each a write of its own; nobody deletes a record while sessions move",
			BackedUp:  true,
			Sizing:    transfersSizing(),
			Subjects:  &Number{Value: strconv.Itoa(transferRecords), Source: transfersSource + ": one key for each of its records"},
			Source:    transfersSource + ": history 1, no age, three copies on file, no atomic batch and a byte limit of 1 GiB; a record is at most 96 KiB (dispatch://INFRA-8537/comment/2ef3dd16-d1bc-4204-b68f-356772fbd3a3), and max_value_size adds kv Update's " + strconv.Itoa(kvUpdateHeader) + "-byte expected-sequence header (kvUpdateHeader) and the header its import adds (RequestInfoHeaderMaxBytes), " + fanoutHeaderCounted,
		},
	}
}

const (
	transferMaxBytes  = 96 << 10
	transferRecords   = 21_690
	transfersMaxBytes = 1 << 30
	transfersSource   = "dispatch://INFRA-8537/comment/1452e4e5-7bd7-44e9-85e2-8d2fdcfb2c11"
)

func transfersSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What:    "transfer records",
				Size:    Number{Value: "14000", Source: transfersSource + ": at most 14 KB for a record on average"},
				Count:   &Number{Value: strconv.Itoa(transferRecords), Source: transfersSource + ": the 2,169 sessions that the sign-in counts, at ten times"},
				History: oneRecordPerKey(),
			},
		},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): the records at ten times; the byte limit, 1 GiB, is more than twice them",
	}
}

func sessionRegistrySizing() *Sizing {
	token := "a1:" + strings.Repeat("f", 32) + ":" + strings.Repeat("f", 64) + ":" + strings.Repeat("f", 64)
	stamp := strings.Repeat("9", 19)
	resume := `{"stream_id":"` + strings.Repeat("f", 32) + `","seq":` + strings.Repeat("9", 20) + `}`
	projects := `["` + strings.Join(slices.Repeat([]string{strings.Repeat("K", 10)}, 16), `","`) + `"]`
	growth := len(`,"admission_token":"`+token+`"`) + len(`,"keyless_admission":"`+token+`"`) +
		len(`,"narrowed_until":`+stamp) + len(`,"claimed_at":`+stamp) + len(`,"projects_checked_at":`+stamp) + len(`,"credential_at":`+stamp) +
		len(`,"broker_token":true`) + len(`,"confirms_gap":true`) + len(`,"told_resume_gap":`+resume) + len(`,"refused_projects":`+projects) +
		len(`,"end_doubt":"`) + 32 + len(`"`)
	return &Sizing{
		Terms: []Term{
			{
				What: "session registrations",
				Size: Number{
					Value:       strconv.Itoa(2_052_652+growth*3_155) + "/3155",
					Source:      "testdata/measured-2026-12-10.json: the bucket's 7-day maximum of 2,052,652 bytes over its 3,155 subjects, the mean stored record, plus eleven fields in each record: admission_token and keyless_admission at 165 characters each (internal/session NewAdmissionToken: a1, 32, 64 and 64 hex digits, joined by colons); narrowed_until, claimed_at, projects_checked_at and credential_at (each a positive int64 of at most 19 digits); broker_token and confirms_gap (true); told_resume_gap, a stream id of 32 hex digits (internal/id New, which stamps the stream) and a uint64 of at most 20 digits; refused_projects, at most 16 project keys (internal/cipher/oauthwire MaxProjects) of at most 10 characters (internal/contracts ProjectKeyPattern); and end_doubt, 32 hex digits (internal/id New). machine_label, which those records lacked too, is not counted: the listener sets no limit for it",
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
		Source: "dispatch://INFRA-7052/comment/5fc7578f-7fa4-4a34-869b-5a9bef27574c: this row's records gained fields after the measurement, so the row states its measured records and that growth together",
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
