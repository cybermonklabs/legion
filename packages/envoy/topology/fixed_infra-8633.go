package topology

import (
	"math"
	"strconv"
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
	// state context.<partition>.<sid>.<ctx>, the router's private routing.router.<sid>.<ctx>,
	// each re-store's nonce nonce.<partition>.<copy id>, until its source settles, and the wakes
	// owed to each session that ENVOY_NOTIFICATIONS refused, wake.<partition>.<h> (FanoutOwner,
	// FanoutCheckpoint, FanoutAuthorityState, FanoutContextState, FanoutNonce and FanoutWake).
	// A partition owner writes its owner key by compare-and-set on its revision.
	// Every state mutation, including nonce creation and the router's view,
	// commits in an atomic batch fenced by the owner revision.
	FanoutStateBucket = "envoy_fanout"
	// FanoutLivenessBucket holds one key for each partition, <partition>, whose owner renews it
	// (listenerwire.FanoutLiveness); a readiness report reads every partition's.
	FanoutLivenessBucket = "envoy_fanout_liveness"
)

// fanoutStateMaxValueBytes is FanoutStateBucket's largest value: the largest encoded maximum of the
// records it stores, listenerwire's FanoutOwnerMaxBytes, FanoutCheckpointMaxBytes,
// FanoutNonceMaxBytes, FanoutContextStateMaxBytes, FanoutAuthorityStateMaxBytes and
// FanoutWakeMaxBytes, each measured by listenerwire/fanout_live_test.go, which is the authority
// state's.
var fanoutStateMaxValueBytes = max(
	listenerwire.FanoutOwnerMaxBytes,
	listenerwire.FanoutCheckpointMaxBytes,
	listenerwire.FanoutNonceMaxBytes,
	listenerwire.FanoutContextStateMaxBytes,
	listenerwire.FanoutAuthorityStateMaxBytes,
	listenerwire.FanoutWakeMaxBytes,
	listenerwire.ReadinessHealthMaxBytes(listenerwire.FanoutMaxPartitions, true),
)

// fanoutLivenessAge is FanoutLivenessBucket's age: three and a half times the two seconds at which
// an owner renews its partition's key, so a renewal that lands up to five seconds late keeps the
// key, and an owner silent for seven seconds no longer reads as alive.
const fanoutLivenessAge = 7 * time.Second

// FanoutStateFixedSettings declares FanoutStateBucket without capacity: one version of each key on
// file storage at three replicas, no age limit, atomic batch publishes, which a partition owner's
// state batch is, per-message TTLs, which the purge marker of each settled nonce key carries so
// that it leaves the bucket rather than stay for good under no age limit, as each recovery point
// carries its own, and a value limit of the largest record's encoded maximum, the authority
// state's, plus FanoutStateBatchHeader's block with the commit, the longest header block of any
// state batch message, a witnessed checkpoint's, plus RequestInfoHeaderMaxBytes, the
// Nats-Request-Info line that each write gains as it crosses the fan-out account's service import
// into the store account: nats-server holds a message's header block and its value together to
// the stream's max_msg_size, and checks an atomic batch's message before it removes that line.
// The largest value and the longest header block never meet in one message, since an authority
// state carries no witness lines, so the limit holds every write with room. It is not a row
// of Declared: its byte limit is capacity sized from the reviewed partition count and the live and
// absent contexts at fan-out's encoded maxima, inputs not yet measured, so production provisions
// none of it until the provisioning table's owner adds a row derived from this value. Each call
// returns fresh values, which a caller may change.
func FanoutStateFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       FanoutStateBucket,
			History:      1,
			MaxValueSize: int32(fanoutStateMaxValueBytes + fanoutHeaderBytes(FanoutStateBatchHeader(FanoutStateBucket, true)) + RequestInfoHeaderMaxBytes),
			Storage:      nats.FileStorage,
			Replicas:     3,
		},
		AllowAtomic: true,
		AllowMsgTTL: true,
		Owner:       "INFRA-8633",
		Source:      "dispatch://INFRA-8633/spec#b-fanout-engine (R5: the owner revision and the state batches of envoy_fanout); dispatch://INFRA-8633/artifact/plan-md, Names (the keys of envoy_fanout) and task f-wire (one history, no age, allow_atomic, max_value_size from the encoded maxima); max_value_size adds the longest header block of a state batch's message, a witnessed checkpoint's (FanoutStateBatchHeader, held to internal/fanout/store's stateBatchHeader by TestTheLongestStateBatchHeaderIsTopologys), which nats-server v2.15.4 counts with the value, and RequestInfoHeaderMaxBytes, the Nats-Request-Info line each write gains across the fan-out account's import into the store account, which nats-server v2.15.4 counts for an atomic batch's message before it removes it (server/stream.go, processJetStreamAtomicBatchMsg); allow_msg_ttl for the expiring purge markers of settled nonce keys; capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// FanoutLivenessFixedSettings declares FanoutLivenessBucket without capacity: one version of each
// key on file storage at three replicas, each key gone fanoutLivenessAge after its last write, and
// a value limit of listenerwire.FanoutLivenessMaxBytes plus the header block of the compare-and-set
// by which an owner renews its key (jetstream.KeyValue.Update), NATS/1.0 and its expected last
// subject sequence at a uint64's 20 digits, plus RequestInfoHeaderMaxBytes, the Nats-Request-Info
// line that the renewal gains as it crosses the fan-out account's service import into the store
// account: nats-server holds a message's header block and its value together to the stream's
// max_msg_size, and on a stream of three replicas checks them before it removes that line. It is
// not a row of Declared: its byte limit is capacity sized from the reviewed partition count, an
// input not yet decided, so production provisions none of it until the provisioning table's owner
// adds a row derived from this value. Each call returns fresh values, which a caller may change.
func FanoutLivenessFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       FanoutLivenessBucket,
			History:      1,
			TTL:          fanoutLivenessAge,
			MaxValueSize: int32(listenerwire.FanoutLivenessMaxBytes + fanoutLivenessHeaderBytes() + RequestInfoHeaderMaxBytes),
			Storage:      nats.FileStorage,
			Replicas:     3,
		},
		Owner:  "INFRA-8633",
		Source: "dispatch://INFRA-8633/spec#b-fanout-ops-replay (R7: readiness while every partition has an active owner); dispatch://INFRA-8633/artifact/plan-md, Names (the two-second liveness renewal and seven-second age) and task f-wire; max_value_size adds the header block of the compare-and-set renewal, which nats-server v2.15.4 counts with the value, and RequestInfoHeaderMaxBytes, the Nats-Request-Info line the renewal gains across the fan-out account's import into the store account, which nats-server v2.15.4 counts on a stream of three replicas before it removes it (server/jetstream_cluster.go, processClusteredInboundMsg); capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

func fanoutLivenessHeaderBytes() int {
	return fanoutHeaderBytes([]string{nats.ExpectedLastSubjSeqHdr + ": " + strconv.FormatUint(math.MaxUint64, 10)})
}

// ControlStream is ENVOY_CONTROL, which holds partition 0's control fence and the leading copy of
// each of its pass records, on ControlFanoutPrefix, and catch-up's witness and visibility records
// beside them, every subject under ControlSubjects.
const ControlStream = "ENVOY_CONTROL"

// ControlSubjects is ENVOY_CONTROL's one subject filter, which ENVOY_NOTIFICATIONS' explicit
// subject list leaves out, and ControlFanoutPrefix the part of it fan-out writes: its control
// fence, notifications.envoy.control.fanout.fence.0, and its pass copies,
// notifications.envoy.control.fanout.pass.
const (
	ControlSubjects     = "notifications.envoy.control.>"
	ControlFanoutPrefix = "notifications.envoy.control.fanout."
)

// controlAge is ENVOY_CONTROL's age: a catch-up confirmation lives at least 24 hours plus its
// read bounds, and the pass copy it names must outlive it, while it stays below
// ENVOY_NOTIFICATIONS' 72 hours, so the stream never holds a copy its pass outlived there.
const controlAge = 48 * time.Hour

// ControlFixedSettings declares ControlStream without capacity: ControlSubjects on file storage at
// three replicas, ENVOY_NOTIFICATIONS' own, each message kept controlAge, deletes, purges and
// per-message TTLs refused, so only age takes a message from it, and discard new, so a write
// refused for room stores nothing and is made again once room returns, as ENVOY_NOTIFICATIONS'
// are. No write of fan-out's there carries a Nats-Msg-Id, so its duplicate window is nats-server's
// default. It is not a row of Declared: its byte limit is the provisioning table's row, sized from
// fan-out's pass copies, validation records and control-fence versions over controlAge and from
// catch-up's records (FanoutPersistedKinds), so production provisions none of it until that row
// exists. Each call returns fresh values, which a caller may change.
func ControlFixedSettings() Store {
	return Store{
		Stream: &nats.StreamConfig{
			Name:       ControlStream,
			Subjects:   []string{ControlSubjects},
			Retention:  nats.LimitsPolicy,
			MaxAge:     controlAge,
			Duplicates: 2 * time.Minute,
			Discard:    nats.DiscardNew,
			DenyDelete: true,
			DenyPurge:  true,
			Storage:    nats.FileStorage,
			Replicas:   3,
		},
		Owner:  "INFRA-8633",
		Source: "dispatch://INFRA-8633/artifact/plan-md, task f-lead (ENVOY_CONTROL: notifications.envoy.control.>, deletes, purges and per-message TTLs refused, discard new, ENVOY_NOTIFICATIONS' replicas and placement, a 48-hour age below ENVOY_NOTIFICATIONS' 72); capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// fanoutNotificationsStream is ENVOY_NOTIFICATIONS, which holds fan-out's sources, its copy fences
// and its control records. internal/bus names it, and this package cannot import internal/bus.
const fanoutNotificationsStream = "ENVOY_NOTIFICATIONS"

// FanoutCount is how many of one persisted kind fan-out keeps, the factor by which a capacity term
// multiplies the kind's byte bound.
type FanoutCount string

// The counts of fan-out's persisted kinds.
const (
	// FanoutPerPartition is one for each partition: one key, or one mailbox-fence subject that keeps
	// one version, and two while its owner replaces it.
	FanoutPerPartition FanoutCount = "per partition"
	// FanoutPerProjectOnEachPartition is one for each project of the authority writer's list, on
	// each partition.
	FanoutPerProjectOnEachPartition FanoutCount = "per project on each partition"
	// FanoutPerContext is one for each live context and for each absent context that the 72-hour
	// absence bound keeps.
	FanoutPerContext FanoutCount = "per context"
	// FanoutPerSession is one for each session with a registered context, live or absent.
	FanoutPerSession FanoutCount = "per session with a registered context, live or absent"
	// FanoutPerDecidedCopy is Batch × C on each partition: one nonce key for each copy or marker
	// of the decided sources above the partition's committed checkpoint, of which it holds at most
	// Batch (ENVOY_FANOUT_BATCH), each source at most C copies, its largest recipient count times
	// the context cap; the committed checkpoint purges the keys of the sources it settles.
	FanoutPerDecidedCopy FanoutCount = "Batch × C: nonce keys of the decided sources above a partition's committed checkpoint"
	// FanoutPerNonceMarker is M × Batch × C on each partition: one purge marker for each nonce key
	// a commit settles, each kept its one-second Nats-TTL, M the most checkpoint commits the
	// partition makes in one second.
	FanoutPerNonceMarker FanoutCount = "M × Batch × C: purge markers of a partition's settled nonce keys within their one-second TTL"
	// FanoutPerRecoveryPoint is 1,440 + 72 on each partition: one recovery point for each minute of
	// its owner's clock, kept 24 hours, the first of each hour kept 96 hours.
	FanoutPerRecoveryPoint FanoutCount = "1,440 + 72 per partition: recovery points, one each minute kept 24 hours, the first of each hour kept 96 hours"
	// FanoutOne is one in all.
	FanoutOne FanoutCount = "one"
	// FanoutPerWrite is one for each write until its stream's age or its per-message TTL expires.
	FanoutPerWrite FanoutCount = "per write the stream keeps"
	// FanoutPerConfirmedRegistration is R_reg: one registration marker for each confirmed
	// registration.
	FanoutPerConfirmedRegistration FanoutCount = "R_reg: confirmed registrations over 72 hours"
	// FanoutPerUnknownContext is R_ctx: one context_unknown marker in each mailbox of a context's
	// session for each loss of that context's resolution, every one of which follows a restore of
	// ENVOY_NOTIFICATIONS or envoy_context_records.
	FanoutPerUnknownContext FanoutCount = "R_ctx: context_unknown markers stored over 72 hours"
	// FanoutPerRebuiltMailbox is R_rebuild: one rebuild_complete marker in each mailbox subject
	// written after each restore.
	FanoutPerRebuiltMailbox FanoutCount = "R_rebuild: mailbox subjects written after restores over 72 hours"
	// FanoutPerOwnerTermMailbox is R_term: one term marker in each mailbox subject written in each
	// owner term, and in each in-place recovery that changes the mailbox identity.
	FanoutPerOwnerTermMailbox FanoutCount = "R_term: mailbox subjects written per owner term over 72 hours"
	// FanoutPerGapMarker is R_gap: every repository_withheld, retention and stream_replaced marker
	// stored, counted per mailbox, with no copy subtracted, since a recovery stores each gap in
	// every registered mailbox whatever sources that context followed.
	FanoutPerGapMarker FanoutCount = "R_gap: gap markers stored per mailbox over 72 hours"
	// FanoutPerPartitionZeroTermSubject is K + 1: one validation record on each key subject that
	// partition 0's owner proves or writes in each owner term, and on the pass subject, and again
	// after each writer hold that gives ENVOY_NOTIFICATIONS a new identity.
	FanoutPerPartitionZeroTermSubject FanoutCount = "K + 1: authority subjects proved or written per owner term of partition 0 over 72 hours"
	// FanoutPerCopyFenceWrite is 3 + T + F × 72 h for each partition and for the router slot: a
	// copy-fence version for each daily refresh in 72 hours, three, one for each owner term the slot
	// began in 72 hours, T, and F for each of 72 hours, F the most copy-fence stores other than
	// refreshes and takeovers a slot makes in an hour of a run (retried acquisitions, repairs and
	// the store before a control record written again), each kept until ENVOY_NOTIFICATIONS' age,
	// since no write deletes one.
	FanoutPerCopyFenceWrite FanoutCount = "3 + T + F × 72 h: copy-fence versions per partition and for the router slot over 72 hours"
	// FanoutPerControlFenceWrite is partition 0's control-fence versions, counted as the copy
	// fence's are with ENVOY_CONTROL's 48 hours in place of 72: one for each daily refresh, two,
	// one for each owner term of partition 0 over the busiest 48 hours, T, and F for each of 48
	// hours, each kept until ENVOY_CONTROL's age, since no write deletes one.
	FanoutPerControlFenceWrite FanoutCount = "2 + T + F × 48 h: control-fence versions of partition 0 over 48 hours"
	// FanoutPerControlPass is one leading pass copy for each pass of partition 0's authority
	// writer, one each 30 seconds, over ENVOY_CONTROL's 48 hours.
	FanoutPerControlPass FanoutCount = "5,760: pass copies, one each 30 seconds over 48 hours"
	// FanoutPerControlValidation is V: one validation record on ENVOY_CONTROL's pass subject in
	// each owner term of partition 0, and one for each change of ENVOY_CONTROL's identity its owner
	// takes in place, over 48 hours.
	FanoutPerControlValidation FanoutCount = "V: owner terms of partition 0 and in-place identity changes of ENVOY_CONTROL over 48 hours"
)

// passRecordMaxBytes is the pass codec's encoded maximum at protocol 5,
// listenerwire.CatchupPassRecord with CatchupAuthorityProjectsMax project lines, both identities at
// their longest, every sequence and both revisions at their largest and refused_added at
// CatchupAuthorityIndexKeysMax, measured by
// TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor.
const passRecordMaxBytes = 53350

// fanoutPointMaxBytes is a recovery point's value at its longest, both its sequences at their
// largest, measured by store's TestTheLargestRecoveryPointFitsItsStatedBytes.
const fanoutPointMaxBytes = 80

// FanoutPersistedKind is one row of fan-out's persisted-kind inventory, with the counts and byte
// bound from which its store's row in the provisioning table is sized.
type FanoutPersistedKind struct {
	// Store is the bucket or stream that holds the kind.
	Store string
	// Form is the kind's key in a bucket, or its subject in a stream, with each variable token in
	// angle brackets: <partition> is a partition's number, and router is the read-once arm's slot.
	Form string
	// Count is how many records of this row fan-out keeps, with each kind's term in Counts where set.
	Count FanoutCount
	// Counts is the count of each record kind a row of several kinds holds, by kind; nil for a row
	// of one kind, which Count alone counts.
	Counts map[string]FanoutCount
	// MaxBytes bounds one encoded value or record body, excluding headers and storage overhead.
	// It is 0 for a bodyless record or an unstated bound.
	MaxBytes int
	// StoredMaxBytes bounds the complete stored record, including its subject, header block and
	// storage overhead, under contextCap. It is nil where only the value or body is bounded.
	StoredMaxBytes func(contextCap int) (int, error)
	// Unresolved names missing measured inputs or unstated bounds, and is empty when none are
	// missing.
	Unresolved string
	// Source is where the count, byte bounds and unresolved inputs come from.
	Source string
}

// FanoutPersistedKinds is every kind of key and record that fan-out persists, in one closed list,
// each with its capacity term: in FanoutStateBucket each partition's owner key, checkpoint and
// recovery points, each context's state, each project's authority state on each partition, each
// nonce key and its purge marker, each wake key, and the router slot's owner key and checkpoint; in
// FanoutLivenessBucket each partition's key and the router slot's; both fences of each partition
// and the router slot's copy fence; mailbox markers in ENVOY_MAILBOXES; authority records and pass
// records, each beside the validation records of its subject and the pass subject beside a
// takeover's repair copy, the authority index and owners' retirement requests in
// ENVOY_NOTIFICATIONS; and partition 0's control fence and its pass copies, beside the validation
// records of their subject, in ENVOY_CONTROL. Each call returns fresh values, which a caller may
// change.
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
			Store: FanoutStateBucket, Form: "readiness", Count: FanoutOne, MaxBytes: listenerwire.ReadinessHealthMaxBytes(listenerwire.FanoutMaxPartitions, true),
			Source: "H(P), the encoded readiness health body for P partitions, bounded by H(256) with the optional router slot; ReadinessHealthMaxBytes is measured by TestTheLargestReadinessHealthBodyEncodesWithinItsStatedBytes; one partition-zero owner-fenced key",
		},
		{
			Store: FanoutStateBucket, Form: "point.<partition>.<mailboxes>.<source>.<covered>.<minute>", Count: FanoutPerRecoveryPoint, MaxBytes: fanoutPointMaxBytes,
			Source: "a recovery point's value, a JSON object of its source start and its open rebuild's floor, at most 80 bytes, measured by store's TestTheLargestRecoveryPointFitsItsStatedBytes, which prints its largest key and stored record; one for each minute of the owner's clock in which it commits or ticks, kept by its Nats-TTL of 24 hours, and the first of each hour by one of 96 hours, so 1,440 + 72 a partition",
		},
		{
			Store: FanoutStateBucket, Form: "context.<partition>.<sid>.<ctx>", Count: FanoutPerContext, MaxBytes: listenerwire.FanoutContextStateMaxBytes,
			Source: "listenerwire.FanoutContextState at FanoutContextStateMaxBytes, measured by TestTheLargestFanoutContextStateEncodesWithinItsStatedBytes, which holds the digests of a context's accepted and followed topics, the number of its authority parts, its cut and its retirement sequence, and no topic text; one state for each live context and for each absent context that the 72-hour absence bound keeps (protocol.AbsenceLimit)",
		},
		{
			Store: FanoutStateBucket, Form: "authority.<partition>.<project>", Count: FanoutPerProjectOnEachPartition, MaxBytes: listenerwire.FanoutAuthorityStateMaxBytes,
			Source: "listenerwire.FanoutAuthorityState at FanoutAuthorityStateMaxBytes, which its encoder and decoder refuse past, measured by TestTheLargestFanoutAuthorityStateEncodesWithinItsStatedBytes; one for each project of the authority writer's list, as each partition applied it; envoy_fanout's largest value, which a batch of authority states can end on (store's storeFloors), so it is stored under a state batch message's header block with the commit and no witness, Nats-TTL or purge line, at most 284 bytes (store's TestTheLongestStateBatchHeaderIsTopologys), and written across the fan-out account's import, which adds a Nats-Request-Info line of at most RequestInfoHeaderMaxBytes that the stream counts and does not store; the bucket's value limit is this value, FanoutStateBatchHeader's longer block and that line together, measured by TestEachFanoutBucketStoresItsLargestValueUnderItsWritesHeaderAtItsLimit",
		},
		{
			Store: FanoutStateBucket, Form: "nonce.<partition>.<copy id>", Count: FanoutPerDecidedCopy, MaxBytes: listenerwire.FanoutNonceMaxBytes,
			Counts: map[string]FanoutCount{"nonce key": FanoutPerDecidedCopy, "purge marker": FanoutPerNonceMarker},
			Source: "listenerwire.FanoutNonce at FanoutNonceMaxBytes, measured by TestTheLargestFanoutNonceEncodesWithinItsStatedBytes; at most one for each copy or marker of the decided sources above a partition's committed checkpoint, at most Batch × C, purged once that checkpoint settles its source; each purge leaves a marker with no value that its Nats-TTL of one second (store's nonceMarkerTTL) removes, at most M × Batch × C (decision 30); C, the largest recipient count of a source times the context cap, and M, the most checkpoint commits a partition makes in one second, are unmeasured: INFRA-8286's next version's recipient histogram, INFRA-8632's next spec version's context cap and the deciding run's report",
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
			Store: FanoutStateBucket, Form: "wake.<partition>.<h>", Count: FanoutPerSession, MaxBytes: listenerwire.FanoutWakeMaxBytes,
			Source: "listenerwire.FanoutWake at FanoutWakeMaxBytes, measured by TestTheLargestFanoutWakeEncodesWithinItsStatedBytes, which holds at most FanoutWakeProjectsMax owed wakes, one for each project of ENVOY_FANOUT_PROJECTS; at most one key on its partition for each session the partition's owner owes a wake it could not send, h the SHA-256 of the session id, deleted once it holds none",
		},
		{
			Store: FanoutStateBucket, Form: "routing.router.<sid>.<ctx>", Count: FanoutPerContext, MaxBytes: listenerwire.FanoutContextStateMaxBytes,
			Source: "listenerwire.FanoutContextState at FanoutContextStateMaxBytes; one private view entry for each context applied by the read-once router, saved with its checkpoint in owner-fenced batches; topic texts and authority bytes remain in envoy_context_records; the router-context count, complete stored-key/header envelope and ten-times transfer bytes remain unmeasured",
		},
		{
			Store: FanoutLivenessBucket, Form: "<partition>", Count: FanoutPerPartition, MaxBytes: listenerwire.FanoutLivenessMaxBytes,
			Source: "listenerwire.FanoutLiveness at FanoutLivenessMaxBytes, measured by TestTheLargestFanoutLivenessEncodesWithinItsStatedBytes; one key for each partition owner, gone fanoutLivenessAge after its last renewal; each renewal is a compare-and-set whose header block takes at most 71 bytes, written across the fan-out account's import, which adds a Nats-Request-Info line of at most RequestInfoHeaderMaxBytes that the stream counts and does not store, so the bucket's value limit is the three together, measured by TestEachFanoutBucketStoresItsLargestValueUnderItsWritesHeaderAtItsLimit",
		},
		{
			Store: FanoutLivenessBucket, Form: "router", Count: FanoutOne, MaxBytes: listenerwire.FanoutLivenessMaxBytes,
			Source: "listenerwire.FanoutLiveness at FanoutLivenessMaxBytes, under the same compare-and-set header block of at most 71 bytes; the read-once arm's one router slot",
		},
		{
			Store: fanoutNotificationsStream, Form: native.CopyFencePrefix + "<partition>", Count: FanoutPerCopyFenceWrite, MaxBytes: listenerwire.FanoutFenceMaxBytes,
			Source: "listenerwire.FanoutFence at FanoutFenceMaxBytes, measured by TestTheLargestFanoutFenceEncodesWithinItsStatedBytes; one subject for each partition, which keeps each version with no TTL until ENVOY_NOTIFICATIONS' age deletes it (decision 29): one from each daily refresh (store.FenceRefreshEvery), one from each owner term's install and F from each hour's other stores; T, the owner terms each partition begins over 72 hours, and F are unmeasured: the deciding run's takeovers, its report and deployment rollouts",
		},
		{
			Store: fanoutNotificationsStream, Form: native.CopyFencePrefix + "router", Count: FanoutPerCopyFenceWrite, MaxBytes: listenerwire.FanoutFenceMaxBytes,
			Source: "listenerwire.FanoutFence at FanoutFenceMaxBytes; the read-once arm's one router slot, which keeps each version with no TTL until ENVOY_NOTIFICATIONS' age deletes it (decision 29): one from each daily refresh, one from each router term's install and F from each hour's other stores; T, the router terms over 72 hours, and F are unmeasured: the deciding run's router takeovers, its report and deployment rollouts",
		},
		{
			Store: native.MailboxStream, Form: native.MailboxFencePrefix + "<partition>", Count: FanoutPerPartition, MaxBytes: listenerwire.FanoutFenceMaxBytes,
			Source: "listenerwire.FanoutFence at FanoutFenceMaxBytes; one subject for each partition, which keeps one version with no TTL, and two while its owner replaces it",
		},
		{
			Store: native.MailboxStream, Form: native.SessionMailboxPrefix + "<sid>.<ctx>", Count: FanoutPerWrite,
			StoredMaxBytes: fanoutMailboxMarkerStoredMaxBytes,
			Counts: map[string]FanoutCount{
				native.MarkerRegistration:        FanoutPerConfirmedRegistration,
				native.GapKindContextUnknown:     FanoutPerUnknownContext,
				native.MarkerRebuildComplete:     FanoutPerRebuiltMailbox,
				native.MarkerTerm:                FanoutPerOwnerTermMailbox,
				native.GapKindRepositoryWithheld: FanoutPerGapMarker,
				native.GapKindRetention:          FanoutPerGapMarker,
				native.GapKindStreamReplaced:     FanoutPerGapMarker,
			},
			Unresolved: "R_reg (confirmed registrations accumulated over 72 hours): the registration census count is unmeasured; R_ctx (context_unknown markers stored over 72 hours: at most the restores of ENVOY_NOTIFICATIONS and envoy_context_records in 72 hours, 3 (dispatch://INFRA-7052/comment/2dfd7dc7-4b7b-4b35-9375-488b98cf7ec9), times the contexts registered at one times, times the mailboxes of each session): the registered contexts and the mailboxes of each session at one times are unmeasured; R_rebuild (mailbox subjects written after each restore accumulated over 72 hours: at most 3 restores in 72 hours (dispatch://INFRA-7052/comment/2dfd7dc7-4b7b-4b35-9375-488b98cf7ec9), times the mailboxes each restore rebuilds): the mailboxes each restore rebuilds are unmeasured; R_term (mailbox subjects written in each owner term accumulated over 72 hours, plus each in-place recovery that changes the mailbox identity): the deciding run's takeovers and deployment rollouts/failovers are unmeasured; R_gap (repository_withheld, retention and stream_replaced markers stored per mailbox accumulated over 72 hours, the stream_replaced markers from at most 3 restores in 72 hours (dispatch://INFRA-7052/comment/2dfd7dc7-4b7b-4b35-9375-488b98cf7ec9)): retention passes and withheld sources, with the registered mailboxes each reaches, and the registered mailboxes each restore reaches, are unmeasured",
			Source:     "every listenerwire.FanoutMarkerKinds kind, encoded by native.BuildFanoutMarkerHeader, has no body and a header bounded by native.CopyHeaderMaxBytes(cap); StoredRecordBytes of the maximum session mailbox subject (2,006 bytes) and that header, 22 + 2,006 + 4 + native.CopyHeaderMaxBytes(cap) + 8 = 6,843 + 65 * cap complete stored bytes, measured against the server by TestTheStoredSizeMatchesTheBytesTheServerStores; native.FanoutCopyTTL keeps each marker 72 hours; the marker part is 10 * (R_reg + R_ctx + R_rebuild + R_term + R_gap) * (6,843 + 65 * cap) bytes; R_gap counts every gap marker per mailbox with no session copy subtracted, since store's recoverCheckpoint and storeInRegistered store each recovery gap in every registered mailbox",
		},
		{
			Store: fanoutNotificationsStream, Form: native.AuthorityRecordPrefix + "<owner>.<repo>", Count: FanoutPerWrite,
			Counts:     map[string]FanoutCount{"record": FanoutPerWrite, "validation record": FanoutPerPartitionZeroTermSubject},
			Unresolved: "R_auth (keys' records stored over 72 hours): the rate of change of the keys' sets is unmeasured; K (key subjects proved or written in each owner term of partition 0 over 72 hours, and in each writer hold that gives ENVOY_NOTIFICATIONS a new identity): the deciding run's takeovers of partition 0 and the in-place restores are unmeasured",
			Source:     "listenerwire.CatchupRepositoryAuthorityRecord at CatchupAuthorityRepositoriesMax repositories and CatchupAuthorityProjectsMax projects encodes in 6,194 bytes, measured by TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor; one record for each change of a key's sets, and one for each key with a set in force at least once each 24 hours (protocol.AuthorityRewriteInterval); a validation record has an empty body and a header line of 50 bytes at the largest sequence (listenerwire.CatchupAuthorityValidationHeader), one on each key subject partition 0's owner proves or writes in its term; each kept for ENVOY_NOTIFICATIONS' age",
		},
		{
			Store: fanoutNotificationsStream, Form: native.AuthorityPassSubject, Count: FanoutPerWrite,
			Counts:     map[string]FanoutCount{"record": FanoutPerWrite, "repair copy": FanoutPerWrite, "validation record": FanoutPerPartitionZeroTermSubject},
			Unresolved: "the pass subject's validation records over 72 hours, one in each owner term of partition 0 and each writer hold that gives ENVOY_NOTIFICATIONS a new identity: the deciding run's takeovers of partition 0 and the in-place restores are unmeasured",
			Source:     "listenerwire.CatchupPassRecord at CatchupAuthorityProjectsMax project lines encodes in 53,350 bytes, measured by TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor; one record for each pass of partition 0's authority writer, one each store.AuthorityPassEvery; a repair copy is a stopped owner's pass, which ENVOY_CONTROL's leading copy carried, stored once by the next owner's takeover in place of the pass that owner never stored, so it is one of those records and adds none; a validation record has an empty body and a header line of 50 bytes at the largest sequence; each kept for ENVOY_NOTIFICATIONS' age",
		},
		{
			Store: fanoutNotificationsStream, Form: native.AuthorityIndexSubject, Count: FanoutPerWrite,
			Unresolved: "the indexes stored over 72 hours, one in each pass after a key's record changed, each 24-hour rewrite and each owner term of partition 0: the rate of change of the keys' sets and the deciding run's takeovers are unmeasured",
			Source:     "listenerwire.CatchupAuthorityIndex at CatchupAuthorityIndexKeysMax keys, which partition 0's authority writer never passes (store.AuthorityWriter), encodes in 69,623 bytes, measured by TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor; one index for each pass that stored a key's record and each pass that stores every set again, each kept for ENVOY_NOTIFICATIONS' age",
		},
		{
			Store: fanoutNotificationsStream, Form: "notifications.envoy.retire.<partition>", Count: FanoutPerWrite, MaxBytes: listenerwire.CatchupOwnerRetirementRequestMaxBytes,
			Source: "listenerwire.CatchupOwnerRetirementRequest at CatchupOwnerRetirementRequestMaxBytes, measured by TestTheLargestCatchupContextValuesEncodeWithinTheirStatedBytes; one request for each context of a session absent past the 72-hour absence bound, and again each hour in which no retirement lands while the session stays absent, each kept for ENVOY_NOTIFICATIONS' age",
		},
		{
			Store: ControlStream, Form: ControlFanoutPrefix + "fence.0", Count: FanoutPerControlFenceWrite, MaxBytes: listenerwire.FanoutFenceMaxBytes,
			Source: "listenerwire.FanoutFence at FanoutFenceMaxBytes; partition 0's control fence, which keeps each version with no TTL until ENVOY_CONTROL's 48-hour age deletes it: one from each daily refresh (store.FenceRefreshEvery), one from each owner term's install, and F, as the copy fence's term counts it; T, the owner terms of partition 0 over the busiest 48 hours, and F are unmeasured: the deciding run's takeovers of partition 0 and deployment rollouts",
		},
		{
			Store: ControlStream, Form: ControlFanoutPrefix + "pass", Count: FanoutPerWrite, MaxBytes: passRecordMaxBytes,
			Counts: map[string]FanoutCount{"pass copy": FanoutPerControlPass, "validation record": FanoutPerControlValidation},
			Source: "a pass copy is listenerwire.CatchupPassRecord at its encoded maximum, 53,350 bytes, measured by TestTheLargestAuthorityRecordAndIndexEncodeBelowTheSourceLimitFloor, one for each pass of partition 0's authority writer, one each store.AuthorityPassEvery; a validation record has an empty body and a header line of 50 bytes at the largest sequence (listenerwire.CatchupAuthorityValidationHeader), one in each owner term of partition 0 and one for each in-place change of ENVOY_CONTROL's identity; each kept for ENVOY_CONTROL's 48-hour age; V is unmeasured: the deciding run's takeovers of partition 0 and the in-place restores of ENVOY_CONTROL",
		},
	}
}

func fanoutMailboxMarkerStoredMaxBytes(contextCap int) (int, error) {
	header, err := native.CopyHeaderMaxBytes(contextCap)
	if err != nil {
		return 0, err
	}
	const mailboxSubjectMaxBytes = len(native.SessionMailboxPrefix) + native.NativeSessionIDMaxBytes + 1 + 64
	return StoredRecordBytes(mailboxSubjectMaxBytes, header, 0), nil
}

// StoredRecordBytes is the bytes a stream's stored bytes count for one message whose subject,
// header block and data are subject, header and data bytes long, header 0 for a message with no
// header: nats-server's file store keeps it as one record of its length, sequence, time and
// subject length, the subject, the header block's length where it has one, the block, the data and
// a hash (fileStoreMsgSizeRaw, nats-server v2.15.4). A header block counts as the stream stores
// it: NATS/1.0 and CRLF, a line and CRLF for each value, and a CRLF.
func StoredRecordBytes(subject, header, data int) int {
	if header == 0 {
		return 22 + subject + data + 8
	}
	return 22 + subject + 4 + header + data + 8
}
