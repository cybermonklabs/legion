package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The names of fan-out's own stores, which the fixed settings below declare and Declared does not
// provision.
const (
	// FanoutStateBucket holds each partition's owner key owner.<partition> and checkpoint
	// checkpoint.<partition>, each project's authority state on each partition
	// authority.<partition>.<project>, which matches that partition's checkpoint, each context's
	// state context.<sid>.<ctx>, and each re-store's nonce nonce.<partition>.<copy id>, the copy or
	// marker id it re-stores, until the partition's checkpoint settles its source (listenerwire's
	// FanoutOwner, FanoutCheckpoint, FanoutAuthorityState, FanoutContextState and FanoutNonce). A
	// partition owner writes its owner key by compare-and-set on its revision, creates a nonce key
	// by compare-and-set on the key holding no value, and writes the rest, and deletes a nonce key,
	// in atomic batches that the owner key's revision conditions.
	FanoutStateBucket = "envoy_fanout"
	// FanoutLivenessBucket holds one key for each partition, <partition>, whose owner renews it
	// (listenerwire.FanoutLiveness); a readiness report reads every partition's.
	FanoutLivenessBucket = "envoy_fanout_liveness"
)

// fanoutStateMaxValueBytes is FanoutStateBucket's largest value: the largest encoded maximum of the
// records it stores, listenerwire's FanoutOwnerMaxBytes, FanoutCheckpointMaxBytes,
// FanoutNonceMaxBytes and FanoutAuthorityStateMaxBytes, each measured by
// listenerwire/fanout_live_test.go, which is the authority state's. The context state is held with
// the context record, whose redesign replaces its topics: nothing is stored at
// FanoutContextStateMaxBytes, which is past the server's max payload, so it takes no part here.
const fanoutStateMaxValueBytes = max(
	listenerwire.FanoutOwnerMaxBytes,
	listenerwire.FanoutCheckpointMaxBytes,
	listenerwire.FanoutNonceMaxBytes,
	listenerwire.FanoutAuthorityStateMaxBytes,
)

// fanoutLivenessAge is FanoutLivenessBucket's age: twice the five seconds at which an owner renews
// its partition's key, so one late renewal costs nothing and an owner silent for ten seconds no
// longer reads as alive.
const fanoutLivenessAge = 10 * time.Second

// FanoutStateFixedSettings declares FanoutStateBucket without capacity: one version of each key on
// file storage at three replicas, no age limit, values up to the largest record's encoded maximum,
// atomic batch publishes, which a partition owner's state batch is, and per-message TTLs, which the
// purge marker of each settled nonce key carries so that it leaves the bucket rather than stay for
// good under no age limit. It is not a row of Declared: its byte limit is capacity sized from the
// reviewed partition count and the live and absent contexts at fan-out's encoded maxima, inputs not
// yet measured, so production provisions none of it until the provisioning table's owner adds a row
// derived from this value. Each call returns fresh values, which a caller may change.
func FanoutStateFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       FanoutStateBucket,
			History:      1,
			MaxValueSize: fanoutStateMaxValueBytes,
			Storage:      nats.FileStorage,
			Replicas:     3,
		},
		AllowAtomic: true,
		AllowMsgTTL: true,
		Owner:       "INFRA-8633",
		Source:      "dispatch://INFRA-8633/spec#b-fanout-engine (R5: the owner revision and the state batches of envoy_fanout); dispatch://INFRA-8633/artifact/plan-md, Names (the keys of envoy_fanout) and task f-wire (one history, no age, allow_atomic, max_value_size from the encoded maxima); allow_msg_ttl for the expiring purge markers of settled nonce keys; capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// FanoutLivenessFixedSettings declares FanoutLivenessBucket without capacity: one version of each
// key on file storage at three replicas, each key gone fanoutLivenessAge after its last write, and
// values up to listenerwire.FanoutLivenessMaxBytes. It is not a row of Declared: its byte limit is
// capacity sized from the reviewed partition count, an input not yet decided, so production
// provisions none of it until the provisioning table's owner adds a row derived from this value.
// Each call returns fresh values, which a caller may change.
func FanoutLivenessFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       FanoutLivenessBucket,
			History:      1,
			TTL:          fanoutLivenessAge,
			MaxValueSize: listenerwire.FanoutLivenessMaxBytes,
			Storage:      nats.FileStorage,
			Replicas:     3,
		},
		Owner:  "INFRA-8633",
		Source: "dispatch://INFRA-8633/spec#b-fanout-ops-replay (R7: readiness while every partition has an active owner); dispatch://INFRA-8633/artifact/plan-md, Names (the five-second liveness renewal and ten-second age) and task f-wire; capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// fanoutNotificationsStream is ENVOY_NOTIFICATIONS, which holds fan-out's sources, its copy fences
// and its control records. internal/bus names it, and this package cannot import internal/bus.
const fanoutNotificationsStream = "ENVOY_NOTIFICATIONS"

// FanoutCount is how many of one persisted kind fan-out keeps, the factor by which a capacity term
// multiplies the kind's encoded maximum.
type FanoutCount string

// The counts of fan-out's persisted kinds.
const (
	// FanoutPerPartition is one for each partition: one key, or one fence subject that keeps one
	// version, and two while its owner replaces it.
	FanoutPerPartition FanoutCount = "per partition"
	// FanoutPerProjectOnEachPartition is one for each project of the authority writer's list, on
	// each partition.
	FanoutPerProjectOnEachPartition FanoutCount = "per project on each partition"
	// FanoutPerContext is one for each live context and for each absent context that the 72-hour
	// absence bound keeps.
	FanoutPerContext FanoutCount = "per context"
	// FanoutPerUnsettledCopy is at most one for each copy or marker of a partition's unsettled
	// sources, which admission's in-flight bound limits.
	FanoutPerUnsettledCopy FanoutCount = "per unsettled copy"
	// FanoutOne is one in all.
	FanoutOne FanoutCount = "one"
	// FanoutPerWrite is one for each write, which its stream keeps for the stream's age.
	FanoutPerWrite FanoutCount = "per write the stream keeps"
)

// FanoutPersistedKind is one kind of key or record that fan-out persists, with its capacity term:
// how many of it fan-out keeps and the encoded maximum of each, from which its store's row in the
// provisioning table is sized.
type FanoutPersistedKind struct {
	// Store is the bucket or stream that holds the kind.
	Store string
	// Form is the kind's key in a bucket, or its subject in a stream, with each variable token in
	// angle brackets: <partition> is a partition's number, and router is the read-once arm's slot.
	Form string
	// Count is how many of the kind fan-out keeps.
	Count FanoutCount
	// MaxBytes is the encoded maximum of one value or record body, the listenerwire constant that
	// its encoded-maximum test measures; 0 where listenerwire states none.
	MaxBytes int
	// Unresolved names the input that an unstated maximum waits for, and is empty where MaxBytes is
	// stated.
	Unresolved string
	// Source is where Count and MaxBytes come from.
	Source string
}

// FanoutPersistedKinds is every kind of key and record that fan-out persists, in one closed list,
// each with its capacity term: in FanoutStateBucket each partition's owner key and checkpoint, each
// context's state, each project's authority state on each partition, each nonce key, and the
// router slot's owner key and checkpoint; in FanoutLivenessBucket each partition's key and the
// router slot's; both fences of each partition and the router slot's copy fence; and the control
// records fan-out stores in ENVOY_NOTIFICATIONS: its authority changes, its pass records and its
// owners' retirement requests. Each call returns fresh values, which a caller may change.
func FanoutPersistedKinds() []FanoutPersistedKind {
	return []FanoutPersistedKind{
		{
			Store: FanoutStateBucket, Form: "owner.<partition>", Count: FanoutPerPartition, MaxBytes: listenerwire.FanoutOwnerMaxBytes,
			Source: "listenerwire.FanoutOwner at FanoutOwnerMaxBytes, measured by TestTheLargestFanoutOwnerEncodesWithinItsStatedBytes; one owner key for each partition",
		},
		{
			Store: FanoutStateBucket, Form: "checkpoint.<partition>", Count: FanoutPerPartition, MaxBytes: listenerwire.FanoutCheckpointMaxBytes,
			Source: "listenerwire.FanoutCheckpoint at FanoutCheckpointMaxBytes, measured by TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes; one checkpoint for each partition",
		},
		{
			Store: FanoutStateBucket, Form: "context.<sid>.<ctx>", Count: FanoutPerContext,
			Unresolved: "the encoded maximum of the context state of spec v15 R6, which holds the digests of a context's accepted and followed topics, ctx, the number of its authority parts, its cut and its retirement sequence, and no topic text: listenerwire.FanoutContextStateMaxBytes is a state that holds topic texts, past the server's max_payload, so it sizes nothing",
			Source:     "one state for each live context and for each absent context that the 72-hour absence bound keeps (protocol.AbsenceLimit)",
		},
		{
			Store: FanoutStateBucket, Form: "authority.<partition>.<project>", Count: FanoutPerProjectOnEachPartition, MaxBytes: listenerwire.FanoutAuthorityStateMaxBytes,
			Source: "listenerwire.FanoutAuthorityState at FanoutAuthorityStateMaxBytes, which its encoder and decoder refuse past, measured by TestTheLargestFanoutAuthorityStateEncodesWithinItsStatedBytes; one for each project of the authority writer's list, as each partition applied it",
		},
		{
			Store: FanoutStateBucket, Form: "nonce.<partition>.<copy id>", Count: FanoutPerUnsettledCopy, MaxBytes: listenerwire.FanoutNonceMaxBytes,
			Source: "listenerwire.FanoutNonce at FanoutNonceMaxBytes, measured by TestTheLargestFanoutNonceEncodesWithinItsStatedBytes; at most one for each copy or marker of a partition's unsettled sources, purged once the partition's checkpoint settles its source",
		},
		{
			Store: FanoutStateBucket, Form: "owner.router", Count: FanoutOne, MaxBytes: listenerwire.FanoutOwnerMaxBytes,
			Source: "listenerwire.FanoutOwner at FanoutOwnerMaxBytes; the read-once arm's one router slot",
		},
		{
			Store: FanoutStateBucket, Form: "checkpoint.router", Count: FanoutOne, MaxBytes: listenerwire.FanoutCheckpointMaxBytes,
			Source: "listenerwire.FanoutCheckpoint at FanoutCheckpointMaxBytes; the read-once arm's one router slot",
		},
		{
			Store: FanoutLivenessBucket, Form: "<partition>", Count: FanoutPerPartition, MaxBytes: listenerwire.FanoutLivenessMaxBytes,
			Source: "listenerwire.FanoutLiveness at FanoutLivenessMaxBytes, measured by TestTheLargestFanoutLivenessEncodesWithinItsStatedBytes; one key for each partition owner, gone fanoutLivenessAge after its last renewal",
		},
		{
			Store: FanoutLivenessBucket, Form: "router", Count: FanoutOne, MaxBytes: listenerwire.FanoutLivenessMaxBytes,
			Source: "listenerwire.FanoutLiveness at FanoutLivenessMaxBytes; the read-once arm's one router slot",
		},
		{
			Store: fanoutNotificationsStream, Form: native.CopyFencePrefix + "<partition>", Count: FanoutPerPartition, MaxBytes: listenerwire.FanoutFenceMaxBytes,
			Source: "listenerwire.FanoutFence at FanoutFenceMaxBytes, measured by TestTheLargestFanoutFenceEncodesWithinItsStatedBytes; one subject for each partition, which keeps one version with no TTL, and two while its owner replaces it",
		},
		{
			Store: fanoutNotificationsStream, Form: native.CopyFencePrefix + "router", Count: FanoutOne, MaxBytes: listenerwire.FanoutFenceMaxBytes,
			Source: "listenerwire.FanoutFence at FanoutFenceMaxBytes; the read-once arm's one router slot, one version with no TTL, and two while its owner replaces it",
		},
		{
			Store: native.MailboxStream, Form: native.MailboxFencePrefix + "<partition>", Count: FanoutPerPartition, MaxBytes: listenerwire.FanoutFenceMaxBytes,
			Source: "listenerwire.FanoutFence at FanoutFenceMaxBytes; one subject for each partition, which keeps one version with no TTL, and two while its owner replaces it",
		},
		{
			Store: fanoutNotificationsStream, Form: native.AuthorityRecordPrefix + "<owner>.<repo>", Count: FanoutPerWrite,
			Unresolved: "the encoded maximum of listenerwire.CatchupRepositoryAuthorityRecord, which listenerwire does not state: its list of projects has no bound of its own",
			Source:     "one record for each change of a repository's set, and one for each repository with a set in force at least once each 24 hours (protocol.AuthorityRewriteInterval), each kept for ENVOY_NOTIFICATIONS' age",
		},
		{
			Store: fanoutNotificationsStream, Form: native.AuthorityPassSubject, Count: FanoutPerWrite,
			Unresolved: "the encoded maximum of listenerwire.CatchupPassRecord, which listenerwire does not state: its list of projects has no bound of its own",
			Source:     "one record for each pass of partition 0's authority writer, one each store.AuthorityPassEvery, each kept for ENVOY_NOTIFICATIONS' age",
		},
		{
			Store: fanoutNotificationsStream, Form: "notifications.envoy.retire.<partition>", Count: FanoutPerWrite, MaxBytes: listenerwire.CatchupOwnerRetirementRequestMaxBytes,
			Source: "listenerwire.CatchupOwnerRetirementRequest at CatchupOwnerRetirementRequestMaxBytes, measured by TestTheLargestCatchupContextValuesEncodeWithinTheirStatedBytes; one request for each context of a session absent past the 72-hour absence bound, and again each hour in which no retirement lands while the session stays absent, each kept for ENVOY_NOTIFICATIONS' age",
		},
	}
}
