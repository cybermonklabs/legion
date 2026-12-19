package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// The fixture under testdata/shared is the one .github/scripts/release-push.test.sh hands
// `release-push.sh relock-tree`: the relock entries, each <entry>.json at its top, two of which
// share one marked line; a MODULE.bazel and a rows file; and under artifact/ an upload laid out as
// the relock workflow uploads it, with the run's snapshot.txt and the rows record of each entry
// that names rows. What this command writes into those two files from that date and those
// records, in one run of every entry, must be, byte for byte, what relock-tree writes from them,
// the two want.* files.
func TestTheSharedFixtureGivesTheBytesRelockTreeWrites(t *testing.T) {
	shared := "testdata/shared"
	root := t.TempDir()
	w := &world{t: t, root: root}
	files, err := filepath.Glob(filepath.Join(shared, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	run := map[string]string{}
	var entries []*entry
	for _, f := range files {
		rel := entryDir + "/" + filepath.Base(f)
		w.write(rel, readFile(t, f))
		e, err := readEntry(root, rel)
		if err != nil {
			t.Fatal(err)
		}
		run[e.Marker] = rel
		entries = append(entries, e)
	}
	date := strings.TrimSpace(readFile(t, filepath.Join(shared, "artifact", "snapshot.txt")))
	module := readFile(t, filepath.Join(shared, "MODULE.bazel.txt"))
	if err := checkMarks(module, run); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if module, err = writeDate(module, e.Marker, date); err != nil {
			t.Fatal(err)
		}
	}
	if want := readFile(t, filepath.Join(shared, "want.MODULE.bazel.txt")); module != want {
		t.Fatalf("MODULE.bazel is\n%s\nwant\n%s", module, want)
	}
	rows := readFile(t, filepath.Join(shared, "rows.MODULE.bazel.txt"))
	for _, e := range entries {
		if e.Rows == nil {
			continue
		}
		record := readFile(t, filepath.Join(shared, "artifact", e.name+".rows.json"))
		var moves []rowMove
		if err := json.Unmarshal([]byte(record), &moves); err != nil {
			t.Fatal(err)
		}
		if again, err := recordBytes(moves); err != nil || string(again) != record {
			t.Fatalf("the record of %s is not the bytes this command writes for its moves:\n%s", e.name, again)
		}
		if rows, err = writeRows(rows, e.Rows.File, moves); err != nil {
			t.Fatal(err)
		}
	}
	if want := readFile(t, filepath.Join(shared, "want.rows.MODULE.bazel.txt")); rows != want {
		t.Fatalf("the rows file is\n%s\nwant\n%s", rows, want)
	}
}
