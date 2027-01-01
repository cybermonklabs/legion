package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/legiontasks"
)

const notificationRetention = 72 * time.Hour

const notificationMaxConsumers = 24_000

const notificationMaxBytes = 104_854 << 20

const spentProofRetention = 181 * time.Second

const spentProofMaxBytes = 31 << 20

const measureSubjects = "envoy-measure.>"

const measureMaxBytes = 1 << 20

const (
	brokerWakeCaptures = "notifications.envoy.brokerwake.>"
	noticeCaptures     = "notifications.envoy.notice.>"

	mailboxSessionCaptures = "notifications.envoy.mailbox.session.>"
)

func notificationSubjects() []string {
	return []string{
		"notifications.agent.>",
		"notifications.dispatch.>",
		"notifications.github.>",
		"notifications.slack.>",
		"notifications.legion.>",
		"private.*.notifications.legion.wake",
		"notifications.ghostwispr.>",
		"notifications.whatsapp.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.>",
		"notifications.envoy.resume.>",
		"notifications.envoy.takeover.>",
		"envoy.private.direct_send.>",
		"notifications.envoy.github_rate.>",
		"notifications.envoy.agentinput.cut",
		"notifications.envoy.deadletter.*.*",
		brokerWakeCaptures,
		noticeCaptures,
	}
}

func heldNotificationSubjects() []string {
	return []string{brokerWakeCaptures, noticeCaptures}
}

func clickHouseNotificationFilters() []string {
	return []string{
		"notifications.dispatch.>",
		"notifications.legion.*.state",
		"notifications.legion.*.worker",
		"notifications.github.>",
		"notifications.envoy.refused_message_end.>",
		"notifications.envoy.github_rate.>",
	}
}

func spentProofSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "spent proofs",
			Size: Number{
				Value:       "172",
				Source:      "Managed Prometheus, project theorem-agent-infra: KV_envoy_dpop_proofs' bytes over its messages, the largest over the day before 2026-12-24T00:00Z, as dispatch://INFRA-7052's Verification check storage-v-spent-proofs reads it: 172 B",
				Query:       `max_over_time((nats_stream_total_bytes{namespace='envoy',stream_name='KV_envoy_dpop_proofs'} / nats_stream_total_messages{namespace='envoy',stream_name='KV_envoy_dpop_proofs'})[1d:5m])`,
				EvaluatedAt: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
			},
			Rate: &Rate{
				Number: Number{Value: "510", Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): about 510 writes a second at ten times, one for each request once INFRA-6428 removes the shared token"},
				Basis:  TenTimes,
			},
			Hold: &Number{
				Value:  strconv.FormatInt(int64(spentProofRetention/time.Second), 10),
				Source: "the bucket's TTL, cmd/listener/brokerauth.go spentProofRetention: 2 × ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan + 1 minute",
			},
		}},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1)",
	}
}

func measureSizing() *Sizing {
	const none = "natsgrant.Measure: no grant publishes on envoy-measure.>, so the stream holds no message"
	return &Sizing{
		Terms:  []Term{{What: "messages", Size: Number{Value: "0", Source: none}, Count: &Number{Value: "0", Source: none}}},
		Source: none,
	}
}

func legionTasksSizing() *Sizing {
	const none = "no program reads or writes task values: legiontasks keeps only Bucket, and natsgrant.Listener keeps its reads for earlier listeners. The person retired its design (dispatch://INFRA-2811/ask/b7b7f3fb-40cc-4799-b08d-23cd0a4254da), and INFRA-8609's spec version 10 replaces it (" + keyedRowsDecision + ", item 3)"
	return &Sizing{
		Terms: []Term{
			{
				What:    "task keys",
				Size:    Number{Value: "0", Source: none},
				Count:   &Number{Value: "0", Source: none},
				History: oneRecordPerKey(),
			},
		},
		Source: keyedSizingSource,
	}
}

const (
	mailboxMaxAge        = 72 * time.Hour
	mailboxStartMaxBytes = 20_000_000_000
	mailboxCopies        = 35_000_000
	mailboxStartFraction = 10
)

func mailboxSizing() *Sizing {
	const sum = "dispatch://INFRA-7053/comment/fac743b7-a474-4146-9389-6103e84be18d"
	return &Sizing{
		Terms: []Term{
			{
				What: "session copies of the sessions that have moved, at most one session in " + strconv.Itoa(mailboxStartFraction),
				Size: Number{
					Value:  "18000/7",
					Source: sum + ": the copies of all sessions over 72 hours at ten times today's load take 90,000,000,000 B stored, and are 35 to 41 million copies; the fewest copies give the largest mean",
				},
				Count: &Number{
					Value:  strconv.Itoa(mailboxCopies / mailboxStartFraction),
					Source: "35,000,000 copies of all sessions over 72 hours at ten times today's load (" + sum + ") ÷ " + strconv.Itoa(mailboxStartFraction) + ", the upper fraction of the sessions that the starting byte limit serves",
				},
			},
		},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): the starting byte limit is at least twice the copies of one session in " + strconv.Itoa(mailboxStartFraction) + "; the limit is raised before more sessions move, and reaches 180,000,000,000 B once all have",
	}
}

func rowsINFRA7052() []Store {
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:              Stream,
				Subjects:          notificationSubjects(),
				Retention:         nats.LimitsPolicy,
				MaxConsumers:      notificationMaxConsumers,
				MaxBytes:          notificationMaxBytes,
				MaxMsgsPerSubject: -1,
				Discard:           nats.DiscardNew,
				MaxAge:            notificationRetention,
				Storage:           nats.FileStorage,
				Replicas:          Replicas,
				Duplicates:        notificationRetention,
			},
			Consumers: append([]Consumer{{
				Config: nats.ConsumerConfig{
					Durable:        ClickHouseNotificationsDurable,
					FilterSubjects: clickHouseNotificationFilters(),
					AckPolicy:      nats.AckExplicitPolicy,
					DeliverPolicy:  nats.DeliverAllPolicy,
					ReplayPolicy:   nats.ReplayInstantPolicy,
					MaxDeliver:     -1,
					MaxAckPending:  10_000,
					AckWait:        60 * time.Second,
				},
				Owner:  "LINUX-2194",
				Source: "dispatch://INFRA-7052/spec#b-storage-provisioning (R4): ClickHouse's clickhouse-notifications with the configuration internal/bus.ClickHouseDurableConfig gives it, every filter of internal/bus.ClickHouseFilters, at the stream's copies",
			}}, fanoutLogReaders()...),
			HeldSubjects: heldNotificationSubjects(),
			Reserved:     true,
			Global:       true,
			Owner:        "INFRA-7052",
			Writer:       "Envoy's publishers through internal/bus: the listener's publish route, Dispatch's outbox and the Legion daemon",
			WriteRule:    "one message per Nats-Msg-Id inside the 72-hour duplicate window; a message leaves only by age, and a full stream refuses a new one (discard new)",
			BackedUp:     true,
			Measured:     &MeasuredStore{Bytes: 5_497_365_664, Subjects: 149_620, EvaluatedAt: measuredAt},
			Source:       "dispatch://INFRA-7052/spec#b-storage-bytes: ⌈10 × the 7-day maximum ÷ 0.5⌉ over testdata/measured-2026-12-10.json; age, duplicate window and consumer cap from internal/bus's streamCfg; subjects internal/bus.StreamCarriedSubjects and the captures of dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\", the held ones only by the held streams update; max_msgs_per_subject -1, allow_atomic absent and allow_batched declared, owed to the held streams update",
		},
		{
			Stream: &nats.StreamConfig{
				Name:       MailboxStream,
				Subjects:   []string{mailboxSessionCaptures},
				Retention:  nats.LimitsPolicy,
				MaxBytes:   mailboxStartMaxBytes,
				Discard:    nats.DiscardNew,
				MaxAge:     mailboxMaxAge,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
				Duplicates: 2 * time.Minute,
				RePublish: &nats.RePublish{
					Source:      mailboxSessionCaptures,
					Destination: "envoy.live.session.>",
				},
			},
			Reserved:  true,
			Owner:     "INFRA-7052",
			Writer:    "fan-out",
			WriteRule: "one message for each session copy, each conditional on the session's last copy; a message leaves only by the 72-hour age, since the stream takes no Nats-TTL and nobody deletes one; a full stream refuses a new one (discard new)",
			BackedUp:  true,
			Sizing:    mailboxSizing(),
			Subjects: &Number{
				Value:  "85220",
				Source: "dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\": one subject for each session with a copy less than 72 hours old, also after the session ended, 8,522 today, at ten times",
			},
			Source: "dispatch://INFRA-7052/comment/eed906e2-d375-4f2a-afce-ce2c0ca62f4f: session mail alone, a 72-hour age, no per-message TTL, no denied purge, no atomic batch, no message-count or message-size limit; no copy carries a message id, so the duplicate window is the server's default, 2 minutes; the republish of the session copies to envoy.live.session.>; direct reads off",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   DPoPProofBucket,
				History:  1,
				TTL:      spentProofRetention,
				MaxBytes: spentProofMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-7052",
			Writer:    "every listener's broker auth (cmd/listener/brokerauth.go)",
			WriteRule: "a create of one key per spent proof, its jti and target URI, which expires with the bucket's TTL; the one delete gives a proof back after a 503 an edge listener answered before serving anything",
			Measured:  &MeasuredStore{Bytes: 15_480, Subjects: 165, EvaluatedAt: measuredAt},
			Sizing:    spentProofSizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes (R1): 510 writes a second at ten times × the 181-second TTL × the measured proof size ÷ 0.5, rounded up to a MiB (Sizing); the TTL is cmd/listener/brokerauth.go spentProofRetention",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LegionAgentBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-7052",
			Writer:    "no program of this repository (register P-envoy-51); internal/legionagents reads it",
			WriteRule: "each Legion session under session.<id>, and the same entry under issue.<ISSUE>.<id> and role.<role_token>.<id>, never deleted",
			Measured:  &MeasuredStore{Bytes: 0, Subjects: 0, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes: no measured bytes, so the 64 MiB floor",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   legiontasks.Bucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-7052",
			Writer:    "none: no program reads or writes task values; the listener's grant keeps reads for earlier listeners",
			WriteRule: "holds no key; a later writer brings its own bound",
			Source:    "one history entry, file storage and no age limit; the byte limit is Sizing's 64 MiB floor, since no code writes the bucket (" + keyedRowsDecision + ", item 3)",
			Sizing:    legionTasksSizing(),
		},
		{
			Stream: &nats.StreamConfig{
				Name:       MeasureStream,
				Subjects:   []string{measureSubjects},
				Retention:  nats.LimitsPolicy,
				MaxBytes:   measureMaxBytes,
				Discard:    nats.DiscardNew,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
				Duplicates: 2 * time.Minute,
			},
			Global:    true,
			Owner:     "INFRA-7052",
			Writer:    "none: no grant publishes on envoy-measure.> (natsgrant.Measure)",
			WriteRule: "stores nothing",
			Source:    "natsgrant.Measure: no grant publishes on envoy-measure.>, so the stream holds no message and its byte limit is a bound alone (measureMaxBytes)",
			Sizing:    measureSizing(),
		},
	}
}
