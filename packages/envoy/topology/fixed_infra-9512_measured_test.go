package topology

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// The stored header blocks of the mark stores' writes in bytes, as the write probe read them back
// from the rig's streams, or took them as they arrived less the Nats-Request-Info line the stream
// strips: TestVownerProbeMarkStoreWrites at 34669391, remote run 20261225T162152Z-346693916b8c-d529,
// scaled. Each is at the revision, sequence and partition the rig wrote it at.
const (
	measuredMarkcopyBlockBytes        = 258
	measuredTombstoneBlockBytes       = 259
	measuredMarkheldBlockBytes        = 258
	measuredAnsweredBlockBytes        = 258
	measuredAnsweredOpBlockBytes      = 258
	measuredRepairPartitionBlockBytes = 258
	measuredRepairBlockBytes          = 258
	measuredMarksIdentityBlockBytes   = 258
	measuredFanoutEndsIdentityBytes   = 257
	measuredReconciledBlockBytes      = 258
	measuredWakeKeyBlockBytes         = 257
	measuredAnsweredPurgeBlockBytes   = 218
	measuredMarkcopyPurgeBlockBytes   = 219
	measuredContextBlockBytes         = 237
	measuredCheckpointBlockBytes      = 259
	measuredWitnessBlockBytes         = 351

	measuredRecordBlockBytes        = 99
	measuredHeldBlockBytes          = 98
	measuredFanoutIdentityBytes     = 98
	measuredMarksEndsIdentityBytes  = 98
	measuredReconcileGenBlockBytes  = 98
	measuredFanoutFenceBlockBytes   = 58
	measuredHoldBarrierBlockBytes   = 0
	measuredRolesFenceBlockBytes    = 0
	measuredFanoutRequestInfoBytes  = 50
	measuredOwnerRequestInfoBytes   = 65
	measuredEndToolRequestInfoBytes = 51
)

const (
	boundMarkKeyCommitBlock = "NATS/1.0\r\n" +
		"Nats-Batch-Commit: 1\r\n" +
		"Nats-Batch-Id: 0123456789abcdef0123456789abcdef\r\n" +
		"Nats-Batch-Sequence: 2\r\n" +
		"Nats-Expected-Stream: KV_envoy_fanout\r\n" +
		"Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n" +
		"Nats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.255\r\n" +
		"\r\n"
	boundMarkKeyFirstBlock = "NATS/1.0\r\n" +
		"Nats-Batch-Id: 0123456789abcdef0123456789abcdef\r\n" +
		"Nats-Batch-Sequence: 1\r\n" +
		"Nats-Expected-Stream: KV_envoy_fanout\r\n" +
		"Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n" +
		"\r\n"
	boundMarkKeyPurgeBlock = "NATS/1.0\r\n" +
		"Nats-Batch-Id: 0123456789abcdef0123456789abcdef\r\n" +
		"Nats-Batch-Sequence: 1\r\n" +
		"Nats-Expected-Stream: KV_envoy_fanout\r\n" +
		"Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n" +
		"KV-Operation: PURGE\r\n" +
		"Nats-Rollup: sub\r\n" +
		"Nats-TTL: 1s\r\n" +
		"\r\n"
	boundUnreadablePurgeBlock = "NATS/1.0\r\n" +
		"Nats-Batch-Id: 0123456789abcdef0123456789abcdef\r\n" +
		"Nats-Batch-Sequence: 1\r\n" +
		"Nats-Expected-Stream: KV_envoy_fanout\r\n" +
		"Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n" +
		"Nats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.0\r\n" +
		"KV-Operation: PURGE\r\n" +
		"Nats-Rollup: sub\r\n" +
		"Nats-TTL: 1s\r\n" +
		"Nats-Batch-Commit: 1\r\n" +
		"\r\n"

	boundSessionMarksCASBlock = "NATS/1.0\r\n" +
		"Nats-Expected-Stream: KV_envoy_session_marks\r\n" +
		"Nats-Expected-Last-Subject-Sequence: 4611686018427387903\r\n" +
		"\r\n"
	boundFanoutFenceBlock = "NATS/1.0\r\n" +
		"Nats-Expected-Stream: KV_envoy_session_marks\r\n" +
		"\r\n"
	boundFanoutRequestInfoLine = `Nats-Request-Info: {"acc":"FANOUT","rtt":9223372036854775807}` + "\r\n"
)

func TestTheFanoutMarkTermCoversEachMeasuredStoredBlock(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		kind     string
		measured int
		bound    string
	}{
		{"markcopy.<sid> holding a copy", measuredMarkcopyBlockBytes, boundMarkKeyCommitBlock},
		{"markcopy.<sid> holding a tombstone", measuredTombstoneBlockBytes, boundMarkKeyCommitBlock},
		{"markheld.<sid>", measuredMarkheldBlockBytes, boundMarkKeyCommitBlock},
		{"answered.<owner>.<sid>", measuredAnsweredBlockBytes, boundMarkKeyCommitBlock},
		{"answered.<owner>.<sid>.op", measuredAnsweredOpBlockBytes, boundMarkKeyCommitBlock},
		{"marks-repair.<partition>", measuredRepairPartitionBlockBytes, boundMarkKeyCommitBlock},
		{"marks-repair", measuredRepairBlockBytes, boundMarkKeyCommitBlock},
		{"marks-identity", measuredMarksIdentityBlockBytes, boundMarkKeyCommitBlock},
		{"ends-identity", measuredFanoutEndsIdentityBytes, boundMarkKeyCommitBlock},
		{"marks-reconciled", measuredReconciledBlockBytes, boundMarkKeyCommitBlock},
		{"wake-key", measuredWakeKeyBlockBytes, boundMarkKeyCommitBlock},
		{"a key's first message in WriteOwnKey's batch", 0, boundMarkKeyFirstBlock},
		{"an answered key's purge marker", measuredAnsweredPurgeBlockBytes, boundMarkKeyPurgeBlock},
		{"markcopy.<sid>'s purge marker", measuredMarkcopyPurgeBlockBytes, boundMarkKeyPurgeBlock},
		{"an unreadable key's purge marker", 0, boundUnreadablePurgeBlock},
	} {
		if markFanoutWriteHeaderMaxBytes < v.measured {
			t.Errorf("%s stored a %d-byte block on the rig, past markFanoutWriteHeaderMaxBytes, %d", v.kind, v.measured, markFanoutWriteHeaderMaxBytes)
		}
		if markFanoutWriteHeaderMaxBytes < len(v.bound) {
			t.Errorf("%s stores a %d-byte block at its bound, %q, past markFanoutWriteHeaderMaxBytes, %d", v.kind, len(v.bound), v.bound, markFanoutWriteHeaderMaxBytes)
		}
	}
}

func TestTheSessionMarksTermsCoverEachMeasuredStoredBlock(t *testing.T) {
	t.Parallel()
	limit := int(SessionMarksFixedSettings().Config().MaxMsgSize)
	for _, v := range []struct {
		kind     string
		measured int
		bound    string
		fanout   bool
	}{
		{"mark.<sid>", measuredRecordBlockBytes, boundSessionMarksCASBlock, true},
		{"held.<sid>", measuredHeldBlockBytes, boundSessionMarksCASBlock, true},
		{"fanout-identity", measuredFanoutIdentityBytes, boundSessionMarksCASBlock, true},
		{"ends-identity", measuredMarksEndsIdentityBytes, boundSessionMarksCASBlock, true},
		{"reconcile-gen", measuredReconcileGenBlockBytes, boundSessionMarksCASBlock, true},
		{"fanout-fence", measuredFanoutFenceBlockBytes, boundFanoutFenceBlock, true},
		{"the hold's hold.barrier.<hold id>", measuredHoldBarrierBlockBytes, "", false},
		{"the role service's roles-fence", measuredRolesFenceBlockBytes, "", false},
	} {
		if SessionMarksWriteHeaderBytes < v.measured || SessionMarksWriteHeaderBytes < len(v.bound) {
			t.Errorf("%s stores a %d-byte block on the rig and %d bytes at its bound, %q; SessionMarksWriteHeaderBytes is %d", v.kind, v.measured, len(v.bound), v.bound, SessionMarksWriteHeaderBytes)
		}
		if !v.fanout {
			continue
		}
		if arrived := sessionMarksMaxValueBytes + len(v.bound) + len(boundFanoutRequestInfoLine); limit < arrived {
			t.Errorf("%s arrives at %d bytes with the largest value, %d bytes, under its bound block and FANOUT's line %q, past max_msg_size %d", v.kind, arrived, sessionMarksMaxValueBytes, boundFanoutRequestInfoLine, limit)
		}
	}
	for account, measured := range map[string]int{"FANOUT": measuredFanoutRequestInfoBytes, "OWNER_THEOREM_SESSION": measuredOwnerRequestInfoBytes, "ENDTOOL": measuredEndToolRequestInfoBytes} {
		if RequestInfoHeaderMaxBytes < measured {
			t.Errorf("%s's Nats-Request-Info line arrived at %d bytes on the rig, past RequestInfoHeaderMaxBytes, %d", account, measured, RequestInfoHeaderMaxBytes)
		}
	}
	if RequestInfoHeaderMaxBytes < len(boundFanoutRequestInfoLine) {
		t.Errorf("FANOUT's Nats-Request-Info line is %d bytes at its bound, %q, past RequestInfoHeaderMaxBytes, %d", len(boundFanoutRequestInfoLine), boundFanoutRequestInfoLine, RequestInfoHeaderMaxBytes)
	}
}

func TestTheExistingFanoutKindsCoverMeasuredBlocks(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		kind     string
		measured int
		commit   bool
	}{
		{"context.<partition>.<sid>.<context>", measuredContextBlockBytes, false},
		{"checkpoint.<partition>", measuredCheckpointBlockBytes, true},
	} {
		if term := fanoutHeaderBytes(FanoutStateBatchHeader(FanoutStateBucket, v.commit)); term < v.measured {
			t.Errorf("%s stored a %d-byte block on the rig, past FanoutStateBatchHeader's %d bytes", v.kind, v.measured, term)
		}
	}
	const witnessLines = "Envoy-Checkpoint-Stored-Seq: 4611686018427387903\r\n" +
		"Envoy-Checkpoint-Stream-Id: 0123456789abcdef0123456789abcdef\r\n"
	for _, header := range []int{measuredWitnessBlockBytes, len(boundMarkKeyCommitBlock) + len(witnessLines)} {
		arrived := listenerwire.FanoutCheckpointMaxBytes + header + len(boundFanoutRequestInfoLine)
		if limit := int(FanoutStateFixedSettings().Config().MaxMsgSize); limit < arrived {
			t.Errorf("a witnessed checkpoint arrives at %d bytes, past envoy_fanout's max_msg_size %d", arrived, limit)
		}
	}
}
