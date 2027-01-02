package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

func allocatedBy(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestTheMixHoldsNoAnswerThatNothingReads runs alone, as it reads the allocations of the whole
// process.
func TestTheMixHoldsNoAnswerThatNothingReads(t *testing.T) {
	const decoded = 64 << 20
	var zipped bytes.Buffer
	w := gzip.NewWriter(&zipped)
	if _, err := w.Write(make([]byte, decoded)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", encodingGzip)
		_, _ = w.Write(zipped.Bytes())
	}))
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, "", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", hour: "22"})
	mr := newMixRun(s, newLogger("test", io.Discard))
	load := &requestLoad{recs: newCollector[reqRec](1)}

	allocated := allocatedBy(func() {
		mr.send(t.Context(), a, mixRequest{entry: s.entries[0], method: http.MethodGet, path: "/long"}, true, load)
	})
	recs := load.recs.snapshot()
	if len(recs) != 1 || recs[0].status != http.StatusOK || recs[0].decodedBytes != decoded || recs[0].answerBytes != int64(zipped.Len()) {
		t.Fatalf("the send recorded %+v, want one answer of 200, %d bytes as sent and %d decoded", recs, zipped.Len(), decoded)
	}
	if allocated > decoded/8 {
		t.Errorf("one answer of %d bytes decoded took %d bytes of allocations, want at most %d: the answer was held", decoded, allocated, decoded/8)
	}
}

// TestACollectorNeverCopiesItsRecordsToGrow runs alone, as it reads the allocations of the whole
// process.
func TestACollectorNeverCopiesItsRecordsToGrow(t *testing.T) {
	const records, size = 1 << 20, 8
	c := newCollector[int64](1)
	allocated := allocatedBy(func() {
		for i := range int64(records) {
			c.add(i)
		}
	})
	if most := uint64(records * size * 3 / 2); allocated > most {
		t.Errorf("%d records of %d bytes took %d bytes of allocations, want at most %d", records, size, allocated, most)
	}
	got := c.snapshot()
	if len(got) != records {
		t.Fatalf("the snapshot holds %d records, want %d", len(got), records)
	}
	for i, v := range got {
		if v != int64(i) {
			t.Fatalf("record %d of the snapshot is %d: the records are out of order", i, v)
		}
	}
}
