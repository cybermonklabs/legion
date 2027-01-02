package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

// The listeners' notices to Dispatch of the kept role copies they ended unread. ENVOY_KEPT_NOTICES
// holds two families, each read by its own durable whose filter is that family's subject alone, so
// neither durable receives the other's notices:
//
//   - the kept notices of dispatch://INFRA-3663 (KeptNoticesSubjects): an expiry notice names one
//     copy whose keep ended, a given-up notice a stretch of a role's kept lane a drain gave up with
//     no evidence that it holds no copy. Their durable is KeptNoticesDurable.
//   - the marked expiry notices of dispatch://INFRA-9487 (MarkedExpirySubject): the expiry of a copy
//     a listener parked for the role's next ordinary holder, which Dispatch records as that copy's
//     debt. Their durable is MarkedExpiryDurable, which Dispatch acknowledges once the debt commits.
//
// Dispatch reads them through the durables alone, never by subject. The stream keeps a notice at
// most 72 hours (MaxAge), acknowledged or not: an acknowledgement does not remove a notice, its age
// does, so a notice no durable takes within 72 hours is lost. While the stream is full it refuses a
// new notice (DiscardNew); the listener keeps the copy and tries the notice again on a later walk,
// after a pause.
const (
	KeptNoticesStream        = "ENVOY_KEPT_NOTICES"
	KeptNoticesSubjectPrefix = "envoy.kept.notices."
	KeptNoticesSubjects      = KeptNoticesSubjectPrefix + ">"
	KeptNoticesDurable       = "dispatch-kept-notices"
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
//     nothing and the lane's next walk retries it. Three listeners run the sweep, each with its
//     own bucket: every listener but an edge runs it, and the deployment runs one hub session
//     listener, one webhook listener and one listener beside Dispatch (cybermonklabs/legion#13421).
//     3 × 2,000 × 73 = 438,000.
//   - at most 396 marked expiry notices, a modelled upper bound: a listener stores a marked notice
//     in place of an expiry notice (bus.Client.PublishKeptCopyExpiry), for a copy it parked for the
//     role's next ordinary holder, so the marked notices of 72 hours are at most the expiry notices
//     of those hours, the 396 of the read above. No released listener writes a marked notice yet.
//   - an expiry or given-up notice stored as at most 835 bytes, the size cybermonklabs/legion#13421's
//     internal/bus TestTheLargestKeptNoticeTakesItsRowsSize measured at f3420a82, and a marked notice
//     as at most MarkedExpiryLargestBytes: internal/bus TestTheLargestMarkedNoticeTakesItsRowsSize
//     stores, through the bus's own publish, a marked notice with a 64-character role, a
//     136-character dedupe key (publish. and a 128-character idempotency key), 20-digit sequences, a
//     36-character event id, the 32-character id the bus gives the notification stream as its
//     source_stream_id, and the message id envoy.marked-expiry.v1.<stream id>.envoy.kept-expired.<role>.<sequence>
//     with its expected-stream header, in nats-server's file store record.
//
// The limits are the limits dispatch://INFRA-7052/spec gives ENVOY_KEPT_NOTICES for the kept
// notices of dispatch://INFRA-3663 at its line 361, 8,767,920 messages and 8,767,920 × 835 =
// 7,321,213,200 bytes, raised by the load of the marked notices, as that line asks: ten times the
// marked input is half of the marked part of each limit, each marked notice at
// MarkedExpiryLargestBytes. 8,767,920 is 2 × 10 × 438,396, the form cybermonklabs/legion#13421's
// row gives at f3420a82 (396 expiry notices and 438,000 given-up notices). Each message of the base
// is KeptNoticeLargestBytes, 835 bytes: the spec's 798 is older, and
// dispatch://INFRA-9487/comment/30b3108b-b960-450b-a7bc-c889c402d614 corrects it to 835.
const (
	keptNoticesSpecMaxMsgs   = 8_767_920
	keptNoticesSpecMaxBytes  = keptNoticesSpecMaxMsgs * KeptNoticeLargestBytes
	markedExpiryNotices      = 396
	KeptNoticeLargestBytes   = 835
	MarkedExpiryLargestBytes = 884
	markedExpiryMaxMsgs      = 2 * 10 * markedExpiryNotices
	markedExpiryMaxBytes     = markedExpiryMaxMsgs * MarkedExpiryLargestBytes
	keptNoticesMaxMsgs       = keptNoticesSpecMaxMsgs + markedExpiryMaxMsgs
	keptNoticesMaxBytes      = keptNoticesSpecMaxBytes + markedExpiryMaxBytes
	keptNoticesAge           = 72 * time.Hour
)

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
				Durable:       MarkedExpiryDurable,
				FilterSubject: MarkedExpirySubject,
				AckPolicy:     nats.AckExplicitPolicy,
				AckWait:       2 * time.Minute,
				MaxDeliver:    -1,
			},
			Owner:  "dispatch://INFRA-9487",
			Source: "internal/dispatch/outbox, readMarkedExpiries: acknowledged once the parked copy's debt commits in the holder transaction",
		}},
		Owner:  "dispatch://INFRA-3663",
		Source: "the listeners' kept notices to Dispatch (dispatch://INFRA-3663) and their marked expiry notices (dispatch://INFRA-9487); the limits are keptNoticesLimit's",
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
				Size: Reading{Value: "835", Source: FromModel, Query: "internal/bus TestTheLargestKeptNoticeTakesItsRowsSize: the base counts each kept notice at 835 bytes, the largest, though a given-up notice's own record is 792 bytes"},
				Rate: Reading{
					Value:       "at most 438,000 in 72 h",
					Source:      FromModel,
					Query:       "3 listeners × 2,000 an hour (topology.KeptGivenUpPerHour) × 73 hours' tokens in any 72 hours (the sizing comment above keptNoticesSpecMaxMsgs); 0 stored, $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS {\"subjects_filter\":\"notifications.envoy.kept.given-up.>\"}",
					EvaluatedAt: readAt,
				},
			},
			{
				Kind: "marked expiry notices",
				Size: Reading{Value: "884", Source: FromModel, Query: "internal/bus TestTheLargestMarkedNoticeTakesItsRowsSize"},
				Rate: Reading{
					Value:       "at most 396 in 72 h",
					Source:      FromModel,
					Query:       "a marked notice stands in place of an expiry notice, so at most the 396 expiry notices of 72 h, $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS {\"subjects_filter\":\"notifications.envoy.kept.expired.>\"} (the sizing comment above keptNoticesSpecMaxMsgs)",
					EvaluatedAt: readAt,
				},
			},
		},
		Multiplier: 10,
		Budget:     keptNoticesAge,
		Fill:       0.5,
		Source:     "dispatch://INFRA-7052/spec line 361: the kept notices' limits, 8,767,920 messages and 8,767,920 × 835 = 7,321,213,200 bytes (dispatch://INFRA-9487/comment/30b3108b-b960-450b-a7bc-c889c402d614 corrects the spec's 798 to 835), raised by the marked notices' load, ten times their input at most half of their part",
	}
}
