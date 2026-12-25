package store

import (
	"encoding/hex"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Every kind of message a state batch sends, its header built by stateBatchHeader, the one header
// code of commitBatchSequence and createOwnerKey, with each value at its longest: a batch id of 16
// bytes in hex, the last of maxBatchMessages, a uint64's 20 digits in every sequence, the owner
// key's subject under the router slot's token, the longest slot, and a stream identity of
// native.StreamIDMaxBytes. Each kind sets a field of batchEntry, and every field beside the key and
// the value is set by one kind, so a header line a new field adds is counted here. Each header is
// at most topology.FanoutStateBatchHeader's block, and the longest, a witnessed checkpoint that
// ends its batch, holds exactly its lines. Each header, with its kind's largest value and
// topology.RequestInfoHeaderMaxBytes, the Nats-Request-Info line the fan-out account's import adds,
// fits envoy_fanout's max_value_size.
func TestTheLongestStateBatchHeaderIsTopologys(t *testing.T) {
	t.Parallel()
	batch := hex.EncodeToString(make([]byte, 16))
	owner := stateSubject(OwnerKey(listenerwire.RouterSlot))
	sequence := uint64(math.MaxUint64)
	witness := &checkpointWitness{stored: math.MaxUint64, identity: strings.Repeat("s", native.StreamIDMaxBytes)}
	value := max(listenerwire.FanoutOwnerMaxBytes, listenerwire.FanoutCheckpointMaxBytes, listenerwire.FanoutNonceMaxBytes,
		listenerwire.FanoutContextStateMaxBytes, listenerwire.FanoutAuthorityStateMaxBytes, listenerwire.FanoutWakeMaxBytes)
	point := len(encodePoint(recoveryPoint{SourceStart: math.MaxUint64, OpenCopyFloorSeq: math.MaxUint64}))
	type batchKind struct {
		name   string
		entry  batchEntry
		commit bool
		value  int
	}
	kinds := []batchKind{
		{"a state value", batchEntry{}, false, value},
		{"a state value that ends its batch", batchEntry{}, true, value},
		{"a value conditional on its own subject's sequence", batchEntry{last: &sequence}, true, value},
		{"a purge marker", batchEntry{purgeTTL: nonceMarkerTTL}, true, 0},
		{"a recovery point", batchEntry{ttl: hourlyPointTTL}, true, point},
		{"a witnessed checkpoint's check", batchEntry{witness: witness, last: &sequence}, false, listenerwire.FanoutCheckpointMaxBytes},
		{"a witnessed checkpoint", batchEntry{witness: witness}, true, listenerwire.FanoutCheckpointMaxBytes},
	}
	fields := reflect.TypeFor[batchEntry]()
	for i := range fields.NumField() {
		name := fields.Field(i).Name
		if name == "key" || name == "value" {
			continue
		}
		if !slices.ContainsFunc(kinds, func(k batchKind) bool { return !reflect.ValueOf(k.entry).Field(i).IsZero() }) {
			t.Errorf("no kind sets batchEntry's %s, so its header lines go uncounted", name)
		}
	}
	topologyLines := topology.FanoutStateBatchHeader(topology.FanoutStateBucket, true)
	limit := int(topology.FanoutStateFixedSettings().Bucket.MaxValueSize)
	longest, longestName := 0, ""
	for _, kind := range kinds {
		header := stateBatchHeader(batch, maxBatchMessages, owner, math.MaxUint64, kind.entry, kind.commit)
		size := headerBlockBytes(header)
		if size > linesBlockBytes(topologyLines) {
			t.Errorf("%s carries a %d-byte header block %v, past FanoutStateBatchHeader's %d", kind.name, size, header, linesBlockBytes(topologyLines))
		}
		if size+kind.value+topology.RequestInfoHeaderMaxBytes > limit {
			t.Errorf("%s, a %d-byte header block, a %d-byte value and the import's %d-byte line, is past envoy_fanout's max_value_size of %d", kind.name, size, kind.value, topology.RequestInfoHeaderMaxBytes, limit)
		}
		if size > longest {
			longest, longestName = size, kind.name
		}
		t.Logf("%s: a %d-byte header block, at most %d bytes with its value", kind.name, size, size+kind.value)
		if kind.name != "a witnessed checkpoint" {
			continue
		}
		want := map[string]int{}
		for _, line := range topologyLines {
			name, value, _ := strings.Cut(line, ": ")
			want[name] = len(value)
		}
		got := map[string]int{}
		for name, values := range header {
			got[name] = len(values[0])
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("a witnessed checkpoint carries the lines %v, by name and value length; FanoutStateBatchHeader states %v", got, want)
		}
	}
	if longest != linesBlockBytes(topologyLines) {
		t.Errorf("the longest header block, %s's, is %d bytes; FanoutStateBatchHeader's is %d", longestName, longest, linesBlockBytes(topologyLines))
	}
}

func headerBlockBytes(header nats.Header) int {
	size := len("NATS/1.0\r\n") + len("\r\n")
	for name, values := range header {
		for _, value := range values {
			size += len(name) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

func linesBlockBytes(lines []string) int {
	size := len("NATS/1.0\r\n") + len("\r\n")
	for _, line := range lines {
		size += len(line) + len("\r\n")
	}
	return size
}
