package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// knownSessionRetention is KnownSessionBucket's TTL, a known session's 30-day record
// (internal/bus.KnownSessionBucketMaxAge).
const knownSessionRetention = 30 * 24 * time.Hour

// MailboxFixedSettings declares ENVOY_MAILBOXES without capacity. It is not a row of Declared or
// DeclaredFor: its owner must supply capacity before adding a row derived from this value.
// Each call returns independently mutable settings.
func MailboxFixedSettings() Store {
	return Store{
		Stream: &nats.StreamConfig{
			Name:        "ENVOY_MAILBOXES",
			Subjects:    []string{"notifications.envoy.mailbox.>"},
			Retention:   nats.LimitsPolicy,
			Discard:     nats.DiscardNew,
			Storage:     nats.FileStorage,
			Replicas:    3,
			Duplicates:  72 * time.Hour,
			AllowMsgTTL: true,
			DenyPurge:   true,
			RePublish: &nats.RePublish{
				Source:      "notifications.envoy.mailbox.session.>",
				Destination: "envoy.live.session.>",
			},
		},
		AllowAtomic: true,
		Owner:       "INFRA-7053",
		Writer:      "native fan-out and role-mail services",
		WriteRule:   "session and role mailbox copies and writer fences; Nats-TTL controls expiry, the role service deletes settled or compacted role copies and old writer-fence versions, and fan-out deletes older mailbox-fence versions",
		BackedUp:    true,
		Source:      "dispatch://INFRA-7053/spec v39 (Shared identities/subjects, Fan-out storage and recovery, Role mail); dispatch://INFRA-7052/artifact/plan-md@v129 Decision 76; duplicate window, direct reads, purge and backup from dispatch://INFRA-7053/comment/1b2b81a3-51de-4b23-91b5-35a44c74c8a8",
	}
}

// TransfersFixedSettings declares envoy_transfers without byte or value-size capacity. It stays
// outside Declared and DeclaredFor until its owner supplies capacity in a row derived from it.
// Its state has no age and keeps one version of each key, and the bucket takes atomic batch
// publishes (AllowAtomic) and per-message TTLs (AllowMsgTTL), which Config renders for a bucket.
// Each call returns independently mutable settings.
func TransfersFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:   "envoy_transfers",
			History:  1,
			Storage:  nats.FileStorage,
			Replicas: 3,
		},
		AllowAtomic: true,
		AllowMsgTTL: true,
		Owner:       "INFRA-7053",
		Writer:      "the session move tool",
		WriteRule:   "one key per moved session holding its transfer state, with no age limit",
		BackedUp:    true,
		Source:      "dispatch://INFRA-7053/spec v39 (Cohorts and rollback); dispatch://INFRA-7052/artifact/plan-md@v129 Decision 76; backup from dispatch://INFRA-7053/comment/1b2b81a3-51de-4b23-91b5-35a44c74c8a8; atomic publication and message TTLs from dispatch://INFRA-7052/artifact/plan-md@v136 Decision 88",
	}
}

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
				MaxBytes: 32 << 20, // the larger of ⌈10 × 2,052,652 B ÷ 0.7⌉ (28 MiB) and ⌈sessionRegistrySizing ÷ 0.7⌉ (32 MiB)
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session)",
			WriteRule: "one key per live session id holding its registration, expiring with the deployment's session age (Inputs.SessionMaxAge)",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 2_052_652, Subjects: 3_155, EvaluatedAt: measuredAt},
			Sizing:    sessionRegistrySizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is the input --session-max-age, 2 hours when unset; INFRA-8633's census adds admission_token and written_at to each record",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   KnownSessionBucket,
				History:  1,
				TTL:      knownSessionRetention,
				MaxBytes: 626 << 20, // the larger of ⌈10 × 15,202,377 B ÷ 0.7⌉ (208 MiB) and ⌈knownSessionSizing ÷ 0.7⌉ (626 MiB)
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7053",
			Writer:    "every listener (internal/session), and the absence census of INFRA-8633 in the listeners that enable it (internal/census)",
			WriteRule: "one key per session id that registered in the last 30 days, and the census's census.clock and one census.s.<SHA-256 hex> key per known session, each expiring with the bucket's TTL; no census key is deleted",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 15_202_377, Subjects: 35_413, EvaluatedAt: measuredAt},
			Sizing:    knownSessionSizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes over testdata/measured-2026-12-10.json; the age is internal/bus.KnownSessionBucketMaxAge; the census term is dispatch://INFRA-8633/comment/b836f6d4-c52a-4bfc-8924-b173e5687019 point 5",
		},
	}
}

// sessionRegistrySizing is SessionBucket's input: its measured registration records at ten times,
// each grown by the two fields INFRA-8633's absence census adds to every registry write. A held
// row takes the larger of its measured ten times and this input.
func sessionRegistrySizing() *Sizing {
	growth := len(`,"admission_token":""`) + 32 + len(`,"written_at":`) + 19
	return &Sizing{
		Terms: []Term{
			{
				What: "measured session-registration population",
				Size: Number{
					Value:       "2052652",
					Source:      "testdata/measured-2026-12-10.json: the entire bucket's 7-day maximum stored bytes, not an average record size",
					Query:       `max by (stream_name) (max_over_time(nats_stream_total_bytes{namespace="envoy"}[7d:1h]))`,
					EvaluatedAt: measuredAt,
				},
				Count:   &Number{Value: "10", Source: "INFRA-7052 storage-bytes: ten times the measured population"},
				History: oneRecordPerKey(),
			},
			{
				What: "census fields added to session registrations",
				Size: Number{
					Value:  strconv.Itoa(growth),
					Source: "internal/session SessionEntry and TestTheCensusFieldsAtTheirLargestGrowAnEncodedRegistrationByEightySixBytes: admission_token adds 53 JSON bytes and written_at adds 33 at their maximum emitted lengths",
				},
				Count: &Number{
					Value:       "31550",
					Source:      "testdata/measured-2026-12-10.json: ten times KV_envoy_sessions' 7-day maximum of 3,155 subjects",
					Query:       `max by (stream_name) (max_over_time(nats_stream_subject_count{namespace="envoy"}[7d]))`,
					EvaluatedAt: subjectsReadAt,
				},
				History: oneRecordPerKey(),
			},
		},
		Source: "dispatch://INFRA-7052/comment/5fc7578f-7fa4-4a34-869b-5a9bef27574c: INFRA-8633's census changes this row's records, so the row states its measured records and the census's growth together",
	}
}

// knownSessionSizing also counts census rows that outlive their known-session records: a row
// written during its record's lifetime can remain for another bucket age.
func knownSessionSizing() *Sizing {
	// The census sends Nats-Expected-Stream, and Nats-Expected-Last-Subject-Sequence with its
	// subject, the clock key, on every state write (jetstream.WithExpectStream and
	// WithExpectLastSequenceForSubject in nats.go v1.55.0's applyPublishHeaders).
	clockSubject := "$KV." + KnownSessionBucket + ".census.clock"
	stateHeader := len("NATS/1.0\r\n") + len("Nats-Expected-Stream: KV_"+KnownSessionBucket+"\r\n") +
		len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n") +
		len("Nats-Expected-Last-Subject-Sequence-Subject: "+clockSubject+"\r\n") + len("\r\n")
	return &Sizing{
		Terms: []Term{
			{
				What: "measured known-session population",
				Size: Number{
					Value:       "15202377",
					Source:      "testdata/measured-2026-12-10.json: the entire bucket's 7-day maximum stored bytes, not an average record size",
					Query:       `max by (stream_name) (max_over_time(nats_stream_total_bytes{namespace="envoy"}[7d:1h]))`,
					EvaluatedAt: measuredAt,
				},
				Count:   &Number{Value: "10", Source: "INFRA-7052 storage-bytes: ten times the measured population"},
				History: oneRecordPerKey(),
			},
			{
				What: "absence census records",
				Size: Number{
					Value:  strconv.Itoa(recordBytes(len("$KV."+KnownSessionBucket+".census.s.")+64, stateHeader, 100)),
					Source: "INFRA-8633's census (internal/census/records.go sessionKey: census.s. and the 64-hex SHA-256 of the session id; store.go put; TestCensusEncodedBounds: a state value of at most 100 bytes), in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count: &Number{
					Value:       "708260",
					Source:      "2 × 10 × 35,413 subjects from testdata/measured-2026-12-10.json, read before any census key existed: census rows at T are at most K(T − 30d) + K(T), where K counts known-session records, chunk keys and delete markers but no census key (dispatch://INFRA-8633/comment/df211b71-456a-486e-89f5-caffb26a8a28). The census writes or refreshes a row only for a session that internal/session KnownSessions.EachKnown yields, which applies the same KnownSessionRetention cutoff as KnownSessions.Get, so no row follows a record the bucket aged out. The factor 2 bounds the retained union, not just the current known population; future readings must exclude census. keys",
					Query:       `max by (stream_name) (max_over_time(nats_stream_subject_count{namespace="envoy"}[7d]))`,
					EvaluatedAt: subjectsReadAt,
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
		Source: "dispatch://INFRA-7052/comment/5fc7578f-7fa4-4a34-869b-5a9bef27574c: the measured known-session term, and the census term at the census record's tested maximum for twice the ten-times known-session subjects (dispatch://INFRA-8633/comment/df211b71-456a-486e-89f5-caffb26a8a28), with the clock",
	}
}
