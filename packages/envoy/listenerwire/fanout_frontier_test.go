package listenerwire_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire"
)

// earliestFrontierVector names the committed checkpoint vector whose ends frontier holds the
// earliest time the field holds.
const earliestFrontierVector = "a partition whose ends frontier holds the earliest time the field holds, one nanosecond after Go's zero time"

// A checkpoint whose ends frontier is marks.EarliestFrontierAt encodes to the committed vector of
// that checkpoint, with the field written 0001-01-01T00:00:00.000000001Z, within
// FanoutCheckpointMaxBytes, and the vector decodes to that time, never to a checkpoint that holds
// no frontier.
func TestTheEarliestFrontierRoundTrips(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "fanout", "FanoutCheckpoint.json"))
	if err != nil {
		t.Fatalf("read the checkpoint's vectors: %v", err)
	}
	var vectors struct {
		Valid []struct {
			Name, Value string
		} `json:"valid"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the checkpoint's vectors: %v", err)
	}
	var vector string
	for _, row := range vectors.Valid {
		if row.Name == earliestFrontierVector {
			vector = row.Value
		}
	}
	if vector == "" {
		t.Fatalf("testdata/fanout/FanoutCheckpoint.json holds no valid vector %q", earliestFrontierVector)
	}

	held := uint64(702)
	checkpoint := listenerwire.FanoutCheckpoint{
		SourceStreamID: "src-1", SourceSeq: 880, MailboxStreamID: "mbx-2026a",
		EndsFrontierAt: marks.EarliestFrontierAt, LowestHeldStreamID: "src-1", LowestHeldSeq: &held,
	}
	encoded, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		t.Fatalf("encode a checkpoint whose frontier is the earliest time: %v", err)
	}
	if string(encoded) != vector {
		t.Errorf("a checkpoint whose frontier is the earliest time encodes to\n%s\nwant the committed vector\n%s", encoded, vector)
	}
	if !strings.Contains(string(encoded), `"ends_frontier_at":"0001-01-01T00:00:00.000000001Z"`) {
		t.Errorf("the encoding %s does not write the frontier as 0001-01-01T00:00:00.000000001Z", encoded)
	}
	if len(encoded) > listenerwire.FanoutCheckpointMaxBytes {
		t.Errorf("the encoding takes %d bytes, past FanoutCheckpointMaxBytes = %d", len(encoded), listenerwire.FanoutCheckpointMaxBytes)
	}
	decoded, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint]([]byte(vector))
	if err != nil {
		t.Fatalf("decode the committed vector: %v", err)
	}
	if !decoded.EndsFrontierAt.Equal(marks.EarliestFrontierAt) {
		t.Errorf("the committed vector decodes to the frontier %s, want EarliestFrontierAt %s", decoded.EndsFrontierAt, marks.EarliestFrontierAt)
	}
}
