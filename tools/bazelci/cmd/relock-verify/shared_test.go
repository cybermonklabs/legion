package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// The fixture under testdata/shared is the one .github/scripts/release-push.test.sh hands
// `release-push.sh relock-tree`: a MODULE.bazel and a rows file, and under artifact/ an upload laid
// out as the relock workflow uploads it, with the run's snapshot.txt and its rows record. What this
// command writes into those two files from that date and record must be, byte for byte, what
// relock-tree writes from them, the two want.* files.
func TestTheSharedFixtureGivesTheBytesRelockTreeWrites(t *testing.T) {
	shared := "testdata/shared"
	root := t.TempDir()
	w := &world{t: t, root: root}
	w.write(entryArg, readFile(t, filepath.Join(shared, "fixture.json")))
	e, err := readEntry(root, entryArg)
	if err != nil {
		t.Fatal(err)
	}
	record := readFile(t, filepath.Join(shared, "artifact", e.name+".rows.json"))
	var moves []rowMove
	if err := json.Unmarshal([]byte(record), &moves); err != nil {
		t.Fatal(err)
	}
	if again, err := recordBytes(moves); err != nil || string(again) != record {
		t.Fatalf("the fixture's record is not the bytes this command writes for its moves:\n%s", again)
	}
	date := strings.TrimSpace(readFile(t, filepath.Join(shared, "artifact", "snapshot.txt")))
	module, err := writeDate(readFile(t, filepath.Join(shared, "MODULE.bazel.txt")), e.Marker, date)
	if err != nil {
		t.Fatal(err)
	}
	if want := readFile(t, filepath.Join(shared, "want.MODULE.bazel.txt")); module != want {
		t.Fatalf("MODULE.bazel is\n%s\nwant\n%s", module, want)
	}
	rows, err := writeRows(readFile(t, filepath.Join(shared, "rows.MODULE.bazel.txt")), e.Rows.File, moves)
	if err != nil {
		t.Fatal(err)
	}
	if want := readFile(t, filepath.Join(shared, "want.rows.MODULE.bazel.txt")); rows != want {
		t.Fatalf("the rows file is\n%s\nwant\n%s", rows, want)
	}
}
