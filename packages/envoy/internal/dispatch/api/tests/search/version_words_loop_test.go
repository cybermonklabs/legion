//go:build testhooks

package search_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

const versionsWithoutWords = `select count(*) from artifact_versions where search is null and mime is null`

type versionWordsRun struct {
	*dutytest.Run
	database *store.Store
	clock    *clocktest.Fake
	wake     chan struct{}
	records  *logtest.Recorder
	upload   func(name, text string) string
}

func runVersionWords(t *testing.T) versionWordsRun {
	t.Helper()
	r := startVersionWords(t, nil, search.VersionWordsLoopForTest)
	apitest.RestAfter(t, r.Run, 1, "the builder's rest after its first pass, which finds every version with its words")
	r.Release(t)
	r.clock.Advance(searchkit.SearchItemsWorkerGap)
	return r
}

type buildVersionWordsLoop func(database *store.Store, wake <-chan struct{}, c clock.Clock, first bool) duty.WokenLoop

func startVersionWords(t *testing.T, seed func(r versionWordsRun), build buildVersionWordsLoop) versionWordsRun {
	t.Helper()
	w := newSearchAtCutWorld(t, "VWL", "Stow the marlinspike", "The marlinspike notes.")
	r := versionWordsRun{
		database: w.database, wake: make(chan struct{}, 1), records: &logtest.Recorder{},
		clock: clocktest.New(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)),
		upload: func(name, text string) string {
			t.Helper()
			return apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, name, text).ID
		},
	}
	logtest.SetDefault(t, r.records)
	if seed != nil {
		seed(r)
	}
	r.Run = apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop {
		return build(r.database, r.wake, r.clock, true)
	})
	return r
}

func (r versionWordsRun) requireWithoutWords(t *testing.T, want int64, when string) {
	t.Helper()
	if without := apitest.CountRows(t, r.database, versionsWithoutWords); without != want {
		t.Errorf("%s, %d versions stand without their words, want %d", when, without, want)
	}
}

func (r versionWordsRun) next(t *testing.T, passes int64, what string) time.Duration {
	t.Helper()
	for {
		wait := r.Next(t, what)
		if wait.Passes < passes {
			continue
		}
		if !wait.OK {
			return 0
		}
		return wait.At.Sub(r.clock.Now())
	}
}

func TestTheVersionWordsBuilderFillsOnAWakeAndLeavesAFailingVersionOut(t *testing.T) {
	r := runVersionWords(t)
	failing := r.upload("failing.md", "# Failing\n\nThe orlop lies below.\n")
	r.upload("other.md", "# Other\n\nThe marlinspike lies aft.\n")
	apitest.SeedExec(t, r.database, "refuse to make the words of one text", `
		create or replace function public.document_version_words(p_text text) returns tsvector
		language plpgsql immutable strict as $$
		begin
		  if p_text like '%orlop%' then raise exception 'no words of the orlop'; end if;
		  return public.search_vector('', public.search_document_text(p_text));
		end $$`)
	takeEveryVersionsWordsOut(t, r.database)
	r.wake <- struct{}{}
	if wait := r.next(t, 2, "the builder's wait after the wake"); wait != searchkit.SearchItemsWorkerRetry {
		t.Errorf("after a version failed, the builder looks again after %v, want %v", wait, searchkit.SearchItemsWorkerRetry)
	}
	r.requireWithoutWords(t, 1, "after the wake, with one version whose words cannot be made")
	lines := apitest.LinesOf(r.records, slog.LevelError, "dispatch: make the search words of a document version")
	if len(lines) != 1 {
		t.Fatalf("the builder logged %d failures, want 1", len(lines))
	}
	var logged string
	lines[0].Attrs(func(attr slog.Attr) bool {
		if attr.Key == "error" {
			logged = attr.Value.String()
		}
		return true
	})
	if !strings.Contains(logged, failing) || !strings.Contains(logged, "version 1") {
		t.Errorf("the failure is logged as %q, which does not name version 1 of document %s", logged, failing)
	}

	r.Release(t)
	r.clock.Advance(searchkit.SearchItemsWorkerRetry)
	if wait := r.next(t, 3, "the builder's wait after it tried the version again"); wait != 2*searchkit.SearchItemsWorkerRetry {
		t.Errorf("after the version failed again, the builder looks again after %v, want %v", wait, 2*searchkit.SearchItemsWorkerRetry)
	}

	apitest.SeedExec(t, r.database, "make the words of each text again", `
		create or replace function public.document_version_words(p_text text) returns tsvector
		language sql immutable strict as 'select public.search_vector('''', public.search_document_text(p_text))'`)
	r.Release(t)
	r.clock.Advance(2 * searchkit.SearchItemsWorkerRetry)
	if wait := r.next(t, 4, "the builder's rest once the version's words are made"); wait != 0 {
		t.Errorf("with the words of every version made, the builder looks again after %v, want a rest", wait)
	}
	r.requireWithoutWords(t, 0, "once the words of each text can be made")
}

func TestTheVersionWordsBuilderLooksAgainWhereAnotherOneHasEachVersion(t *testing.T) {
	r := runVersionWords(t)
	r.upload("other.md", "# Other\n\nThe marlinspike lies aft.\n")
	takeEveryVersionsWordsOut(t, r.database)
	ctx := t.Context()
	other, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other builder's transaction: %v", err)
	}
	defer other.Rollback(ctx)
	rows, err := other.Query(ctx, `select id::text from artifact_versions where search is null and mime is null`)
	if err != nil {
		t.Fatalf("read the waiting versions: %v", err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(waiting) == 0 {
		t.Fatalf("read the waiting versions: %d, %v", len(waiting), err)
	}
	for _, id := range waiting {
		if held, err := duty.TryTransactionLease(ctx, other, "version-words:"+id); err != nil || !held {
			t.Fatalf("take version %s as the other builder does: %t, %v", id, held, err)
		}
	}
	r.wake <- struct{}{}
	if wait := r.next(t, 2, "the builder's wait while the other one has each version"); wait != searchkit.SearchItemsWorkerRetry {
		t.Errorf("while another builder has each version, this one looks again after %v, want %v", wait, searchkit.SearchItemsWorkerRetry)
	}
	r.requireWithoutWords(t, int64(len(waiting)), "while another builder has each version")
	if err := other.Rollback(ctx); err != nil {
		t.Fatalf("end the other builder's transaction: %v", err)
	}
	r.Release(t)
	r.clock.Advance(searchkit.SearchItemsWorkerRetry)
	if wait := r.next(t, 3, "the builder's rest once the other one stopped"); wait != 0 {
		t.Errorf("once the other builder stopped, this one looks again after %v, want a rest", wait)
	}
	r.requireWithoutWords(t, 0, "once the other builder stopped without its work done")
}

func TestTheVersionWordsBuilderWarnsOnceAMinuteWhileASaveMakesItsOwnWords(t *testing.T) {
	r := runVersionWords(t)
	const warning = "dispatch: too many document versions wait for their search words, so each save makes its own until they are made"
	warned := func(passes int64, age string, want int, when string) {
		t.Helper()
		takeEveryVersionsWordsOut(t, r.database)
		storetest.PastTheTriggers(t, r.database, "write past the triggers", `update artifact_versions set created_at = clock_timestamp() - interval '`+age+`'`)
		r.wake <- struct{}{}
		r.next(t, passes, "the builder's wait "+when)
		if lines := apitest.LinesOf(r.records, slog.LevelWarn, warning); len(lines) != want {
			t.Errorf("%s, the builder has warned %d times, want %d", when, len(lines), want)
		}
		r.requireWithoutWords(t, 0, when)
		r.Release(t)
	}
	warned(2, "-1 hour", 0, "with short texts that have not waited")
	r.clock.Advance(searchkit.SearchItemsWorkerGap)
	warned(3, "1 minute", 1, "with versions that wait for a minute")
	r.clock.Advance(searchkit.SearchItemsWorkerGap)
	warned(4, "1 minute", 1, "with other ones in the same minute")
	r.clock.Advance(time.Minute)
	warned(5, "1 minute", 2, "with other ones a minute later")
}
