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
	// owner holds, the keys fanout-identity, ends-identity, reconcile-gen and fanout-fence, the
	// hold's barrier, hold.barrier, or hold.barrier.<hold id> until #6707, and roles-fence.
	SessionMarksBucket = native.MarksBucket
	// SessionEndsBucket holds the owners' end keys end.<owner>.<sid>, the operator's end keys
	// end.<owner>.<sid>.op, and the hold's barrier, hold.barrier, or hold.barrier.<hold id> until #6707.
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

// RepairReportPoll is how often partition 0 reads each partition's marks-repair.<partition> report.
const RepairReportPoll = time.Minute

// MarkCompareAndSetHeaderBytes is the header block of a compare-and-set write to a file-store
// bucket at the largest sequence a file store keeps, 70 bytes: NATS/1.0 and CRLF, a
// Nats-Expected-Last-Subject-Sequence line naming 2^62 - 1, 19 digits, and a CRLF. nats-server's
// file store holds flags in a sequence's two top bits (server/filestore.go:9424-9426 at v2.15.4),
// so it stores no sequence of 20 digits, and a compare-and-set that a bucket stores names a
// sequence that bucket stores.
const MarkCompareAndSetHeaderBytes = len("NATS/1.0\r\n") + len("Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n") + len("\r\n")

// SessionMarksWriteHeaderBytes is a conservative write-header bound for SessionMarksBucket, 116
// bytes: NATS/1.0 and CRLF, a Nats-Expected-Stream line naming KV_envoy_session_marks, a
// Nats-Expected-Last-Subject-Sequence line naming 2^62 - 1, 19 digits, and a CRLF. The
// compare-and-set keys carry both lines; fanout-fence carries the stream line alone, and the
// hold's barrier and roles-fence carry no header.
const SessionMarksWriteHeaderBytes = len("NATS/1.0\r\n") + len("Nats-Expected-Stream: KV_"+SessionMarksBucket+"\r\n") + len("Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n") + len("\r\n")

// MarkOwnerEndKeyHeaderBytes is the header block of an owner's put of its end key, 59 bytes:
// NATS/1.0 and CRLF, a Nats-Msg-Id line of 32 hexadecimal characters, and a CRLF.
const MarkOwnerEndKeyHeaderBytes = len("NATS/1.0\r\n") + len("Nats-Msg-Id: 0123456789abcdef0123456789abcdef\r\n") + len("\r\n")

const (
	markPartitionMaxDigits = len("4294967295")
	markSequenceMaxDigits  = len("4611686018427387903")

	markFanoutWriteHeaderMaxBytes = len("NATS/1.0\r\n") +
		len("Nats-Batch-Id: \r\n") + 64 +
		len("Nats-Batch-Sequence: \r\n") + markSequenceMaxDigits +
		len("Nats-Expected-Stream: KV_"+native.FanoutBucket+"\r\n") +
		len("Nats-Expected-Last-Subject-Sequence: \r\n") + markSequenceMaxDigits +
		len("Nats-Expected-Last-Subject-Sequence-Subject: $KV."+native.FanoutBucket+".owner.\r\n") + markPartitionMaxDigits +
		len("Nats-Batch-Commit: 1\r\n") +
		len("\r\n")

	sessionMarksMaxValueBytes = max(
		native.MarkRecordMaxBytes,
		native.HeldMaxBytes,
		native.FanoutIdentityRecordMaxBytes,
		native.IdentityRecordMaxBytes,
		native.ReconcileGenMaxBytes,
		native.FanoutFenceMaxBytes,
	)
)

// SessionMarksFixedSettings declares SessionMarksBucket without capacity, as the stream its bucket
// is: the stream nats.go makes for a bucket of one version per key on file storage at three
// replicas with no age limit (bucketStream), which discards new writes and answers direct gets, as
// the fenced record reads and Dispatch's suspension read need. Deletes are allowed, since fan-out
// removes a key only by STREAM.MSG.DELETE of its one message, while purges and roll-ups are refused,
// with no atomic batch and no per-message TTL. Its MaxValueSize is the largest value of its keys,
// native.MarkRecordMaxBytes among them, plus the conservative write-header bound
// SessionMarksWriteHeaderBytes and the Nats-Request-Info line FANOUT's import adds
// (RequestInfoHeaderMaxBytes): nats-server holds a message's header block and value together to its
// stream's MaxMsgSize (server/stream.go:6779 at v2.15.4), and a three-replica stream checks the
// import's line before it strips it, so a write at both bounds is stored. It is not a row of
// Declared: its byte limit is capacity sized by SessionMarksNeedBytes from population inputs not
// yet measured, so production provisions none of it until the provisioning table's owner adds a
// row derived from this value. Each call returns fresh values, which a caller may change.
func SessionMarksFixedSettings() Store {
	marks := markBucketStream(SessionMarksBucket, int32(sessionMarksMaxValueBytes+SessionMarksWriteHeaderBytes+RequestInfoHeaderMaxBytes))
	return Store{
		Stream: &marks,
		Owner:  "INFRA-9512",
		Source: "dispatch://INFRA-9512/spec#b-m-stores (component 6: discard new, history 1, no age limit, deny_delete false, deny_purge true, roll-ups off, allow_atomic false, and allow_direct true for the fenced record reads and Dispatch's suspension read); MaxValueSize is the largest value of the mark records (listenerwire/native), the header block of its writes, a compare-and-set naming the stream, and the longest Nats-Request-Info line FANOUT's import adds (dispatch://INFRA-9512/comment/f2aaeb98-80ba-42e1-8251-8f263efb557e); capacity is the provisioning table's row, from SessionMarksNeedBytes",
	}
}

// SessionEndsFixedSettings declares SessionEndsBucket without capacity, with the settings of
// SessionMarksFixedSettings, direct gets among them, since the operator's end command reads
// end.<owner>.<sid>.op by a direct get. Its MaxValueSize is native.MarkEndMaxBytes, the larger
// header block of the end keys' two writers, the operator's compare-and-set
// (MarkCompareAndSetHeaderBytes) above the owner's Nats-Msg-Id (MarkOwnerEndKeyHeaderBytes), and the
// longest Nats-Request-Info line their imports add (RequestInfoHeaderMaxBytes). It is not a row of
// Declared: its byte limit is capacity sized by SessionEndsNeedBytes from population inputs not yet
// measured, so production provisions none of it until the provisioning table's owner adds a row
// derived from this value. Each call returns fresh values, which a caller may change.
func SessionEndsFixedSettings() Store {
	ends := markBucketStream(SessionEndsBucket, int32(native.MarkEndMaxBytes+max(MarkCompareAndSetHeaderBytes, MarkOwnerEndKeyHeaderBytes)+RequestInfoHeaderMaxBytes))
	return Store{
		Stream: &ends,
		Owner:  "INFRA-9512",
		Source: "dispatch://INFRA-9512/spec#b-m-stores (component 6: discard new, history 1, no age limit, deny_delete false, deny_purge true, roll-ups off, allow_atomic false); allow_direct true for the operator's direct get of an end key; MaxValueSize is native.MarkEndMaxBytes, the larger of its writers' header blocks and the longest Nats-Request-Info line their imports add (dispatch://INFRA-9512/comment/f2aaeb98-80ba-42e1-8251-8f263efb557e); capacity is the provisioning table's row, from SessionEndsNeedBytes",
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
// within the window. S is ten times the highest average session start rate over any 24-hour
// window, rounded up to a whole start a minute: W is 9 whole days, and each day holds at most
// 1,440 × S starts, so W × S, 12,960 × S, bounds the starts D counts.
func MarkRecordsMaxCount(live, starts uint64) uint64 {
	return MarkStandingMax + markEndedSessions(live, starts)
}

// MarkTombstonesMaxCount is T = L + M + (W + the tombstone keep) × S, the most markcopy.<sid>
// tombstones at once, for live sessions live when the window opens and starts session starts a
// minute. S is ten times the highest average session start rate over any 24-hour window, rounded
// up to a whole start a minute: W and the tombstone keep are 13 whole days, and each day holds at
// most 1,440 × S starts, so 18,720 × S bounds the starts T counts.
func MarkTombstonesMaxCount(live, starts uint64) uint64 {
	return live + MarkStandingMax + (MarkWindowMinutes+MarkTombstoneKeepMinutes)*starts
}

// EndKeysMaxCount is 2 × O × D, the most end keys at once: an owner key end.<owner>.<sid> and an
// operator key end.<owner>.<sid>.op for each of owners owners and each session D counts, for live
// sessions live when the window opens and starts session starts a minute. S is ten times the
// highest average session start rate over any 24-hour window, rounded up to a whole start a minute:
// W is 9 whole days, and each day holds at most 1,440 × S starts, so 12,960 × S bounds the starts
// D counts.
func EndKeysMaxCount(live, starts, owners uint64) uint64 {
	return 2 * owners * markEndedSessions(live, starts)
}

func sessionMarksKeyBytes(key, value int) uint64 {
	return uint64(StoredRecordBytes(len("$KV."+SessionMarksBucket+".")+key, SessionMarksWriteHeaderBytes, value))
}

// SessionMarksRecordBytes is the bytes SessionMarksBucket's stream stores for one mark.<sid> record
// at its bound: the longest key, SessionMarksWriteHeaderBytes and native.MarkRecordMaxBytes, as
// StoredRecordBytes counts them. SessionMarksNeedBytes counts each
// record at this size.
func SessionMarksRecordBytes() uint64 {
	return sessionMarksKeyBytes(len(native.MarkRecordKeyPrefix)+native.NativeSessionIDMaxBytes, native.MarkRecordMaxBytes)
}

const sessionEndsOwnerKeyMaxBytes = len("$KV."+SessionEndsBucket+"."+native.EndKeyPrefix) + native.MarkOwnerMaxBytes + len(".") + native.NativeSessionIDMaxBytes

// SessionEndsOwnerKeyBytes is the bytes SessionEndsBucket's stream stores for one owner's end key
// end.<owner>.<sid> at its bound: the longest key, the owner's Nats-Msg-Id header block and
// native.MarkEndMaxBytes. SessionEndsNeedBytes counts each owner key at this size.
func SessionEndsOwnerKeyBytes() uint64 {
	return uint64(StoredRecordBytes(sessionEndsOwnerKeyMaxBytes, MarkOwnerEndKeyHeaderBytes, native.MarkEndMaxBytes))
}

// SessionEndsOperatorKeyBytes is the bytes SessionEndsBucket's stream stores for one operator's
// end key end.<owner>.<sid>.op at its bound: the longest key, the operator's compare-and-set
// header block and native.MarkEndMaxBytes. SessionEndsNeedBytes counts each operator key at this
// size.
func SessionEndsOperatorKeyBytes() uint64 {
	return uint64(StoredRecordBytes(sessionEndsOwnerKeyMaxBytes+len(native.EndOperatorSuffix), MarkCompareAndSetHeaderBytes, native.MarkEndMaxBytes))
}

func fanoutMarkKeyBytes(key, value int) uint64 {
	return uint64(StoredRecordBytes(len("$KV."+native.FanoutBucket+".")+key, markFanoutWriteHeaderMaxBytes, value))
}

// SessionMarksNeedBytes is the most bytes SessionMarksBucket holds, for live sessions live when the
// window opens and starts session starts a minute: its terms alone, with no free room, each key at
// its conservative stored-size bound (StoredRecordBytes), its subject at the longest session id
// (native.NativeSessionIDMaxBytes), the write-header bound (SessionMarksWriteHeaderBytes)
// and its largest value, times its count. Those are MarkRecordsMaxCount mark.<sid> records at
// native.MarkRecordMaxBytes, a held.<sid> key for each record and tombstone, one each of
// fanout-identity, ends-identity, reconcile-gen and fanout-fence, the hold's barrier, hold.barrier,
// or hold.barrier.<hold id> until #6707, and roles-fence. The barrier and roles-fence use the
// bucket's largest value as a conservative bound. A caller rounds starts (S) up to a whole start
// a minute.
func SessionMarksNeedBytes(live, starts uint64) uint64 {
	records := MarkRecordsMaxCount(live, starts)
	held := records + MarkTombstonesMaxCount(live, starts)
	return records*SessionMarksRecordBytes() +
		held*sessionMarksKeyBytes(len(native.HeldKeyPrefix)+native.NativeSessionIDMaxBytes, native.HeldMaxBytes) +
		sessionMarksKeyBytes(len(native.FanoutIdentityKey), native.FanoutIdentityRecordMaxBytes) +
		sessionMarksKeyBytes(len(native.EndsIdentityKey), native.IdentityRecordMaxBytes) +
		sessionMarksKeyBytes(len(native.ReconcileGenKey), native.ReconcileGenMaxBytes) +
		sessionMarksKeyBytes(len(native.FanoutFenceKey), native.FanoutFenceMaxBytes) +
		sessionMarksKeyBytes(len("hold.barrier"), sessionMarksMaxValueBytes) +
		sessionMarksKeyBytes(len("roles-fence"), sessionMarksMaxValueBytes)
}

// SessionEndsNeedBytes is the most bytes SessionEndsBucket holds, for live sessions live when the
// window opens, starts session starts a minute and owners owners: its terms alone, with no free
// room, each key at its stored size at its bound (StoredRecordBytes) under the longest owner token
// (native.MarkOwnerMaxBytes) and session id, with native.MarkEndMaxBytes of value. Those are the
// EndKeysMaxCount end keys, half of them owner keys end.<owner>.<sid> under the owner's
// Nats-Msg-Id (MarkOwnerEndKeyHeaderBytes) and half operator keys end.<owner>.<sid>.op under the
// operator's compare-and-set (MarkCompareAndSetHeaderBytes), and the hold's barrier, hold.barrier,
// or hold.barrier.<hold id> until #6707. The bucket's largest value and the compare-and-set header
// conservatively bound that barrier's stored size, including its longer subject and headerless put.
// A caller passes starts (S) rounded up to the next whole session start a minute.
func SessionEndsNeedBytes(live, starts, owners uint64) uint64 {
	each := owners * markEndedSessions(live, starts)
	return each*SessionEndsOwnerKeyBytes() +
		each*SessionEndsOperatorKeyBytes() +
		uint64(StoredRecordBytes(len("$KV."+SessionEndsBucket+".hold.barrier"), MarkCompareAndSetHeaderBytes, native.MarkEndMaxBytes))
}

// FanoutMarkTermsBytes is the most bytes the mark core's keys take in envoy_fanout, for live
// sessions live when the window opens, starts session starts a minute, owners owners and partitions
// partitions: its terms alone, each key at its conservative stored-size bound, its subject at the
// longest owner token, session id and partition, and a 334-byte header bound for the mark-core
// state-batch writes counted here (batch id, batch sequence, expected stream and last sequence,
// expected owner-key subject, and commit). This does not bound every form of the shared batch
// builder. The largest value (StoredRecordBytes) and header bound apply to each counted key.
// Those are MarkRecordsMaxCount markcopy.<sid> records at native.MarkCopyMaxBytes (V);
// MarkTombstonesMaxCount tombstones,
// markcopy.<sid> values of at most V too; a markheld.<sid> key for each record and tombstone;
// 2 × EndKeysMaxCount answered keys, answered.<owner>.<sid> and answered.<owner>.<sid>.op, since a
// new identity can start each end key's keep again once; one marks-repair.<partition> for each
// partition and one marks-repair; and one each of marks-identity, ends-identity, marks-reconciled
// and wake-key. Purge-marker headers fit the 334-byte bound by size, though their lines differ;
// the population term for purge markers of removed keys is not in this sum. A caller passes
// starts (S) rounded up to the next whole session start a minute.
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
