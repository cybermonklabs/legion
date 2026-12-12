package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// The catch-up service's three stores and the parts of their longest records. The service's wire
// contracts and its fixed settings declare each in the packages that add the service, which this
// package may not import (TestTopologyImportsNoServingPackage), so each is stated here with its
// source.
const (
	// catchupQueueStream is the service's work queue. catchupQueueSubjectPrefix begins each
	// context's one subject of it, <prefix><sid>.<ctx>.
	catchupQueueStream        = "ENVOY_CATCHUP_REQUESTS"
	catchupQueueSubjectPrefix = "envoy.catchup-queue.v1.session."
	// catchupQueueDuplicates is the queue's duplicate window: a request's longest queue wait, 5
	// minutes; twice the servers' clock skew, 10 minutes, since the endpoint's clock stamps the
	// wait and a replica's judges it; its reads' longest run, 5; and the minute to answer: 21
	// minutes, rounded up to the next five.
	catchupQueueDuplicates = 25 * time.Minute

	// catchupBudgetBucket holds one budget record per sender, each kept one refill time after its
	// last write by the per-message TTL that write carries.
	catchupBudgetBucket = "envoy_sender_budget"

	// catchupBudgetTTLMaxBytes is the longest Nats-TTL value a budget record's write carries. The
	// writer sends its TTL, a whole number of seconds, as Go's duration text
	// (internal/senderbudget's write, time.Duration.String), and refuses a refill time over 100
	// years, 876,000 hours (senderbudget's maxRecordTTL). So the text has at most six digits of
	// hours and two each of minutes and seconds, as one second short of 100 years, 875999h59m59s,
	// has.
	catchupBudgetTTLMaxBytes = len("875999h59m59s")

	// catchupPositionsBucket holds one position per native context and one legacy position per
	// moved session, each kept catchupPositionsRetention after its last write.
	catchupPositionsBucket    = "envoy_session_positions"
	catchupPositionsRetention = 72 * time.Hour

	// The longest parts of a key, a subject or a message id: a session id of the native path, at
	// most 253 bytes, the most a KV key token holds (native.SessionIDMaxBytes); a context id, 64
	// lowercase hexadecimal characters (native.ValidContextID); and a request id, 128 random bits
	// as 32 lowercase hexadecimal characters.
	catchupSessionIDMaxBytes = 253
	catchupContextIDBytes    = 64
	catchupRequestIDBytes    = 32

	// The encoded maxima the wire contracts state and their tests measure: a queued request
	// (listenerwire.CatchupQueuedRequestMaxBytes), a budget record
	// (listenerwire.CatchupBudgetRecordMaxBytes) and a native position, above the legacy
	// position's (native.PositionMaxBytes).
	catchupQueuedRequestMaxBytes = 8_668
	catchupBudgetRecordMaxBytes  = 1_047_552
	catchupPositionMaxBytes      = 818
)

// catchupQueueRecordBytes is the largest queued request in the queue's file store (recordBytes): on
// its context's subject <prefix><sid>.<ctx>, under the two headers the endpoint's store sends,
// Nats-Msg-Id <sid>.<ctx>.<request id> and Nats-Expected-Stream naming the queue, with the largest
// encoded queued request as its value.
var catchupQueueRecordBytes = recordBytes(
	len(catchupQueueSubjectPrefix)+catchupSessionIDMaxBytes+len(".")+catchupContextIDBytes,
	len("NATS/1.0\r\n")+
		len("Nats-Msg-Id: ")+catchupSessionIDMaxBytes+len(".")+catchupContextIDBytes+len(".")+catchupRequestIDBytes+len("\r\n")+
		len("Nats-Expected-Stream: ")+len(catchupQueueStream)+len("\r\n")+
		len("\r\n"),
	catchupQueuedRequestMaxBytes,
)

// catchupBudgetRecordBytes is the largest budget record in the bucket's file store (recordBytes):
// on $KV.envoy_sender_budget.<sid>, written conditional on the key's last sequence (kvUpdateHeader)
// with Nats-Expected-Stream naming the bucket's stream and the longest Nats-TTL its writer sends,
// with the largest encoded record as its value.
var catchupBudgetRecordBytes = recordBytes(
	len("$KV."+catchupBudgetBucket+".")+catchupSessionIDMaxBytes,
	kvUpdateHeader+
		len("Nats-Expected-Stream: ")+len("KV_"+catchupBudgetBucket)+len("\r\n")+
		len("Nats-TTL: ")+catchupBudgetTTLMaxBytes+len("\r\n"),
	catchupBudgetRecordMaxBytes,
)

// The largest positions in the bucket's file store (recordBytes): a native context's on
// $KV.envoy_session_positions.<sid>.<ctx> and a moved session's legacy one on
// $KV.envoy_session_positions.<sid>.legacy, each written conditional on the key's last revision
// (kvUpdateHeader), each at the native position's encoded maximum, which a legacy position stays
// below. A legacy key's delete marker, the same header and KV-Operation: DEL with no value, is
// smaller than either.
var (
	catchupNativePositionBytes = recordBytes(
		len("$KV."+catchupPositionsBucket+".")+catchupSessionIDMaxBytes+len(".")+catchupContextIDBytes,
		kvUpdateHeader,
		catchupPositionMaxBytes,
	)
	catchupLegacyPositionBytes = recordBytes(
		len("$KV."+catchupPositionsBucket+".")+catchupSessionIDMaxBytes+len(".legacy"),
		kvUpdateHeader,
		catchupPositionMaxBytes,
	)
)

// The sources of the rows' inputs and of the numbers they owe.
const (
	// catchupSizingSource is the rule of each row's input.
	catchupSizingSource = "dispatch://INFRA-7052/spec#b-storage-bytes (R1): the stated input at ten times ÷ 0.7, rounded up to a MiB; the input as dispatch://INFRA-8632/artifact/plan-md states it (\"Storage rows\" and decision 3), with no placeholder, floor or average while a number of it is owed"
	// catchupRecordSource is the source of each record size: the file store's record of the
	// longest subject, the headers the writer sends and the value's encoded maximum.
	catchupRecordSource = "in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw), of a session id of 253 bytes (native.SessionIDMaxBytes), a context id of 64 and a request id of 32 hexadecimal characters, and an expected last sequence of 20 digits"
	// catchupLiveSessions is the live sessions at ten times, the factor of each per-context count.
	catchupLiveSessions = "the live sessions at ten times, from INFRA-7049's T5 reading: 10 × the peak live sessions, which INFRA-7053's architect puts at 21,690 until T5 holds 7 days (dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef, item 3)"
	// catchupContextCap is the issue and the read that give the context cap.
	catchupContextCap = "INFRA-8632: the context cap, the most contexts one session holds, which its next spec version gives after INFRA-7049's T15 reading (dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef)"
)

// rowsINFRA8632 are the catch-up service's capacity rows: its work queue, the sender budget and the
// session positions, each with its input stated in terms and each number of it with its source,
// or, while no reading gives it, the issue that owes it. A row a number of whose input is owed has
// no byte limit, since any limit would be a placeholder.
//
// DeclaredFor does not take them: nothing on this table refuses a row whose input is owed, so an
// apply would make such a row's store with no byte limit. They join the table once it refuses an
// unresolved row, as its owner decides; until then only their tests read them. The queue's
// durable is no part of its row: the service's fixed settings declare it, with its
// acknowledgement limit of 32 times the deployment's replica count, and the service checks it at
// start.
func rowsINFRA8632() []Store {
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:                 catchupQueueStream,
				Subjects:             []string{catchupQueueSubjectPrefix + "*.*"},
				Retention:            nats.WorkQueuePolicy,
				Storage:              nats.FileStorage,
				Replicas:             3,
				Discard:              nats.DiscardNew,
				MaxMsgsPerSubject:    1,
				DiscardNewPerSubject: true,
				Duplicates:           catchupQueueDuplicates,
			},
			Owner:     "INFRA-8632",
			Writer:    "the catch-up service's storage identity: its endpoint stores each request it admits, and a replica's acknowledgement through the durable envoy-catchup removes it",
			WriteRule: "one request on each context's subject envoy.catchup-queue.v1.session.<sid>.<ctx>, stored under Nats-Msg-Id <sid>.<ctx>.<request id>; the subject keeps it alone and refuses a second, and a replica's acknowledgement removes it (work queue)",
			Source:    "dispatch://INFRA-8632/spec#b-catchup-service (R1: the work queue, each context's one-message subject that only the service writes, the duplicate window over Q, D and the answer's minute); dispatch://INFRA-7053/spec, Client processing and catch-up (one work-queue stream, a full stream answered unavailable); the durable envoy-catchup, with its acknowledgement limit of 32 times the deployment's replica count, is the service's fixed settings (CatchupRequestsFixedSettings, packages/envoy/topology/fixed_infra-8632.go on INFRA-8632's branch), which the service checks at start, and no part of this row; the byte limit is Sizing's, and none while a number of it is owed",
			Sizing: &Sizing{
				Terms: []Term{{
					What: "queued requests",
					Size: Number{
						Value:  strconv.Itoa(catchupQueueRecordBytes),
						Source: "the largest queued request, listenerwire.CatchupQueuedRequestMaxBytes = 8,668 B (catchup_live_test.go TestTheLargestCatchupRequestEncodesWithinItsStatedBytes), on envoy.catchup-queue.v1.session.<sid>.<ctx> under the endpoint's Nats-Msg-Id <sid>.<ctx>.<request id> and Nats-Expected-Stream: ENVOY_CATCHUP_REQUESTS (internal/catchup serveCatchup, storeRequest), " + catchupRecordSource,
					},
					Count: &Number{Owed: catchupContextCap + ". The count is then " + catchupLiveSessions + " × that cap: one outstanding request for each context, since each context's subject keeps one message and refuses a new one (MaxMsgsPerSubject 1, DiscardNewPerSubject)"},
				}},
				Source: catchupSizingSource,
			},
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   catchupBudgetBucket,
				History:  1,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			AllowMsgTTL: true,
			Owner:       "INFRA-8632",
			Writer:      "the catch-up service and the role service, each write conditional on the key's last sequence (internal/senderbudget)",
			WriteRule:   "one key per sender, <sid>, holding its budget record: its balance, the time it is refilled to and its open reservations; each reservation and each settle replaces the record and carries a Nats-TTL of one refill time, the time the sender's empty budget takes to refill to the burst (burst × a minute ÷ rate, rounded up to whole seconds, at least 1 s), so the key leaves one refill time after its last write; the bucket has no age, and an expired record leaves no subject delete marker (dispatch://INFRA-8632/comment/d982869a-42c6-43b9-bfd0-63b294651da0)",
			Source:      "dispatch://INFRA-8632/spec#b-catchup-budget (R4); dispatch://INFRA-7053/spec (v50), Sender budget (one compare-and-set record per sender in envoy_sender_budget, in the store account; each write carries a per-message TTL of one refill time, rounded up to whole seconds and at least 1 s, and the bucket allows message TTLs, places no subject delete marker and has no age limit), as dispatch://INFRA-8632/comment/d982869a-42c6-43b9-bfd0-63b294651da0 decides; the stream is the service's fixed settings (SenderBudgetFixedSettings, packages/envoy/topology/fixed_infra-8632.go on INFRA-8632's branch); the byte limit is Sizing's, and none while a number of it is owed",
			Sizing: &Sizing{
				Terms: []Term{
					{
						What: "sender budget records",
						Size: Number{
							Value:  strconv.Itoa(catchupBudgetRecordBytes),
							Source: "the largest budget record, listenerwire.CatchupBudgetRecordMaxBytes = 1,047,552 B (catchup_live_test.go TestTheLargestBudgetRecordEncodesWithinItsStatedBytes), on $KV.envoy_sender_budget.<sid> under the 71-byte expected-revision header, Nats-Expected-Stream: KV_envoy_sender_budget (bus.PublishIfLastSubjectSequence) and the longest Nats-TTL its writer sends, 875999h59m59s, Go's duration text of a whole number of seconds up to the 100 years past which internal/senderbudget refuses a refill time (maxRecordTTL), " + catchupRecordSource,
						},
						Count:   &Number{Owed: "INFRA-7049: the senders that wrote within one refill time at ten times, the agent sessions plus the role service's sources, from its T1 reading of the agent family and its T9 reading of role sends a second. One refill time is the time a sender's empty budget takes to refill to the burst at the configured rate, the Nats-TTL every write of its record carries, so a sender's key leaves the bucket one refill time after its last write (dispatch://INFRA-8632/comment/d982869a-42c6-43b9-bfd0-63b294651da0)"},
						History: oneRecordPerKey(),
					},
					{
						What: "budget writes",
						Size: Number{
							Value:  strconv.Itoa(catchupBudgetRecordBytes),
							Source: "the largest budget record, as the sender budget records term states it",
						},
						Rate: &Rate{
							Number: Number{Owed: "INFRA-7049: its T1 reading of the agent family's sends and its T9 reading of role sends a second. Each agent-sourced send writes its sender's record twice, its reservation and its settle, which gives back the charge of any of today's three refunds (refused, not_captured, duplicate) in the same write (internal/senderbudget Reserve, Settle)"},
							Basis:  Today,
						},
						Hold: &Number{
							Value:  "0",
							Source: "each write replaces its key's one record (the bucket's History, 1), so it holds no bytes past the record the sender budget records term counts; the term states the bucket's write rate, an input of this row in dispatch://INFRA-8632/artifact/plan-md, decision 3",
						},
						History: oneRecordPerKey(),
					},
					holdBarrier(catchupBudgetBucket),
				},
				Source: catchupSizingSource,
			},
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   catchupPositionsBucket,
				History:  1,
				TTL:      catchupPositionsRetention,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			NoRollup:  true,
			Owner:     "INFRA-8632",
			Writer:    "each native session, through its library's position writes (positions.UpdateNative, UpdateLegacy, DeleteLegacy), each conditional on the key's last revision; the catch-up service reads them",
			WriteRule: "one key per native context, <sid>.<ctx>, holding its position, and one key per moved session, <sid>.legacy, holding its legacy position; each kept 72 hours after its last write, with no subject delete marker",
			Source:    "dispatch://INFRA-7053/spec, Presence, positions and the legacy bridge (the bucket in the store account, refusing rollup headers and subject delete markers), and Statements of The Spec that change, row the-server-keeps-a-consumer-until-its-floor-is-recorded (native position records remain for 72 hours after their last write); the row is INFRA-8632's (dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef, item 1); the byte limit is Sizing's, and none while a number of it is owed",
			Sizing: &Sizing{
				Terms: []Term{
					{
						What: "native context positions",
						Size: Number{
							Value:  strconv.Itoa(catchupNativePositionBytes),
							Source: "the largest native position, native.PositionMaxBytes = 818 B (sizes_test.go), on $KV.envoy_session_positions.<sid>.<ctx> under the 71-byte expected-revision header (kvpublish.Update), " + catchupRecordSource,
						},
						Count:   &Number{Owed: catchupContextCap + ". The count is then one key for each context: " + catchupLiveSessions + " × that cap, and the contexts retired within the bucket's 72 hours, whose keys stay until their age ends"},
						History: oneRecordPerKey(),
					},
					{
						What: "legacy positions of moved sessions",
						Size: Number{
							Value:  strconv.Itoa(catchupLegacyPositionBytes),
							Source: "native.PositionMaxBytes = 818 B, above the largest legacy position (sizes_test.go), on $KV.envoy_session_positions.<sid>.legacy under the 71-byte expected-revision header (kvpublish.Update), " + catchupRecordSource,
						},
						Count:   &Number{Owed: "INFRA-7053: the move tool's cap on the sessions it moves, one <sid>.legacy key for each, kept 72 hours after its last write (dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef, items 1 and 3: 10 × the peak live sessions of INFRA-7049's T5 reading, 21,690 until T5 holds 7 days), which no code holds yet"},
						History: oneRecordPerKey(),
					},
					holdBarrier(catchupPositionsBucket),
				},
				Source: catchupSizingSource,
			},
		},
	}
}
