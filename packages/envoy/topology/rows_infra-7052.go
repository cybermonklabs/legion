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

// legionTasksSizing is legiontasks.Bucket's input: no code writes the bucket, so it holds no key but
// the hold barrier (keyedRowsDecision, item 3). Whoever writes it later brings its own bound.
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
			holdBarrier(legiontasks.Bucket),
		},
		Source: keyedSizingSource,
	}
}

// measureMaxBytes is MeasureStream's byte limit, #6707's measureMaxBytes: the stream stores
// nothing, and an account may require a limit.
const measureMaxBytes = 1 << 20

// ciEventsRetention is CIEventsStream's age and duplicate window, 72 hours (R11), the window its
// population counts.
const ciEventsRetention = 72 * time.Hour

// ciEventsMaxBytes is CIEventsStream's byte limit, from its population alone (ciEventsSizing):
// ⌈149,302,142,710 B ÷ 0.7⌉ = 213,288,775,300 B, 203,408.03 MiB, so 203,409 MiB,
// 213,289,795,584 B (198.64 GiB).
const ciEventsMaxBytes = 203_409 << 20

// ciEventsModelRef is the CI lane's 72-hour census model, by its exact version and digest.
const ciEventsModelRef = "dispatch://INFRA-8514/artifact/ci-census-model-b2eaf9dd549baaad79d1f768db5230aef31c1b9787ab469fde13b06243c18a6d@v1 (sha256:b2eaf9dd549baaad79d1f768db5230aef31c1b9787ab469fde13b06243c18a6d)"

// ciEventsModel is the source of every message count and byte number of ciEventsSizing: the census
// model, accepted as the stream's input, and the limits stated beside it.
const ciEventsModel = ciEventsModelRef + ", accepted as ENVOY_CI_EVENTS' input in dispatch://INFRA-7052/comment/c96cfd65-009e-4f28-b463-7c19a38f0bf9. It is a MODEL, not a measurement: its installation list is provisional, the check runs of other Apps are unknown (23,189 heads, none sampled), and it has no confidence interval"

// ciEventsSubjects is the source of ciEventsSizing's subject counts: the census model's count of
// subjects in R11's family, its repositories times its event kinds. That count is the model's
// cardinality: no setting of the stream bounds its subjects.
const ciEventsSubjects = ciEventsModelRef + "'s count of subjects in R11's family notifications.ci.<owner>.<repo>.<kind> (dispatch://INFRA-7052/spec#b-storage-ci-stream): its installations' 404 repositories (240 + 160 + 4) × its 3 event kinds (workflow_job, check_run, workflow_run) = 1,212 today, and ten times that, 12,120, at ten times (dispatch://INFRA-7052/artifact/plan-md@v130, Decision 77). It is the census model's cardinality, not a bound any setting enforces"

// ciEventsSizing is CIEventsStream's input: the CI lane's population over the stream's 72-hour
// age, every workflow_job action of every repository of the configured App with the check_run and
// workflow_run publications and the redelivery sweep's writes, at today's demand and at ten times
// it, as the census model gives it (ciEventsModel, ciEventsSubjects). Its ten-times message count
// is the duplicate-map input of the hub's memory formula, and its subject counts the
// subject-index input.
func ciEventsSizing() *Sizing {
	number := func(value string) Number { return Number{Value: value, Source: ciEventsModel} }
	subjects := func(value string) Number { return Number{Value: value, Source: ciEventsSubjects} }
	return &Sizing{
		Population: &Population{
			Window: Number{
				Value:  strconv.FormatInt(int64(ciEventsRetention/time.Second), 10),
				Source: "the stream's 72-hour age (ciEventsRetention), the window the census model " + ciEventsModelRef + " counts",
			},
			Today:    Load{Messages: number("13056535"), Bytes: number("14930214271"), Subjects: subjects("1212")},
			TenTimes: Load{Messages: number("130565347"), Bytes: number("149302142710"), Subjects: subjects("12120")},
		},
		Source: "dispatch://INFRA-7052/spec#b-storage-ci-stream (R11) over dispatch://INFRA-7052/spec#b-storage-bytes (R1): ⌈the population's bytes at ten times ÷ 0.7⌉, rounded up to a MiB",
	}
}

// retirementRequests are the retirement requests Stream carries, one token after the prefix: a
// store-service lane no session consumer takes (internal/bus's storeServiceStreamLanes), which
// the catch-up service's one durable, CatchupRetirementsDurable, reads.
const retirementRequests = "notifications.envoy.retire.*"

// notificationSubjects are Stream's subjects, as internal/bus carries them
// (bus.StreamCarriedSubjects): the notification subjects every consumer filter takes, then the
// private daemon wake lane, the listener's own kept, resume and takeover lanes, and the store
// records, the retirement requests among them.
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
		"private.*.notifications.legion.*.wake",
		"notifications.envoy.kept.>",
		"notifications.envoy.resume.>",
		"notifications.envoy.takeover.>",
		"notifications.envoy.fanout.owner.>",
		"notifications.envoy.context.>",
		"notifications.envoy.authority.>",
		"notifications.envoy.deadletter.>",
		"notifications.envoy.writer.>",
		retirementRequests,
		"notifications.envoy.agentinput.cut",
	}
}

// rowsINFRA7052 are INFRA-7052's rows: the notification stream, the four stores no child's spec
// names (the spent proofs, the Legion agent registry, the Legion task bucket and the measurement
// stream), which this issue owns until its architect names another owner, and the CI events stream.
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
			// The catch-up service's durable: a pull consumer of the retirement requests, each message
			// acknowledged by itself, on three copies, with the settings the catch-up service's spec
			// states: one request in flight at a time, a 30-second ack wait and no delivery limit, so a
			// request is handled in order and redelivered until the service acknowledges it.
			Consumers: []Consumer{{
				Config: nats.ConsumerConfig{
					Durable:       CatchupRetirementsDurable,
					AckPolicy:     nats.AckExplicitPolicy,
					FilterSubject: retirementRequests,
					AckWait:       30 * time.Second,
					MaxDeliver:    -1,
					MaxAckPending: 1,
					Replicas:      3,
				},
				Owner:  "INFRA-7053",
				Source: `dispatch://INFRA-7053/spec@v56, "Retirement by the partition owner"`,
			}},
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
			Writer:    "none: no program reads or writes task values; the listener's grant keeps reads for earlier listeners",
			WriteRule: "holds no key but the hold barrier; the row stays because #6707's declared set names the bucket, and a later writer brings its own bound",
			Source:    "cybermonklabs/legion#6707 at a51db471 declared legiontasks.Bucket with one history entry, file storage and no age limit; the byte limit is Sizing's 64 MiB floor, since no code writes the bucket (" + keyedRowsDecision + ", item 3)",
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
		{
			Stream: &nats.StreamConfig{
				Name:       CIEventsStream,
				Subjects:   []string{CIEventsSubjectPrefix + ">"},
				Retention:  nats.LimitsPolicy,
				MaxBytes:   ciEventsMaxBytes,
				Discard:    nats.DiscardNew,
				MaxAge:     ciEventsRetention,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Duplicates: ciEventsRetention,
			},
			Owner:     "INFRA-7052",
			Writer:    "INFRA-8063's CI lane: each pull request's check and workflow events, on notifications.ci.<owner>.<repository>.<kind>; no program of this repository publishes there yet",
			WriteRule: "one message per Nats-Msg-Id inside the 72-hour duplicate window; a message leaves only by age, and a full stream refuses a new CI event (discard new) and no other stream's",
			BackedUp:  true,
			Source:    "dispatch://INFRA-7052/spec#b-storage-ci-stream (R11): subjects notifications.ci.> alone, limits retention, a 72-hour age equal to its duplicate window, discard new, three file copies and a byte limit of its own, set from its population alone (Sizing)",
			Sizing:    ciEventsSizing(),
		},
	}
}
