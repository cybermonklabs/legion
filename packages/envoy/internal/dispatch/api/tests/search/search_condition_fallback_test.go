//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	fallbackHeldPhrase   = "copper gannet whistles twice"
	fallbackAbsentPhrase = "brass quillfeather wobbles sideways"
)

func fallbackParagraph(phrase string) string {
	return `We keep asking whether the lighthouse keeper logs the tide at dawn, and the harbour clerk wrote "` + phrase +
		`" in the margin of the ferry ledger, so check what the keeper wrote before the pilot boat leaves.`
}

const searchBM25ReadMark = "select list, kind, id, written_at\n  from ("

type fallbackWorld struct {
	handler                   http.Handler
	database                  *store.Store
	served                    *api.ServerForTest
	recorder                  *storetest.StatementRecorder
	issue                     string
	held, near, decoy, galley string
}

func newFallbackWorld(t *testing.T, options testserver.TestServerOptions) *fallbackWorld {
	t.Helper()
	recorder := &storetest.StatementRecorder{}
	options.Tracer = recorder
	return newFallbackWorldTraced(t, options, recorder)
}

func newFallbackWorldTraced(t *testing.T, options testserver.TestServerOptions, recorder *storetest.StatementRecorder) *fallbackWorld {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "FALL", "Harbour pilot roster", "")
	return &fallbackWorld{
		handler: handler, database: database, served: served, recorder: recorder, issue: issue.Key,
		held:   apitest.SearchComment(t, handler, issue.Key, "alice", fallbackParagraph(fallbackHeldPhrase)),
		near:   apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn."),
		decoy:  apitest.SearchComment(t, handler, issue.Key, "alice", "Spring tide floods the slipway."),
		galley: apitest.SearchComment(t, handler, issue.Key, "alice", "Bread rises in the warm galley."),
	}
}

type clockAhead struct{ ahead atomic.Int64 }

func (c *clockAhead) clock() clock.Clock {
	return clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) })
}

type firstReadAhead struct {
	*storetest.StatementRecorder
	clockAhead
	by     time.Duration
	beside func()
	search atomic.Pointer[pgx.Conn]
	reads  atomic.Int64
	mu     sync.Mutex
	limits []int64
}

func (d *firstReadAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, searchBM25ReadMark) {
		if d.search.CompareAndSwap(nil, conn) {
			d.ahead.Add(int64(d.by))
		}
		if d.search.Load() == conn {
			d.reads.Add(1)
		}
	}
	ctx = d.StatementRecorder.TraceQueryStart(ctx, conn, data)
	if limit, sets := statementTimeoutOf(data.SQL); sets && d.betweenReads(conn) {
		d.mu.Lock()
		d.limits = append(d.limits, limit)
		d.mu.Unlock()
		d.beside()
	}
	return ctx
}

func (d *firstReadAhead) betweenReads(conn *pgx.Conn) bool {
	return d.search.Load() == conn && d.reads.Load() == 1
}

func (d *firstReadAhead) limitsBetweenReads() []int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.limits)
}

var shareLookups = []string{searchkit.SearchBM25ProjectSharesForTest, core.SearchKeywordListRowsKeptForTest, core.SearchKeywordListRowsReachedForTest}

type shareLookupAhead struct {
	*storetest.StatementRecorder
	clockAhead
	by     time.Duration
	mu     sync.Mutex
	search *pgx.Conn
	limit  int64
	after  []int64
	reads  int
}

func (d *shareLookupAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	limit, sets := statementTimeoutOf(data.SQL)
	switch {
	case slices.Contains(shareLookups, data.SQL):
		if d.search == conn {
			d.after = append(d.after, d.limit)
		}
		d.search, d.limit = conn, 0
		d.ahead.Add(int64(d.by))
	case d.search != conn:
	case sets:
		d.limit = limit
	case strings.Contains(data.SQL, bm25ReadSQLStart):
		d.after = append(d.after, d.limit)
		d.reads++
	}
	return d.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

func (d *shareLookupAhead) limitsAfterLookups() (limits []int64, reads int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.after), d.reads
}

func statementTimeoutOf(sql string) (milliseconds int64, sets bool) {
	const setting = "set local statement_timeout = "
	at := strings.LastIndex(sql, setting)
	if at < 0 {
		return 0, false
	}
	milliseconds, err := strconv.ParseInt(strings.TrimSpace(sql[at+len(setting):]), 10, 64)
	return milliseconds, err == nil
}

func anotherConnectionsTimeout(t *testing.T, w *fallbackWorld) func() {
	return func() {
		if _, err := w.database.Pool.Exec(context.Background(), "set local statement_timeout = 7"); err != nil {
			t.Errorf("set another connection's statement timeout beside the search: %v", err)
		}
	}
}

type fallbackSearch struct {
	answer displaymodel.SearchResponse
	record testserver.StoredSearchRecord
	reads  int
}

func (w *fallbackWorld) Search(t *testing.T, query url.Values) fallbackSearch {
	t.Helper()
	mark := len(w.recorder.Statements())
	response := apitest.ServeSearch(w.handler, apitest.SearchAs("/api/v1/search?"+query.Encode(), "alice", ""))
	id := apitest.SearchIDOf(t, "the search of "+query.Get("q"), response)
	var search fallbackSearch
	for _, statement := range searchStatementsSince(w.recorder, mark) {
		if strings.Contains(statement, searchBM25ReadMark) {
			search.reads++
		}
	}
	api.ServerDetachedForTest(w.served).Wait()
	search.answer = apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	search.record = oneSearchRecord(t, w.database, "id = $1::uuid", id)
	return search
}

func requireRecordedAsAnswered(t *testing.T, what string, search fallbackSearch) {
	t.Helper()
	var kinds, ids []string
	for _, result := range search.answer.Results {
		kinds, ids = append(kinds, result.Kind), append(ids, result.ID)
	}
	if !slices.Equal(search.record.ResultKinds, kinds) || !slices.Equal(search.record.ResultIDs, ids) {
		t.Errorf("%s: the record holds the results %v %v, want the answer's %v %v", what, search.record.ResultKinds, search.record.ResultIDs, kinds, ids)
	}
	if search.record.Total == nil || *search.record.Total != search.answer.Total {
		t.Errorf("%s: the record's total is %v, want the answer's %d", what, search.record.Total, search.answer.Total)
	}
	if search.record.Broadened != search.answer.Query.Broadened {
		t.Errorf("%s: the record's broadened is %t, want the answer's %t", what, search.record.Broadened, search.answer.Query.Broadened)
	}
}

func TestSearchAnswersAParagraphWhosePhraseNoItemHoldsByItsWordsBroadened(t *testing.T) {
	t.Parallel()
	q := fallbackParagraph(fallbackAbsentPhrase)
	for _, row := range []struct {
		name    string
		meaning bool
	}{{"keywords only", false}, {"with the meaning half", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{}
			const fogTitle, fogSpec = "Fog horn calibration", "Routine upkeep notes."
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{q: apitest.QueryVector(), apitest.IssueEmbeddingText(fogTitle, fogSpec): apitest.AngledVector(0.8, 4)}}
			if row.meaning {
				options.Embedder = embedder
			}
			w := newFallbackWorld(t, options)
			query := url.Values{"q": {q}}
			var meaningOnly string
			if row.meaning {
				meaningOnly = apitest.CreateSearchIssue(t, w.handler, "FALL", fogTitle, fogSpec)
				apitest.EmbedWindowsAs(t, w.database, embedder, "comment_block", "comment/"+w.near, apitest.AngledVector(0.9, 3))
				apitest.ProcessAllPending(t, w.database, embedder)
			} else {
				query.Set("keywords_only", "true")
			}
			search := w.Search(t, query)
			answer := search.answer
			if row.meaning && answer.Degraded != "" {
				t.Fatalf("the search answered degraded %q, want its meaning half run", answer.Degraded)
			}
			if len(answer.Results) == 0 {
				t.Fatalf("the paragraph answered no result (total %d), want the comments that hold its words", answer.Total)
			}
			lead := []string{w.held}
			if row.meaning {
				lead = []string{w.near, w.held}
			}
			for place, id := range lead {
				if place >= len(answer.Results) || answer.Results[place].Kind != "comment" || answer.Results[place].ID != id {
					t.Fatalf("results = %v, want the comments %v first", searchRowsOf(answer), lead)
				}
			}
			near, decoy := searchPlaceOf(answer, "comment", w.near), searchPlaceOf(answer, "comment", w.decoy)
			if near < 0 || decoy < 0 || near > decoy {
				t.Fatalf("results = %v, want the comment %s (eight words) above the comment %s (one word)", searchRowsOf(answer), w.near, w.decoy)
			}
			if searchPlaceOf(answer, "comment", w.galley) >= 0 {
				t.Fatalf("results = %v, want nothing of the comment %s, which holds no word of the query", searchRowsOf(answer), w.galley)
			}
			if row.meaning && searchPlaceOf(answer, "issue", meaningOnly) < 0 {
				t.Fatalf("results = %v, want the issue %s, which holds no word of the query but stands near it in meaning", searchRowsOf(answer), meaningOnly)
			}
			if !answer.Query.Broadened || !slices.Equal(answer.Query.Operators, []string{contracts.SearchOperatorPhrase}) {
				t.Fatalf("query = %+v, want broadened, and the phrase it read named", answer.Query)
			}
			if !search.record.Broadened {
				t.Fatalf("the record stores broadened false, want true")
			}
			requireRecordedAsAnswered(t, "the broadened search", search)
		})
	}
}

func TestSearchAnswersAnExclusionNoItemMeetsByItsOtherWordsBroadened(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testserver.TestServerOptions{})
	search := w.Search(t, apitest.Keywords("slipway keeper -tide"))
	for _, id := range []string{w.decoy, w.near, w.held} {
		if searchPlaceOf(search.answer, "comment", id) < 0 {
			t.Fatalf("results = %v, want the comment %s, which holds slipway or keeper", searchRowsOf(search.answer), id)
		}
	}
	if searchPlaceOf(search.answer, "comment", w.galley) >= 0 {
		t.Fatalf("results = %v, want nothing of the comment %s, which holds no word of the query", searchRowsOf(search.answer), w.galley)
	}
	if !search.answer.Query.Broadened || !search.record.Broadened ||
		!slices.Equal(search.answer.Query.Operators, []string{contracts.SearchOperatorExclude}) {
		t.Fatalf("query = %+v, record broadened %t, want broadened in both and the exclusion named", search.answer.Query, search.record.Broadened)
	}
	requireRecordedAsAnswered(t, "the broadened exclusion", search)
	for _, result := range search.answer.Results {
		snippet := strings.ToLower(result.Snippet)
		if strings.Contains(snippet, "<mark>tide</mark>") || !strings.Contains(snippet, "<mark>") {
			t.Fatalf("the snippet of the %s %s is %q, want slipway or keeper marked and tide not", result.Kind, result.ID, result.Snippet)
		}
	}
}

func TestSearchAnswersAnOperatorQueryWhoseWordsNoItemHoldsWithNothingNotBroadened(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testserver.TestServerOptions{})
	search := w.Search(t, apitest.Keywords("quillfeather OR sideways"))
	if len(search.answer.Results) != 0 || search.answer.Total != 0 {
		t.Fatalf("results = %v (total %d), want none", searchRowsOf(search.answer), search.answer.Total)
	}
	if search.answer.Query.Broadened || search.record.Broadened ||
		!slices.Equal(search.answer.Query.Operators, []string{contracts.SearchOperatorOr}) {
		t.Fatalf("query = %+v, record broadened %t, want the OR named and broadened false in both", search.answer.Query, search.record.Broadened)
	}
	requireRecordedAsAnswered(t, "the OR of words no item holds", search)
}

// If this test fails because it is brittle, delete it.
func TestABroadenedReadHasAllOfWhatTheFirstReadLeft(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	ahead := &firstReadAhead{StatementRecorder: recorder}
	w := newFallbackWorldTraced(t, testserver.TestServerOptions{Tracer: ahead, Clock: ahead.clock()}, recorder)
	bound := api.ServerStatementBoundForTest(w.served)
	ahead.by, ahead.beside = bound/4, anotherConnectionsTimeout(t, w)
	search := w.Search(t, apitest.Keywords(fallbackParagraph(fallbackAbsentPhrase)))
	if search.reads != 2 || !search.answer.Query.Broadened {
		t.Fatalf("the search made %d bm25 reads and answered broadened %t, want 2 and true", search.reads, search.answer.Query.Broadened)
	}
	most := (bound - ahead.by).Milliseconds()
	least := most - (3 * time.Second).Milliseconds()
	if limits := ahead.limitsBetweenReads(); len(limits) != 1 || limits[0] < least || limits[0] > most {
		t.Fatalf("between its two reads the search set the statement timeout to %v ms, want it set once, to all that the first read left of the %s bound, with the server's clock %s ahead at the first read: between %d and %d ms",
			limits, bound, ahead.by, least, most)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReadHasAllOfWhatTheLookupOfItsProjectsShareLeft(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name             string
		oneList, recount bool
		lookups          int
	}{
		{"a list for each kind", false, false, 1},
		{"one list", true, false, 1},
		{"one list while a recount is owed", true, true, 2},
	} {
		for _, row := range []struct {
			name, q   string
			broadened bool
		}{
			{"the first read", "lighthouse keeper tide", false},
			{"the broadened read", `"` + fallbackAbsentPhrase + `" lighthouse keeper tide`, true},
		} {
			t.Run(form.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				recorder := &storetest.StatementRecorder{}
				lookup := &shareLookupAhead{StatementRecorder: recorder}
				w := newFallbackWorldTraced(t, testserver.TestServerOptions{
					SearchTestOptions: apitest.SearchTestOptions{SearchOneKeywordList: form.oneList}, Tracer: lookup, Clock: lookup.clock(),
				}, recorder)
				if form.recount {
					if err := w.database.RecountSearchWordCounts(t.Context(), "FALL"); err != nil {
						t.Fatal(err)
					}
				}
				bound := api.ServerStatementBoundForTest(w.served)
				lookup.by = bound / 4
				query := apitest.Keywords(row.q)
				query.Set("project", "FALL")
				search := w.Search(t, query)
				if len(search.answer.Results) == 0 || search.answer.Query.Broadened != row.broadened {
					t.Fatalf("the search answered %v, broadened %t; want the comments that hold its words, broadened %t", searchRowsOf(search.answer), search.answer.Query.Broadened, row.broadened)
				}
				limits, reads := lookup.limitsAfterLookups()
				if len(limits) != form.lookups || reads != 1 {
					t.Fatalf("the search made %d lookups of its project's share and %d reads after them, under the statement timeouts %v ms, want %d lookups and one read", len(limits), reads, limits, form.lookups)
				}
				for at, limit := range limits {
					most := (bound - time.Duration(at+1)*lookup.by).Milliseconds()
					if least := most - (3 * time.Second).Milliseconds(); limit < least || limit > most {
						t.Errorf("the statement after lookup %d of %d ran under a statement timeout of %d ms set after it, want all that the lookups left of the %s bound, with the server's clock %s ahead at each: between %d and %d ms",
							at+1, form.lookups, limit, bound, lookup.by, least, most)
					}
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABroadenedReadPastItsBoundFailsTheSearch(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	cut := &secondReadCut{StatementRecorder: recorder}
	w := newFallbackWorldTraced(t, testserver.TestServerOptions{Tracer: cut}, recorder)
	ctx := t.Context()
	apitest.CreateSearchIssue(t, w.handler, "FALL", "Keeper ledger", strings.Repeat("The lighthouse keeper logs the tide at dawn. ", 4000))
	apitest.DrainSearchItems(t, ctx, w.database)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: fallbackParagraph(fallbackAbsentPhrase), Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	for _, row := range []struct {
		name      string
		cut       bool
		broadened bool
	}{
		{"within its bound", false, true},
		{"past its bound", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			cut.on.Store(row.cut)
			cut.reads.Store(0)
			tx, err := api.ServerBeginKeywordReadForTest(w.served, ctx, parameters, time.Minute)
			if err != nil {
				t.Fatalf("begin the search's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			read, err := searchkit.ReadBM25ForTest(ctx, tx, parameters, time.Minute)
			if !row.broadened {
				if !searchkit.SearchStatementEnded(err) {
					t.Fatalf("the read answered %v, error %v; want the error of a statement that ran out of time", searchkit.SearchBM25ReadIdsForTest(&read), err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the read failed: %v; want the second read's answer", err)
			}
			if !searchkit.SearchBM25ReadBroadenedForTest(&read) || len(searchkit.SearchBM25ReadIdsForTest(&read)) == 0 {
				t.Fatalf("the read answered %v, broadened %t; want candidates, broadened", searchkit.SearchBM25ReadIdsForTest(&read), searchkit.SearchBM25ReadBroadenedForTest(&read))
			}
		})
	}
}

type secondReadCut struct {
	*storetest.StatementRecorder
	on    atomic.Bool
	reads atomic.Int64
}

func (c *secondReadCut) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, searchBM25ReadMark) && c.reads.Add(1) == 2 && c.on.Load() {
		_, _ = conn.PgConn().Exec(ctx, "set local statement_timeout = '1ms'").ReadAll()
	}
	return c.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

type slowBroadenedSearch struct {
	*firstReadAhead
	countTakes              time.Duration
	countSleeps, readSleeps string
	started                 time.Time
	countedAfter, readAfter atomic.Int64
}

const broadenedReadSleeps = "dispatch_test.broadened_read_sleeps"

func (d *slowBroadenedSearch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if d.betweenReads(conn) && strings.Contains(data.SQL, searchBM25ReadMark) {
		_, _ = conn.PgConn().Exec(ctx, "set local "+broadenedReadSleeps+" = '"+d.readSleeps+"'").ReadAll()
		d.readAfter.Store(time.Since(d.started).Milliseconds())
	}
	return d.firstReadAhead.TraceQueryStart(ctx, conn, data)
}

func (d *slowBroadenedSearch) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	const count = "select count(*) from ("
	for _, queued := range data.Batch.QueuedQueries {
		if d.betweenReads(conn) && strings.HasPrefix(queued.SQL, count) {
			d.countedAfter.Store(time.Since(d.started).Milliseconds())
			d.ahead.Add(int64(d.countTakes))
			queued.SQL = "select count(*) from (select pg_sleep(" + d.countSleeps + ")) held, (" + strings.TrimPrefix(queued.SQL, count)
		}
	}
	return d.firstReadAhead.TraceBatchStart(ctx, conn, data)
}

func slowBroadenedRead(t *testing.T, w *fallbackWorld) {
	t.Helper()
	apitest.SeedExec(t, w.database, "make the read's text configuration sleep where the broadened read asks for it", `
		create or replace function public.search_items_bm25_config() returns regconfig language plpgsql volatile as $$
		begin
		  perform pg_sleep(coalesce(nullif(current_setting('`+broadenedReadSleeps+`', true), ''), '0')::float8);
		  return 'pg_catalog.english'::regconfig;
		end $$`)
}

// If this test fails because it is brittle, delete it.
func TestABroadenedSearchThatRunsOutOfTimeIsNoEmptyAnswer(t *testing.T) {
	t.Parallel()
	for _, keywordsOnly := range []string{"true", "false"} {
		for _, row := range []struct {
			name, author            string
			firstTakes, countTakes  time.Duration
			countSleeps, readSleeps string
			finds                   bool
			degraded                string
		}{
			{"an author, a quick count", "alice", 0, 0, "0", "0", true, ""},
			{"an author, a count that takes more than half of the time left", "alice", 0, searchkit.SearchStatementBound * 6 / 10, "0", "0", true, ""},
			{"an author, a count that takes more than the time left", "alice", searchkit.SearchStatementBound * 7 / 10, 0, "60", "0", false, ""},
			{"an author, a count and a read that fit the time left alone, not together", "alice", 0, searchkit.SearchStatementBound * 8 / 10, "0", "5", false, ""},
			{"no author, a read that takes more than half of the time left", "", 0, 0, "0", "8", true, ""},
			{"no author, a read that takes more than the time left", "", searchkit.SearchStatementBound * 8 / 10, 0, "0", "60", false, ""},
			{"no author, a read that takes more than the time left, a fallback that has time", "", searchkit.SearchStatementBound * 8 / 10, 0, "0", "60", true, contracts.SearchDegradedMeaningTimeout},
		} {
			fallback := time.Nanosecond
			if row.degraded != "" {
				if keywordsOnly == "true" {
					continue
				}
				fallback = apitest.PastTheRun
			}
			t.Run("keywords_only="+keywordsOnly+", "+row.name, func(t *testing.T) {
				t.Parallel()
				recorder := &storetest.StatementRecorder{}
				slow := &slowBroadenedSearch{firstReadAhead: &firstReadAhead{StatementRecorder: recorder, by: row.firstTakes}, countTakes: row.countTakes, countSleeps: row.countSleeps, readSleeps: row.readSleeps}
				options := testserver.TestServerOptions{Tracer: slow, Clock: slow.clock()}
				options.Embedder = &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
				w := newFallbackWorldTraced(t, options, recorder)
				slow.beside = anotherConnectionsTimeout(t, w)
				(*api.ServerSearchFallbackBudgetForTest(w.served)) = fallback
				slowBroadenedRead(t, w)
				apitest.DrainSearchItems(t, t.Context(), w.database)
				query := apitest.Keywords(`"` + fallbackAbsentPhrase + `" lighthouse keeper tide`)
				if row.author != "" {
					query.Set("author", row.author)
				}
				query.Set("kind", "comment")
				query.Set("keywords_only", keywordsOnly)
				slow.started = time.Now()
				response := apitest.ServeSearch(w.handler, apitest.SearchAs("/api/v1/search/results?"+query.Encode(), "alice", ""))
				left := (api.ServerStatementBoundForTest(w.served) - row.firstTakes).Milliseconds()
				type step struct {
					name        string
					left, after int64
				}
				var steps []step
				if row.author != "" {
					steps = append(steps, step{"count", left, slow.countedAfter.Load()})
				}
				if slow.reads.Load() > 1 {
					steps = append(steps, step{"read", left - row.countTakes.Milliseconds(), slow.readAfter.Load()})
				}
				limits := slow.limitsBetweenReads()
				if len(limits) != len(steps) {
					t.Fatalf("the broadened search set the statement timeouts %v ms, want one for each of %+v", limits, steps)
				}
				for at, step := range steps {
					if least := (step.left - step.after) * 3 / 4; limits[at] < least || limits[at] > step.left {
						t.Errorf("the broadened search's %s ran under a timeout of %d ms, want all of the time left: between %d and %d ms", step.name, limits[at], least, step.left)
					}
				}
				if !row.finds {
					if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"SEARCH_TIMEOUT"`) {
						t.Fatalf("the search answered %d %s, want 503 SEARCH_TIMEOUT: three comments hold its words", response.Code, response.Body.String())
					}
					return
				}
				if response.Code != http.StatusOK {
					t.Fatalf("the search answered %d %s, want the three comments that hold its words", response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				if answer.Degraded != row.degraded {
					t.Fatalf("the search answered degraded %q, want %q", answer.Degraded, row.degraded)
				}
				if answer.Total != 3 || len(answer.Results) != 3 || !answer.Query.Broadened {
					t.Fatalf("the search answered %d of %d, broadened %t; want the three comments that hold its words, broadened", len(answer.Results), answer.Total, answer.Query.Broadened)
				}
			})
		}
	}
}

func TestSearchAnswersAParagraphWhosePhraseAnItemHoldsByItsCondition(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testserver.TestServerOptions{})
	search := w.Search(t, apitest.Keywords(fallbackParagraph(fallbackHeldPhrase)))
	if len(search.answer.Results) == 0 || search.answer.Results[0].Kind != "comment" || search.answer.Results[0].ID != w.held {
		t.Fatalf("results = %v, want first the comment %s, which holds the phrase", searchRowsOf(search.answer), w.held)
	}
	if search.answer.Query.Broadened || search.record.Broadened {
		t.Fatalf("the answer's broadened is %t and the record's %t, want false: the condition matched", search.answer.Query.Broadened, search.record.Broadened)
	}
	requireRecordedAsAnswered(t, "the phrase that matched", search)
}

func TestSearchAnswersAQueryWhoseConditionMatchesOrThatWritesNoneAsBefore(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testserver.TestServerOptions{})
	type hit struct{ kind, id string }
	for _, row := range []struct {
		q         string
		operators []string
		want      []hit
	}{
		{"lighthouse keeper -gannet", []string{contracts.SearchOperatorExclude}, []hit{{"comment", w.near}}},
		{"slipway OR galley", []string{contracts.SearchOperatorOr}, []hit{{"comment", w.galley}, {"comment", w.decoy}}},
		{`"keeper logs the tide"`, []string{contracts.SearchOperatorPhrase}, []hit{{"comment", w.near}, {"comment", w.held}}},
		{"lighthouse keeper dawn", []string{}, []hit{{"comment", w.near}, {"comment", w.held}}},
		{"quillfeather sideways", []string{}, nil},
	} {
		t.Run(row.q, func(t *testing.T) {
			search := w.Search(t, apitest.Keywords(row.q))
			var got []hit
			for _, result := range search.answer.Results {
				got = append(got, hit{result.Kind, result.ID})
			}
			if !slices.Equal(got, row.want) || search.answer.Total != len(row.want) {
				t.Fatalf("results = %v (total %d), want %v", got, search.answer.Total, row.want)
			}
			if search.answer.Query.Broadened || !slices.Equal(search.answer.Query.Operators, row.operators) {
				t.Fatalf("query = %+v, want the operators %v and not broadened", search.answer.Query, row.operators)
			}
			requireRecordedAsAnswered(t, row.q, search)
		})
	}
}

func TestASearchAtACutAnswersAParagraphWhosePhraseNoItemHeldWithNothing(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "FALLCUT", "Harbour pilot roster", "The roster.")
	held := w.Comment(t, fallbackParagraph(fallbackHeldPhrase))
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Fill(t, cut)

	if found := w.searchAt(t, apitest.Keywords(fallbackParagraph(fallbackHeldPhrase)), cut); found.hit("comment", held) == nil {
		t.Fatalf("results = %v, want the comment %s, which held the phrase at the cut", searchRowsOf(found.SearchResponse), held)
	}
	answer := w.searchAt(t, apitest.Keywords(fallbackParagraph(fallbackAbsentPhrase)), cut)
	if len(answer.Results) != 0 || answer.Total != 0 || answer.Query.Broadened {
		t.Fatalf("results = %v (total %d), query = %+v, want none and not broadened", searchRowsOf(answer.SearchResponse), answer.Total, answer.Query)
	}
}
