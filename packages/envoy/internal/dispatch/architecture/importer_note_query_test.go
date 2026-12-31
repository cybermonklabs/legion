package architecture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func noteIDs(queries ...githubtest.BlobQuery) []string {
	var ids []string
	for _, asked := range queries {
		ids = append(ids, slices.Collect(maps.Values(asked.IDs))...)
	}
	slices.Sort(ids)
	return ids
}

func blobIDs(files map[string]string) []string {
	var ids []string
	for _, content := range files {
		ids = append(ids, githubtest.BlobID(content))
	}
	slices.Sort(ids)
	return ids
}

func noteReads(answered []githubtest.Answered) (queries int, byREST []string) {
	for _, request := range answered {
		if request.Path == "/graphql" {
			queries++
		}
		if _, id, ok := strings.Cut(request.Path, "/git/blobs/"); ok {
			byREST = append(byREST, id)
		}
	}
	slices.Sort(byREST)
	return queries, byREST
}

func TestAPushReadsItsChangedNotesInOneQuery(t *testing.T) {
	t.Parallel()
	const count, changes = 82, 69
	fake := &fakeSource{t: t, files: numberedNotes(0, count)}
	importer, database, github := newCountedFixture(t, fake, lastingToken)
	firstImport(t, importer, github)
	fake.takeNoteQueries()

	changed := map[string]string{}
	endings := []string{"Größe, 字 and 😀.\n", "One line.\r\nAnd another.\r\n", "No line end"}
	for i := range changes {
		changed[fmt.Sprintf("part-%04d.md", i)] = fmt.Sprintf("---\ntitle: Part %d\n---\nPart %d, changed. %s", i, i, endings[i%len(endings)])
	}
	files := maps.Clone(fake.files)
	maps.Copy(files, changed)
	fake.commit, fake.files = commitTwo, files
	pushCommit(t, importer, commitTwo)

	requireImported(t, database, commitTwo, files)
	requireSnapshot(t, database, commitTwo, files)
	answered := github.Take()
	queries, byREST := noteReads(answered)
	t.Logf("a push that changes %d notes of %d paid for %d REST requests and %d GraphQL queries", changes, count, len(paidPaths(answered))-queries, queries)
	if queries != 1 || len(byREST) != 0 {
		t.Errorf("the push read its %d changed notes with %d queries and %d REST requests; want one query and no request", changes, queries, len(byREST))
	}
	if asked, want := noteIDs(fake.takeNoteQueries()...), blobIDs(changed); !slices.Equal(asked, want) {
		t.Errorf("the query asked for %d notes; want the %d changed ones, each once", len(asked), len(want))
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestANoteThatTheQueryDoesNotProveIsReadByREST(t *testing.T) {
	const count = 8
	unproven := []string{"part-0001.md", "part-0003.md", "part-0004.md", "part-0006.md"}
	changed := map[string]string{}
	for name, content := range numberedNotes(0, count) {
		changed[name] = content + "One more line.\n"
	}
	for _, row := range []struct {
		name    string
		answer  func(w http.ResponseWriter, asked githubtest.BlobQuery, texts map[string]any) (answered bool)
		held    bool
		queries int
		byREST  []string
		logged  int
	}{
		{
			name: "one has no text, one is cut short, one has other bytes and one is left out",
			answer: func(_ http.ResponseWriter, asked githubtest.BlobQuery, texts map[string]any) bool {
				for alias, id := range asked.IDs {
					switch id {
					case githubtest.BlobID(changed[unproven[0]]):
						texts[alias] = map[string]any{"isTruncated": false, "text": nil}
					case githubtest.BlobID(changed[unproven[1]]):
						texts[alias] = map[string]any{"isTruncated": true, "text": changed[unproven[1]][:20]}
					case githubtest.BlobID(changed[unproven[2]]):
						texts[alias] = map[string]any{"isTruncated": false, "text": "\uFEFF" + changed[unproven[2]]}
					case githubtest.BlobID(changed[unproven[3]]):
						delete(texts, alias)
					}
				}
				return false
			},
			queries: 1,
			byREST: blobIDs(map[string]string{
				"no text": changed[unproven[0]], "cut": changed[unproven[1]], "other": changed[unproven[2]], "left out": changed[unproven[3]],
			}),
		},
		{
			name: "GitHub answers 200 with an error beside every text",
			answer: func(w http.ResponseWriter, _ githubtest.BlobQuery, texts map[string]any) bool {
				if err := json.NewEncoder(w).Encode(map[string]any{
					"data":   map[string]any{"repository": texts},
					"errors": []any{map[string]any{"message": "Something went wrong while executing your query."}},
				}); err != nil {
					t.Errorf("encode the answer: %v", err)
				}
				return true
			},
			queries: 1, byREST: blobIDs(changed), logged: 1,
		},
		{
			name: "GitHub answers 502",
			answer: func(w http.ResponseWriter, _ githubtest.BlobQuery, _ map[string]any) bool {
				writeStatus(w, http.StatusBadGateway)
				return true
			},
			queries: 1, byREST: blobIDs(changed), logged: 1,
		},
		{
			name: "GitHub answers that the GraphQL limit is spent",
			answer: func(w http.ResponseWriter, _ githubtest.BlobQuery, _ map[string]any) bool {
				fmt.Fprint(w, `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 11."}]}`)
				return true
			},
			queries: 1, byREST: blobIDs(changed), logged: 1,
		},
		{name: "a recorded GraphQL limit holds the query back", held: true, queries: 0, byREST: blobIDs(changed), logged: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := &fakeSource{t: t, files: numberedNotes(0, count)}
			_, database := newImporterFixture(t, fake)
			github := &githubtest.ETags{Next: fake.handler()}
			limits := ratelimit.New(database.Pool)
			importer := countedImporter(t, database, github, lastingToken, githubapp.WithLimits(limits))
			firstImport(t, importer, github)
			if row.held {
				if _, err := limits.Record(t.Context(), "graphql:"+githubapp.InstallationScope(fake.installationID), time.Hour, githubrate.CausePrimaryLimit); err != nil {
					t.Fatalf("record the installation's GraphQL limit: %v", err)
				}
			}
			logged := capturePushLogs(t)
			pass, reads := leasedImports(t, importer, database)

			fake.commit, fake.files, fake.answerNotes = commitTwo, changed, row.answer
			pass()

			requireImported(t, database, commitTwo, changed)
			requireSnapshot(t, database, commitTwo, changed)
			queries, byREST := noteReads(github.Take())
			if queries != row.queries || !slices.Equal(byREST, row.byREST) {
				t.Errorf("the import sent %d queries and read the notes %q by REST; want %d queries, and %q read by REST", queries, byREST, row.queries, row.byREST)
			}
			if got := reads.take(); len(got) != 1 || !got[0].succeeded || got[0].cause != "" {
				t.Errorf("the pass recorded %+v; want one attempt that succeeded, with no cause", got)
			}
			var warnings []any
			for _, line := range logtest.JSONLines(t, logged.String()) {
				if message, _ := line["msg"].(string); line["level"] == "WARN" && strings.Contains(message, "query for architecture notes failed") {
					warnings = append(warnings, line)
				}
			}
			if len(warnings) != row.logged {
				t.Errorf("the pass logged %d failed queries: %v; want %d", len(warnings), warnings, row.logged)
			}
		})
	}
}

func TestALargeImportTakesSeveralQueries(t *testing.T) {
	t.Parallel()
	const count, mostNotes, large = 250, 100, "part-0120.md"
	files := numberedNotes(0, count)
	files[large] = (files[large] + strings.Repeat("A long note.\n", notes.MaxFileSize/10))[:notes.MaxFileSize]
	sizes := map[string]int{}
	for _, content := range files {
		sizes[githubtest.BlobID(content)] = len(content)
	}

	t.Run("each query is answered", func(t *testing.T) {
		t.Parallel()
		fake := &fakeSource{t: t, files: files}
		importer, database, github := newCountedFixture(t, fake, lastingToken)
		if first := syncCore(t.Context(), importer); first.err != nil {
			t.Fatalf("the import: %v", first.err)
		}
		requireSnapshot(t, database, commitOne, files)
		if _, byREST := noteReads(github.Take()); len(byREST) != 0 {
			t.Errorf("the import read %d notes by REST; want none", len(byREST))
		}
		asked := fake.takeNoteQueries()
		for n, query := range asked {
			size := 0
			for _, id := range query.IDs {
				size += sizes[id]
			}
			t.Logf("query %d asks for %d notes of %d bytes", n+1, len(query.IDs), size)
			if len(query.IDs) > mostNotes || size > notes.MaxFileSize {
				t.Errorf("query %d asks for %d notes of %d bytes; want at most %d notes and %d bytes", n+1, len(query.IDs), size, mostNotes, notes.MaxFileSize)
			}
		}
		if got, want := noteIDs(asked...), blobIDs(files); !slices.Equal(got, want) {
			t.Errorf("the queries asked for %d notes; want the %d of the source, each once", len(got), len(want))
		}
	})

	t.Run("the second query fails", func(t *testing.T) {
		t.Parallel()
		var queries atomic.Int32
		fake := &fakeSource{t: t, files: files, answerNotes: func(w http.ResponseWriter, _ githubtest.BlobQuery, _ map[string]any) bool {
			if queries.Add(1) != 2 {
				return false
			}
			writeStatus(w, http.StatusBadGateway)
			return true
		}}
		importer, database, github := newCountedFixture(t, fake, lastingToken)
		if first := syncCore(t.Context(), importer); first.err != nil {
			t.Fatalf("the import: %v", first.err)
		}
		requireSnapshot(t, database, commitOne, files)
		asked := fake.takeNoteQueries()
		if len(asked) != 2 {
			t.Fatalf("the import sent %d queries; want none after the second one failed", len(asked))
		}
		want := slices.DeleteFunc(blobIDs(files), func(id string) bool { return slices.Contains(noteIDs(asked[0]), id) })
		if _, byREST := noteReads(github.Take()); !slices.Equal(byREST, want) {
			t.Errorf("the import read %d notes by REST; want the %d that the first query did not bring, each once", len(byREST), len(want))
		}
	})
}

func TestAnImportWhoseTimeEndsInItsQueryRecordsThatQuery(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	fake := &fakeSource{t: t, files: validFiles(), holdArchBlobs: true}
	importer, _ := newImporterFixture(t, fake)
	deadlines := clocktest.New(start)
	importer.Clock = deadlines

	answered := syncInBackground(importer)
	fake.blobs.waitHeld(t)
	deadlines.AwaitArmedAt(t, "the flight's deadline, syncTimeout after it began", start.Add(syncTimeout))
	deadlines.Advance(syncTimeout)
	answer := waitForSync(t, answered, "the sync whose query was held past its deadline")
	if !errors.Is(answer.err, context.DeadlineExceeded) {
		t.Fatalf("the sync answered %v; want its deadline", answer.err)
	}
	if recorded := answer.source.LastError; recorded == nil {
		t.Fatal("the source records no error; want the query that was held as its time ended")
	} else if !strings.Contains(*recorded, "/graphql") {
		t.Fatalf("the source records %q; want the query that was held as its time ended", *recorded)
	}
}
