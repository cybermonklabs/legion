//go:build testhooks

package search_test

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	documentsWithoutRows = `select count(*) from document_search where search is not null and words_version is null`
	documentsBehind      = `select count(*) from document_search where search is not null and words_version <> number`
	documentRowsFailure  = "dispatch: store the search words of a document in rows"
	documentFillRests    = "dispatch: the first fill of document_words rests, because the server writes more write-ahead log than the fill allows"
)

func (r versionWordsRun) requireCount(t *testing.T, statement string, want int64, what string) {
	t.Helper()
	if got := apitest.CountRows(t, r.database, statement); got != want {
		t.Errorf("%s: %d, want %d", what, got, want)
	}
}

func (r versionWordsRun) seedDocuments(t *testing.T, documents int) {
	t.Helper()
	apitest.SeedExec(t, r.database, "documents", `
		with made as (
		  insert into artifacts (slug, name, kind, created_by, project_key)
		  select 'rows-' || n, 'rows-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}', 'VWL' from generate_series(1, $1::int) n returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'The marlinspike lies aft.', '[]' from made`, documents)
}

func (r versionWordsRun) saveAgain(t *testing.T, document string, at time.Time) {
	t.Helper()
	apitest.SeedExec(t, r.database, "the next version of a document", `insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select artifact_id, number + 1, 'The sextant lies forward.', '[]', $2 from document_search where artifact_id = $1::uuid`, document, at)
}

func (r versionWordsRun) rested() time.Time { return r.clock.Now().Add(-search.DocumentWordsRest) }

func TestTheVersionWordsBuilderStoresTheRowsOfEveryDocument(t *testing.T) {
	r := startVersionWords(t, func(r versionWordsRun) { r.seedDocuments(t, store.DocumentsWithoutWordRowsLimit+5) }, search.VersionWordsLoopForTest)
	without := apitest.CountRows(t, r.database, documentsWithoutRows)
	if wait := r.next(t, 1, "the builder's wait after the first documents"); wait != time.Second {
		t.Errorf("after one read of the documents, the builder looks again after %v, want %v", wait, time.Second)
	}
	r.requireCount(t, documentsWithoutRows, without-store.DocumentsWithoutWordRowsLimit, "the documents without rows after one read of them")
	r.Release(t)
	r.clock.Advance(time.Second)
	apitest.RestAfter(t, r.Run, 2, "the builder's rest once every document has its rows")
	r.requireCount(t, documentsWithoutRows, 0, "the documents without rows after the second read")
	r.Release(t)
	r.clock.Advance(searchkit.SearchItemsWorkerGap)

	document := r.upload("saved.md", "# Saved\n\nThe marlinspike lies aft.\n")
	takeEveryVersionsWordsOut(t, r.database)
	r.wake <- struct{}{}
	apitest.RestAfter(t, r.Run, 3, "the builder's rest after a document without words")
	r.requireCount(t, documentsWithoutRows, 0, "the documents without rows once the words of a new one are made")
	r.Release(t)
	r.clock.Advance(searchkit.SearchItemsWorkerGap)

	r.saveAgain(t, document, r.rested())
	r.requireCount(t, documentsBehind, 1, "the documents whose rows are of an older version, after a save")
	r.wake <- struct{}{}
	apitest.RestAfter(t, r.Run, 4, "the builder's rest after a save")
	r.requireCount(t, documentsBehind, 0, "the documents whose rows are of an older version, once the builder went on")
}

// TestASavedDocumentGetsItsRowsOnceItHasRested: the rows of a saved document are stored when it has not been saved for
// search.DocumentWordsRest, by a builder that nothing else wakes then, and by one that is still at work.
func TestASavedDocumentGetsItsRowsOnceItHasRested(t *testing.T) {
	r := runVersionWords(t)
	var document string
	if err := r.database.Pool.QueryRow(t.Context(), `select artifact_id::text from document_search where words_version = number limit 1`).Scan(&document); err != nil {
		t.Fatalf("read a document with its rows: %v", err)
	}
	r.saveAgain(t, document, r.clock.Now())
	r.wake <- struct{}{}
	if wait := r.next(t, 2, "the builder's wait after a save"); wait != search.DocumentWordsRest {
		t.Errorf("after a save, the builder looks again after %v, want %v", wait, search.DocumentWordsRest)
	}
	r.requireCount(t, documentsBehind, 1, "the documents whose rows are of an older version, right after a save")

	r.Release(t)
	r.clock.Advance(search.DocumentWordsRest / 2)
	r.saveAgain(t, document, r.clock.Now())
	r.wake <- struct{}{}
	if wait := r.next(t, 3, "the builder's wait after the second save"); wait != search.DocumentWordsRest {
		t.Errorf("after a second save, the builder looks again after %v, want %v from that save on", wait, search.DocumentWordsRest)
	}
	r.requireCount(t, documentsBehind, 1, "the documents whose rows are of an older version, right after a second save")

	r.Release(t)
	r.clock.Advance(search.DocumentWordsRest)
	apitest.RestAfter(t, r.Run, 4, "the builder's rest once the document has rested")
	r.requireCount(t, documentsBehind, 0, "the documents whose rows are of an older version, once the document has rested")

	look, storeOne := search.DocumentWordsForTest(r.database, r.clock)
	r.saveAgain(t, document, r.clock.Now())
	look()
	if more, next := storeOne(t.Context(), true); more || !next.Equal(r.clock.Now().Add(search.DocumentWordsRest)) {
		t.Errorf("right after a save a builder stores a document: %t, and looks again at %v, want none and %v", more, next, r.clock.Now().Add(search.DocumentWordsRest))
	}
	r.clock.Advance(search.DocumentWordsRest)
	if more, _ := storeOne(t.Context(), true); !more {
		t.Error("a builder that is still at work stores no document once it has rested, want the one that was saved")
	}
	r.requireCount(t, documentsBehind, 0, "the documents whose rows are of an older version, beside a builder at work")
}

func TestOnlyTheFirstBuilderOfAProcessFillsDocumentWords(t *testing.T) {
	var document string
	r := startVersionWords(t, func(r versionWordsRun) {
		document = r.upload("saved.md", "# Saved\n\nThe marlinspike lies aft.\n")
		if stored, err := r.database.StoreDocumentWords(t.Context(), store.DocumentWithoutWordRows{ArtifactID: document, Number: 1}); err != nil || !stored {
			t.Fatalf("store the words of a document in rows: %t, %v", stored, err)
		}
		r.saveAgain(t, document, r.rested())
	}, func(database *store.Store, wake <-chan struct{}, c clock.Clock, _ bool) duty.WokenLoop {
		return search.VersionWordsLoopForTest(database, wake, c, false)
	})
	without := apitest.CountRows(t, r.database, documentsWithoutRows)
	if without == 0 {
		t.Fatal("every document has its rows before the builder starts")
	}
	apitest.RestAfter(t, r.Run, 1, "the second builder's rest")
	r.requireCount(t, documentsBehind, 0, "the documents whose rows are of an older version")
	r.requireCount(t, documentsWithoutRows, without, "the documents without rows beside the second builder")
}

func TestTwoBuildersShareTheDocumentsOfTheirProcess(t *testing.T) {
	t.Parallel()
	const saved, documents = store.DocumentsWithoutWordRowsLimit + 8, 3 * store.DocumentsWithoutWordRowsLimit
	r := versionWordsRun{database: newSearchAtCutWorld(t, "VWL", "Stow the marlinspike", "The marlinspike notes.").database, clock: clocktest.New(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))}
	r.seedDocuments(t, saved)
	look, storeOne := search.DocumentWordsForTest(r.database, r.clock)
	storeEvery := func(what string) {
		t.Helper()
		for range 2 + documents/store.DocumentsWithoutWordRowsLimit {
			look()
			var builders sync.WaitGroup
			for index := range search.VersionWordsBuilders {
				builders.Go(func() {
					for more := true; more; {
						more, _ = storeOne(t.Context(), index == 0)
					}
				})
			}
			builders.Wait()
			r.clock.Advance(time.Second)
		}
		r.requireCount(t, documentsWithoutRows, 0, "the documents without rows after "+what)
		r.requireCount(t, documentsBehind, 0, "the documents whose rows are of an older version after "+what)
		r.requireCount(t, `select count(*) from document_search d where (select count(*) from document_words w where w.no = d.words_no) is distinct from length(d.search)`, 0,
			"the documents with another number of rows than words after "+what)
		r.requireCount(t, `select count(*) from document_words w where not exists (select from document_search d where d.words_no = w.no)`, 0, "the rows of no document after "+what)
	}
	storeEvery("the first fill")
	apitest.SeedExec(t, r.database, "the next version of each document", `insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select d.artifact_id, d.number + 1, 'The sextant lies forward.', '[]', $1 from document_search d join artifacts a on a.id = d.artifact_id where a.slug like 'rows-%'`, r.rested())
	r.requireCount(t, documentsBehind, saved, "the documents whose rows are of an older version, after a save of each")
	apitest.SeedExec(t, r.database, "more documents", `
		with made as (
		  insert into artifacts (slug, name, kind, created_by, project_key)
		  select 'more-' || n, 'more-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}', 'VWL' from generate_series(1, $1::int) n returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'The marlinspike lies aft.', '[]' from made`, documents-saved)
	storeEvery("saves and new documents")
}

func TestADocumentWithoutItsNewestVersionHoldsUpNoOther(t *testing.T) {
	r := startVersionWords(t, func(r versionWordsRun) {
		lost := r.upload("lost.md", "# Lost\n\nThe marlinspike lies aft.\n")
		r.seedDocuments(t, 3)
		storetest.PastTheTriggers(t, r.database, "delete the newest version", `delete from artifact_versions where artifact_id = '`+lost+`'`)
	}, search.VersionWordsLoopForTest)
	apitest.RestAfter(t, r.Run, 1, "the builder's rest beside a document whose newest version is gone")
	r.requireCount(t, documentsWithoutRows, 1, "the documents without rows beside the one whose newest version is gone")
}

func TestADocumentWhoseRowsCannotBeStoredIsLeftOut(t *testing.T) {
	r := startVersionWords(t, func(r versionWordsRun) {
		r.seedDocuments(t, 3)
		r.upload("failing.md", "# Failing\n\nThe orlop lies below.\n")
		apitest.SeedExec(t, r.database, "refuse the rows of one word", `
			create function public.refuse_orlop() returns trigger language plpgsql as $$ begin raise exception 'no rows of the orlop'; end $$`)
		apitest.SeedExec(t, r.database, "refuse the rows of one word", `
			create trigger refuse_orlop before insert on public.document_words for each row when (new.word = 'orlop') execute function public.refuse_orlop()`)
	}, search.VersionWordsLoopForTest)
	if wait := r.next(t, 1, "the builder's wait after the rows of a document were refused"); wait != searchkit.SearchItemsWorkerRetry {
		t.Errorf("after the rows of a document were refused, the builder looks again after %v, want %v", wait, searchkit.SearchItemsWorkerRetry)
	}
	r.requireCount(t, documentsWithoutRows, 1, "the documents without rows beside the one that is refused")
	r.Release(t)
	r.clock.Advance(searchkit.SearchItemsWorkerRetry)
	if wait := r.next(t, 2, "the builder's wait after the rows were refused again"); wait != 2*searchkit.SearchItemsWorkerRetry {
		t.Errorf("after the rows were refused again, the builder looks again after %v, want %v", wait, 2*searchkit.SearchItemsWorkerRetry)
	}
	if lines := apitest.LinesOf(r.records, slog.LevelError, documentRowsFailure); len(lines) != 2 {
		t.Errorf("the builder logged %d failures, want 2", len(lines))
	}
	apitest.SeedExec(t, r.database, "take the rows again", `drop trigger refuse_orlop on public.document_words`)
	r.Release(t)
	r.clock.Advance(2 * searchkit.SearchItemsWorkerRetry)
	apitest.RestAfter(t, r.Run, 3, "the builder's rest once the rows are taken")
	r.requireCount(t, documentsWithoutRows, 0, "the documents without rows once the rows are taken")
}

func (r versionWordsRun) beginPass(t *testing.T, passes int64) {
	t.Helper()
	if wait := r.Next(t, "the builder's next pass"); !wait.OK || wait.Passes != passes {
		t.Fatalf("after %d passes the builder is about to wait for %v (%t), want a pass after %d", wait.Passes, wait.At, wait.OK, passes)
	}
	r.Release(t)
}

func besideLog(written func(context.Context) (int64, error)) buildVersionWordsLoop {
	return func(database *store.Store, wake <-chan struct{}, c clock.Clock, first bool) duty.WokenLoop {
		return search.VersionWordsLoopBesideLogForTest(database, wake, c, first, written)
	}
}

func TestTheFirstFillOfDocumentWordsRestsForWhatTheServerWrote(t *testing.T) {
	var reads atomic.Int64
	r := startVersionWords(t, func(r versionWordsRun) { r.seedDocuments(t, 3) }, besideLog(func(context.Context) (int64, error) {
		if reads.Add(1) == 1 {
			return 7 << 40, nil
		}
		return 7<<40 + 25<<20, nil
	}))
	start := r.clock.Now()
	without := apitest.CountRows(t, r.database, documentsWithoutRows)
	r.beginPass(t, 0)
	for _, rest := range []time.Duration{time.Second, 2 * time.Second, 2500 * time.Millisecond} {
		r.clock.AwaitArmedAt(t, "the fill's rest", start.Add(rest))
		r.requireWithoutWords(t, 0, "while the fill rests")
		r.requireCount(t, documentsWithoutRows, without-1, "the documents without rows while the fill rests")
		if rest == time.Second {
			takeEveryVersionsWordsOut(t, r.database)
		}
		r.clock.Set(start.Add(rest))
	}
	apitest.RestAfter(t, r.Run, 1, "the builder's rest after the fill")
	r.requireCount(t, documentsWithoutRows, 0, "the documents without rows once the log was paid off")
}

func TestTheFirstFillOfDocumentWordsLogsEachTenMinutesOfRest(t *testing.T) {
	var written atomic.Int64
	r := startVersionWords(t, nil, besideLog(func(context.Context) (int64, error) { return written.Load(), nil }))
	apitest.RestAfter(t, r.Run, 1, "the builder's rest before the server is busy")
	r.Release(t)
	r.clock.Advance(searchkit.SearchItemsWorkerGap)
	r.upload("new.md", "# New\n\nThe marlinspike lies aft.\n")
	written.Add(1 << 30)
	r.wake <- struct{}{}
	r.beginPass(t, 1)
	for minute := range 21 {
		r.clock.AwaitArmedAt(t, "the fill's rest", r.clock.Now().Add(time.Second))
		if got, want := len(apitest.LinesOf(r.records, slog.LevelWarn, documentFillRests)), minute/10; got != want {
			t.Fatalf("after %d minutes of rest, the fill has logged %d lines, want %d", minute, got, want)
		}
		written.Add(60 * 20 << 20)
		r.clock.Advance(time.Minute)
	}
	r.clock.AwaitArmedAt(t, "the fill's rest", r.clock.Now().Add(time.Second))
	r.requireCount(t, documentsWithoutRows, 1, "the documents without rows while the server is busy")
	lines := apitest.LinesOf(r.records, slog.LevelWarn, documentFillRests)
	named := map[string]int64{}
	lines[0].Attrs(func(attr slog.Attr) bool {
		if attr.Value.Kind() == slog.KindInt64 {
			named[attr.Key] = attr.Value.Int64()
		}
		return true
	})
	if named["bytes_per_second"] != 20<<20 || named["limit"] != search.DocumentWordsFillLogPerSecond {
		t.Errorf("the line names %v, want 20 MiB a second and the limit", named)
	}
	r.clock.Advance(10 * time.Second)
	apitest.RestAfter(t, r.Run, 2, "the builder's rest once the server is quiet")
	r.requireCount(t, documentsWithoutRows, 0, "the documents without rows once the server is quiet")
}
