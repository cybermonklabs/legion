package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The bench drives the base's build and the head's (r8.sh reads server-main.log and
// server-head.log), and a build writes its log as slog's text or as one JSON object a line, so
// readRecomputes reads the hub's recompute line in each form: the lines a local start of one tree
// wrote with one legion-view subscription, built once with each handler.
func TestReadRecomputesReadsTheTextAndTheJSONLine(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		log  string
		want []recompute
	}{
		{"server-text.stderr", []recompute{{Cause: "subscribe", ElapsedMs: 10}, {Cause: "change", ElapsedMs: 7}}},
		{"server-json.stderr", []recompute{{Cause: "subscribe", ElapsedMs: 8}, {Cause: "change", ElapsedMs: 5}}},
	} {
		path := filepath.Join("testdata", form.log)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readRecomputes(path, 0, info.Size())
		if err != nil {
			t.Fatalf("read the recomputes of %s: %v", form.log, err)
		}
		if !slices.Equal(got, form.want) {
			t.Errorf("the recomputes of %s = %+v, want %+v", form.log, got, form.want)
		}
	}
}
