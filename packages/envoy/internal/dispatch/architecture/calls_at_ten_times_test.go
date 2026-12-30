package architecture

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func logImportCalls(t *testing.T, rest int) {
	t.Helper()
	line, err := json.Marshal(map[string]any{"caller": "architecture_import", "unit": "event", "open": 0, "rest": rest, "graphql": 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", line)
}

func paidByAPush(t *testing.T, changed int) (lists, notes int) {
	t.Helper()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database, github := newCountedFixture(t, fake, lastingToken)
	firstImport(t, importer, github)
	files := validFiles()
	for _, name := range slices.Sorted(maps.Keys(files))[:changed] {
		files[name] += "\nOne more line.\n"
	}
	fake.commit, fake.files = commitTwo, files
	pushCommit(t, importer, commitTwo)
	requireImported(t, database, commitTwo, files)
	for _, path := range paidPaths(github.Take()) {
		if strings.Contains(path, "/git/blobs/") {
			notes++
		} else {
			lists++
		}
	}
	return lists, notes
}

func TestAnImportsCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	t.Run("a push that changes no note", func(t *testing.T) {
		t.Parallel()
		lists, notes := paidByAPush(t, 0)
		logImportCalls(t, lists+notes)
		if lists+notes != 0 {
			t.Errorf("the push paid for %d lists and %d notes, want nothing", lists, notes)
		}
	})
	t.Run("the lists of a push that changes notes", func(t *testing.T) {
		t.Parallel()
		one, _ := paidByAPush(t, 1)
		three, _ := paidByAPush(t, 3)
		logImportCalls(t, one)
		if one != 2 || three != one {
			t.Errorf("a push that changes one note paid for %d lists and one that changes three for %d, want 2 each", one, three)
		}
	})
	t.Run("a changed note", func(t *testing.T) {
		t.Parallel()
		_, notes := paidByAPush(t, 3)
		logImportCalls(t, notes/3)
		if notes != 3 {
			t.Errorf("a push that changes three notes paid for %d notes, want 3", notes)
		}
	})
}
