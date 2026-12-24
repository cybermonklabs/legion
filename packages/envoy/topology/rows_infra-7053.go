package topology

import (
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const knownSessionRetention = 30 * 24 * time.Hour

// MailboxFixedSettings declares ENVOY_MAILBOXES without capacity. It is not a row of Declared or
// DeclaredFor: its owner supplies capacity before adding a row derived from it, fan-out's part of
// its input among it (FanoutTermsAt). Each call returns independently mutable settings.
func MailboxFixedSettings() Store {
	return Store{
		Stream: &nats.StreamConfig{
			Name:        MailboxStream,
			Subjects:    []string{"notifications.envoy.mailbox.>"},
			Retention:   nats.LimitsPolicy,
			Discard:     nats.DiscardNew,
			Storage:     nats.FileStorage,
			Replicas:    Replicas,
			Duplicates:  72 * time.Hour,
			AllowMsgTTL: true,
			DenyPurge:   true,
			RePublish: &nats.RePublish{
				Source:      "notifications.envoy.mailbox.session.>",
				Destination: "envoy.live.session.>",
			},
		},
		AllowAtomic: true,
		Reserved:    true,
		Owner:       "INFRA-7053",
		Writer:      "native fan-out and role-mail services",
		WriteRule:   "session and role mailbox copies and writer fences; Nats-TTL controls expiry, the role service deletes settled or compacted role copies and old writer-fence versions, and fan-out deletes older mailbox-fence versions",
		BackedUp:    true,
		Source:      "dispatch://INFRA-7053/spec v39 (Shared identities/subjects, Fan-out storage and recovery, Role mail); dispatch://INFRA-7052/artifact/plan-md@v129 Decision 76; duplicate window, direct reads, purge and backup from dispatch://INFRA-7053/comment/1b2b81a3-51de-4b23-91b5-35a44c74c8a8; allow_atomic from dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\"",
	}
}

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
				MaxBytes: 64 << 20,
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
				MaxBytes: 32 << 20,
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
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is the input --session-max-age, 2 hours when unset (internal/bus.SessionBucketMaxAge); INFRA-8633's census adds admission_token and written_at to each record",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   KnownSessionBucket,
				History:  1,
				TTL:      knownSessionRetention,
				MaxBytes: 417 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session), and the absence census of INFRA-8633 in the listeners that enable it (internal/census)",
			WriteRule: "one key per session id that registered in the last 30 days, and the census's census.clock and one census.s.<SHA-256 hex> key per known session, each expiring with the bucket's TTL; no census key is deleted",
			BackedUp:  true,
			Copied:    true,
			Measured:  &MeasuredStore{Bytes: 15_202_377, Subjects: 35_413, EvaluatedAt: measuredAt},
			Sizing:    knownSessionSizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is internal/bus.KnownSessionBucketMaxAge; the census term is dispatch://INFRA-8633/comment/b836f6d4-c52a-4bfc-8924-b173e5687019 point 5",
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
					Source:      "testdata/measured-2026-12-10.json: the bucket's 7-day maximum of 2,052,652 bytes over its 3,155 subjects, the mean stored record, plus INFRA-8633's admission_token (32 lowercase hex) and written_at (a positive int64 of at most 19 digits) in each record (internal/session registry.go SessionEntry; TestCensusEncodedBounds)",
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
		Source: "dispatch://INFRA-7052/comment/5fc7578f-7fa4-4a34-869b-5a9bef27574c: INFRA-8633's census changes this row's records, so the row states its measured records and the census's growth together",
	}
}

func knownSessionSizing() *Sizing {
	sessions := Number{
		Value:       "354130",
		Source:      "testdata/measured-2026-12-10.json: KV_envoy_known_sessions held at most 35,413 subjects in the 7 days, at ten times; the subjects count chunk keys too, so this bounds the known sessions from above",
		Query:       `max by (stream_name) (max_over_time(nats_stream_subject_count{namespace="envoy"}[7d]))`,
		EvaluatedAt: subjectsReadAt,
	}
	clockSubject := "$KV." + KnownSessionBucket + ".census.clock"
	stateHeader := len("NATS/1.0\r\n") + len("Nats-Expected-Stream: KV_"+KnownSessionBucket+"\r\n") +
		len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n") +
		len("Nats-Expected-Last-Subject-Sequence-Subject: "+clockSubject+"\r\n") + len("\r\n")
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
				Count:   &sessions,
				History: oneRecordPerKey(),
			},
			{
				What: "absence census records",
				Size: Number{
					Value:  strconv.Itoa(recordBytes(len("$KV."+KnownSessionBucket+".census.s.")+64, stateHeader, 100)),
					Source: "INFRA-8633's census (internal/census/records.go sessionKey: census.s. and the 64-hex SHA-256 of the session id; store.go put, with Nats-Expected-Stream and the last sequence of census.clock; TestCensusEncodedBounds: a state value of at most 100 bytes), in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count: &Number{
					Value:  sessions.Value,
					Source: "one census record per session known within the bucket's 30-day age, never more and never deleted (dispatch://INFRA-8633/comment/5502ec64-02a7-4931-b931-2ca80ac59659 point 1), bounded by the known sessions at ten times above",
				},
				History: oneRecordPerKey(),
			},
			{
				What: "the census clock",
				Size: Number{
					Value:  strconv.Itoa(recordBytes(len(clockSubject), kvUpdateHeader, 213)),
					Source: "INFRA-8633's census (internal/census/store.go writeClock through the bucket's update; TestCensusEncodedBounds: a clock value of at most 213 bytes), in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count:   &Number{Value: "1", Source: "internal/census/records.go: the one key census.clock"},
				History: oneRecordPerKey(),
			},
		},
		Source: "dispatch://INFRA-7052/comment/5fc7578f-7fa4-4a34-869b-5a9bef27574c: both terms, the measured known-session term and the census term at the census record's tested maximum, with the clock",
	}
}
