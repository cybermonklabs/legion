package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/legiontasks"
)

// notificationRetention is Stream's age and duplicate window, 72 hours: the dashboard's retry
// promise (contracts.DeliveryDuplicateWindow, internal/bus's streamDuplicateWindow).
const notificationRetention = 72 * time.Hour

// notificationMaxConsumers is Stream's consumer cap, internal/bus's streamMaxConsumers.
const notificationMaxConsumers = 24_000

// notificationMaxBytes is Stream's byte limit: ⌈10 × 5,497,365,664 B ÷ 0.7⌉ = 78,533,795,200 B,
// 74,895.7 MiB, so 74,896 MiB.
const notificationMaxBytes = 74_896 << 20

// spentProofRetention is DPoPProofBucket's TTL, ciphertoken.SpentProofRetention on main:
// 2 × ProofClockSkew + ProofLifespan + 1 minute, 181 seconds.
const spentProofRetention = 181 * time.Second

// spentProofMaxBytes is DPoPProofBucket's byte limit. Its input, spentProofSizing, is 510 writes a
// second at ten times, for the bucket's 181-second TTL, of the measured size of one stored proof,
// 172 B (testdata/spent-proof-size-2026-12-10.json), so the limit is ⌈510 × 181 × 172 ÷ 0.7⌉ =
// 22,681,886 B, 21.6 MiB, rounded up to 22 MiB.
const spentProofMaxBytes = 22 << 20

// spentProofSizing is DPoPProofBucket's input, which the row keeps in either class: one key for
// each request's proof, at R1's 510 writes a second at ten times, each held for the bucket's TTL.
func spentProofSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "spent proofs",
			Size: Number{
				Value:       "172",
				Source:      "Managed Prometheus, project theorem-agent-infra: KV_envoy_dpop_proofs' bytes over its messages on one server at one instant, the largest over 7 days (testdata/spent-proof-size-2026-12-10.json)",
				Query:       `max_over_time((max by (stream_name) (nats_stream_total_bytes{namespace="envoy",stream_name="KV_envoy_dpop_proofs"} / (nats_stream_total_messages{namespace="envoy",stream_name="KV_envoy_dpop_proofs"} > 0)))[7d:5m])`,
				EvaluatedAt: time.Date(2026, 12, 10, 10, 30, 55, 269_000_000, time.UTC),
			},
			Rate: &Rate{
				Number: Number{Value: "510", Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): about 510 writes a second at ten times, one for each request once INFRA-6428 removes the shared token"},
				Basis:  TenTimes,
			},
			Hold: &Number{
				Value:  strconv.FormatInt(int64(spentProofRetention/time.Second), 10),
				Source: "the bucket's TTL, ciphertoken.SpentProofRetention (spentProofRetention)",
			},
		}},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1)",
	}
}

// measureSizing is MeasureStream's input: no grant publishes on its subjects, so it holds no
// message.
func measureSizing() *Sizing {
	const none = "natsgrant.Measure: no grant publishes on envoy-measure.>, so the stream holds no message"
	return &Sizing{
		Terms:  []Term{{What: "messages", Size: Number{Value: "0", Source: none}, Count: &Number{Value: "0", Source: none}}},
		Source: "cybermonklabs/legion#6707 at a51db471, internal/streamset/streamset.go:93-96",
	}
}

// floorMaxBytes is the byte limit of a row production holds at 0 bytes: 64 MiB, since a limit of
// 0 would refuse its first write. A keyed bucket production does not hold keeps it too where its
// stated bound ÷ 0.7 is smaller, or while a number of that bound is owed;
// TestEveryNewStoreRowNamesTheSourceOfEachNumber names each owed number.
const floorMaxBytes = 64 << 20

// legionTasksSizing is legiontasks.Bucket's input: one key per claim, which the bucket keeps with
// no age and whose delete leaves a marker for good, so no finite bound on its keys is known; and
// the hold barrier.
func legionTasksSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What:    "claims' current tasks",
				Size:    Number{Owed: "INFRA-7052: a bound on a key's length. A key is a claim token, legion-<project>-<issue>-<n>-<agent>, which no code bounds in length (packages/daemon/internal/claim AgentToken); a value is at most 29 bytes, {\"task\":<uint64>} (legiontasks Value.Encode), and no build carries the daemon's writer, whose headers the record holds"},
				Count:   &Number{Owed: "INFRA-7052: a finite bound on the keys. One key per claim stays until the daemon replaces or deletes it, the bucket has no age, so a delete's marker stays for good (legiontasks Config), and no build carries the daemon's writer"},
				History: oneRecordPerKey(),
			},
			holdBarrier(legiontasks.Bucket),
		},
		Source: keyedSizingSource,
	}
}

// measureMaxBytes is MeasureStream's byte limit, #6707's measureMaxBytes: the stream stores
// nothing, and an account may require a limit.
const measureMaxBytes = 1 << 20

// notificationSubjects are Stream's subjects, as internal/bus carries them
// (bus.StreamCarriedSubjects): the notification subjects every consumer filter takes, then the
// listener's own kept, resume and takeover lanes.
func notificationSubjects() []string {
	return []string{
		"notifications.agent.>",
		"notifications.dispatch.>",
		"notifications.github.>",
		"notifications.slack.>",
		"notifications.legion.>",
		"notifications.ghostwispr.>",
		"notifications.whatsapp.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.>",
		"notifications.envoy.resume.>",
		"notifications.envoy.takeover.>",
	}
}

// rowsINFRA7052 are INFRA-7052's rows: the notification stream, and the four stores no child's
// spec names (the spent proofs, the Legion agent registry, the Legion task bucket and the
// measurement stream), which this issue owns until its architect names another owner.
func rowsINFRA7052() []Store {
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:         Stream,
				Subjects:     notificationSubjects(),
				Retention:    nats.LimitsPolicy,
				MaxConsumers: notificationMaxConsumers,
				MaxBytes:     notificationMaxBytes,
				Discard:      nats.DiscardNew,
				MaxAge:       notificationRetention,
				Storage:      nats.FileStorage,
				Replicas:     3,
				Duplicates:   notificationRetention,
			},
			Owner:     "INFRA-7052",
			Writer:    "Envoy's publishers through internal/bus: the listener's publish route, Dispatch's outbox and the Legion daemon",
			WriteRule: "one message per Nats-Msg-Id inside the 72-hour duplicate window; a message leaves only by age, and a full stream refuses a new one (discard new)",
			BackedUp:  true,
			Measured:  &MeasuredStore{Bytes: 5_497_365_664, Subjects: 149_620, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes: ⌈10 × the 7-day maximum ÷ 0.7⌉ over testdata/measured-2026-12-10.json; subjects, age, duplicate window and consumer cap from internal/bus's streamCfg",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   DPoPProofBucket,
				History:  1,
				TTL:      spentProofRetention,
				MaxBytes: spentProofMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-7052",
			Writer:    "every listener's broker auth (cmd/listener/brokerauth.go)",
			WriteRule: "a create of one key per spent proof, its jti and target URI, which expires with the bucket's TTL; the one delete gives a proof back after a 503 an edge listener answered before serving anything (proofSpend.release)",
			Measured:  &MeasuredStore{Bytes: 15_480, Subjects: 165, EvaluatedAt: measuredAt},
			Sizing:    spentProofSizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes (R1): 510 writes a second at ten times × the 181-second TTL × the measured proof size ÷ 0.7, rounded up to a MiB (Sizing)",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LegionAgentBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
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
				Replicas: 3,
			},
			Owner:     "INFRA-7052",
			Writer:    "the Legion daemon, the bucket's one writer (legiontasks)",
			WriteRule: "one key per claim holding its current task, replaced on each change",
			Source:    "cybermonklabs/legion#6707 at a51db471, legiontasks/legiontasks.go:47-49 (Config); the byte limit is Sizing's, and the 64 MiB floor while its keys have no finite bound",
			Sizing:    legionTasksSizing(),
		},
		{
			Stream: &nats.StreamConfig{
				Name:       MeasureStream,
				Subjects:   []string{"envoy-measure.>"},
				Retention:  nats.LimitsPolicy,
				MaxBytes:   measureMaxBytes,
				Discard:    nats.DiscardNew,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Duplicates: 2 * time.Minute,
			},
			Owner:     "INFRA-7052",
			Writer:    "none: no grant publishes on envoy-measure.> (natsgrant.Measure)",
			WriteRule: "stores nothing; the operator makes and raises it inside a hold",
			Source:    "cybermonklabs/legion#6707 at a51db471, internal/streamset/streamset.go:93-96, and measureMaxBytes at :50-51",
			Sizing:    measureSizing(),
		},
	}
}
