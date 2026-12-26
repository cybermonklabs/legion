package store

import (
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// The largest recovery point a partition stores, and what a partition keeps of them. Its value at
// its longest, both sequences at their largest, encodes to exactly the bytes the persisted-kind row
// states. Its key at its longest, the largest partition number, the largest covered copy sequence
// and the largest minute, is stored under the header block of a state batch's commit and its
// four-day Nats-TTL. A partition keeps one point for each minute of a day and the first of each
// hour for three days more. The test prints the largest key and value, the largest stored record,
// the count kept and their bytes together.
func TestTheLargestRecoveryPointFitsItsStatedBytes(t *testing.T) {
	value := encodePoint(recoveryPoint{SourceStart: math.MaxUint64, OpenCopyFloorSeq: math.MaxUint64})
	var row *topology.FanoutPersistedKind
	for _, kind := range topology.FanoutPersistedKinds() {
		if kind.Store == topology.FanoutStateBucket && strings.HasPrefix(kind.Form, "point.") {
			row = &kind
		}
	}
	if row == nil {
		t.Fatal("no persisted-kind row states the recovery points of envoy_fanout")
	}
	if len(value) != row.MaxBytes {
		t.Errorf("the largest recovery point encodes to %d bytes, %s; its row states %d", len(value), value, row.MaxBytes)
	}
	key := PointKey(uint32(listenerwire.FanoutMaxPartitions-1), "mailboxes", "notifications", math.MaxUint64, math.MaxInt64/60)
	lines := append(topology.FanoutStateBatchHeader(topology.FanoutStateBucket, true), "Nats-TTL: "+hourlyPointTTL.String())
	header := len("NATS/1.0\r\n") + len("\r\n")
	for _, line := range lines {
		header += len(line) + len("\r\n")
	}
	record := topology.StoredRecordBytes(len(stateSubject(key)), header, len(value))
	kept := int(pointTTL.Minutes()) + int((hourlyPointTTL - pointTTL).Hours())
	t.Logf("the largest recovery point: key %d bytes (%s), value %d bytes, stored record %d bytes with a %d-byte header block", len(key), key, len(value), record, header)
	t.Logf("a partition keeps %d recovery points, at most %d bytes", kept, kept*record)
}
