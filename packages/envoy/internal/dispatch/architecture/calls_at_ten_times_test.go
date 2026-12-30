package architecture

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func logImportCalls(t *testing.T, rest, graphql int) {
	t.Helper()
	line, err := json.Marshal(map[string]any{"caller": "architecture_import", "unit": "event", "open": 0, "rest": rest, "graphql": graphql})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", line)
}

func paidByAPush(t *testing.T, changed int) (lists, notes, queries int) {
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
		switch {
		case path == "/graphql":
			queries++
		case strings.Contains(path, "/git/blobs/"):
			notes++
		default:
			lists++
		}
	}
	return lists, notes, queries
}

func TestAnImportsCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	t.Run("a push that changes no note", func(t *testing.T) {
		t.Parallel()
		lists, notes, queries := paidByAPush(t, 0)
		logImportCalls(t, lists+notes, queries)
		if lists+notes+queries != 0 {
			t.Errorf("the push paid for %d lists, %d notes and %d queries, want nothing", lists, notes, queries)
		}
	})
	t.Run("the lists of a push that changes notes", func(t *testing.T) {
		t.Parallel()
		one, _, oneQueries := paidByAPush(t, 1)
		three, _, threeQueries := paidByAPush(t, 3)
		logImportCalls(t, one, oneQueries)
		if one != 2 || three != one {
			t.Errorf("a push that changes one note paid for %d lists and one that changes three for %d, want 2 each", one, three)
		}
		if oneQueries != 1 || threeQueries != oneQueries {
			t.Errorf("a push that changes one note paid for %d queries and one that changes three for %d, want 1 each", oneQueries, threeQueries)
		}
	})
	t.Run("a changed note", func(t *testing.T) {
		t.Parallel()
		_, notes, _ := paidByAPush(t, 3)
		logImportCalls(t, notes/3, 0)
		if notes != 0 {
			t.Errorf("a push that changes three notes paid for %d notes, want none beside its query", notes)
		}
	})
}
