package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The two stores of dispatch://INFRA-9487. Their limits are the ones INFRA-7052's architect gives in
// infra9487Limits: each row's byte limit is that record's (Bound), and each row states what each
// server's memory is counted from, its subjects and its message ids. Neither stream takes atomic
// batches.
const infra9487Limits = "dispatch://INFRA-9487/comment/30b3108b-b960-450b-a7bc-c889c402d614"

const (
	// ControllerFeedReceiptsStream holds a receipt after the controller's host writes a feed.
	ControllerFeedReceiptsStream = "ENVOY_CONTROLLER_FEED_RECEIPTS"
	// ControllerFeedReceiptPrefix begins the subjects keyed by each accepted feed.
	ControllerFeedReceiptPrefix = "envoy.controller-feed.receipt."
	// ControllerFeedReceiptSubjects is the receipt stream's full subject family.
	ControllerFeedReceiptSubjects = ControllerFeedReceiptPrefix + ">"
	// KeptNoticesStream holds the listeners' notices to Dispatch of the kept role copies they ended
	// unread: the kept notices of dispatch://INFRA-3663 (KeptNoticesSubjects) and the marked expiry
	// notices of dispatch://INFRA-9487 (MarkedExpirySubject).
	KeptNoticesStream        = "ENVOY_KEPT_NOTICES"
	KeptNoticesSubjectPrefix = "envoy.kept.notices."
	KeptNoticesSubjects      = KeptNoticesSubjectPrefix + ">"
	KeptNoticesDurable       = "dispatch-kept-notices"
	// MarkedExpirySubject is a listener's marked expiry notice of a parked role copy, a second
	// subject of KeptNoticesStream outside the ordinary notification stream.
	MarkedExpirySubject = "envoy.dispatch.marked-expiry.v1"
	// MarkedExpiryDurable is the sole consumer of marked expiry notices, on KeptNoticesStream.
	MarkedExpiryDurable = "dispatch-marked-expiries"
)

// The receipts: at most 2 receipts (a feed's exact representation and its canonical manifest) for
// each of at most 5,000 controller feeds in 72 hours, the larger of a floor of 5,000 and the 2,950
// feeds of Dispatch's event log from 2026-12-29T20:47:20Z to 2027-01-01T20:47:20Z; ten times that is
// half of the limit, so the limit holds 2 × 10 × 5,000 × 2 = 200,000 receipts, each on a subject of
// its own, each stored as at most 651 bytes (nats-server v2.15.4's file store record of a 163-byte
// subject, 106 bytes of headers and a 348-byte body).
const (
	controllerFeedReceiptFeeds        = 5_000
	controllerFeedReceiptsPerFeed     = 2
	ControllerFeedReceiptLargestBytes = 651
	controllerFeedReceiptSubjects     = 2 * 10 * controllerFeedReceiptFeeds * controllerFeedReceiptsPerFeed
	controllerFeedReceiptsMaxBytes    = controllerFeedReceiptSubjects * ControllerFeedReceiptLargestBytes
)

// The kept notices: dispatch://INFRA-7052/spec line 361 gives the kept notices of
// dispatch://INFRA-3663 8,767,920 messages, 2 × 10 × 438,396 (396 expiry notices of 72 hours and at
// most 438,000 given-up notices, cybermonklabs/legion#13421 at f3420a82), each at most 835 bytes
// (KeptNoticeLargestBytes; infra9487Limits corrects the spec's 798); the marked notices add
// 2 × 10 × 396 = 7,920 messages, each at most 884 bytes (MarkedExpiryLargestBytes), since a listener
// stores a marked notice in place of an expiry notice.
const (
	keptNoticesSpecMaxMsgs   = 8_767_920
	KeptNoticeLargestBytes   = 835
	markedExpiryNotices      = 396
	MarkedExpiryLargestBytes = 884
	markedExpiryMaxMsgs      = 2 * 10 * markedExpiryNotices
	keptNoticesMaxMsgs       = keptNoticesSpecMaxMsgs + markedExpiryMaxMsgs
	keptNoticesMaxBytes      = keptNoticesSpecMaxMsgs*KeptNoticeLargestBytes + markedExpiryMaxMsgs*MarkedExpiryLargestBytes
	keptNoticesAge           = 72 * time.Hour
	// keptNoticeIDs is the notices with a message id that the stream stores in 72 hours at ten times:
	// every expiry, given-up and marked notice carries one.
	keptNoticeIDs = 10 * (396 + 438_000 + markedExpiryNotices)
)

func rowsINFRA9487() []Store {
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:              ControllerFeedReceiptsStream,
				Subjects:          []string{ControllerFeedReceiptSubjects},
				Retention:         nats.LimitsPolicy,
				Storage:           nats.FileStorage,
				Replicas:          Replicas,
				Discard:           nats.DiscardNew,
				MaxAge:            contracts.DeliveryDuplicateWindow,
				MaxMsgsPerSubject: 1,
				MaxBytes:          controllerFeedReceiptsMaxBytes,
			},
			Writer:    "the listeners' controller feed intake (internal/bus, controller_feed_receipt.go): a receipt once a feed's representation or canonical manifest is accepted",
			WriteRule: "one message per receipt on envoy.controller-feed.receipt.<role>.<event id>.<issued>.<digest>, written only where its subject holds none (Nats-Expected-Last-Subject-Sequence 0) and with no message id; a message leaves by its 72-hour age, and a full stream refuses a new one (discard new)",
			Source:    infra9487Limits + ": 130,200,000 B, 200,000 receipts of at most 651 B",
			Bound:     infra9487Limits,
			Subjects: &Number{
				Value:  strconv.Itoa(controllerFeedReceiptSubjects),
				Source: infra9487Limits + ": one subject for each receipt, 2 × 10 × 5,000 × 2",
			},
		},
		{
			Stream: &nats.StreamConfig{
				Name:       KeptNoticesStream,
				Subjects:   []string{KeptNoticesSubjects, MarkedExpirySubject},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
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
				Source: "internal/dispatch/outbox, readMarkedExpiries: acknowledged once the parked copy's debt commits in the holder transaction",
			}},
			Writer:    "the listeners (cmd/listener): the kept notices of dispatch://INFRA-3663 on envoy.kept.notices.>, and a marked expiry notice on envoy.dispatch.marked-expiry.v1 in place of an expiry notice for a copy parked for the role's next ordinary holder (internal/bus, PublishKeptCopyExpiry); no Dispatch program writes it",
			WriteRule: "one message per notice, each with its message id inside the 72-hour duplicate window; a message leaves only by its 72-hour age, acknowledged or not, deletes are refused, and a full stream refuses a new one (discard new)",
			Source:    infra9487Limits + ": 8,775,840 messages and 8,767,920 × 835 + 7,920 × 884 = 7,328,214,480 B",
			Bound:     infra9487Limits,
			MessageIDs: &MessageIDs{
				Messages: Number{
					Value:  strconv.Itoa(keptNoticeIDs),
					Source: "ten times the 396 expiry, at most 438,000 given-up and at most 396 marked notices of 72 hours (" + infra9487Limits + "), each with a message id",
				},
				Share: Number{Value: "1", Source: "the duplicate window is the stream's age, 72 hours, so it holds all of them"},
				// The id is internal/bus's storageID: envoy.storage.v1. and a 64-character HMAC, or, with
				// no key, the longer logical id; either is longer than 36 characters.
				Characters: 81,
			},
		},
	}
}
