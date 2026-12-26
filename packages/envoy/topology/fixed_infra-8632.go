package topology

import (
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The names of the catch-up service's stores, which the fixed settings below declare and Declared
// does not provision. The positions bucket's name is native.PositionsBucket, which the native wire
// contracts declare.
const (
	// CatchupRequestsStream is the catch-up service's work queue: each request the endpoint
	// admits waits there, on its context's own queue subject, until a replica pulls it through
	// CatchupRequestsDurable and acknowledges it.
	CatchupRequestsStream = "ENVOY_CATCHUP_REQUESTS"
	// CatchupRequestsSubjectPrefix begins each context's queue subject,
	// <prefix><sid>.<ctx>, the one subject a context's request is stored on. Only the catch-up
	// service's storage identity publishes there: the endpoint stores a request a session sent on
	// its own request subject, and no session publishes into the stream. So the prefix lies outside
	// envoy.catchup.v1.>: neither the session export envoy.catchup.v1.*.session.>
	// (listenerwire.CatchupSessionExports), nor its same-name import into the session account, nor
	// a session's publish grant under it (envoy.catchup.v1.*.session.<sid>.>) reaches a queue
	// subject, and no catch-up endpoint, whose answering identity subscribes envoy.catchup.v1.>,
	// receives a stored request as one sent to it. A queue subject under the export, as
	// envoy.catchup.v1.queue.session.<sid>.<ctx> would be, is one a session may publish and one the
	// endpoints' wildcard takes as a request of verb "queue". It lies outside notifications. and
	// envoy.live.session. too, so no other stream of the store account captures it and no stream
	// import carries it to a session.
	CatchupRequestsSubjectPrefix = "envoy.catchup-queue.v1.session."
	// CatchupRequestsSubjects is every queue subject: one session id and one context id after
	// CatchupRequestsSubjectPrefix. It is the stream's one subject and the durable's filter.
	CatchupRequestsSubjects = CatchupRequestsSubjectPrefix + "*.*"
	// CatchupRequestsDurable is the one pull durable every catch-up replica takes requests from.
	CatchupRequestsDurable = "envoy-catchup"
	// CatchupRetirementsDurable is the pull durable of ENVOY_NOTIFICATIONS through which the
	// catch-up service takes each partition owner's absence retirement request, in order. Storage
	// provisions it beside CatchupRequestsDurable; the service reads it at start and never creates
	// it.
	CatchupRetirementsDurable = "catchup-retirements"
	// CatchupRetirementsSubjects is CatchupRetirementsDurable's one filter: the retirement request
	// subject of every partition, notifications.envoy.retire.<partition>.
	CatchupRetirementsSubjects = "notifications.envoy.retire.*"
	// SenderBudgetBucket holds one compare-and-set budget record per sender, which the catch-up
	// service and the role service share.
	SenderBudgetBucket = "envoy_sender_budget"
)

// catchupRequestsDuplicates is CatchupRequestsStream's duplicate window. It covers a request from
// its store to its acknowledgement, the bound R1 sets on the age of its answer: the longest queue
// wait Q, 5 minutes by default, measured on the endpoint's clock and judged on a replica's, each
// within the clock-skew bound S of the NATS servers, contracts.ClockSkewBound's 5 minutes, so 2S,
// 10 minutes; the longest run of its reads D, 5 minutes by default; and the minute after its reads
// in which the replica publishes its answer or gives it up. 5 + 10 + 5 + 1 = 21 minutes, rounded up
// to the next five minutes, is 25 minutes. A store of the same request id inside it is answered as
// a duplicate, so a retried store of an attempt the service has already run stores nothing.
const catchupRequestsDuplicates = 25 * time.Minute

// catchupRequestsMaxAge is the longest CatchupRequestsStream keeps a request. A request that no
// replica takes, such as one a consumer's next-record lookup passes over while the stream's leader
// reads it whole, holds its context's one-message subject, which refuses every later attempt of
// that context until the request leaves; the age frees it. It stays above
// catchupRequestsDuplicates, so a retried store inside the duplicate window still finds the first
// one and is answered as a duplicate rather than stored again.
const catchupRequestsMaxAge = time.Hour

// CatchupRequestsAckWait is the durable's acknowledgement wait, and the longest the catch-up
// service starts under: a running replica sends an in-progress acknowledgement at least every
// third of it, so the server offers a stopped replica's request again within 10 seconds of that
// replica's last one, inside the 15 seconds in which a stopped replica's work must resume.
const CatchupRequestsAckWait = 10 * time.Second

// CatchupReadersPerReplica is how many requests each catch-up replica runs at once, R1's 32
// readers. A replica takes a request from the durable only with a reader free, so the durable,
// which holds at most that many unacknowledged requests for each replica, is never held by a
// replica that cannot run what it holds.
const CatchupReadersPerReplica = 32

// sessionPositionsRetention is how long envoy_session_positions keeps a key after its last write:
// the bucket keeps one version of each key, so the age of that version is the time since the key
// was last written.
const sessionPositionsRetention = 72 * time.Hour

// CatchupRequestsFixedSettings declares CatchupRequestsStream and its durable for a catch-up
// service of replicas replicas, without capacity. It is not a row of Declared: the stream's byte
// and message limits are capacity sized from the ten-times reconnect population and the context
// cap, inputs not yet measured, so production provisions none of it until the provisioning table's
// owner adds a row derived from this value. It panics when replicas is below 2: the service runs
// as two or more replicas, so a smaller count is a caller's mistake that no store should be sized
// for. Each call returns fresh values, which a caller may change.
func CatchupRequestsFixedSettings(replicas int) Store {
	if replicas < 2 {
		panic(fmt.Sprintf("topology: the catch-up service runs as at least 2 replicas, not %d", replicas))
	}
	return Store{
		Stream: &nats.StreamConfig{
			Name:     CatchupRequestsStream,
			Subjects: []string{CatchupRequestsSubjects},
			// A work queue: a replica's acknowledgement removes the request, and an
			// unacknowledged one is delivered again, so a lost replica loses no admitted request.
			Retention: nats.WorkQueuePolicy,
			Storage:   nats.FileStorage,
			Replicas:  3,
			Discard:   nats.DiscardNew,
			// A context's subject holds its one outstanding request and refuses a new one, which
			// the endpoint answers unavailable, as it answers a full stream.
			MaxMsgsPerSubject:    1,
			DiscardNewPerSubject: true,
			Duplicates:           catchupRequestsDuplicates,
			MaxAge:               catchupRequestsMaxAge,
		},
		Consumers: []Consumer{{
			Config: nats.ConsumerConfig{
				Durable:       CatchupRequestsDurable,
				AckPolicy:     nats.AckExplicitPolicy,
				DeliverPolicy: nats.DeliverAllPolicy,
				FilterSubject: CatchupRequestsSubjects,
				MaxAckPending: CatchupReadersPerReplica * replicas,
				AckWait:       CatchupRequestsAckWait,
				// Unlimited delivery: a request the server stopped delivering after a finite
				// count would stay unacknowledged on its context's one-message subject, which
				// then refuses every later request of that context. A redelivered request older
				// than Q is answered unavailable and acknowledged instead, which frees the subject.
				MaxDeliver: -1,
				Replicas:   3,
			},
			Owner:  "dispatch://INFRA-8632",
			Source: "dispatch://INFRA-8632/spec#b-catchup-service (R1: one durable, the in-progress acknowledgement every third of an AckWait of at most 10 seconds, a pull only with a free reader); dispatch://INFRA-7053/spec, Client processing and catch-up (an acknowledgement limit of 32 times the replica count); unlimited delivery from dispatch://INFRA-8632/comment/5d6923b5-05cb-4340-96c4-79a8de936dbb, item 4; the 10-second AckWait from dispatch://INFRA-8632/comment/76a164c2-3b59-43d5-b725-beae0781e386",
		}},
		Owner:  "dispatch://INFRA-8632",
		Source: "dispatch://INFRA-8632/spec#b-catchup-service (R1: the work queue, each context's one-message subject that only the service writes, the duplicate window over Q, D and the answer's minute); dispatch://INFRA-7053/spec, Client processing and catch-up (one work-queue stream, a full stream answered unavailable); capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// CatchupRetirementsFixedSettings declares CatchupRetirementsDurable, a durable of the stream
// ENVOY_NOTIFICATIONS, which internal/bus declares: what the catch-up service requires of it, a
// pull durable that takes an explicit acknowledgement of each request and filters on
// CatchupRetirementsSubjects alone, delivering every request the stream holds there in order, one
// at a time (MaxAckPending 1), with a 30-second acknowledgement wait and unlimited redelivery, so a
// failed retirement is retried rather than dropped. It is not a row of Declared: storage
// provisions it beside CatchupRequestsDurable. Each call returns a fresh value, which a caller may
// change.
func CatchupRetirementsFixedSettings() Consumer {
	return Consumer{
		Config: nats.ConsumerConfig{
			Durable:       CatchupRetirementsDurable,
			AckPolicy:     nats.AckExplicitPolicy,
			DeliverPolicy: nats.DeliverAllPolicy,
			FilterSubject: CatchupRetirementsSubjects,
			MaxAckPending: 1,
			AckWait:       30 * time.Second,
			MaxDeliver:    -1,
		},
		Owner:  "dispatch://INFRA-8632",
		Source: "dispatch://INFRA-8632/spec#b-catchup-records (R7: the pull durable catchup-retirements on ENVOY_NOTIFICATIONS, explicit acknowledgement, sole filter notifications.envoy.retire.*, MaxAckPending 1, AckWait 30 seconds and unlimited MaxDeliver; storage provisions it and the service checks it at start without creating or changing it)",
	}
}

// SenderBudgetFixedSettings declares SenderBudgetBucket without capacity, as the stream its bucket
// is: the stream nats.go makes for a bucket of one version per key with no age limit
// (bucketStream), allowing a TTL on each message. One key holds each sender's record, which the
// catch-up and role services update by compare-and-set on its revision. The bucket has no age
// limit of its own: every write of a record carries a per-message TTL of two refill times, a
// refill time being the time its sender's empty budget takes to refill to the burst
// (internal/senderbudget), so a key leaves two refill times after its sender's last write, once
// its record would read as a full budget, and the bucket holds a key only for each sender that
// wrote within two refill times.
// It places no subject delete marker when a record's TTL runs out (SubjectDeleteMarkerTTL 0), so an
// expired key holds no message, reads as one never written and takes its next write conditional on
// 0. nats.go v1.55.0's KeyValueConfig has no per-message TTL, and its jetstream package's allows
// the TTLs only beside LimitMarkerTTL, which places those markers (jetstream/kv.go:659-671). So the
// store is created as this stream, and a client opens the bucket on it by name, as it opens the
// positions bucket (jetstream/kv.go:509-532 takes any stream KV_<bucket> that keeps at least one
// version per subject). It is not a row of Declared: its byte limit is capacity sized from the
// senders that wrote within two refill times, at ten times, each record at most
// listenerwire.CatchupBudgetRecordMaxBytes, and the write rate of their reservations, inputs not
// yet measured, so production provisions none of it until the provisioning table's owner adds a
// row derived from this value. Each call returns fresh values, which a caller may change.
func SenderBudgetFixedSettings() Store {
	budget := bucketStream(&nats.KeyValueConfig{
		Bucket:   SenderBudgetBucket,
		History:  1,
		Storage:  nats.FileStorage,
		Replicas: 3,
	})
	budget.AllowMsgTTL = true
	return Store{
		Stream: &budget,
		Owner:  "dispatch://INFRA-8632",
		Source: "dispatch://INFRA-8632/spec#b-catchup-budget (R4); dispatch://INFRA-7053/spec, Sender budget (one compare-and-set record per sender in envoy_sender_budget, in the store account; each write carries a per-message TTL of two refill times, and the bucket allows message TTLs and places no subject delete marker), as dispatch://INFRA-8632/comment/84654f24-f0c7-43d8-bb68-6ffb8a1b3391 decides; capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// SessionPositionsFixedSettings declares native.PositionsBucket without capacity, as the stream
// its bucket is: the stream nats.go makes for a bucket of one version per key, kept 72 hours after
// its last write (bucketStream), with rollup headers refused. Sessions write their own keys of it,
// so it refuses a Nats-Rollup header, the purge a client could otherwise send to clear another
// version of the subject, and it places no subject delete marker when a key's age runs out
// (SubjectDeleteMarkerTTL 0, and no per-message TTL). nats.go v1.55.0's KeyValueConfig can state
// neither: a bucket it creates allows rollups (kv.go:422-534), and it has no marker setting. So
// the store is created as this stream, and a client opens the bucket on it by name
// (JetStreamContext.KeyValue), which takes any stream KV_<bucket> that keeps at least one version
// per subject (kv.go:397-419). It is not a row of Declared: its byte limit is capacity sized from
// one key per context and one legacy key per moved session at the positions' encoded maximum,
// inputs not yet measured, so production provisions none of it until the provisioning table's
// owner adds a row derived from this value. Each call returns fresh values, which a caller may
// change.
func SessionPositionsFixedSettings() Store {
	positions := bucketStream(&nats.KeyValueConfig{
		Bucket:   native.PositionsBucket,
		History:  1,
		TTL:      sessionPositionsRetention,
		Storage:  nats.FileStorage,
		Replicas: 3,
	})
	positions.AllowRollup = false
	return Store{
		Stream: &positions,
		Owner:  "dispatch://INFRA-8632",
		Source: "dispatch://INFRA-7053/spec, Presence, positions and the legacy bridge (the bucket in the store account, refusing rollup headers and subject delete markers), and Statements of The Spec that change, row the-server-keeps-a-consumer-until-its-floor-is-recorded (native position records remain for 72 hours after their last write); capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}
