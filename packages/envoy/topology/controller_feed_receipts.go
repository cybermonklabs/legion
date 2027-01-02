package topology

import (
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The sizing input of ControllerFeedReceiptsStream, the receipts stored in its age
// (contracts.DeliveryDuplicateWindow, 72 hours):
//
//   - at most 5,000 controller feeds in 72 hours: the larger of a floor of 5,000 and the 2,950
//     feeds measured. The measure reads Dispatch's event log (GET /api/v1/events/log, through
//     dispatch api) from 2026-12-29T20:47:20Z to 2027-01-01T20:47:20Z, with the person-scope
//     credential of session 01a2a555-3eaf-769d-8f88-1d14f669b454 for sami@theorem.dev, which
//     sees 30 projects; the read ended 2027-01-01T22:11:49Z. A feed comes from a new issue
//     (issue_create.go), a closed issue (issue_patch.go), a write that moves an issue's own or
//     resolved level (api/core/controller_feed.go, addLevel), a write that moves which issues
//     serve a priority (addMembership), or a priority's title, rank or deletion
//     (api/priorities.go), and a write feeds each project it touches once (queueControllerFeed).
//     So the measure counts as one feed each the 251 issue.created and 365 issue.closed events
//     and the 324 issue.updated events whose changed names priority, resolved_priority or
//     priority_from, and as one feed for each of the 30 projects the 40 issue.updated events
//     whose changed names parent or advances and the 27 priority events: an upper bound for the
//     projects the credential sees. The log leaves out the events of a project hidden from the
//     credential, so for all projects the count is a lower bound. The floor is for those hidden
//     projects: it is 1.7 times the measured feeds, and the limit holds ten times the floor at
//     half fill, 100,000 feeds, 33.9 times the measured feeds. The projects hidden from the
//     credential would have to write 32.9 times the feeds of the 30 it sees before the stream
//     refuses a receipt.
//   - at most 2 receipts for each feed: a feed's exact representation and its canonical manifest
//     each take one (internal/bus ControllerFeedReceiptIDs).
//   - each stored as at most 651 bytes in nats-server's file store record (22 + subject + 4 +
//     headers + body + 8, nats-server v2.15.4 server/filestore.go fileStoreMsgSizeRaw): a 163-byte
//     subject, envoy.controller-feed.receipt. (30) with a 28-byte role (legion-, a 10-character
//     project key, contracts.ProjectKeyPattern, and -controller), two 19-digit integers (the event
//     id and its issue time) and a 64-character digest, with their 3 dots; 106 bytes of headers
//     (NATS/1.0, Nats-Expected-Stream with this stream's name and
//     Nats-Expected-Last-Subject-Sequence 0); and a body of at most 348 bytes, the JSON of a
//     253-byte recipient (native.LegacySessionIDMaxBytes), a 32-character stream id
//     (internal/id.New) and a 20-digit sequence.
//
// Ten times the input is half of the limit. Each receipt has a subject of its own and the stream
// keeps one message a subject, so the stream is sized for 2 × 10 × 5,000 × 2 = 200,000 subjects of
// 651 B (controllerFeedReceiptSubjects), one receipt each: each server's memory is counted from them.
const (
	controllerFeedReceiptMeasuredFeeds = 2950
	controllerFeedReceiptFloorFeeds    = 5000
	controllerFeedReceiptFeeds         = max(controllerFeedReceiptMeasuredFeeds, controllerFeedReceiptFloorFeeds)
	controllerFeedReceiptsPerFeed      = 2
	ControllerFeedReceiptLargestBytes  = 651
	controllerFeedReceiptSubjects      = 2 * 10 * controllerFeedReceiptFeeds * controllerFeedReceiptsPerFeed
	controllerFeedReceiptsMaxBytes     = controllerFeedReceiptSubjects * ControllerFeedReceiptLargestBytes
)

func controllerFeedReceiptsLimit() *ByteLimit {
	return &ByteLimit{
		Loads: []Load{{
			Kind: "controller feed receipts",
			Size: Reading{
				Value:  strconv.Itoa(ControllerFeedReceiptLargestBytes),
				Source: FromModel,
				Query:  "the largest receipt's file store record: the comment above controllerFeedReceiptFeeds",
			},
			Rate: Reading{
				Value:       "at most " + strconv.Itoa(controllerFeedReceiptFeeds*controllerFeedReceiptsPerFeed) + " in 72 h",
				Source:      "Dispatch's event log, read with a person-scope session credential",
				Query:       "2 receipts for each of max(2,950 measured, 5,000 floor) feeds; GET /api/v1/events/log from 2026-12-29T20:47:20Z to 2027-01-01T20:47:20Z, counted as the comment above controllerFeedReceiptFeeds says; a lower bound for projects hidden from the credential",
				EvaluatedAt: time.Date(2027, 1, 1, 22, 11, 49, 0, time.UTC),
			},
		}},
		Multiplier: 10,
		Budget:     contracts.DeliveryDuplicateWindow,
		Fill:       0.5,
		Source:     "dispatch://INFRA-9487/comment/0b72533f-b97a-48b5-8d2a-3777e0201c3b: a byte limit at least twice what ten times today's load would fill",
	}
}
