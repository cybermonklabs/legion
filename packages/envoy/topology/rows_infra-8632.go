package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// The wire contracts and writers are not on this storage branch, and topology cannot import
// serving packages. Keep their bounds traceable to the source read rather than adding copies.
const (
	catchupBranch = "legion/INFRA-8632 at 2558d9ea868aafdd748f4c98d109173b54d5b98f"

	catchupQueueStream        = "ENVOY_CATCHUP_REQUESTS"
	catchupQueueSubjectPrefix = "envoy.catchup-queue.v1.session."
	// catchupQueueDuplicates is the queue's duplicate window (catchupRequestsDuplicates): a
	// request's longest queue wait, 5 minutes; twice the servers' clock skew, 10 minutes, since the
	// endpoint's clock stamps the wait and a replica's judges it; its reads' longest run, 5; and the
	// minute to answer: 21 minutes, rounded up to the next five.
	catchupQueueDuplicates = 25 * time.Minute

	catchupBudgetBucket = "envoy_sender_budget"

	// catchupBudgetTTLMaxBytes is the longest Nats-TTL value a budget record's write carries:
	// internal/senderbudget writes two refill times as Go's duration text (time.Duration.String),
	// a refill time being ⌈60 s × burst ÷ rate a minute⌉, and New takes a rate of 1 to 60,000 a
	// minute (bus.MaxSenderMessagesPerMinute) and a burst of 1 to 2,000 (MaxBurst). So the TTL is a
	// whole number of seconds up to 2 × 120,000 s, 66h40m0s, whose text holds at most two digits
	// each of hours, minutes and seconds, as 11h17m20s, two refill times of a burst of 1,016 at 3 a
	// minute, does.
	catchupBudgetTTLMaxBytes = len("11h17m20s")

	catchupPositionsBucket    = "envoy_session_positions"
	catchupPositionsRetention = 72 * time.Hour

	// The longest parts of a key, a subject or a message id: a session id of the native path,
	// 1,905 bytes (native.NativeSessionIDMaxBytes), whose alphabet a subject and JSON write as it
	// is; a session id of the legacy path, 253 bytes (native.LegacySessionIDMaxBytes); a context id,
	// 64 lowercase hexadecimal characters (native.ValidContextID); a request id, 128 random bits as
	// 32 lowercase hexadecimal characters; and the digest of a native position key, n.<pkey>, 64
	// lowercase hexadecimal characters (native.NativePositionKey).
	catchupSessionIDMaxBytes       = 1_905
	catchupLegacySessionIDMaxBytes = 253
	catchupContextIDBytes          = 64
	catchupRequestIDBytes          = 32
	catchupPositionKeyDigestBytes  = 64

	// The encoded maxima the wire contracts state and their tests measure: a queued request
	// (listenerwire.CatchupQueuedRequestMaxBytes), a budget record
	// (listenerwire.CatchupBudgetRecordMaxBytes) and a native position (native.PositionMaxBytes).
	catchupQueuedRequestMaxBytes = 10_320
	catchupBudgetRecordMaxBytes  = 966_050
	catchupPositionMaxBytes      = 2_559
	catchupProgressMaxBytes      = 161

	// catchupLegacyPositionMaxBytes is the largest legacy position (native.EncodeLegacyPosition):
	// its three fields in their order, with no space and no trailing newline (encodeRecord), a
	// source stream identity of 64 characters, which JSON writes as they are
	// (native.StreamIDMaxBytes of streamIDPattern, [A-Za-z0-9._-]), and a source_seq of
	// native.JSONSequenceMax, 9007199254740991: 130 bytes.
	catchupLegacyPositionMaxBytes = len(`{"protocol":1,"source_stream_id":"","source_seq":}`) + 64 + len("9007199254740991")
)

// catchupQueueRecordBytes is the largest queued request in the queue's file store (recordBytes): on
// its context's subject <prefix><sid>.<ctx>, under the two headers the endpoint's store sends
// (bus.Client.StoreMessage), Nats-Msg-Id <sid>.<ctx>.<request id> and Nats-Expected-Stream naming
// the queue, with the largest encoded queued request as its value.
var catchupQueueRecordBytes = recordBytes(
	len(catchupQueueSubjectPrefix)+catchupSessionIDMaxBytes+len(".")+catchupContextIDBytes,
	len("NATS/1.0\r\n")+
		len("Nats-Msg-Id: ")+catchupSessionIDMaxBytes+len(".")+catchupContextIDBytes+len(".")+catchupRequestIDBytes+len("\r\n")+
		len("Nats-Expected-Stream: ")+len(catchupQueueStream)+len("\r\n")+
		len("\r\n"),
	catchupQueuedRequestMaxBytes,
)

// catchupBudgetRecordBytes is the largest budget record in the bucket's file store (recordBytes):
// on $KV.envoy_sender_budget.<sid>, of a sender whose id is a session id of the native path
// (listenerwire.CatchupBudgetKeyDigest refuses any other), written conditional on the key's last
// sequence (kvUpdateHeader) with Nats-Expected-Stream naming the bucket's stream and the longest
// Nats-TTL its writer sends (bus.Client.PublishIfLastSubjectSequence), with the largest encoded
// record as its value.
var catchupBudgetRecordBytes = recordBytes(
	len("$KV."+catchupBudgetBucket+".")+catchupSessionIDMaxBytes,
	kvUpdateHeader+
		len("Nats-Expected-Stream: ")+len("KV_"+catchupBudgetBucket)+len("\r\n")+
		len("Nats-TTL: ")+catchupBudgetTTLMaxBytes+len("\r\n"),
	catchupBudgetRecordMaxBytes,
)

// The largest positions in the bucket's file store (recordBytes), each written conditional on the
// key's last revision (kvUpdateHeader, kvpublish.Update): a native context's on
// $KV.envoy_session_positions.n.<pkey> at the native position's encoded maximum, and a moved
// session's legacy one on $KV.envoy_session_positions.<sid>.legacy at the legacy position's. A
// legacy key's delete marker, the same header and KV-Operation: DEL with no value
// (kvpublish.Delete), is smaller than its position.
var (
	catchupNativePositionBytes = recordBytes(
		len("$KV."+catchupPositionsBucket+".n.")+catchupPositionKeyDigestBytes,
		kvUpdateHeader,
		catchupPositionMaxBytes,
	)
	catchupLegacyPositionBytes = recordBytes(
		len("$KV."+catchupPositionsBucket+".")+catchupLegacySessionIDMaxBytes+len(".legacy"),
		kvUpdateHeader,
		catchupLegacyPositionMaxBytes,
	)
	catchupProgressBytes = recordBytes(
		len("$KV."+catchupPositionsBucket+".p.")+catchupPositionKeyDigestBytes,
		kvUpdateHeader+len("Nats-Expected-Stream: ")+len("KV_"+catchupPositionsBucket)+len("\r\n"),
		catchupProgressMaxBytes,
	)
)

const (
	catchupSizingSource  = "dispatch://INFRA-7052/spec#b-storage-bytes (R1): the stated input at ten times ÷ 0.7, rounded up to a MiB; the input as dispatch://INFRA-8632/artifact/plan-md states it (\"Storage rows\" and decision 3), with no placeholder, floor or average while a number of it is owed"
	catchupRecordSource  = "in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw), with an expected last sequence of 20 digits, 2^64 - 1, where the write names one; each constant as " + catchupBranch + " states it"
	catchupLiveSessions  = "the live sessions at ten times, from INFRA-7049's T5 reading: 10 × the peak live sessions, which INFRA-7053's architect puts at 21,690 until T5 holds 7 days (dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef, item 3)"
	catchupContextCap    = "INFRA-7049: its T15 reading of contexts per session, from which the context cap comes, the most contexts one session holds: the deployment's positive value of at least 2 from INFRA-7052's storage table, with no default (dispatch://INFRA-8632/spec@v17, \"Limits, sizes and times\"; dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef). That spec and the storage table read for this row do not state its value"
	catchupProgressValue = "CatchupPredecessorProgressMaxBytes = 161 B (listenerwire/catchup_generated.go, measured by its largest shared vector): protocol, mailbox_stream_id, progress and sent_through; on $KV.envoy_session_positions.p.<pred>, 94 bytes (native.PredecessorProgressKeySubject), under the expected-key-revision header plus Nats-Expected-Stream naming KV_envoy_session_positions, 121 bytes at a 20-digit revision; " + catchupRecordSource
	catchupProgressKeys  = "INFRA-7053: the ten-times count of distinct (successor session, context, predecessor session) triples whose progress was written within the last 72 hours, including retired contexts and predecessors no longer in the current chain. dispatch://INFRA-7053/spec, \"Predecessor mail\" and \"Storage\", requires one p.<pred> key per predecessor of a context and retains it for 72 hours after its last write, but lists a chain of any length in pages and states no population or churn bound. Its derivation needs the context population from " + catchupLiveSessions + ", the context cap (" + catchupContextCap + "), and the retained predecessor-chain population over that 72-hour window"
)

// Keep unresolved rows outside DeclaredFor: provisioning does not reject owed inputs and would
// otherwise create unlimited stores. The queue durable also needs the deployment's catch-up
// replica count, which is not an input of this table; its fixed-settings declaration owns it.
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
			WriteRule: "one request on each context's subject envoy.catchup-queue.v1.session.<sid>.<ctx>, stored under Nats-Msg-Id <sid>.<ctx>.<request id> with Nats-Expected-Stream: ENVOY_CATCHUP_REQUESTS; the subject keeps it alone and refuses a second, and a replica's acknowledgement removes it (work queue)",
			Source:    "dispatch://INFRA-8632/spec#b-catchup-service (R1: the work queue, each context's one-message subject that only the service writes, the duplicate window over Q, D and the answer's minute); dispatch://INFRA-7053/spec, Client processing and catch-up (one work-queue stream, a full stream answered unavailable); the stream's settings are the service's fixed settings, CatchupRequestsFixedSettings in packages/envoy/topology/fixed_infra-8632.go on " + catchupBranch + ", whose durable envoy-catchup, with an acknowledgement limit of 32 times the catch-up deployment's replica count, a 10-second acknowledgement wait and unlimited delivery (dispatch://INFRA-8632/artifact/plan-md, correction 4), the service checks at start and is no part of this row; the byte limit is Sizing's, and none while a number of it is owed",
			Sizing: &Sizing{
				Terms: []Term{{
					What: "queued requests",
					Size: Number{
						Value:  strconv.Itoa(catchupQueueRecordBytes),
						Source: "the largest queued request, listenerwire.CatchupQueuedRequestMaxBytes = 10,320 B (packages/contracts/src/envoy-catchup.ts CATCHUP_QUEUED_REQUEST_MAX_BYTES, measured by catchup_live_test.go TestTheLargestCatchupRequestEncodesWithinItsStatedBytes), on envoy.catchup-queue.v1.session.<sid>.<ctx> of a session id of 1,905 bytes (native.NativeSessionIDMaxBytes) and a context id of 64 hexadecimal characters, under the endpoint's Nats-Msg-Id <sid>.<ctx>.<request id> of a 32-character request id and Nats-Expected-Stream: ENVOY_CATCHUP_REQUESTS (internal/catchup serveCatchup and storeRequest, bus.Client.StoreMessage), " + catchupRecordSource,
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
			Writer:      "the catch-up service and the role service, and the listener once it moves onto the record, each through internal/senderbudget, each write conditional on the key's last sequence",
			WriteRule:   "one key per sender, <sid>, holding its budget record: its balance, the time it is refilled to and an entry for each reservation that holds a charge taken within the last refill time; each reservation and each settle that changes the record replaces it and carries a Nats-TTL of two refill times, a refill time being the time the sender's empty budget takes to refill to the burst (burst × a minute ÷ rate, rounded up to whole seconds, at least 1 s), so the key leaves two refill times after its last write, once its record would read as a full budget; a reservation the empty budget refuses writes nothing; the bucket has no age, and an expired record leaves no subject delete marker",
			Source:      "dispatch://INFRA-8632/spec#b-catchup-budget (R4) and its \"Limits, sizes and times\" (a record's Nats-TTL of two refill times, a burst of at most 2,000), as dispatch://INFRA-8632/comment/84654f24-f0c7-43d8-bb68-6ffb8a1b3391 and dispatch://INFRA-8632/artifact/plan-md, correction 13, decide; dispatch://INFRA-7053/spec, Sender budget (one compare-and-set record per sender in envoy_sender_budget, in the store account, the bucket allowing message TTLs with no subject delete marker and no age limit); the stream's settings are the service's fixed settings, SenderBudgetFixedSettings in packages/envoy/topology/fixed_infra-8632.go on " + catchupBranch + "; the byte limit is Sizing's, and none while a number of it is owed",
			Sizing: &Sizing{
				Terms: []Term{
					{
						What: "sender budget records",
						Size: Number{
							Value:  strconv.Itoa(catchupBudgetRecordBytes),
							Source: "the largest budget record, listenerwire.CatchupBudgetRecordMaxBytes = 966,050 B, 7,000 entries of at most 137 bytes and a comma and 50 bytes of the record's own fields (packages/contracts/src/envoy-catchup.ts CATCHUP_BUDGET_RECORD_MAX_BYTES, measured by catchup_live_test.go TestTheLargestBudgetRecordEncodesWithinItsStatedBytes), on $KV.envoy_sender_budget.<sid> of a session id of 1,905 bytes (native.NativeSessionIDMaxBytes, which listenerwire.CatchupBudgetKeyDigest requires of every sender), under the 71-byte expected-sequence header, Nats-Expected-Stream: KV_envoy_sender_budget (bus.Client.PublishIfLastSubjectSequence) and the longest Nats-TTL its writer sends, 9 bytes of Go's duration text of two refill times of at most 120,000 s each, as 11h17m20s (internal/senderbudget New and refillTime, a rate of at most bus.MaxSenderMessagesPerMinute = 60,000 a minute and a burst of at most MaxBurst = 2,000), " + catchupRecordSource,
						},
						Count:   &Number{Owed: "INFRA-7049: the senders that wrote within two refill times at ten times, the agent sessions plus the role service's sources, from its T1 reading of the agent family and its T9 reading of role sends a second. Every write of a sender's record carries a Nats-TTL of two refill times, so its key leaves the bucket two refill times after its last write (dispatch://INFRA-8632/spec#b-catchup-budget; dispatch://INFRA-8632/comment/84654f24-f0c7-43d8-bb68-6ffb8a1b3391; internal/senderbudget on " + catchupBranch + ")"},
						History: oneRecordPerKey(),
					},
					{
						What: "budget writes",
						Size: Number{
							Value:  strconv.Itoa(catchupBudgetRecordBytes),
							Source: "the largest budget record, as the sender budget records term states it",
						},
						Rate: &Rate{
							Number: Number{Owed: "INFRA-7049: its T1 reading of the agent family's sends and its T9 reading of role sends a second. Each agent-sourced send writes its sender's record twice, its reservation and its settle, which gives back the charge of any of today's three refunds (refused, not_captured, duplicate) in the same write; a reservation the empty budget refuses writes nothing (internal/senderbudget Reserve, Settle)"},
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
			Writer:    "each native session writes its contexts' positions (positions.UpdateNative), the move tool and the listener write and delete each moved session's legacy position (positions.UpdateLegacy, DeleteLegacy), and the catch-up service writes each predecessor-progress key (dispatch://INFRA-7053/spec, \"Predecessor mail\"), each write conditional on the key's last revision; the catch-up service reads the positions",
			WriteRule: "one key per native context, n.<pkey>, holding its position; one key per moved session, <sid>.legacy, holding its legacy position; and one key per predecessor of a context, p.<pred>, holding the context's progress through that predecessor's mailboxes; each kept 72 hours after its last write, with no subject delete marker",
			Source:    "dispatch://INFRA-7053/spec, Presence, positions and the legacy bridge (the bucket in the store account, refusing rollup headers and subject delete markers; the keys <sid>.legacy and n.<pkey>), Predecessor mail (a progress key p.<pred> for each predecessor of a context, kept 72 hours after its last write like every position record), and Statements of The Spec that change, row the-server-keeps-a-consumer-until-its-floor-is-recorded (native position records remain for 72 hours after their last write); the row is INFRA-8632's (dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef, item 1); the stream's settings are the service's fixed settings, SessionPositionsFixedSettings in packages/envoy/topology/fixed_infra-8632.go on " + catchupBranch + "; the byte limit is Sizing's, and none while a number of it is owed",
			Sizing: &Sizing{
				Terms: []Term{
					{
						What: "native context positions",
						Size: Number{
							Value:  strconv.Itoa(catchupNativePositionBytes),
							Source: "the largest native position, native.PositionMaxBytes = 2,559 B (listenerwire/native/sizes.go, measured by sizes_test.go TestEachRecordsEncodedMaximumIsItsMaximalRecordsLength), on $KV.envoy_session_positions.n.<pkey>, 94 bytes whatever the session id's length (native.NativePositionKeySubject), under the 71-byte expected-revision header (kvpublish.Update), " + catchupRecordSource,
						},
						Count:   &Number{Owed: catchupContextCap + ". The count is then one key for each context: " + catchupLiveSessions + " × that cap, and the contexts retired within the bucket's 72 hours, whose keys stay until their age ends"},
						History: oneRecordPerKey(),
					},
					{
						What: "legacy positions of moved sessions",
						Size: Number{
							Value:  strconv.Itoa(catchupLegacyPositionBytes),
							Source: "the largest legacy position, 130 B: native.EncodeLegacyPosition's three fields with a source stream identity of 64 characters (native.StreamIDMaxBytes) and a source_seq of native.JSONSequenceMax, 9007199254740991, which sizes_test.go holds below native.PositionMaxBytes, on $KV.envoy_session_positions.<sid>.legacy of a session id of 253 bytes (native.LegacySessionIDMaxBytes) under the 71-byte expected-revision header (kvpublish.Update); the key's delete marker (kvpublish.Delete) is smaller, " + catchupRecordSource,
						},
						Count:   &Number{Owed: "INFRA-7053: the move tool's cap on the sessions it moves, one <sid>.legacy key for each, kept 72 hours after its last write (dispatch://INFRA-7053/comment/e188714c-8c45-4cf4-ab01-a0f7bcee81ef, items 1 and 3: 10 × the peak live sessions of INFRA-7049's T5 reading, 21,690 until T5 holds 7 days), which no code holds yet"},
						History: oneRecordPerKey(),
					},
					{
						What:    "predecessor progress keys",
						Size:    Number{Value: strconv.Itoa(catchupProgressBytes), Source: catchupProgressValue},
						Count:   &Number{Owed: catchupProgressKeys},
						History: oneRecordPerKey(),
					},
					holdBarrier(catchupPositionsBucket),
				},
				Source: catchupSizingSource,
			},
		},
	}
}
