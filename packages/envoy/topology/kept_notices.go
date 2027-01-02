package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

// The listeners' notices to Dispatch of the kept role copies they ended unread: an expiry notice
// names one copy whose keep ended, a given-up notice a stretch of a role's kept lane a drain gave
// up with no evidence that it holds no copy (below the read floor, below the sweep's base, or a
// named copy the stream no longer holds). Dispatch reads them through its durable alone, never by
// subject, so a read of a rare notice walks no block of ENVOY_NOTIFICATIONS. The row, its durable,
// its sizing input (keptNoticesLimit) and the grants (natsgrant's keptNoticesPublish and
// keptNoticesDurable) retire together.
//
// The row stores a second subject, MarkedExpirySubject, for Dispatch's marked role expiries
// (dispatch://INFRA-9487 keeps them here, not in a stream of their own), so the one row declares
// the stream either change finds on the hub. Dispatch's durable keeps its filter, the notices' own
// subjects: it reads no marked expiry.
const (
	KeptNoticesStream        = "ENVOY_KEPT_NOTICES"
	KeptNoticesSubjectPrefix = "envoy.kept.notices."
	KeptNoticesSubjects      = KeptNoticesSubjectPrefix + ">"
	KeptNoticesDurable       = "dispatch-kept-notices"
	MarkedExpirySubject      = "envoy.dispatch.marked-expiry.v1"
)

// KeptGivenUpPerHour is the most given-up notices one listener stores in an hour: cmd/listener's
// budget meters its give-ups by it, and the row's given-up input is sized from it.
const KeptGivenUpPerHour = 2_000

// The sizing input, the notices the listeners store in 72 hours, the stream's age:
//
//   - 396 expiry notices, on 141 subjects: $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS with
//     subjects_filter notifications.envoy.kept.expired.>, from a legion-namespace pod as user
//     service with its jsread token and the inbox prefix _INBOX_legion_jsread, read
//     2026-12-25T05:37:21.459Z to 05:37:21.481Z; the stream's max_age is 72 h and its first and
//     last messages were stored 2026-12-22T05:37:21Z and 2026-12-25T05:37:21Z, so the counts are
//     the whole 72 hours. The same read found 0 given-up notices (notifications.envoy.kept.given-up.>),
//     which no released listener writes yet, and, as its control, 13,654 messages on 3,641 subjects
//     under notifications.envoy.kept.>: 8,839 on 1,747 cursor subjects, 396 on the 141 expiry
//     subjects and 4,419 copies on 1,753 default-lane subjects.
//   - at most 438,000 given-up notices: each listener stores at most 2,000 an hour
//     (KeptGivenUpPerHour), from a token bucket that holds none at the listener's start
//     and at most an hour's, so at most 73 hours' worth in any 72 hours; a give-up past it stores
//     nothing and the lane's next walk retries it. A seed of the sweep, a raise of its base or a new
//     stream gives up at most one stretch per lane whose cursor lies below the base, 1,753 lanes
//     above, and a copy is given up at most once, below the floor or as a named copy the stream no
//     longer holds, about 61 copies an hour above, so an hour's tokens hold a seed. Three listeners
//     run the sweep, each with its own bucket: every listener but an edge runs it, and the
//     deployment runs one hub session listener (packages/envoy/infra/gcp/clusteredhub_listener.go:128,
//     Replicas 1), one webhook listener and
//     one listener beside Dispatch (theorem-labs/agent-infra at 71d1b9a2: envoy-cluster/listener.go:87
//     and dispatch/appdeployment.go:24, each listenerReplicas = 1; envoy-cluster/Pulumi.prod.yaml:136-159,
//     hubHosts, lists the other two listeners as edges). 3 × 2,000 × 73 = 438,000.
//   - each stored as at most 835 bytes. No notice can be read without a read by subject, so the
//     size is the bus encoder's (internal/bus, TestTheLargestKeptNoticeTakesItsRowsSize) for an
//     expiry notice of a delivery's copy with a 64-character role, a 136-character dedupe key
//     (publish. and a 128-character idempotency key), 20-digit sequences and a 36-character event
//     id, its subject, message id (which names the event) and expected-stream header, in nats-server's file store record; the largest given-up
//     notice, with the longest reason (below_floor), is 792 bytes.
//
// Ten times the input is half of each limit.
const (
	keptNoticeExpiries     = 396
	keptNoticeListeners    = 3
	keptNoticesInput       = keptNoticeExpiries + keptNoticeListeners*KeptGivenUpPerHour*73
	KeptNoticeLargestBytes = 835
	keptNoticesMaxMsgs     = 2 * 10 * keptNoticesInput
	keptNoticesMaxBytes    = keptNoticesMaxMsgs * KeptNoticeLargestBytes
	keptNoticesAge         = 72 * time.Hour
)

// KeptNoticesDurableConfig is Dispatch's durable as the row declares it, which Dispatch creates
// when the hub holds the stream without it.
func KeptNoticesDurableConfig() nats.ConsumerConfig {
	return keptNotices().Consumers[0].Config
}

func keptNotices() Store {
	return Store{
		Stream: &nats.StreamConfig{
			Name:       KeptNoticesStream,
			Subjects:   []string{KeptNoticesSubjects, MarkedExpirySubject},
			Retention:  nats.LimitsPolicy,
			Storage:    nats.FileStorage,
			Replicas:   3,
			Discard:    nats.DiscardNew,
			MaxAge:     keptNoticesAge,
			MaxMsgs:    keptNoticesMaxMsgs,
			MaxBytes:   keptNoticesMaxBytes,
			DenyDelete: true,
			Duplicates: keptNoticesAge,
		},
		Consumers: []Consumer{{
			Config: nats.ConsumerConfig{
				Durable:       KeptNoticesDurable,
				FilterSubject: KeptNoticesSubjects,
				AckPolicy:     nats.AckExplicitPolicy,
				DeliverPolicy: nats.DeliverAllPolicy,
				ReplayPolicy:  nats.ReplayInstantPolicy,
				MaxDeliver:    -1,
				MaxAckPending: 1000,
				AckWait:       2 * time.Minute,
			},
			Source: "dispatch://INFRA-3663; internal/dispatch/outbox, takeKeptNotices: acked once the notice's holder transaction commits",
		}},
		Source: "dispatch://INFRA-3663; the listeners' kept notices to Dispatch; the limits are keptNoticesLimit's",
		Limit:  keptNoticesLimit(),
	}
}

func keptNoticesLimit() *ByteLimit {
	readAt := time.Date(2026, 12, 25, 5, 37, 21, 459_000_000, time.UTC)
	return &ByteLimit{
		Loads: []Load{
			{
				Kind: "expiry notices",
				Size: Reading{Value: "835", Source: FromModel, Query: "internal/bus TestTheLargestKeptNoticeTakesItsRowsSize"},
				Rate: Reading{
					Value:       "396 in 72 h",
					Source:      "the hub's JetStream API, read with the jsread grant",
					Query:       "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS {\"subjects_filter\":\"notifications.envoy.kept.expired.>\"}",
					EvaluatedAt: readAt,
				},
			},
			{
				Kind: "given-up notices",
				Size: Reading{Value: "792", Source: FromModel, Query: "internal/bus TestTheLargestKeptNoticeTakesItsRowsSize"},
				Rate: Reading{
					Value:       "at most 438,000 in 72 h",
					Source:      FromModel,
					Query:       "3 listeners × 2,000 an hour (topology.KeptGivenUpPerHour) × 73 hours' tokens in any 72 hours (the comment above keptNoticesInput); 0 stored, $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS {\"subjects_filter\":\"notifications.envoy.kept.given-up.>\"}",
					EvaluatedAt: readAt,
				},
			},
		},
		Multiplier: 10,
		Budget:     keptNoticesAge,
		Fill:       0.5,
		Source:     "dispatch://INFRA-7052's storage conditions for ENVOY_KEPT_NOTICES: ten times the input at most half of each limit",
	}
}
