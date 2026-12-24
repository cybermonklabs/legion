package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The names of the mark stores, which the fixed settings below declare and Declared does not
// provision.
const (
	// SessionMarksBucket holds fan-out's mark.<sid> records, the held.<sid> key of each session an
	// owner holds, the keys fanout-identity, ends-identity, reconcile-gen and fanout-fence, and the
	// hold's hold.barrier and the role service's roles-fence.
	SessionMarksBucket = native.MarksBucket
	// SessionEndsBucket holds the owners' end keys end.<owner>.<sid>, the operator's end keys
	// end.<owner>.<sid>.op, and the hold's hold.barrier.
	SessionEndsBucket = native.EndsBucket
)

// MarkStandingMax is M, the most marks standing at once: ten times the live sessions of the
// marked-mail problem's table.
const MarkStandingMax = 21_700

// MarkWindowMinutes is W, the longest an end key or an ended record stays, in minutes: twice the
// end-key keep of 96 hours from fan-out's answer, plus the 24 hours within which that answer comes
// while a writer hold of ENVOY_MAILBOXES may stand, 216 hours.
const MarkWindowMinutes = 12_960

// MarkTombstoneKeepMinutes is the tombstone keep, in minutes: a markcopy.<sid> tombstone stays 96
// hours from its record's deletion, the end-key keep's span.
const MarkTombstoneKeepMinutes = 5_760

// RestoredRecordWindow is the restored-record window: a partition's owner closes the window of its
// marks-repair.<partition> report this long after the report's window_start.
const RestoredRecordWindow = 60 * time.Minute

// RepairReportPoll is how often the read-only follow-up to a repair reads marks-repair again, so
// that follow-up waits at most RestoredRecordWindow plus RepairReportPoll, 61 minutes, for the
// repair's report to close.
const RepairReportPoll = time.Minute

const (
	markPartitionMaxDigits    = len("4294967295")
	markSequenceMaxDigits     = len("18446744073709551615")
	markHeaderFrameBytes      = len("NATS/1.0\r\n") + len("\r\n")
	markExpectedSequenceBytes = len("Nats-Expected-Last-Subject-Sequence: \r\n") + markSequenceMaxDigits
	markWriteHeaderMaxBytes   = markHeaderFrameBytes + markExpectedSequenceBytes

	markFanoutWriteHeaderMaxBytes = markHeaderFrameBytes +
		len("Nats-Batch-Id: \r\n") + 64 +
		len("Nats-Batch-Sequence: \r\n") + markSequenceMaxDigits +
		len("Nats-Expected-Stream: KV_"+native.FanoutBucket+"\r\n") +
		markExpectedSequenceBytes +
		len("Nats-Expected-Last-Subject-Sequence-Subject: $KV."+native.FanoutBucket+".owner.\r\n") + markPartitionMaxDigits +
		len("Nats-Batch-Commit: 1\r\n")

	sessionMarksMaxValueBytes = max(
		native.MarkRecordMaxBytes,
		native.HeldMaxBytes,
		native.IdentityRecordMaxBytes,
		native.ReconcileGenMaxBytes,
		native.FanoutFenceMaxBytes,
	)
	markEndKeyValueMaxBytes = 512
)

// SessionMarksFixedSettings declares SessionMarksBucket without capacity, as the stream its bucket
// is: the stream nats.go makes for a bucket of one version per key on file storage at three
// replicas with no age limit (bucketStream), which discards new writes and answers direct gets, as
// the fenced record reads and Dispatch's suspension read need. Deletes are allowed, since fan-out
// removes a key only by STREAM.MSG.DELETE of its one message, while purges and roll-ups are refused,
// with no atomic batch and no per-message TTL. Its MaxValueSize is the largest value of its keys,
// native.MarkRecordMaxBytes among them, and 71 bytes, the largest header block a write to it
// carries: a compare-and-set's Nats-Expected-Last-Subject-Sequence at a sequence of 20 digits.
// nats-server holds a message's header block and value together to its stream's MaxMsgSize
// (server/stream.go:6779 at v2.15.4), so a record of the largest value written by compare-and-set
// is stored. It is not a row of Declared: its byte limit is capacity sized by SessionMarksNeedBytes
// from population inputs not yet measured, so production provisions none of it until the
// provisioning table's owner adds a row derived from this value. Each call returns fresh values,
// which a caller may change.
func SessionMarksFixedSettings() Store {
	marks := markBucketStream(SessionMarksBucket, int32(sessionMarksMaxValueBytes+markWriteHeaderMaxBytes))
	return Store{
		Stream: &marks,
		Owner:  "INFRA-9512",
		Source: "dispatch://INFRA-9512/spec#b-m-stores (component 6: discard new, history 1, no age limit, deny_delete false, deny_purge true, roll-ups off, allow_atomic false, and allow_direct true for the fenced record reads and Dispatch's suspension read); MaxValueSize is the largest value of the mark records (listenerwire/native) and the header of a compare-and-set; capacity is the provisioning table's row, from SessionMarksNeedBytes",
	}
}

// SessionEndsFixedSettings declares SessionEndsBucket without capacity, with the settings of
// SessionMarksFixedSettings, direct gets among them, since the operator's end command reads
// end.<owner>.<sid>.op by a direct get, and a MaxValueSize of native.MarkEndMaxBytes and the larger
// header block of the end keys' two writers: the 71 bytes of the operator's compare-and-set, above
// the owner's 32-hex Nats-Msg-Id. It is not a row of Declared: its byte limit is capacity sized by
// SessionEndsNeedBytes from population inputs not yet measured, so production provisions none of
// it until the provisioning table's owner adds a row derived from this value. Each call returns
// fresh values, which a caller may change.
func SessionEndsFixedSettings() Store {
	ends := markBucketStream(SessionEndsBucket, int32(native.MarkEndMaxBytes+markWriteHeaderMaxBytes))
	return Store{
		Stream: &ends,
		Owner:  "INFRA-9512",
		Source: "dispatch://INFRA-9512/spec#b-m-stores (component 6: discard new, history 1, no age limit, deny_delete false, deny_purge true, roll-ups off, allow_atomic false); allow_direct true for the operator's direct get of an end key; MaxValueSize is native.MarkEndMaxBytes and the larger of its writers' header blocks; capacity is the provisioning table's row, from SessionEndsNeedBytes",
	}
}

func markBucketStream(bucket string, maxValueBytes int32) nats.StreamConfig {
	stream := bucketStream(&nats.KeyValueConfig{
		Bucket:       bucket,
		History:      1,
		MaxValueSize: maxValueBytes,
		Storage:      nats.FileStorage,
		Replicas:     3,
	})
	stream.DenyDelete = false
	stream.DenyPurge = true
	stream.AllowRollup = false
	return stream
}

func markEndedSessions(live, starts uint64) uint64 {
	return live + MarkStandingMax + MarkWindowMinutes*starts
}

// MarkRecordsMaxCount is R = M + D, the most mark.<sid> records at once, one for each session, for
// live sessions live when the window opens and starts session starts a minute. D = L + M + W × S
// is the sessions that can hold an ended record within W: each session live when the window opens,
// each session marked then, which has no presence and so is not live, and each session that starts
// within the window. A caller passes starts (S) rounded up to the next whole session start a
// minute.
func MarkRecordsMaxCount(live, starts uint64) uint64 {
	return MarkStandingMax + markEndedSessions(live, starts)
}

// MarkTombstonesMaxCount is T = L + M + (W + the tombstone keep) × S, the most markcopy.<sid>
// tombstones at once, for live sessions live when the window opens and starts session starts a
// minute. A caller passes starts (S) rounded up to the next whole session start a minute.
func MarkTombstonesMaxCount(live, starts uint64) uint64 {
	return live + MarkStandingMax + (MarkWindowMinutes+MarkTombstoneKeepMinutes)*starts
}

// EndKeysMaxCount is 2 × O × D, the most end keys at once: an owner key end.<owner>.<sid> and an
// operator key end.<owner>.<sid>.op for each of owners owners and each session D counts, for live
// sessions live when the window opens and starts session starts a minute. A caller passes starts
// (S) rounded up to the next whole session start a minute.
func EndKeysMaxCount(live, starts, owners uint64) uint64 {
	return 2 * owners * markEndedSessions(live, starts)
}

func sessionMarksKeyBytes(key, value int) uint64 {
	return uint64(StoredRecordBytes(len("$KV."+SessionMarksBucket+".")+key, markWriteHeaderMaxBytes, value))
}

func sessionEndsKeyBytes(key, value int) uint64 {
	return uint64(StoredRecordBytes(len("$KV."+SessionEndsBucket+".")+key, markWriteHeaderMaxBytes, value))
}

func fanoutMarkKeyBytes(key, value int) uint64 {
	return uint64(StoredRecordBytes(len("$KV."+native.FanoutBucket+".")+key, markFanoutWriteHeaderMaxBytes, value))
}

// SessionMarksNeedBytes is the most bytes SessionMarksBucket holds, for live sessions live when the
// window opens and starts session starts a minute: its terms alone, with no free room, each key at
// its stored size at its bound (StoredRecordBytes), its subject at the longest session id
// (native.NativeSessionIDMaxBytes), the 71-byte header block of a compare-and-set at a 20-digit
// sequence and its largest value, times its count. Those are
// MarkRecordsMaxCount mark.<sid> records at native.MarkRecordMaxBytes, a held.<sid> key for each
// record and tombstone, one each of fanout-identity, ends-identity, reconcile-gen and fanout-fence,
// and the hold's hold.barrier and the role service's roles-fence, which no mark record bounds, each
// at the bucket's largest value. A caller passes starts (S) rounded up to the next whole session
// start a minute.
func SessionMarksNeedBytes(live, starts uint64) uint64 {
	records := MarkRecordsMaxCount(live, starts)
	held := records + MarkTombstonesMaxCount(live, starts)
	return records*sessionMarksKeyBytes(len(native.MarkRecordKeyPrefix)+native.NativeSessionIDMaxBytes, native.MarkRecordMaxBytes) +
		held*sessionMarksKeyBytes(len(native.HeldKeyPrefix)+native.NativeSessionIDMaxBytes, native.HeldMaxBytes) +
		sessionMarksKeyBytes(len(native.FanoutIdentityKey), native.IdentityRecordMaxBytes) +
		sessionMarksKeyBytes(len(native.EndsIdentityKey), native.IdentityRecordMaxBytes) +
		sessionMarksKeyBytes(len(native.ReconcileGenKey), native.ReconcileGenMaxBytes) +
		sessionMarksKeyBytes(len(native.FanoutFenceKey), native.FanoutFenceMaxBytes) +
		sessionMarksKeyBytes(len("hold.barrier"), sessionMarksMaxValueBytes) +
		sessionMarksKeyBytes(len("roles-fence"), sessionMarksMaxValueBytes)
}

// SessionEndsNeedBytes is the most bytes SessionEndsBucket holds, for live sessions live when the
// window opens, starts session starts a minute and owners owners: its terms alone, with no free
// room, each key at its stored size at its bound (StoredRecordBytes), with the 71-byte header block
// of a compare-and-set at a 20-digit sequence. Those are EndKeysMaxCount
// end keys, each end.<owner>.<sid>.op at the longest owner token (native.MarkOwnerMaxBytes) and
// session id and a value of 512 bytes, above native.MarkEndMaxBytes, and the hold's hold.barrier
// at the bucket's largest value. A caller passes starts (S) rounded up to the next whole session
// start a minute.
func SessionEndsNeedBytes(live, starts, owners uint64) uint64 {
	endKey := len(native.EndKeyPrefix) + native.MarkOwnerMaxBytes + len(".") + native.NativeSessionIDMaxBytes + len(native.EndOperatorSuffix)
	return EndKeysMaxCount(live, starts, owners)*sessionEndsKeyBytes(endKey, markEndKeyValueMaxBytes) +
		sessionEndsKeyBytes(len("hold.barrier"), native.MarkEndMaxBytes)
}

// FanoutMarkTermsBytes is the most bytes the mark core's keys take in envoy_fanout, for live
// sessions live when the window opens, starts session starts a minute, owners owners and partitions
// partitions: its terms alone, each key at its stored size at its bound, its subject at the longest
// owner token, session id and partition, the largest header block of a partition owner's state
// batch message (its batch id at nats-server's 64-byte bound, its batch sequence, the stream and
// last sequence it expects, the owner key whose sequence it expects and the commit), its largest
// value (StoredRecordBytes), times its count. Those are a markcopy.<sid> copy of each of
// MarkRecordsMaxCount records at native.MarkCopyMaxBytes (V); MarkTombstonesMaxCount tombstones,
// markcopy.<sid> values of at most V too; a markheld.<sid> key for each record and tombstone;
// 2 × EndKeysMaxCount answered keys, answered.<owner>.<sid> and answered.<owner>.<sid>.op, since a
// new identity can start each end key's keep again once; one marks-repair.<partition> for each
// partition and one marks-repair; and one each of marks-identity, ends-identity, marks-reconciled
// and wake-key. The purge markers of removed keys are not in it. A caller passes starts (S)
// rounded up to the next whole session start a minute.
func FanoutMarkTermsBytes(live, starts, owners uint64, partitions uint32) uint64 {
	records := MarkRecordsMaxCount(live, starts)
	tombstones := MarkTombstonesMaxCount(live, starts)
	answered := 2 * EndKeysMaxCount(live, starts, owners)
	copyKey := len(native.MarkCopyKeyPrefix) + native.NativeSessionIDMaxBytes
	heldKey := len(native.MarkHeldKeyPrefix) + native.NativeSessionIDMaxBytes
	answeredKey := len(native.AnsweredKeyPrefix) + native.MarkOwnerMaxBytes + len(".") + native.NativeSessionIDMaxBytes + len(native.EndOperatorSuffix)
	return records*fanoutMarkKeyBytes(copyKey, native.MarkCopyMaxBytes) +
		tombstones*fanoutMarkKeyBytes(copyKey, native.MarkCopyMaxBytes) +
		(records+tombstones)*fanoutMarkKeyBytes(heldKey, native.MarkHeldMaxBytes) +
		answered*fanoutMarkKeyBytes(answeredKey, native.EndAnsweredMaxBytes) +
		uint64(partitions)*fanoutMarkKeyBytes(len(native.MarksRepairKeyPrefix)+markPartitionMaxDigits, native.MarksRepairPartitionMaxBytes) +
		fanoutMarkKeyBytes(len(native.MarksRepairKey), native.MarksRepairMaxBytes) +
		fanoutMarkKeyBytes(len(native.MarksIdentityKey), native.IdentityRecordMaxBytes) +
		fanoutMarkKeyBytes(len(native.EndsIdentityKey), native.IdentityRecordMaxBytes) +
		fanoutMarkKeyBytes(len(native.MarksReconciledKey), native.MarksReconciledMaxBytes) +
		fanoutMarkKeyBytes(len(native.WakeKeyKey), native.WakeKeyValueMaxBytes)
}
