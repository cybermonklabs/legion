package topology

import (
	"encoding/hex"
	"math"
	"strconv"

	"github.com/nats-io/nats.go"
)

// FanoutStateBatchHeader is the header block that a partition owner's state batch
// (internal/fanout/store's commitBatchSequence) puts on a message of bucket's stream, envoy_fanout,
// as its lines, each a name, a colon, a space and its value at its longest: Nats-Batch-Id, a batch
// id, 16 random bytes in hex (internal/id.New); Nats-Batch-Sequence, up to the 1,000 messages of
// nats-server's default atomic batch limit, to which the store holds a batch;
// Nats-Expected-Stream, bucket's stream; Nats-Expected-Last-Subject-Sequence, the owner key's
// revision, a uint64 in decimal; Nats-Expected-Last-Subject-Sequence-Subject, the owner key's
// subject under the longest slot token, the longer of the router slot's token, router, and the
// largest partition number below FanoutMaxPartitions, the most partitions fan-out runs, the bound
// of ENVOY_FANOUT_PARTITIONS; and, where commit is set, Nats-Batch-Commit, which the last message of
// every batch carries. A record that can end a batch takes the commit: a checkpoint, a nonce key, a
// purge marker, and an authority state, since the store commits a project's visibility floor in a
// batch of authority states alone (storeFloors). A context state and a router's context view, which
// the checkpoint always follows, never take it. nats-server holds a message's header block and its
// value together to the stream's max_msg_size (server/stream.go, v2.15.4) and stores the block with
// the value.
func FanoutStateBatchHeader(bucket string, commit bool) []string {
	slot := fanoutRouterSlot
	if partition := strconv.Itoa(FanoutMaxPartitions - 1); len(partition) > len(slot) {
		slot = partition
	}
	lines := []string{
		"Nats-Batch-Id: " + hex.EncodeToString(make([]byte, fanoutStateBatchIDBytes)),
		"Nats-Batch-Sequence: " + strconv.Itoa(fanoutStateBatchMessagesMax),
		nats.ExpectedStreamHdr + ": KV_" + bucket,
		nats.ExpectedLastSubjSeqHdr + ": " + strconv.FormatUint(math.MaxUint64, 10),
		"Nats-Expected-Last-Subject-Sequence-Subject: $KV." + bucket + ".owner." + slot,
	}
	if commit {
		lines = append(lines, "Nats-Batch-Commit: 1")
	}
	return lines
}

// FanoutMaxPartitions is the most partitions fan-out runs, the largest ENVOY_FANOUT_PARTITIONS:
// every partition's number is below it.
const FanoutMaxPartitions = 256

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
