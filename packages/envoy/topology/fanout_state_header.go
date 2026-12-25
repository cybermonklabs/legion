package topology

import (
	"encoding/hex"
	"math"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// FanoutStateBatchHeader is the longest header block that a partition owner's state batch puts on
// a message of bucket's stream, envoy_fanout, as its lines, each a name, a colon, a space and its
// value at its longest. internal/fanout/store's stateBatchHeader (batch.go) builds the header of
// every state batch message, commitBatchSequence's and createOwnerKey's, and store's
// TestTheLongestStateBatchHeaderIsTopologys holds each kind of message it builds at or below these
// lines and the longest, a checkpoint's witnessed rewrite that ends its batch (witnessCheckpoint),
// equal to them. The lines are: Nats-Batch-Id, a batch id, 16 random bytes in hex (internal/id.New);
// Nats-Batch-Sequence, up to the 1,000 messages of nats-server's default atomic batch limit, to
// which the store holds a batch; Nats-Expected-Stream, bucket's stream;
// Nats-Expected-Last-Subject-Sequence, the owner key's revision, a uint64 in decimal;
// Nats-Expected-Last-Subject-Sequence-Subject, the owner key's subject under the longest slot
// token, the longer of the router slot's token, router, and the largest partition number below
// FanoutMaxPartitions, the most partitions fan-out runs, the bound of ENVOY_FANOUT_PARTITIONS;
// Envoy-Checkpoint-Stored-Seq, the sequence a witnessed checkpoint was first stored at, a uint64 in
// decimal; Envoy-Checkpoint-Stream-Id, envoy_fanout's stream identity at native.StreamIDMaxBytes,
// the native-delivery contract's identity bound (native.ValidStreamID), above the 32 hexadecimal
// characters production's stream provisioning generates (internal/id.New); and, where commit is
// set, Nats-Batch-Commit, which the last message of every batch carries. A purge marker's lines,
// a recovery point's Nats-TTL and an owner key's creation are shorter. nats-server holds a
// message's header block and its value together to the stream's max_msg_size (server/stream.go,
// v2.15.4) and stores the block with the value.
func FanoutStateBatchHeader(bucket string, commit bool) []string {
	slot := fanoutRouterSlot
	if partition := strconv.Itoa(listenerwire.FanoutMaxPartitions - 1); len(partition) > len(slot) {
		slot = partition
	}
	lines := []string{
		"Nats-Batch-Id: " + hex.EncodeToString(make([]byte, fanoutStateBatchIDBytes)),
		"Nats-Batch-Sequence: " + strconv.Itoa(fanoutStateBatchMessagesMax),
		nats.ExpectedStreamHdr + ": KV_" + bucket,
		nats.ExpectedLastSubjSeqHdr + ": " + strconv.FormatUint(math.MaxUint64, 10),
		"Nats-Expected-Last-Subject-Sequence-Subject: $KV." + bucket + ".owner." + slot,
		"Envoy-Checkpoint-Stored-Seq: " + strconv.FormatUint(math.MaxUint64, 10),
		"Envoy-Checkpoint-Stream-Id: " + strings.Repeat("s", native.StreamIDMaxBytes),
	}
	if commit {
		lines = append(lines, "Nats-Batch-Commit: 1")
	}
	return lines
}

const (
	fanoutRouterSlot            = "router"
	fanoutStateBatchIDBytes     = 16
	fanoutStateBatchMessagesMax = 1000
)

func fanoutHeaderBytes(lines []string) int {
	if len(lines) == 0 {
		return 0
	}
	n := len("NATS/1.0\r\n") + len("\r\n")
	for _, line := range lines {
		n += len(line) + len("\r\n")
	}
	return n
}
