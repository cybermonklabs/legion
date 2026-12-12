package native

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
)

// FanoutPartitionTag is the domain tag of a session's fan-out partition (FanoutPartition).
const FanoutPartitionTag = "envoy-fanout-partition-v1"

// FanoutPartition is the fan-out partition of session sid among partitions: the first eight bytes
// of SHA-256 over FanoutPartitionTag and sid, framed as every native digest is (each its byte
// length as an unsigned 64-bit big-endian integer, then its bytes), read big-endian, modulo
// partitions. Fan-out routes each of a session's copies through that partition's owner, and the
// role service finds the checkpoint of a notice's partition with it, so
// testdata/fanout_partition.json holds its vectors for both. A count of 0 is a caller's mistake
// that no deployment runs, and panics.
func FanoutPartition(sid string, partitions uint32) uint32 {
	if partitions == 0 {
		panic(fmt.Sprintf("native: fan-out runs at least one partition, not %d", partitions))
	}
	// Sized for a session id at the native path's bound, the larger of the two paths', so hashing
	// one allocates nothing.
	framed := make([]byte, 0, 8+len(FanoutPartitionTag)+8+NativeSessionIDMaxBytes)
	framed = binary.BigEndian.AppendUint64(framed, uint64(len(FanoutPartitionTag)))
	framed = append(framed, FanoutPartitionTag...)
	framed = binary.BigEndian.AppendUint64(framed, uint64(len(sid)))
	framed = append(framed, sid...)
	sum := sha256.Sum256(framed)
	return uint32(binary.BigEndian.Uint64(sum[:8]) % uint64(partitions))
}
