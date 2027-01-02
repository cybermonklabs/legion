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
	plain := make([]byte, decoded)
	var zipped bytes.Buffer
	zip := gzip.NewWriter(&zipped)
	if _, err := zip.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", hour: "22"})
	for name, c := range map[string]struct {
		answer []byte
		zipped bool
	}{"plain": {plain, false}, "zipped": {zipped.Bytes(), true}} {
		t.Run(name, func(t *testing.T) {
			taken := make(chan int, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.zipped {
					if got := r.Header.Get("Accept-Encoding"); got != encodingGzip {
						t.Errorf("the send takes the encoding %q, want %s", got, encodingGzip)
					}
					w.Header().Set("Content-Encoding", encodingGzip)
				}
				n, _ := w.Write(c.answer)
				taken <- n
			}))
			t.Cleanup(srv.Close)
			a := newAPI(srv.URL, "", 1)
			t.Cleanup(a.client.CloseIdleConnections)
			mr := newMixRun(s, newLogger("test", io.Discard))
			recs := newCollector[reqRec](1)

			allocated := allocatedBy(func() {
				mr.send(t.Context(), a, mixRequest{entry: s.entries[0], method: http.MethodGet, path: "/long"}, true, recs)
			})
			if got := recs.snapshot(); len(got) != 1 || got[0].status != http.StatusOK || got[0].transport {
				t.Fatalf("the send recorded %+v, want one answer of 200", got)
			}
			if n := <-taken; n != len(c.answer) {
				t.Errorf("the send took %d bytes of the answer, want all %d", n, len(c.answer))
			}
			if most := uint64(decoded / 8); allocated > most {
				t.Errorf("one answer of %d bytes, %d unpacked, took %d bytes of allocations, want at most %d: the answer was held", len(c.answer), decoded, allocated, most)
			}
		})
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
