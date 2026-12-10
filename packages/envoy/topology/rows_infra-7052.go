package topology

import (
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

// spentProofMaxBytes is DPoPProofBucket's byte limit: 510 writes a second at ten times, for the
// bucket's 181-second TTL, of the measured size of one spent proof, 15,480 B ÷ 165 keys, fill 70%:
// ⌈510 × 181 × 15,480 ÷ 165 ÷ 0.7⌉ = 12,371,938 B, 11.8 MiB, so 12 MiB.
const spentProofMaxBytes = 12 << 20

// floorMaxBytes is the byte limit of a bucket with no measured bytes: 64 MiB.
const floorMaxBytes = 64 << 20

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
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes (R1): 510 writes a second at ten times × the 181-second TTL × the measured proof size ÷ 0.7, rounded up to a MiB (spentProofMaxBytes)",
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
			Source:    "cybermonklabs/legion#6707 at a51db471, legiontasks/legiontasks.go:47-49 (Config); no production readings, so the 64 MiB floor",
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
		},
	}
}
