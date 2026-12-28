package kvchunk

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

func TestAChunkMarkerAPutFollowsIsNotDueForItsPurge(t *testing.T) {
	markers := NewMarkers()
	start := time.Now()
	a, b := Prefix+strings.Repeat("A", generationLength)+".0", Prefix+strings.Repeat("B", generationLength)+".0"
	for _, key := range []string{a, b} {
		markers.Delivered(kvwatch.Entry{Key: key, Op: kvwatch.OpDelete}, start)
	}
	markers.Delivered(kvwatch.Entry{Key: a, Op: kvwatch.OpDelete}, start.Add(MarkerGrace))
	markers.Delivered(kvwatch.Entry{Key: b, Op: kvwatch.OpPut}, start.Add(time.Second))
	dueAt := func(now time.Time) []string { return markers.Due(now.Add(-MarkerGrace)) }
	if due := dueAt(start.Add(MarkerGrace - time.Second)); len(due) != 0 {
		t.Fatalf("inside the grace the markers due are %v, want none", due)
	}
	if due := dueAt(start.Add(MarkerGrace)); !slices.Equal(due, []string{a}) {
		t.Fatalf("past the grace of the first delivery the markers due are %v, want %s alone", due, a)
	}
}

func TestARecordThatFitsIsStoredWholeWhateverTheMaxPayload(t *testing.T) {
	small := []byte(`{"session_id":"s"}`)
	for _, maxPayload := range []int{2048, 2389, 2390, 4096} {
		value, layout, chunks, err := layOut(small, maxPayload, nil)
		if err != nil || layout.Chunked() || len(chunks) != 0 || string(value) != string(small) {
			t.Fatalf("a record of %d bytes under a max payload of %d is laid out as %q in %d chunks (%v), want it whole", len(small), maxPayload, value, len(chunks), err)
		}
	}
	large := make([]byte, 2000)
	if _, _, _, err := layOut(large, 2048, nil); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a record of 2000 bytes under a max payload of 2048 answered %v, want bus.ErrTooLarge", err)
	}
	if _, layout, chunks, err := layOut(large, 1600+HeaderBytes, nil); err != nil || !layout.Chunked() || len(chunks) < 2 {
		t.Fatalf("a record of 2000 bytes under a max payload of %d is %d chunks (%v), want two or more", 1600+HeaderBytes, len(chunks), err)
	}
}

func TestAMarkerOfAMalformedChunkKeyIsNeverDue(t *testing.T) {
	markers := NewMarkers()
	start := time.Now()
	wellFormedKey := Prefix + strings.Repeat("A", generationLength) + ".0"
	for _, key := range []string{Prefix + ">", Prefix + "*.*", Prefix + "AAAA.0", Prefix + strings.Repeat("A", generationLength) + ".01", wellFormedKey} {
		markers.Delivered(kvwatch.Entry{Key: key, Op: kvwatch.OpDelete}, start)
	}
	if due := markers.Due(start); !slices.Equal(due, []string{wellFormedKey}) {
		t.Fatalf("the markers due are %v, want the well-formed %s alone", due, wellFormedKey)
	}
}
