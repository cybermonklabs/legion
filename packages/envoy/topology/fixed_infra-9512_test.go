package topology_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

var markCountVectors = []struct {
	name                  string
	live, starts, owners  uint64
	ended, records, tombs uint64
	endKeys               uint64
}{
	{
		name: "no session live at the opening and none started in it: the 21,700 standing marks and the 21,700 marked at the opening",
		live: 0, starts: 0, owners: 1,
		ended: 21_700, records: 21_700 + 21_700, tombs: 21_700, endKeys: 2 * 21_700,
	},
	{
		name: "one session live when the window opens, beside the 21,700 marked then and not live",
		live: 1, starts: 0, owners: 1,
		ended: 1 + 21_700, records: 21_700 + 21_701, tombs: 1 + 21_700, endKeys: 2 * 21_701,
	},
	{
		name: "one start a minute over the window, and over the tombstone keep's 5,760 minutes after it",
		live: 0, starts: 1, owners: 1,
		ended: 21_700 + 12_960, records: 21_700 + 34_660, tombs: 21_700 + 12_960 + 5_760, endKeys: 2 * 34_660,
	},
	{
		name: "the ten-times population: 21,700 live, ten starts a minute and one owner",
		live: 21_700, starts: 10, owners: 1,
		ended: 21_700 + 21_700 + 129_600, records: 21_700 + 173_000, tombs: 21_700 + 21_700 + 187_200, endKeys: 2 * 173_000,
	},
	{
		name: "the ten-times population with two owners, each with an owner key and an operator key for each session",
		live: 21_700, starts: 10, owners: 2,
		ended: 173_000, records: 194_700, tombs: 230_600, endKeys: 2 * 2 * 173_000,
	},
	{
		name: "no owner names no end key",
		live: 21_700, starts: 10, owners: 0,
		ended: 173_000, records: 194_700, tombs: 230_600, endKeys: 0,
	},
}

// The vectors are populations whose counts are built from what L, M, S and O mean: the 21,700
// standing marks M, the sessions live at the window's opening L, the session starts a minute S over
// the 12,960-minute window W, and the owners O. A session live when the window opens is in L alone,
// and a session marked then, which has no presence, is in M alone, so each adds one to D, the
// sessions that can hold an ended record within W, and R = M + D.
func TestMarkRecordsMaxCountVectors(t *testing.T) {
	t.Parallel()
	for _, v := range markCountVectors {
		if got := topology.MarkRecordsMaxCount(v.live, v.starts); got != v.records {
			t.Errorf("%s: MarkRecordsMaxCount(%d, %d) = %d, want R = M + D = 21,700 + %d = %d", v.name, v.live, v.starts, got, v.ended, v.records)
		}
	}
}

func TestTombstonesMaxCountVectors(t *testing.T) {
	t.Parallel()
	for _, v := range markCountVectors {
		if got := topology.MarkTombstonesMaxCount(v.live, v.starts); got != v.tombs {
			t.Errorf("%s: MarkTombstonesMaxCount(%d, %d) = %d, want T = %d", v.name, v.live, v.starts, got, v.tombs)
		}
	}
}

func TestEndKeysMaxCountVectors(t *testing.T) {
	t.Parallel()
	for _, v := range markCountVectors {
		if got := topology.EndKeysMaxCount(v.live, v.starts, v.owners); got != v.endKeys {
			t.Errorf("%s: EndKeysMaxCount(%d, %d, %d) = %d, want 2 × O × D = 2 × %d × %d = %d", v.name, v.live, v.starts, v.owners, got, v.owners, v.ended, v.endKeys)
		}
	}
}

func TestTheMarkPopulationConstantsNameTheirTerms(t *testing.T) {
	t.Parallel()
	if topology.MarkStandingMax != 21_700 || topology.MarkWindowMinutes != 216*60 || topology.MarkTombstoneKeepMinutes != 96*60 {
		t.Errorf("M, W and the tombstone keep are %d, %d and %d minutes, want 21,700, 216 hours and 96 hours", topology.MarkStandingMax, topology.MarkWindowMinutes, topology.MarkTombstoneKeepMinutes)
	}
	if topology.RestoredRecordWindow != 60*time.Minute {
		t.Errorf("the restored-record window is %s, want 60 minutes", topology.RestoredRecordWindow)
	}
	if topology.RepairReportPoll != time.Minute {
		t.Errorf("the repair report's poll is %s, want one minute", topology.RepairReportPoll)
	}
}

const (
	casHeader         = "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n\r\n"
	ownerEndHeader    = "NATS/1.0\r\nNats-Msg-Id: 0123456789abcdef0123456789abcdef\r\n\r\n"
	marksWriteHeader  = "NATS/1.0\r\nNats-Expected-Stream: KV_envoy_session_marks\r\nNats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n\r\n"
	marksLargestValue = max(native.MarkRecordMaxBytes, native.HeldMaxBytes, native.FanoutIdentityRecordMaxBytes, native.IdentityRecordMaxBytes, native.ReconcileGenMaxBytes, native.FanoutFenceMaxBytes)
)

var (
	longestStateBatchHeader = "NATS/1.0\r\n" +
		"Nats-Batch-Id: " + strings.Repeat("b", 64) + "\r\n" +
		"Nats-Batch-Sequence: 4611686018427387903\r\n" +
		"Nats-Expected-Stream: KV_envoy_fanout\r\n" +
		"Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n" +
		"Nats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.4294967295\r\n" +
		"Nats-Batch-Commit: 1\r\n" +
		"\r\n"
	longestSession = strings.Repeat("s", native.NativeSessionIDMaxBytes)
	longestOwner   = strings.Repeat("o", 64)
)

func storedBytes(subject, header string, value int) uint64 {
	return uint64(topology.StoredRecordBytes(len(subject), len(header), value))
}

// Each mark store's need is its terms alone at the vectors' counts, each key at the stored size of
// its longest subject (a session id of native.NativeSessionIDMaxBytes, an owner token of 64 bytes),
// its writer's header block and its largest value, with the file store's overhead for each
// message. A compare-and-set's header names the largest sequence a file store keeps, 2^62 - 1, and
// a write to envoy_session_marks names the stream it expects as well. In envoy_session_marks: R
// records at MarkRecordMaxBytes, a held key for each record and tombstone, fanout-identity,
// ends-identity, reconcile-gen and fanout-fence, and the hold's hold.barrier and the role service's
// roles-fence at the bucket's largest value, each under that header. In envoy_session_ends: O × D
// owner keys under the owner's Nats-Msg-Id and O × D operator keys under a compare-and-set, each at
// MarkEndMaxBytes, and hold.barrier. No headroom is in it: the storage rows that size a limit from
// it add their own.
func TestTheMarkStoresNeedCoversTheirTerms(t *testing.T) {
	t.Parallel()
	for _, header := range []struct {
		name  string
		bytes int
		block string
	}{
		{"SessionMarksWriteHeaderBytes", topology.SessionMarksWriteHeaderBytes, marksWriteHeader},
		{"MarkCompareAndSetHeaderBytes", topology.MarkCompareAndSetHeaderBytes, casHeader},
		{"MarkOwnerEndKeyHeaderBytes", topology.MarkOwnerEndKeyHeaderBytes, ownerEndHeader},
	} {
		if header.bytes != len(header.block) {
			t.Errorf("%s is %d, want the %d bytes of %q", header.name, header.bytes, len(header.block), header.block)
		}
	}
	marksKey := func(key string, value int) uint64 {
		return storedBytes("$KV.envoy_session_marks."+key, marksWriteHeader, value)
	}
	for _, v := range markCountVectors {
		marks := v.records*marksKey("mark."+longestSession, native.MarkRecordMaxBytes) +
			(v.records+v.tombs)*marksKey("held."+longestSession, native.HeldMaxBytes) +
			marksKey("fanout-identity", native.FanoutIdentityRecordMaxBytes) +
			marksKey("ends-identity", native.IdentityRecordMaxBytes) +
			marksKey("reconcile-gen", native.ReconcileGenMaxBytes) +
			marksKey("fanout-fence", native.FanoutFenceMaxBytes) +
			marksKey("hold.barrier", marksLargestValue) +
			marksKey("roles-fence", marksLargestValue)
		if got := topology.SessionMarksNeedBytes(v.live, v.starts); got != marks {
			t.Errorf("%s: SessionMarksNeedBytes(%d, %d) = %d, want %d: %d records at %d bytes, %d held keys and the single keys", v.name, v.live, v.starts, got, marks, v.records, native.MarkRecordMaxBytes, v.records+v.tombs)
		}
		ends := v.endKeys/2*storedBytes("$KV.envoy_session_ends.end."+longestOwner+"."+longestSession, ownerEndHeader, native.MarkEndMaxBytes) +
			v.endKeys/2*storedBytes("$KV.envoy_session_ends.end."+longestOwner+"."+longestSession+".op", casHeader, native.MarkEndMaxBytes) +
			storedBytes("$KV.envoy_session_ends.hold.barrier", casHeader, native.MarkEndMaxBytes)
		if got := topology.SessionEndsNeedBytes(v.live, v.starts, v.owners); got != ends {
			t.Errorf("%s: SessionEndsNeedBytes(%d, %d, %d) = %d, want %d: %d owner keys, %d operator keys and hold.barrier", v.name, v.live, v.starts, v.owners, got, ends, v.endKeys/2, v.endKeys/2)
		}
	}
}

// envoy_fanout's mark terms at the vectors' counts: R copies at V, T tombstones at V, a markheld
// key for each record and tombstone, two answered keys for each end key, a marks-repair.<partition>
// for each partition, marks-repair, marks-identity, ends-identity, marks-reconciled and wake-key,
// each at the stored size of its longest subject under a state batch's largest header block: its
// batch id at nats-server's 64-byte bound, its batch sequence, the stream and last sequence it
// expects, the owner key of the widest partition and the commit.
func TestFanoutMarkTermsVectors(t *testing.T) {
	t.Parallel()
	key := func(key string, value int) uint64 {
		return storedBytes("$KV.envoy_fanout."+key, longestStateBatchHeader, value)
	}
	copyKey, heldKey := "markcopy."+longestSession, "markheld."+longestSession
	answeredKey := "answered." + longestOwner + "." + longestSession + ".op"
	for _, v := range markCountVectors {
		for _, partitions := range []uint32{1, 64} {
			want := v.records*key(copyKey, native.MarkCopyMaxBytes) +
				v.tombs*key(copyKey, native.MarkCopyMaxBytes) +
				(v.records+v.tombs)*key(heldKey, native.MarkHeldMaxBytes) +
				2*v.endKeys*key(answeredKey, native.EndAnsweredMaxBytes) +
				uint64(partitions)*key("marks-repair.4294967295", native.MarksRepairPartitionMaxBytes) +
				key("marks-repair", native.MarksRepairMaxBytes) +
				key("marks-identity", native.IdentityRecordMaxBytes) +
				key("ends-identity", native.IdentityRecordMaxBytes) +
				key("marks-reconciled", native.MarksReconciledMaxBytes) +
				key("wake-key", native.WakeKeyValueMaxBytes)
			if got := topology.FanoutMarkTermsBytes(v.live, v.starts, v.owners, partitions); got != want {
				t.Errorf("%s, %d partitions: FanoutMarkTermsBytes(%d, %d, %d, %d) = %d, want %d: %d copies and %d tombstones at V = %d bytes, %d markheld keys and %d answered keys", v.name, partitions, v.live, v.starts, v.owners, partitions, got, want, v.records, v.tombs, native.MarkCopyMaxBytes, v.records+v.tombs, 2*v.endKeys)
			}
		}
	}
}

// Each mark store written through a service import has as its max_msg_size its largest value, the
// largest header block its writes carry and the longest Nats-Request-Info line the import adds,
// which a three-copy stream counts before it strips it. For envoy_session_ends that is an end of
// 216 bytes under the operator's 70-byte compare-and-set. For envoy_session_marks it is a record of
// 6,265 bytes under fan-out's compare-and-set, which names the stream too: 116 bytes.
func TestTheMarkStoresMaxMsgSizeVectors(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		store topology.Store
		want  int32
	}{
		{topology.SessionEndsFixedSettings(), 216 + 70 + 127},
		{topology.SessionMarksFixedSettings(), 6_265 + 116 + 127},
	} {
		if got := v.store.Config().MaxMsgSize; got != v.want {
			t.Errorf("%s's max_msg_size is %d, want %d", v.store.Name(), got, v.want)
		}
	}
}

// SessionMarksRecordBytes, INFRA-9901's term, counts each mark.<sid> record at no less than the stored
// size of the longest record fan-out writes. That record has the longest key, MarkRecordMaxBytes,
// and the header block nats-server stores with it. The block is fan-out's compare-and-set at a
// 19-digit sequence with Nats-Expected-Stream beside it, 116 bytes, which the stream keeps once it
// strips Nats-Request-Info.
func TestTheMarkRecordTermCoversTheStoredRecord(t *testing.T) {
	t.Parallel()
	const header = "NATS/1.0\r\nNats-Expected-Stream: KV_envoy_session_marks\r\nNats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n\r\n"
	if want := storedBytes("$KV.envoy_session_marks.mark."+longestSession, header, native.MarkRecordMaxBytes); topology.SessionMarksRecordBytes() < want {
		t.Errorf("SessionMarksRecordBytes() = %d, want at least %d: the longest record fan-out writes, under its %d-byte stored header block", topology.SessionMarksRecordBytes(), want, len(header))
	}
}
