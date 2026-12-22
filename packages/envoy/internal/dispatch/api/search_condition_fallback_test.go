package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The keyword half's fallback for a query whose conditions nothing meets (readBM25): a query that
// writes an operator matches what its websearch_to_tsquery matches, which requires every word of
// it beside the operator, so a paragraph that quotes a phrase no item holds matched nothing at all.
// Where the condition-based read answers no row of any kind, the search reads the query's words
// again as ranked plain words, and the answer and its record say it was broadened. A query whose
// condition matches something, and a query that writes no operator, run the one read they ran
// before.

// fallbackHeldPhrase is a phrase one comment of the fallback world holds, and fallbackAbsentPhrase
// one no item holds: no item holds any of its words.
const (
	fallbackHeldPhrase   = "copper gannet whistles twice"
	fallbackAbsentPhrase = "brass quillfeather wobbles sideways"
)

// fallbackParagraph is a paragraph-shaped query that quotes phrase among words the fallback world's
// items hold. It writes no OR and no word led by a dash, so the phrase is its one operator.
func fallbackParagraph(phrase string) string {
	return `We keep asking whether the lighthouse keeper logs the tide at dawn, and the harbour clerk wrote "` + phrase +
		`" in the margin of the ferry ledger, so check what the keeper wrote before the pilot boat leaves.`
}

// searchBM25ReadMark is a piece of the bm25 read's text (searchBM25ReadSQL) that no other
// statement of a search holds, so counting the statements that hold it counts the reads a search
// made.
const searchBM25ReadMark = "select list, kind, id, written_at\n  from ("

// fallbackWorld is a server traced by recorder, with an issue of project FALL and four comments
// on it: held, the paragraph quoting fallbackHeldPhrase; near, eight of the paragraph's words;
// decoy, one of them; and galley, none.
type fallbackWorld struct {
	handler                   http.Handler
	database                  *store.Store
	served                    *server
	recorder                  *storetest.StatementRecorder
	issue                     string
	held, near, decoy, galley string
}

func newFallbackWorld(t *testing.T, options testServerOptions) *fallbackWorld {
	t.Helper()
	recorder := &storetest.StatementRecorder{}
	options.tracer = recorder
	return newFallbackWorldTraced(t, options, recorder)
}

// newFallbackWorldTraced is the fallback world on a server whose pool options.tracer traces, which
// passes each statement on to recorder.
func newFallbackWorldTraced(t *testing.T, options testServerOptions, recorder *storetest.StatementRecorder) *fallbackWorld {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, "FALL", "Harbour pilot roster", "")
	return &fallbackWorld{
		handler: handler, database: database, served: served, recorder: recorder, issue: issue.Key,
		held:   searchComment(t, handler, issue.Key, "alice", fallbackParagraph(fallbackHeldPhrase)),
		near:   searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn."),
		decoy:  searchComment(t, handler, issue.Key, "alice", "Spring tide floods the slipway."),
		galley: searchComment(t, handler, issue.Key, "alice", "Bread rises in the warm galley."),
	}
}

// firstReadAhead is a statement recorder whose clock reads by ahead of the real clock once the
// first bm25 read it sees is sent, so the search that makes the read has spent a known part of its
// bound, by the clock it measures the bound with (searchParameters.clock, the server's), before its
// second read. The clock keeps the real clock's waits, so nothing in the search waits on it, and no
// wall-clock time passes for the move.
type firstReadAhead struct {
	*storetest.StatementRecorder
	by    time.Duration
	moved atomic.Bool
	ahead atomic.Int64
}

// clock is the server's clock for the move: the real clock, read by ahead once the first read has
// been sent.
func (d *firstReadAhead) clock() clock.Clock {
	return clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(d.ahead.Load())) })
}

func (d *firstReadAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, searchBM25ReadMark) && d.moved.CompareAndSwap(false, true) {
		d.ahead.Add(int64(d.by))
	}
	return d.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

// fallbackSearch is one search of the fallback world as alice: its answer, its record, how many
// bm25 reads it made, a split read (searchKindRead.run) counted once, by its merge
// (searchKindMergeSQL), and the statements it ran between its first read and its second.
type fallbackSearch struct {
	answer  displaymodel.SearchResponse
	record  storedSearchRecord
	reads   int
	between []string
}

// search serves GET /api/v1/search with query as alice, and reads its record once the server has
// stored it.
func (w *fallbackWorld) search(t *testing.T, query url.Values) fallbackSearch {
	t.Helper()
	mark := len(w.recorder.Statements())
	response := serveSearch(w.handler, searchAs("/api/v1/search?"+query.Encode(), "alice", ""))
	id := searchIDOf(t, "the search of "+query.Get("q"), response)
	var search fallbackSearch
	for _, statement := range searchStatementsSince(w.recorder, mark) {
		if strings.Contains(statement, searchBM25ReadMark) || statement == searchKindMergeSQL {
			search.reads++
		} else if search.reads == 1 {
			search.between = append(search.between, statement)
		}
	}
	w.served.detached.Wait()
	search.answer = decodeBody[displaymodel.SearchResponse](t, response)
	search.record = oneSearchRecord(t, w.database, "id = $1::uuid", id)
	return search
}

// requireSecondReadWithinTheBound fails t unless search, between its two bm25 reads, set the
// statement timeout once, to at most half of bound: half of what the first read, which takes some
// milliseconds, left of the search's one bound, so the second read takes no bound of its own and the
// statements after it keep the other half.
func requireSecondReadWithinTheBound(t *testing.T, search fallbackSearch, bound time.Duration) {
	t.Helper()
	if timeout := secondReadTimeout(t, search); timeout < 1 || timeout > bound.Milliseconds()/2 {
		t.Fatalf("the search set the statement timeout to %d ms between its two reads, want at most half the bound, %d ms", timeout, bound.Milliseconds()/2)
	}
}

// secondReadTimeout is the statement timeout, in milliseconds, that search set between its two bm25
// reads; it fails t unless search set it once there. The recorder traces the whole pool, so the
// server's background work can run a statement between the two as well; only the settings are read.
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

// requireRecordedAsAnswered fails t unless the search's record holds what its answer holds: each
// result in rank order, the total and whether it broadened.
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

// A paragraph that quotes a phrase no item holds, beside words the items hold, is answered by the
// items that hold its words, ranked as a query of those plain words ranks them: the comment that
// holds every word but the phrase's first, the one that holds eight of them above the one that
// holds one, and the comment that holds none of them nowhere. The answer and its record say it was
// broadened, and the answer still names the phrase it read. The search reads twice, the condition
// and then the words. A build with no fallback answers nothing: websearch_to_tsquery requires the
// phrase and every word beside it. The meaning statement reads the same way, and holds its meaning
// hits to no condition either, since the broadened reading has none: the comment of eight words,
// which the meaning list holds first and the body list second, then leads, as a hit two lists hold
// leads one that one list holds (searchBM25FusedSQL), and the comment of every word but the
// phrase's follows it. An issue that holds none of the query's words but stands near the query in
// meaning is among the hits too, so a broadened answer says the conditions were dropped, not that
// each hit holds a word (SEARCH_BROADENED_NOTICE).
func TestSearchAnswersAParagraphWhosePhraseNoItemHoldsByItsWordsBroadened(t *testing.T) {
	t.Parallel()
	q := fallbackParagraph(fallbackAbsentPhrase)
	for _, row := range []struct {
		name    string
		meaning bool
	}{{"keywords only", false}, {"with the meaning half", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options := testServerOptions{}
			const fogTitle, fogSpec = "Fog horn calibration", "Routine upkeep notes."
			embedder := &fakeEmbedder{vectors: map[string][]float32{q: queryVector(), issueEmbeddingText(fogTitle, fogSpec): angledVector(0.8, 4)}}
			if row.meaning {
				options.embedder = embedder
			}
			w := newFallbackWorld(t, options)
			query := url.Values{"q": {q}}
			var meaningOnly string
			if row.meaning {
				meaningOnly = createSearchIssue(t, w.handler, "FALL", fogTitle, fogSpec)
				embedWindowsAs(t, w.database, embedder, "comment_block", "comment/"+w.near, angledVector(0.9, 3))
				processAllPending(t, w.database, embedder)
			} else {
				query.Set("keywords_only", "true")
			}
			search := w.search(t, query)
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
			if search.reads != 2 {
				t.Fatalf("the search made %d bm25 reads, want 2: the condition's and the words'", search.reads)
			}
			requireSecondReadWithinTheBound(t, search, w.served.statementBound())
		})
	}
}

// An exclusion is a condition too: `slipway keeper -tide` requires slipway and keeper without tide,
// which no item holds together, so the search reads slipway and keeper again with no condition, and
// the comments that hold either of them come back though each holds tide, broadened. tide ranks
// nothing, and the comment that holds none of the three is nowhere.
func TestSearchAnswersAnExclusionNoItemMeetsByItsOtherWordsBroadened(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testServerOptions{})
	search := w.search(t, keywords("slipway keeper -tide"))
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
	if search.reads != 2 {
		t.Fatalf("the search made %d bm25 reads, want 2", search.reads)
	}
	requireSecondReadWithinTheBound(t, search, w.served.statementBound())
	// The snippets are cut by the words the answer was read by, any of them: tide is excluded and
	// no word the answer ranks by, so no snippet marks it as a match.
	for _, result := range search.answer.Results {
		snippet := strings.ToLower(result.Snippet)
		if strings.Contains(snippet, "<mark>tide</mark>") || !strings.Contains(snippet, "<mark>") {
			t.Fatalf("the snippet of the %s %s is %q, want slipway or keeper marked and tide not", result.Kind, result.ID, result.Snippet)
		}
	}
}

// An operator query whose words no item holds is answered with nothing, not broadened: its second
// read, over its words alone, finds nothing either, so the answer is the condition's, total 0.
func TestSearchAnswersAnOperatorQueryWhoseWordsNoItemHoldsWithNothingNotBroadened(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testServerOptions{})
	search := w.search(t, keywords("quillfeather OR sideways"))
	if len(search.answer.Results) != 0 || search.answer.Total != 0 {
		t.Fatalf("results = %v (total %d), want none", searchRowsOf(search.answer), search.answer.Total)
	}
	if search.answer.Query.Broadened || search.record.Broadened ||
		!slices.Equal(search.answer.Query.Operators, []string{contracts.SearchOperatorOr}) {
		t.Fatalf("query = %+v, record broadened %t, want the OR named and broadened false in both", search.answer.Query, search.record.Broadened)
	}
	requireRecordedAsAnswered(t, "the OR of words no item holds", search)
	if search.reads != 2 {
		t.Fatalf("the search made %d bm25 reads, want 2: the condition's, and the words' that found nothing", search.reads)
	}
}

// The second read takes half of what the first read left of the search's one bound, not half of the
// bound: a first read that is slow leaves the second read less, and the count and the page keep the
// other half of what is left. The server's clock here moves a quarter of the bound ahead as the
// first read is sent (firstReadAhead), so the second read's timeout is at most half of the three
// quarters left, and at least that less a few seconds of other work.
func TestABroadenedReadTakesHalfOfWhatTheFirstReadLeft(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	ahead := &firstReadAhead{StatementRecorder: recorder}
	w := newFallbackWorldTraced(t, testServerOptions{tracer: ahead, clock: ahead.clock()}, recorder)
	bound := w.served.statementBound()
	ahead.by = bound / 4
	search := w.search(t, keywords(fallbackParagraph(fallbackAbsentPhrase)))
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

// A second read that runs past the bound it is given leaves the search the first read's answer: the
// read rolls back to the savepoint it opened before the second read and releases it, and answers
// the first read's empty candidates, not broadened, with no error, so the search answers what it
// would have answered with no second read rather than 503 SEARCH_TIMEOUT. A tiny bound leaves the
// second read 1 ms, which it cannot finish in: an issue's long spec holds the paragraph's words, and
// the second read scores each candidate's whole text. With a bound it can finish in, it answers the
// items that hold the words, broadened. On both paths the transaction holds no open subtransaction
// afterwards (Postgres refuses pg_export_snapshot in one), and the count and the page statement run
// on in it. Only the read its bound ended writes a warning, naming the search's record and the
// timeout the read had, and none of the query's words, so a person can count how often the half
// the second read is given is too little.
//
//nolint:paralleltest // it swaps the process-wide logger (captureLog).
func TestABroadenedReadPastItsBoundAnswersTheFirstReadsAnswer(t *testing.T) {
	w := newFallbackWorld(t, testServerOptions{})
	logged := captureLog(t)
	const recordID = "5d0c9f1e-6a43-4b8e-9b0e-2f4c1a7d3e55"
	ctx := withSearchTrace(t.Context(), &searchTrace{id: recordID})
	createSearchIssue(t, w.handler, "FALL", "Keeper ledger", strings.Repeat("The lighthouse keeper logs the tide at dawn. ", 4000))
	drainSearchItems(t, ctx, w.database)
	parameters := searchParameters{text: fallbackParagraph(fallbackAbsentPhrase), limit: searchDefaultLimit, viewer: everyProjectViewer}
	for _, row := range []struct {
		name      string
		bound     time.Duration
		broadened bool
		warned    bool
	}{
		{"within its bound", time.Minute, true, false},
		{"past its bound", time.Millisecond, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(logged.String())
			tx, err := w.served.beginKeywordRead(ctx, parameters, time.Minute)
			if err != nil {
				t.Fatalf("begin the search's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			read, err := readBM25(ctx, tx, parameters, row.bound)
			if err != nil {
				t.Fatalf("the read failed: %v; want the first read's answer, or the second's", err)
			}
			if read.broadened != row.broadened || (len(read.ids) > 0) != row.broadened {
				t.Fatalf("the read answered %v, broadened %t; want broadened %t, with candidates only where broadened", read.ids, read.broadened, row.broadened)
			}
			var warnings []string
			for line := range strings.Lines(logged.String()[before:]) {
				if strings.Contains(line, "dispatch search: broadened read ended at its bound") {
					warnings = append(warnings, line)
				}
			}
			if !row.warned && len(warnings) != 0 {
				t.Fatalf("the read wrote %q, want no warning: its second read finished", warnings)
			}
			if row.warned && (len(warnings) != 1 || !strings.Contains(warnings[0], "level=WARN") ||
				!strings.Contains(warnings[0], "search_id="+recordID) || !strings.Contains(warnings[0], "timeout_ms=1 ") ||
				strings.Contains(warnings[0], "lighthouse") || strings.Contains(warnings[0], "quillfeather")) {
				t.Fatalf("the read wrote %q, want one warning naming the record %s and the 1 ms timeout, and no word of the query", warnings, recordID)
			}
			// The statements after the read run under a bound of their own here: the tiny bound
			// left them none.
			if _, err := tx.Exec(ctx, "set local statement_timeout = 0"); err != nil {
				t.Fatalf("lift the statement timeout: %v", err)
			}
			var snapshot string
			if err := tx.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot); err != nil {
				t.Fatalf("export the transaction's snapshot after the read: %v; want it exported, as in a transaction with no subtransaction open", err)
			}
			read.deadline = time.Now().Add(time.Minute)
			if read, err = countBM25(ctx, tx, parameters, read); err != nil {
				t.Fatalf("run the capped count after the read: %v", err)
			}
			rows, err := tx.Query(ctx, parameters.kinds.statements().keyword, searchBM25StatementArguments(searchQueryArguments(ctx, parameters), read)...)
			if err != nil {
				t.Fatalf("run the page statement after the read: %v", err)
			}
			defer rows.Close()
			body, err := scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, false)
			if err != nil {
				t.Fatalf("read the page: %v", err)
			}
			if (len(body.Results) > 0) != row.broadened || (body.Total > 0) != row.broadened {
				t.Fatalf("the page is %v, total %d; want hits only where the read broadened", searchRowsOf(body), body.Total)
			}
		})
	}
}

// The same paragraph quoting the phrase an item holds is answered by its condition, as before: the
// comment that holds the phrase and every word beside it is first, the answer is not broadened, and
// the search made its one read.
func TestSearchAnswersAParagraphWhosePhraseAnItemHoldsByItsCondition(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testServerOptions{})
	search := w.search(t, keywords(fallbackParagraph(fallbackHeldPhrase)))
	if len(search.answer.Results) == 0 || search.answer.Results[0].Kind != "comment" || search.answer.Results[0].ID != w.held {
		t.Fatalf("results = %v, want first the comment %s, which holds the phrase", searchRowsOf(search.answer), w.held)
	}
	if search.answer.Query.Broadened || search.record.Broadened {
		t.Fatalf("the answer's broadened is %t and the record's %t, want false: the condition matched", search.answer.Query.Broadened, search.record.Broadened)
	}
	requireRecordedAsAnswered(t, "the phrase that matched", search)
	if search.reads != 1 {
		t.Fatalf("the search made %d bm25 reads, want 1", search.reads)
	}
}

// A query whose condition matches something - an exclusion, an OR, a phrase - and a query that
// writes no operator, whether its words match or not, answer as they did before the fallback: the
// rows and their order, the total, the operators it read, not broadened, from one read.
func TestSearchAnswersAQueryWhoseConditionMatchesOrThatWritesNoneAsBefore(t *testing.T) {
	t.Parallel()
	w := newFallbackWorld(t, testServerOptions{})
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
			search := w.search(t, keywords(row.q))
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
			if search.reads != 1 {
				t.Fatalf("the search made %d bm25 reads, want 1", search.reads)
			}
		})
	}
}

// A search at a past time runs no fallback: its keyword legs read every query as its
// websearch_to_tsquery reads it, a query of plain words too, which there requires each of its words
// (search_as_of.go), so a phrase no item held then is no stricter than a word no item held, and the
// paragraph that quotes one answers nothing, not broadened.
func TestASearchAtACutAnswersAParagraphWhosePhraseNoItemHeldWithNothing(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "FALLCUT", "Harbour pilot roster", "The roster.")
	held := w.comment(t, fallbackParagraph(fallbackHeldPhrase))
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.fill(t, cut)

	if found := w.searchAt(t, keywords(fallbackParagraph(fallbackHeldPhrase)), cut); found.hit("comment", held) == nil {
		t.Fatalf("results = %v, want the comment %s, which held the phrase at the cut", searchRowsOf(found.SearchResponse), held)
	}
	answer := w.searchAt(t, keywords(fallbackParagraph(fallbackAbsentPhrase)), cut)
	if len(answer.Results) != 0 || answer.Total != 0 || answer.Query.Broadened {
		t.Fatalf("results = %v (total %d), query = %+v, want none and not broadened", searchRowsOf(answer.SearchResponse), answer.Total, answer.Query)
	}
}
