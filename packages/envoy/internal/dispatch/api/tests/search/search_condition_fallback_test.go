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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

type firstReadAhead struct {
	*storetest.StatementRecorder
	by    time.Duration
	moved atomic.Bool
	ahead atomic.Int64
}

func (d *firstReadAhead) clock() clock.Clock {
	return clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(d.ahead.Load())) })
}

func (d *firstReadAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, searchBM25ReadMark) && d.moved.CompareAndSwap(false, true) {
		d.ahead.Add(int64(d.by))
	}
	return d.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

var shareLookups = []string{core.SearchKeywordListRowsKeptForTest, core.SearchKeywordListRowsReachedForTest}

type shareLookupAhead struct {
	*storetest.StatementRecorder
	by     time.Duration
	ahead  atomic.Int64
	mu     sync.Mutex
	search *pgx.Conn
	limit  int64
	after  []int64
	reads  int
}

func (d *shareLookupAhead) clock() clock.Clock {
	return clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(d.ahead.Load())) })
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

type fallbackSearch struct {
	answer  displaymodel.SearchResponse
	record  testserver.StoredSearchRecord
	reads   int
	between []string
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
		} else if search.reads == 1 {
			search.between = append(search.between, statement)
		}
	}
	api.ServerDetachedForTest(w.served).Wait()
	search.answer = apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	search.record = oneSearchRecord(t, w.database, "id = $1::uuid", id)
	return search
}

func secondReadTimeout(t *testing.T, search fallbackSearch) int64 {
	t.Helper()
	const setting = "set local statement_timeout = "
	var settings []int64
	for _, statement := range search.between {
		if at := strings.Index(statement, setting); at >= 0 {
			milliseconds, err := strconv.ParseInt(strings.TrimSpace(statement[at+len(setting):]), 10, 64)
			if err != nil {
				t.Fatalf("the search ran %q between its two reads, which sets no number of milliseconds", statement)
			}
			settings = append(settings, milliseconds)
		}
	}
	if len(settings) != 1 {
		t.Fatalf("the search set the statement timeout to %v ms between its two reads (of %q), want it set once", settings, search.between)
	}
	return settings[0]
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
func TestABroadenedReadTakesHalfOfWhatTheFirstReadLeft(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	ahead := &firstReadAhead{StatementRecorder: recorder}
	w := newFallbackWorldTraced(t, testserver.TestServerOptions{Tracer: ahead, Clock: ahead.clock()}, recorder)
	bound := api.ServerStatementBoundForTest(w.served)
	ahead.by = bound / 4
	search := w.Search(t, apitest.Keywords(fallbackParagraph(fallbackAbsentPhrase)))
	if search.reads != 2 || !search.answer.Query.Broadened {
		t.Fatalf("the search made %d bm25 reads and answered broadened %t, want 2 and true", search.reads, search.answer.Query.Broadened)
	}
	most := (bound - ahead.by).Milliseconds() / 2
	least := most - (3*time.Second).Milliseconds()/2
	if timeout := secondReadTimeout(t, search); timeout < least || timeout > most {
		t.Fatalf("the second read's timeout is %d ms, want half of what the first read left of the %s bound, with the server's clock %s ahead at the first read: between %d and %d ms",
			timeout, bound, ahead.by, least, most)
	}
}

// A search with the one list asks how many rows the projects that it names hold, and the read after the
// question has what is left of its time. The broadened read has half of what the first read left, and its
// question takes from that half.
//
// Negative control: a read that gets the whole bound after the question runs over the search's own bound.
func TestAReadOfTheOneListHasWhatTheCountOfItsProjectsRowsLeft(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, q   string
		broadened bool
		share     time.Duration
	}{
		{"the first read", "lighthouse keeper tide", false, 1},
		{"the broadened read", `"` + fallbackAbsentPhrase + `" lighthouse keeper tide`, true, 2},
	} {
		for lookups := 1; lookups <= len(shareLookups); lookups++ {
			t.Run(row.name+", "+strconv.Itoa(lookups)+" lookups", func(t *testing.T) {
				t.Parallel()
				recorder := &storetest.StatementRecorder{}
				lookup := &shareLookupAhead{StatementRecorder: recorder}
				w := newFallbackWorldTraced(t, testserver.TestServerOptions{
					SearchTestOptions: apitest.SearchTestOptions{SearchOneKeywordList: true}, Tracer: lookup, Clock: lookup.clock(),
				}, recorder)
				if lookups > 1 {
					if err := w.database.RecountSearchWordCounts(t.Context(), "FALL"); err != nil {
						t.Fatal(err)
					}
				}
				bound := api.ServerStatementBoundForTest(w.served)
				lookup.by = bound / 8
				query := apitest.Keywords(row.q)
				query.Set("project", "FALL")
				search := w.Search(t, query)
				if len(search.answer.Results) == 0 || search.answer.Query.Broadened != row.broadened {
					t.Fatalf("the search answered %v, broadened %t; want the comments that hold its words, broadened %t", searchRowsOf(search.answer), search.answer.Query.Broadened, row.broadened)
				}
				limits, reads := lookup.limitsAfterLookups()
				if len(limits) != lookups || reads != 1 {
					t.Fatalf("the search made %d lookups of its projects' rows and %d reads after them, under the statement timeouts %v ms, want %d lookups and one read", len(limits), reads, limits, lookups)
				}
				for at, limit := range limits {
					most := (bound/row.share - time.Duration(at+1)*lookup.by).Milliseconds()
					if least := most - (3 * time.Second).Milliseconds(); limit < least || limit > most {
						t.Errorf("the statement after lookup %d of %d ran under a statement timeout of %d ms, want between %d and %d ms of the %s bound", at+1, lookups, limit, least, most, bound)
					}
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABroadenedReadPastItsBoundAnswersTheFirstReadsAnswer(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testserver.TestServerOptions{})
	const recordID = "5d0c9f1e-6a43-4b8e-9b0e-2f4c1a7d3e55"
	ctx := core.WithSearchTraceForTest(t.Context(), core.NewSearchTraceForTest(core.SearchTraceFieldsForTest{Id: recordID}))
	apitest.CreateSearchIssue(t, w.handler, "FALL", "Keeper ledger", strings.Repeat("The lighthouse keeper logs the tide at dawn. ", 4000))
	apitest.DrainSearchItems(t, ctx, w.database)
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: fallbackParagraph(fallbackAbsentPhrase), Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	for _, row := range []struct {
		name      string
		bound     time.Duration
		broadened bool
	}{
		{"within its bound", time.Minute, true},
		{"past its bound", time.Millisecond, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := api.ServerBeginKeywordReadForTest(w.served, ctx, parameters, time.Minute)
			if err != nil {
				t.Fatalf("begin the search's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			read, err := core.ReadBM25ForTest(ctx, tx, parameters, row.bound)
			if err != nil {
				t.Fatalf("the read failed: %v; want the first read's answer, or the second's", err)
			}
			if core.SearchBM25ReadBroadenedForTest(&read) != row.broadened || (len(core.SearchBM25ReadIdsForTest(&read)) > 0) != row.broadened {
				t.Fatalf("the read answered %v, broadened %t; want broadened %t, with candidates only where broadened", core.SearchBM25ReadIdsForTest(&read), core.SearchBM25ReadBroadenedForTest(&read), row.broadened)
			}
			if _, err := tx.Exec(ctx, "set local statement_timeout = 0"); err != nil {
				t.Fatalf("lift the statement timeout: %v", err)
			}
			var snapshot string
			if err := tx.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot); err != nil {
				t.Fatalf("export the transaction's snapshot after the read: %v; want it exported, as in a transaction with no subtransaction open", err)
			}
			(*core.SearchBM25ReadDeadlineForTest(&read)) = time.Now().Add(time.Minute)
			if read, err = core.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
				t.Fatalf("run the capped count after the read: %v", err)
			}
			rows, err := tx.Query(ctx, core.SearchStatementsKeywordForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters)))), core.SearchBM25StatementArgumentsForTest(core.SearchQueryArgumentsForTest(ctx, parameters), read, true)...)
			if err != nil {
				t.Fatalf("run the page statement after the read: %v", err)
			}
			defer rows.Close()
			body, err := core.ScanSearchRowsForTest(rows, (*core.SearchParametersTextForTest(&parameters)), (*core.SearchParametersLimitForTest(&parameters)), (*core.SearchParametersOffsetForTest(&parameters)), false)
			if err != nil {
				t.Fatalf("read the page: %v", err)
			}
			if (len(body.Results) > 0) != row.broadened || (body.Total > 0) != row.broadened {
				t.Fatalf("the page is %v, total %d; want hits only where the read broadened", searchRowsOf(body), body.Total)
			}
		})
	}
}

type slowBroadenedSearch struct {
	*firstReadAhead
	countTakes              time.Duration
	countSleeps, readSleeps string
	started                 time.Time
	timeout, counted        atomic.Int64
	countedAfter            atomic.Int64
}

const broadenedReadSleeps = "dispatch_test.broadened_read_sleeps"

func (d *slowBroadenedSearch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	const setting = "set local statement_timeout = "
	if at := strings.LastIndex(data.SQL, setting); at >= 0 {
		if milliseconds, err := strconv.ParseInt(strings.TrimSpace(data.SQL[at+len(setting):]), 10, 64); err == nil {
			d.timeout.Store(milliseconds)
		}
	}
	if d.moved.Load() && strings.Contains(data.SQL, searchBM25ReadMark) {
		_, _ = conn.PgConn().Exec(ctx, "set local "+broadenedReadSleeps+" = '"+d.readSleeps+"'").ReadAll()
	}
	return d.firstReadAhead.TraceQueryStart(ctx, conn, data)
}

func (d *slowBroadenedSearch) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	const count = "select count(*) from ("
	for _, queued := range data.Batch.QueuedQueries {
		if d.moved.Load() && strings.HasPrefix(queued.SQL, count) {
			if d.counted.CompareAndSwap(0, d.timeout.Load()) {
				d.countedAfter.Store(time.Since(d.started).Milliseconds())
				d.ahead.Add(int64(d.countTakes))
			}
			queued.SQL = "select count(*) from (select pg_sleep(" + d.countSleeps + ")) held, (" + strings.TrimPrefix(queued.SQL, count)
		}
	}
	return d.firstReadAhead.TraceBatchStart(ctx, conn, data)
}

func slowBroadenedRead(t *testing.T, w *fallbackWorld) {
	t.Helper()
	apitest.SeedExec(t, w.database, "make the author's words sleep where the broadened read calls them", `
		create or replace function public.search_author_words(searched_author text, searched_kind text, words tsquery)
		returns table (item tid) language plpgsql volatile as $$
		begin
		  perform pg_sleep(coalesce(nullif(current_setting('`+broadenedReadSleeps+`', true), ''), '0')::float8);
		  return query select s.ctid from public.search_items s
		    where s.kind = searched_kind and s.author->>'id' = searched_author and s.search @@ words;
		end $$`)
}

// If this test fails because it is brittle, delete it.
func TestAnAuthorsBroadenedSearchThatRunsOutOfTimeIsNoEmptyAnswer(t *testing.T) {
	t.Parallel()
	for _, keywordsOnly := range []string{"true", "false"} {
		for _, row := range []struct {
			name                    string
			firstTakes, countTakes  time.Duration
			countSleeps, readSleeps string
			finds                   bool
		}{
			{"a quick count", 0, 0, "0", "0", true},
			{"a count that takes more than half of the time left", 0, core.SearchStatementBound * 6 / 10, "0", "0", true},
			{"a count that takes more than the time left", core.SearchStatementBound * 7 / 10, 0, "60", "0", false},
			{"a count and a read that fit the time left alone, not together", 0, core.SearchStatementBound * 8 / 10, "0", "5", false},
		} {
			t.Run("keywords_only="+keywordsOnly+", "+row.name, func(t *testing.T) {
				t.Parallel()
				recorder := &storetest.StatementRecorder{}
				slow := &slowBroadenedSearch{firstReadAhead: &firstReadAhead{StatementRecorder: recorder, by: row.firstTakes}, countTakes: row.countTakes, countSleeps: row.countSleeps, readSleeps: row.readSleeps}
				options := testserver.TestServerOptions{Tracer: slow, Clock: slow.clock()}
				options.Embedder = &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
				w := newFallbackWorldTraced(t, options, recorder)
				(*api.ServerSearchFallbackBudgetForTest(w.served)) = time.Nanosecond
				slowBroadenedRead(t, w)
				apitest.DrainSearchItems(t, t.Context(), w.database)
				query := apitest.Keywords(`"` + fallbackAbsentPhrase + `" lighthouse keeper tide`)
				query.Set("author", "alice")
				query.Set("kind", "comment")
				query.Set("keywords_only", keywordsOnly)
				slow.started = time.Now()
				response := apitest.ServeSearch(w.handler, apitest.SearchAs("/api/v1/search/results?"+query.Encode(), "alice", ""))
				left := (api.ServerStatementBoundForTest(w.served) - row.firstTakes).Milliseconds()
				least := (left - slow.countedAfter.Load()) * 3 / 4
				if timeout := slow.counted.Load(); timeout < least || timeout > left {
					t.Errorf("the broadened search's count ran under a timeout of %d ms, want all that the first read left: between %d and %d ms", timeout, least, left)
				}
				if !row.finds {
					if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"SEARCH_TIMEOUT"`) {
						t.Fatalf("the search answered %d %s, want 503 SEARCH_TIMEOUT: alice's three comments hold its words", response.Code, response.Body.String())
					}
					if slices.ContainsFunc(recorder.Statements(), func(sql string) bool { return strings.HasPrefix(sql, "rollback to savepoint search_broadened_read") }) {
						t.Error("the search went back to its first, empty read, so only a page that found no time kept it from an empty answer")
					}
					return
				}
				if response.Code != http.StatusOK {
					t.Fatalf("the search answered %d %s, want alice's three comments", response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				if answer.Degraded != "" {
					t.Fatalf("the search answered degraded %q, so its meaning half did not run", answer.Degraded)
				}
				if answer.Total != 3 || len(answer.Results) != 3 || !answer.Query.Broadened {
					t.Fatalf("the search answered %d of %d, broadened %t; want alice's three comments, broadened", len(answer.Results), answer.Total, answer.Query.Broadened)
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
