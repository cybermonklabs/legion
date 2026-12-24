package api

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func warmKindScanPool(t *testing.T, database *store.Store, count int) {
	t.Helper()
	releases := make([]func(), 0, count)
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	for range count {
		conn, err := database.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, conn.Release)
	}
}

// kindScanBackends is each backend that started a body scan among events (a statement calling
// bm25_get_current_score()), in the order of its first start.
func kindScanBackends(events []statementTraceEvent) []uint32 {
	var backends []uint32
	for _, event := range events {
		if !event.ended && strings.Contains(event.sql, "bm25_get_current_score()") && !slices.Contains(backends, event.pid) {
			backends = append(backends, event.pid)
		}
	}
	return backends
}

// kindScansNotEnded is each of backends whose body scan has not ended among events, or, where
// failed is true, has not ended with an error.
func kindScansNotEnded(events []statementTraceEvent, backends []uint32, failed bool) []uint32 {
	var open []uint32
	for _, pid := range backends {
		if !slices.ContainsFunc(events, func(event statementTraceEvent) bool {
			return event.ended && event.pid == pid && strings.Contains(event.sql, "bm25_get_current_score()") && (!failed || event.err != nil)
		}) {
			open = append(open, pid)
		}
	}
	return open
}

// A locked search_items table holds each body scan after it starts. A wide search must start
// multiple scans on different backends before any of them can finish.
func TestSearchWideKindScansOverlap(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	endSearchStatementsAt(t, served, time.Minute)
	issue := createInteractionIssue(t, handler, "OVERLAP", "Sextant calibration", "The sextant drifts.")
	searchComment(t, handler, issue.Key, "alice", "The sextant needs adjustment.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	warmKindScanPool(t, database, 8)
	served.deps.SearchItemsWorkerRuns = true
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	mark := len(trace.recorded())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	}()
	testwait.Until(t, "body scans on two backends while the lock holds them", func() ([]uint32, bool) {
		backends := kindScanBackends(trace.recorded()[mark:])
		return backends, len(backends) >= 2
	})
	release()
	if response := testwait.Receive(t, "the search once the lock is released", answered); response.Code != http.StatusOK {
		t.Fatalf("search answered %d: %s", response.Code, response.Body)
	}
}

// A body scan's cancellation ends the search's other scans: the split's errgroup cancels the
// context every part runs under once one part fails. The scans wait behind a lock the test holds
// on search_items, under a bound of pastTheRun, so no statement_timeout ends any of them during
// the run: the search answers while the lock is still held only because cancelling one scan ended
// the others. The test cancels a backend only once pg_stat_activity shows it waiting behind the
// lock (searchBackendState), as bm25ReadWaits does: the trace records a scan as it starts, before
// pgx sends it, and pg_cancel_backend on a backend that is not yet running it cancels nothing.
func TestSearchCancelsOtherKindScansWhenOneIsCancelled(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	endSearchStatementsAt(t, served, pastTheRun)
	createInteractionIssue(t, handler, "CANCEL", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	warmKindScanPool(t, database, 8)
	served.deps.SearchItemsWorkerRuns = true
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	mark := len(trace.recorded())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	}()
	waiting := testwait.Until(t, "body scans on two backends to wait behind the lock", func() ([]uint32, bool) {
		var waiting []uint32
		for _, pid := range kindScanBackends(trace.recorded()[mark:]) {
			if _, waits := searchBackendState(t, database, pid); waits {
				waiting = append(waiting, pid)
			}
		}
		return waiting, len(waiting) >= 2
	})
	var cancelled bool
	if err := database.Pool.QueryRow(t.Context(), "select pg_cancel_backend($1)", waiting[0]).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel backend %d: cancelled=%t error=%v", waiting[0], cancelled, err)
	}
	response := testwait.Receive(t, "the search to answer while the lock still holds its other scans", answered)
	release()
	if response.Code != http.StatusServiceUnavailable {
		t.Errorf("search answered %d %s; want the statement-timeout response", response.Code, response.Body)
	}
	events := trace.recorded()[mark:]
	if open := kindScansNotEnded(events, kindScanBackends(events), true); len(open) != 0 {
		t.Fatalf("body scans on backends %v had not ended with an error when the search answered", open)
	}
}

// The bound ends every scan of a split read: the search answers its timeout within the bound while
// a lock the test holds on search_items keeps each scan waiting. The bound is the product timeout
// under test, so the wait for the answer has a span of its own, the bound and a slack a loaded
// machine stays inside; a split that did not apply the bound waits behind the lock until the test
// lets it go. The trace keeps each scan's start after the search answers, so the test counts them
// then.
func TestSearchParallelKindScansStopAtTheBound(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	const bound, slack = 2 * time.Second, 3 * time.Second
	endSearchStatementsAt(t, served, bound)
	createInteractionIssue(t, handler, "BOUNDSCAN", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	warmKindScanPool(t, database, 8)
	served.deps.SearchItemsWorkerRuns = true
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	mark := len(trace.recorded())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	}()
	var response *httptest.ResponseRecorder
	select {
	case response = <-answered:
	case <-time.After(bound + slack):
		release()
		testwait.Receive(t, "the search once the lock is released", answered)
		t.Fatalf("the search had not answered %s after it began while the lock held its scans; want its %s bound to end them", bound+slack, bound)
	}
	release()
	requireSearchTimedOut(t, response, bound, "Sextant calibration")
	events := trace.recorded()[mark:]
	backends := kindScanBackends(events)
	if len(backends) < 2 {
		t.Fatalf("only %d body scan(s) started, so the bound ended no split read", len(backends))
	}
	if open := kindScansNotEnded(events, backends, true); len(open) != 0 {
		t.Fatalf("body scans on backends %v had not ended with an error when the search answered", open)
	}
}

type singlePoolTrace struct {
	statementTrace
	mu     sync.Mutex
	events []string
}

func (s *singlePoolTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	s.mu.Lock()
	s.events = append(s.events, "acquire")
	s.mu.Unlock()
	return ctx
}

func (s *singlePoolTrace) TraceAcquireEnd(_ context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Err != nil {
		s.mu.Lock()
		s.events = append(s.events, "unavailable")
		s.mu.Unlock()
	}
}

func (s *singlePoolTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.ToLower(data.SQL), "begin") {
		s.mu.Lock()
		s.events = append(s.events, "begin")
		s.mu.Unlock()
	}
	return s.statementTrace.TraceQueryStart(ctx, conn, data)
}

// A wide search on a pool with no free connection for an extra kind scan begins its transaction,
// then finds no connection and falls back to the one statement, inside the transaction it opened.
// The plan reserves after the path is read, not before the transaction begins, so the "begin" comes
// before the refused acquire.
func TestSearchFallsBackInsideItsTransactionWhenPoolIsTooSmall(t *testing.T) {
	// Not parallel: it reads which read form ran, which depends on searchKindScanSlots, the process-wide cap.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "SMALLPOOL", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	trace := &singlePoolTrace{}
	limited := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trace
	})
	server := &server{deps: Deps{Store: limited}}
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	parameters := searchParameters{text: "sextant", limit: searchDefaultLimit, viewer: everyProjectViewer}
	answer, err := server.runKeywordSearch(withHeldViewer(ctx, parameters.viewer), parameters, time.Minute)
	if err != nil {
		t.Fatalf("search on a one-connection pool: %v", err)
	}
	if !slices.ContainsFunc(answer.Results, func(result displaymodel.SearchResult) bool { return result.ID == issue.Key }) {
		t.Fatalf("the fallback answered %+v; want issue %s", answer.Results, issue.Key)
	}
	trace.mu.Lock()
	events := slices.Clone(trace.events)
	trace.mu.Unlock()
	failed, begin := slices.Index(events, "unavailable"), slices.Index(events, "begin")
	if failed < 0 || begin < 0 || begin > failed {
		t.Fatalf("pool events %v; want the search's transaction to begin, then the extra connection refused", events)
	}
	original := bm25ReadOn(parameters, searchBM25Wide)
	if !slices.ContainsFunc(trace.recorded(), func(event statementTraceEvent) bool { return !event.ended && event.sql == original }) {
		t.Fatal("the search did not use the original read after the extra connection was unavailable")
	}
	if _, err := server.runKeywordSearch(ctx, searchParameters{text: "sextant", limit: searchDefaultLimit}, time.Minute); err == nil {
		t.Fatal("a search with no viewer succeeded")
	}
}

type scoreMergeTrace struct {
	statementTrace
	mergeMu sync.Mutex
	sql     string
	args    []any
}

func (s *scoreMergeTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "with parts as (\n select * from unnest(") {
		s.mergeMu.Lock()
		s.sql, s.args = data.SQL, slices.Clone(data.Args)
		s.mergeMu.Unlock()
	}
	return s.statementTrace.TraceQueryStart(ctx, conn, data)
}

type scoredSearchRow struct {
	list, kind, id string
	written        time.Time
	first, second  *float64
}

func readScoredSearchRows(t *testing.T, rows pgx.Rows) []scoredSearchRow {
	t.Helper()
	defer rows.Close()
	var answer []scoredSearchRow
	for rows.Next() {
		var row scoredSearchRow
		if err := rows.Scan(&row.list, &row.kind, &row.id, &row.written, &row.first, &row.second); err != nil {
			t.Fatal(err)
		}
		answer = append(answer, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestSearchParallelReadAnswersTheSingleStatementRows(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &scoreMergeTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	issue := createInteractionIssue(t, handler, "EQUAL", "Sextant calibration", "The sextant drifts by a degree.")
	searchComment(t, handler, issue.Key, "alice", "The sextant needs calibration.")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'EQUAL-' || n, 'EQUAL', n, 'Sextant calibration',
		       '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, 32) n`); err != nil {
		t.Fatalf("seed the overlapping title and body candidates: %v", err)
	}
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	if _, err := database.Pool.Exec(t.Context(), `
		update search_items set text = text || repeat(' padding', 1060 + substring(id from '[0-9]+$')::int)
		 where kind = 'issue' and project_key = 'EQUAL'`); err != nil {
		t.Fatalf("lengthen the indexed texts: %v", err)
	}
	warmKindScanPool(t, database, 8)
	for _, text := range []string{"sextant", "sextant calibration", "missingword"} {
		parameters := searchParameters{text: text, limit: searchMaxLimit, viewer: everyProjectViewer}
		tx, err := served.beginKeywordRead(t.Context(), parameters, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		// A t.Fatal below, such as readScoredSearchRows's, ends the test with tx open; the rollback
		// gives its connection back before the pool closes. It answers ErrTxClosed, harmlessly, where
		// the loop has rolled tx back already.
		testcleanup.Add(t, func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
		var scoredWant []scoredSearchRow
		read, err := readBM25(t.Context(), tx, parameters, time.Minute)
		if err != nil {
			_ = tx.Rollback(context.Background())
			t.Fatalf("%q single statement: %v", text, err)
		}
		if text == "sextant" {
			if _, err := tx.Exec(t.Context(), searchBM25ReadPlanSettings); err != nil {
				_ = tx.Rollback(context.Background())
				t.Fatal(err)
			}
			var unrescored string
			var indexScore, textScore float64
			if err := tx.QueryRow(t.Context(), `
				select id, score, bm25_text_bm25query_score(text, to_bm25query('sextant', 'search_items_bm25')) from (
				  select id, text, score, row_number() over (order by score, written_at desc, id) as n
				    from (select s.id, s.text, s.written_at, bm25_get_current_score() as score
				            from search_items s
				           where (s.kind = 'issue') is true
				           order by (s.text || '') <@> to_bm25query('sextant', 'search_items_bm25')
				           limit 100) indexed
				) numbered where n = 21`).Scan(&unrescored, &indexScore, &textScore); err != nil {
				_ = tx.Rollback(context.Background())
				t.Fatalf("find the body candidate past the rescore depth: %v", err)
			}
			if math.Abs(indexScore-textScore) < 1e-6 {
				_ = tx.Rollback(context.Background())
				t.Fatalf("unrescored issue %s has equal scan and text scores %v and %v", unrescored, indexScore, textScore)
			}
			statement, names := parameters.bm25Read(searchBM25Wide)
			scoredSQL := strings.Replace(statement, "select list, kind, id, written_at\n  from (", "select list, kind, id, written_at, first, second\n  from (", 1)
			if scoredSQL == statement {
				_ = tx.Rollback(context.Background())
				t.Fatal("the single-statement read has no score projection")
			}
			rows, err := tx.Query(t.Context(), scoredSQL, searchBM25ReadArguments(parameters, read.engine, names)...)
			if err != nil {
				_ = tx.Rollback(context.Background())
				t.Fatal(err)
			}
			scoredWant = readScoredSearchRows(t, rows)
			if _, err := tx.Exec(t.Context(), searchBM25ReadPlanReset); err != nil {
				_ = tx.Rollback(context.Background())
				t.Fatal(err)
			}
			body, title := false, false
			for i, id := range read.ids {
				if id == unrescored && read.kinds[i] == "issue" {
					body = body || read.lists[i] == searchListKeyword
					title = title || read.lists[i] == searchListTitle
				}
			}
			if !body || !title {
				_ = tx.Rollback(context.Background())
				t.Fatalf("unrescored issue %s has body=%t title=%t; want both for the overlap fixture", unrescored, body, title)
			}
		}
		read, err = countBM25(t.Context(), tx, parameters, read)
		if err != nil {
			_ = tx.Rollback(context.Background())
			t.Fatalf("%q count: %v", text, err)
		}
		rows, err := tx.Query(t.Context(), parameters.keywordStatement(), searchBM25StatementArguments(searchQueryArguments(t.Context(), parameters), read)...)
		if err != nil {
			_ = tx.Rollback(context.Background())
			t.Fatalf("%q single-statement page: %v", text, err)
		}
		want, err := scanSearchRows(rows, text, parameters.limit, 0, false)
		rows.Close()
		_ = tx.Rollback(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		mark := len(trace.recorded())
		got, err := served.runKeywordSearch(withHeldViewer(t.Context(), parameters.viewer), parameters, time.Minute)
		if err != nil {
			t.Fatalf("%q parallel search: %v", text, err)
		}
		if want.Total != got.Total || want.Reachable != got.Reachable || !reflect.DeepEqual(want.Results, got.Results) {
			t.Fatalf("%q parallel answer %+v; single statement %+v", text, got, want)
		}
		scans := 0
		for _, event := range trace.recorded()[mark:] {
			if !event.ended && strings.Contains(event.sql, "bm25_get_current_score()") {
				scans++
			}
		}
		if scans < 2 {
			t.Fatalf("%q ran %d body-scan statement(s), so this did not compare the parallel read", text, scans)
		}
		if text == "sextant" {
			trace.mergeMu.Lock()
			mergeSQL, args := trace.sql, slices.Clone(trace.args)
			trace.mergeMu.Unlock()
			scoredSQL := strings.Replace(mergeSQL, "select list, kind, id, written_at from merged", "select list, kind, id, written_at, first, second from merged", 1)
			if scoredSQL == mergeSQL {
				t.Fatal("the parallel merge did not expose its ordering scores")
			}
			rows, err := database.Pool.Query(t.Context(), scoredSQL, args...)
			if err != nil {
				t.Fatal(err)
			}
			scoredGot := readScoredSearchRows(t, rows)
			if !reflect.DeepEqual(scoredGot, scoredWant) {
				t.Fatalf("parallel scored rows differ from the single statement:\ngot  %+v\nwant %+v", scoredGot, scoredWant)
			}
			control := strings.Replace(scoredSQL, "coalesce(b.first, g.second)", "g.second", 1)
			if control == scoredSQL {
				t.Fatal("the merge has no overlap score correction to test")
			}
			rows, err = database.Pool.Query(t.Context(), control, args...)
			if err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(readScoredSearchRows(t, rows), scoredWant) {
				t.Fatal("control: omitting the body score correction did not change the scored rows")
			}
		}
	}
}

func TestSearchFallsBackWhenAllKindScanSlotsAreHeld(t *testing.T) {
	// Not parallel: it fills searchKindScanSlots, the process-wide cap, so any search beside it would fall back.
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	endSearchStatementsAt(t, served, time.Minute)
	createInteractionIssue(t, handler, "FULLCAP", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	served.deps.SearchItemsWorkerRuns = true
	warmKindScanPool(t, database, 24)
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	mark := len(trace.recorded())
	answered := make(chan *httptest.ResponseRecorder, 5)
	for range 4 {
		go func() {
			answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
		}()
	}
	// Each extra connection's open batch holds one slot from before it starts until its read
	// returns, which the lock keeps from happening, so sixteen batches started fill the cap.
	testwait.Until(t, "four searches to open the cap's extra kind scans while the lock holds them", func() (int, bool) {
		opens := 0
		for _, event := range trace.recorded()[mark:] {
			if !event.ended && strings.HasPrefix(event.sql, searchKindOpenStart) {
				opens++
			}
		}
		return opens, opens >= searchKindScanConnections
	})
	fallbackMark := len(trace.recorded())
	go func() {
		answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	}()
	original := bm25ReadOn(searchParameters{}, searchBM25Wide)
	testwait.Until(t, "the fifth search to start the original one-statement read while the cap is held", func() (bool, bool) {
		found := slices.ContainsFunc(trace.recorded()[fallbackMark:], func(event statementTraceEvent) bool {
			return !event.ended && event.sql == original
		})
		return found, found
	})
	release()
	responses := make([]*httptest.ResponseRecorder, 0, 5)
	for range 5 {
		responses = append(responses, testwait.Receive(t, "each search once the lock is released", answered))
	}
	served.detached.Wait()
	var want displaymodel.SearchResponse
	for index, response := range responses {
		searchIDOf(t, "the search", response)
		body := decodeBody[displaymodel.SearchResponse](t, response)
		if index == 0 {
			want = body
		} else if want.Total != body.Total || want.Reachable != body.Reachable || !reflect.DeepEqual(want.Results, body.Results) {
			t.Fatalf("search answers differ: %+v and %+v", want, body)
		}
	}
}

type searchSnapshotTracer struct {
	exported atomic.Bool
	once     sync.Once
	entered  chan struct{}
	release  chan struct{}
}

func (s *searchSnapshotTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_export_snapshot()") {
		s.exported.Store(true)
	}
	if strings.Contains(data.SQL, "bm25_get_current_score()") {
		s.once.Do(func() {
			close(s.entered)
			<-s.release
		})
	}
	return ctx
}

func (*searchSnapshotTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestSearchExportedSnapshotAlsoGovernsPage(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &searchSnapshotTracer{entered: make(chan struct{}), release: make(chan struct{})}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	endSearchStatementsAt(t, served, time.Minute)
	issue := createInteractionIssue(t, handler, "SNAPSHOT", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	warmKindScanPool(t, database, 8)
	served.deps.SearchItemsWorkerRuns = true
	type answer struct {
		body displaymodel.SearchResponse
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		body, err := served.runKeywordSearch(withHeldViewer(t.Context(), everyProjectViewer), searchParameters{text: "sextant", limit: searchDefaultLimit, viewer: everyProjectViewer}, time.Minute)
		answered <- answer{body, err}
	}()
	testwait.Receive(t, "the first keyword scan", trace.entered)
	if _, err := database.Pool.Exec(t.Context(), "update issues set status = 'done' where key = $1", issue.Key); err != nil {
		close(trace.release)
		t.Fatal(err)
	}
	close(trace.release)
	response := testwait.Receive(t, "the search after the write", answered)
	if response.err != nil {
		t.Fatalf("search failed: %v", response.err)
	}
	body := response.body
	if !slices.ContainsFunc(body.Results, func(result displaymodel.SearchResult) bool {
		return result.Kind == "issue" && result.ID == issue.Key && result.Owner.Status == "triage"
	}) {
		t.Fatalf("page answered %+v; want issue %s with its status before the write", body.Results, issue.Key)
	}
	if !trace.exported.Load() {
		t.Fatal("the search ran no pg_export_snapshot before its scans")
	}
}

// searchKindOpenStart begins the batch an extra kind scan sends first on its connection
// (searchKindRead.run): its transaction's begin, then, in the same batch, the import of the
// search's snapshot and the read's settings. The search's own transaction begins with the same
// words and no semicolon (pgx's BeginTx), so the prefix matches the extra connections' batches
// alone.
const searchKindOpenStart = "begin isolation level repeatable read read only;"

// searchKindOpenHold holds each extra kind scan's open batch (searchKindOpenStart) at its start,
// before pgx sends it, until release, so a test can commit between the search's snapshot export
// and an extra connection's first statement. It matches the batch by its begin, so it also holds
// a batch that does not import the snapshot. held counts the batches it has held.
type searchKindOpenHold struct {
	held    atomic.Int64
	gate    chan struct{}
	release func()
}

func newSearchKindOpenHold() *searchKindOpenHold {
	gate := make(chan struct{})
	return &searchKindOpenHold{gate: gate, release: sync.OnceFunc(func() { close(gate) })}
}

func (h *searchKindOpenHold) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, searchKindOpenStart) {
		h.held.Add(1)
		<-h.gate
	}
	return ctx
}

func (*searchKindOpenHold) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// An extra kind scan reads the snapshot the search's own transaction exported, not the database
// as it stands when its connection opens: its open batch imports that snapshot (set transaction
// snapshot) before the scan. The test holds every extra connection's open batch at its start,
// after the export, deletes the comment's search_items row from a connection of its own and
// commits, and then lets the batches go. Comment is not the first kind, whose part runs on the
// search's own connection (searchKindParts), so an extra connection scans it. The split read must
// answer the rows the single statement answered before the delete, the comment's keyword row
// included. A fresh read after the delete must not find the comment: that shows the delete
// changed what a new snapshot reads, so an extra connection that took a snapshot of its own would
// have answered without it.
func TestAnExtraKindScanReadsTheSearchsExportedSnapshot(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	hold := newSearchKindOpenHold()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: hold})
	issue := createInteractionIssue(t, handler, "IMPORT", "Sextant calibration", "The sextant drifts.")
	comment := searchComment(t, handler, issue.Key, "alice", "The sextant needs adjustment.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	warmKindScanPool(t, database, 8)
	parameters := searchParameters{text: "sextant", limit: searchDefaultLimit, viewer: everyProjectViewer}
	singleRead := func() searchBM25Read {
		t.Helper()
		tx, err := served.beginKeywordRead(t.Context(), parameters, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		read, err := readBM25(t.Context(), tx, parameters, time.Minute)
		if err != nil {
			t.Fatalf("the single-statement read: %v", err)
		}
		return read
	}
	findsComment := func(read searchBM25Read) bool {
		for i, id := range read.ids {
			if id == comment && read.kinds[i] == "comment" && read.lists[i] == searchListKeyword {
				return true
			}
		}
		return false
	}
	before := singleRead()
	if !findsComment(before) {
		t.Fatalf("the read before the delete answered (%v, %v, %v); want comment %s in its keyword list", before.lists, before.kinds, before.ids, comment)
	}

	ctx := poolguard.WithTransactionTracking(t.Context())
	kinds := served.prepareSearchKindRead(ctx, parameters)
	if kinds == nil {
		t.Fatal("the wide search prepared no kind scans")
	}
	testcleanup.Add(t, kinds.close)
	tx, err := served.beginKeywordRead(ctx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	plan := planBM25(ctx, tx, parameters, kinds, database.Pool)
	if plan.err != nil || plan.split == nil {
		t.Fatalf("the wide search did not reserve its split: err=%v split=%p", plan.err, plan.split)
	}
	type answer struct {
		read searchBM25Read
		err  error
	}
	answered, done := make(chan answer, 1), make(chan struct{})
	go func() {
		defer close(done)
		read, err := readBM25Planned(ctx, tx, parameters, time.Minute, plan)
		answered <- answer{read, err}
	}()
	// Runs before the rollback and the close registered above, which need the read to have returned.
	testcleanup.Add(t, func() {
		hold.release()
		testwait.Receive(t, "the split read to return once its open batches go on", done)
	})
	extra := int64(len(kinds.marks))
	testwait.Until(t, "every extra kind scan's open batch to reach its start", func() (int64, bool) {
		held := hold.held.Load()
		return held, held == extra
	})
	deleted, err := database.Pool.Exec(t.Context(), "delete from search_items where kind = 'comment' and id = $1", comment)
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("delete comment %s's search_items row: %v (%d rows)", comment, err, deleted.RowsAffected())
	}
	hold.release()
	got := testwait.Receive(t, "the split read once its open batches go on", answered)
	if got.err != nil {
		t.Fatalf("the split read: %v", got.err)
	}
	if !slices.Equal(got.read.lists, before.lists) || !slices.Equal(got.read.kinds, before.kinds) ||
		!slices.Equal(got.read.ids, before.ids) || !slices.EqualFunc(got.read.written, before.written, time.Time.Equal) {
		t.Fatalf("the split read answered (%v, %v, %v) after the delete committed; want its snapshot's rows, read before the delete (%v, %v, %v)",
			got.read.lists, got.read.kinds, got.read.ids, before.lists, before.kinds, before.ids)
	}
	if findsComment(singleRead()) {
		t.Fatalf("a read that began after the delete still found comment %s, so the delete did not change what a new snapshot reads", comment)
	}
}

// requireParallelBM25Matches reads an oracle fixture's wide case both ways in one snapshot and
// fails on any difference in rows or order. It runs the split parts sequentially on the search's own
// connection, so it holds no extra pool connection and runs under the test's four-connection pool;
// the real per-connection parallelism, snapshot import and cancellation are covered by the dedicated
// tests in this file.
func requireParallelBM25Matches(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) {
	t.Helper()
	server := &server{deps: Deps{Store: database}}
	tx, err := server.beginKeywordRead(ctx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	serial, err := readBM25(ctx, tx, parameters, time.Minute)
	if err != nil {
		t.Fatalf("the oracle's single-statement read: %v", err)
	}
	if serial.path != "wide" {
		return
	}
	parts := searchWideKindParts(parameters)
	if len(parts.kinds) < 2 {
		return
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	var merged searchKindRows
	for _, part := range append(slices.Clone(parts.kinds), parts.local) {
		rows, err := readSearchKindPart(ctx, tx, part, parameters, engine, deadline)
		if err != nil {
			t.Fatalf("read a split part: %v", err)
		}
		merged.add(rows)
	}
	rows, err := tx.Query(ctx, searchKindMergeSQL, merged.lists, merged.kinds, merged.ids, merged.written, merged.first, merged.second)
	if err != nil {
		t.Fatal(err)
	}
	parallel, err := scanBM25Read(rows, engine)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(parallel.lists, serial.lists) || !slices.Equal(parallel.kinds, serial.kinds) ||
		!slices.Equal(parallel.ids, serial.ids) || !slices.EqualFunc(parallel.written, serial.written, time.Time.Equal) {
		t.Fatalf("the split read answered (%v, %v, %v), want the single-statement rows (%v, %v, %v)",
			parallel.lists, parallel.kinds, parallel.ids, serial.lists, serial.kinds, serial.ids)
	}
}

// searchReserveTracer counts the two statements only a split read runs: the snapshot export the
// search's own transaction does (pg_export_snapshot), and the snapshot import each extra connection
// does (set transaction snapshot). A search that does not split runs neither, so the counts are the
// signature of a reservation, with no pool-acquire counting a background read could move.
type searchReserveTracer struct {
	exports, imports atomic.Int64
}

func (s *searchReserveTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_export_snapshot()") {
		s.exports.Add(1)
	}
	if strings.Contains(data.SQL, "set transaction snapshot ") {
		s.imports.Add(1)
	}
	return ctx
}

func (*searchReserveTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A search that reads the narrow path reserves nothing for the kind scans it never runs: it exports
// no snapshot and imports none, because the plan reads the path before it reserves, and reserves
// only on the wide path (planBM25). Reserving before the path is known would export a snapshot and
// take up to four of the sixteen process-wide slots for every narrow search, which is the tail this
// change is for and would starve the wide searches the split serves. The control is the same
// fixture's wide search, which exports once and imports on its extra connections: it proves the
// tracer sees a reservation when one happens, so the narrow arm's zero is a real absence.
func TestANarrowSearchReservesNoKindScan(t *testing.T) {
	// Not parallel: it reads searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &searchReserveTracer{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	endSearchStatementsAt(t, served, time.Minute)
	for _, project := range []string{"WIDEP", "NARROWP"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	for _, title := range []string{"Sextant calibration", "Orrery gears", "Chronometer winding", "Theodolite tripod",
		"Barometer seal", "Gyroscope bearing", "Planimeter wheel", "Hygrometer hair", "Pantograph arm",
		"Anemometer cups", "Quadrant arc", "Odometer cable", "Plumb bob line"} {
		createProjectIssue(t, handler, "WIDEP", title, "Routine upkeep of the sextant and "+strings.ToLower(title)+".")
	}
	createProjectIssue(t, handler, "NARROWP", "Abacus frame", "Routine upkeep of the sextant abacus.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	if _, err := database.Pool.Exec(t.Context(), "analyze search_items"); err != nil {
		t.Fatal(err)
	}
	warmKindScanPool(t, database, 8)
	shares := map[string]float64{}
	for _, project := range []string{"WIDEP", "NARROWP"} {
		var share float64
		if err := database.Pool.QueryRow(t.Context(), searchBM25ProjectShares, []string{project}).Scan(&share); err != nil {
			t.Fatal(err)
		}
		shares[project] = share
	}
	if shares["WIDEP"] < searchBM25WideShare || shares["NARROWP"] >= searchBM25WideShare {
		t.Fatalf("the fixture's shares are %v; want WIDEP at %v or more and NARROWP under it", shares, searchBM25WideShare)
	}
	search := func(project string) (int64, int64, string) {
		exports, imports := trace.exports.Load(), trace.imports.Load()
		// The context tracks the connection the transaction holds, so prepareSearchKindRead must
		// run before beginKeywordRead, as both runners do (poolguard.ForConcurrentRead refuses a
		// caller already holding one); a plain context would let the wrong order pass here.
		ctx := poolguard.WithTransactionTracking(t.Context())
		parameters := searchParameters{text: "sextant", project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
		kinds := served.prepareSearchKindRead(ctx, parameters)
		defer kinds.close()
		tx, err := served.beginKeywordRead(ctx, parameters, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		plan := planBM25(ctx, tx, parameters, kinds, served.deps.Store.Pool)
		if plan.err != nil {
			t.Fatalf("plan a search of %q: %v", project, plan.err)
		}
		read, err := readBM25Planned(ctx, tx, parameters, time.Minute, plan)
		if err != nil {
			t.Fatalf("read a search of %q: %v", project, err)
		}
		if len(read.ids) == 0 {
			t.Fatalf("a search of %q answered no candidate, so it measured no read", project)
		}
		return trace.exports.Load() - exports, trace.imports.Load() - imports, read.path
	}
	if exports, imports, path := search("NARROWP"); path != "narrow" || exports != 0 || imports != 0 {
		t.Errorf("a search of the small project read on path %q with %d export(s) and %d imported scan(s); want the narrow path, reserving nothing",
			path, exports, imports)
	}
	if exports, imports, path := search("WIDEP"); path != "wide" || exports != 1 || imports < 1 {
		t.Errorf("the control, a search of the large project, read on path %q with %d export(s) and %d imported scan(s); want the wide path, one export and imported scans",
			path, exports, imports)
	}
}

// searchSnapshotExport is the statement a search's plan exports its transaction's snapshot with
// (searchBM25Plan.decide), which each extra kind scan imports.
const searchSnapshotExport = "select pg_export_snapshot()"

// searchKindOpenTrace is statementTrace that also notes when the search's snapshot export
// started and ended. The read's bound counts from the plan's start, which comes before the export
// (planBM25), and run writes each extra connection's open batch after the export
// (searchKindRead.run), so a batch's statement_timeout is at most the bound less the export's own
// time.
type searchKindOpenTrace struct {
	statementTrace
	exportMu                   sync.Mutex
	exportStarted, exportEnded time.Time
}

func (s *searchKindOpenTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == searchSnapshotExport {
		s.exportMu.Lock()
		s.exportStarted = time.Now()
		s.exportMu.Unlock()
	}
	return s.statementTrace.TraceQueryStart(ctx, conn, data)
}

func (s *searchKindOpenTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if started, _ := ctx.Value(statementTraceKey{}).(statementTraceEvent); started.sql == searchSnapshotExport {
		s.exportMu.Lock()
		s.exportEnded = time.Now()
		s.exportMu.Unlock()
	}
	s.statementTrace.TraceQueryEnd(ctx, conn, data)
}

// exportTook is how long the snapshot export took, from its start to its end, and zero or less
// where no export ran.
func (s *searchKindOpenTrace) exportTook() time.Duration {
	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	return s.exportEnded.Sub(s.exportStarted)
}

// Each extra kind scan's open batch sets the search's client-connection check exactly
// (searchClientConnectionCheck) and one statement_timeout of at most what the search's bound has
// left. With the check, a scan whose client has gone ends within the check's interval, as the
// search's own connection's does, rather than keep a backend and its CPU busy until the timeout; a
// check of '0' turns it off, which a match on the setting's name alone would pass. The bound
// counts from the plan's start, before the snapshot export, and the batch is written after the
// export, so its timeout is at most the bound less the export's own time: a batch with no
// timeout, or one that takes the whole bound afresh, leaves its scan longer than the search has.
// The count of batches is the control: a run that opened fewer extra scans than the read has
// extra parts checked fewer batches than it must, and fails.
func TestEachExtraKindScanOpensWithTheClientCheckAndTheBoundLeft(t *testing.T) {
	// Not parallel: it needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &searchKindOpenTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	issue := createInteractionIssue(t, handler, "CONNCHECK", "Sextant calibration", "The sextant drifts.")
	searchComment(t, handler, issue.Key, "alice", "The sextant needs adjustment.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	warmKindScanPool(t, database, 8)
	const bound, timeoutPrefix = time.Minute, "set local statement_timeout = "
	parameters := searchParameters{text: "sextant", limit: searchDefaultLimit, viewer: everyProjectViewer}
	mark := len(trace.recorded())
	if _, err := served.runKeywordSearch(withHeldViewer(t.Context(), parameters.viewer), parameters, bound); err != nil {
		t.Fatalf("the wide search: %v", err)
	}
	exportTook := trace.exportTook()
	if exportTook <= 0 {
		t.Fatal("the search exported no snapshot, so it ran no split read")
	}
	limit := (bound - exportTook).Milliseconds()
	opens := 0
	for _, event := range trace.recorded()[mark:] {
		if event.ended || !strings.HasPrefix(event.sql, searchKindOpenStart) {
			continue
		}
		opens++
		checks := 0
		var timeouts []int64
		for statement := range strings.SplitSeq(event.sql, "; ") {
			if statement == searchClientConnectionCheck {
				checks++
			}
			if value, ok := strings.CutPrefix(statement, timeoutPrefix); ok {
				milliseconds, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					milliseconds = -1
				}
				timeouts = append(timeouts, milliseconds)
			}
		}
		if checks != 1 {
			t.Errorf("an extra kind scan's open batch set %q %d time(s), want once: %q", searchClientConnectionCheck, checks, event.sql)
		}
		if len(timeouts) != 1 || timeouts[0] < 1 || timeouts[0] > limit {
			t.Errorf("an extra kind scan's open batch set statement_timeout %v ms, want one of 1 to %d ms, the %s bound less the %s its search's snapshot export took: %q",
				timeouts, limit, bound, exportTook, event.sql)
		}
	}
	if want := len(searchWideKindParts(parameters).kinds) - 1; opens != want {
		t.Fatalf("the search opened %d extra kind scans, want %d, one for each kind's part past the first", opens, want)
	}
}

// kindScanAcquireTrace records each acquire from the pool it traces (pgxpool.AcquireTracer): how
// long it took, from its start to its end, and the error the pool refused it with, nil for an
// acquire the pool granted.
type kindScanAcquireTrace struct {
	mu       sync.Mutex
	acquires []kindScanAcquire
}

type kindScanAcquire struct {
	took time.Duration
	err  error
}

type kindScanAcquireStartKey struct{}

func (s *kindScanAcquireTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, kindScanAcquireStartKey{}, time.Now())
}

func (s *kindScanAcquireTrace) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	started, _ := ctx.Value(kindScanAcquireStartKey{}).(time.Time)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acquires = append(s.acquires, kindScanAcquire{took: time.Since(started), err: data.Err})
}

func (*kindScanAcquireTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*kindScanAcquireTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// recorded is how many acquires s has recorded.
func (s *kindScanAcquireTrace) recorded() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.acquires)
}

// since is each acquire s recorded from position mark on.
func (s *kindScanAcquireTrace) since(mark int) []kindScanAcquire {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.acquires[mark:])
}

// kindScanAcquirePool is a pool of size connections on database's own database whose acquires
// trace records, with held of its connections held until the test ends. Each connection has been
// opened once and is idle, so an acquire of a free one takes it well within
// searchKindScanAcquireWait rather than connecting.
func kindScanAcquirePool(t *testing.T, database *store.Store, trace *kindScanAcquireTrace, size, held int) *store.Store {
	t.Helper()
	limited := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = int32(size), 0, 0
		config.ConnConfig.Tracer = trace
	})
	warmKindScanPool(t, limited, size)
	for range held {
		conn, err := limited.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, conn.Release)
	}
	return limited
}

// refusedKindScanAcquireLimit is the longest a test lets a refused kind scan acquire take: two
// orders above searchKindScanAcquireWait's 5 ms, which a loaded machine stays inside, and far
// below an acquire that waits seconds while its search holds its own connection.
const refusedKindScanAcquireLimit = 500 * time.Millisecond

// A kind scan's acquire the pool cannot grant gives up within its short wait
// (searchKindScanAcquireWait), so a search whose extra connections are not free falls back to the
// one statement at once, rather than keep its own connection while it waits for another. The pool
// here has one connection, which the test holds, so the read's first acquire is refused; the trace
// times that acquire from its start to its end, and it must end within
// refusedKindScanAcquireLimit.
func TestARefusedKindScanAcquireGivesUpWithinItsShortWait(t *testing.T) {
	// Not parallel: it takes slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	trace := &kindScanAcquireTrace{}
	limited := kindScanAcquirePool(t, storetest.Open(t), trace, 1, 1)
	kinds := (&server{}).prepareSearchKindRead(t.Context(), searchParameters{text: "sextant", viewer: everyProjectViewer})
	if kinds == nil {
		t.Fatal("the wide search prepared no kind scans")
	}
	testcleanup.Add(t, kinds.close)
	mark := trace.recorded()
	if acquired, err := kinds.acquire(limited.Pool); acquired || err != nil {
		t.Fatalf("the read's acquire on a pool with no free connection answered acquired=%t err=%v; want it refused, with no error", acquired, err)
	}
	acquires := trace.since(mark)
	if len(acquires) != 1 || acquires[0].err == nil {
		t.Fatalf("the read made the acquires %+v; want one, refused", acquires)
	}
	if took := acquires[0].took; took > refusedKindScanAcquireLimit {
		t.Fatalf("the refused acquire took %s; want it to give up within %s, as its %s wait ends", took, refusedKindScanAcquireLimit, searchKindScanAcquireWait)
	}
}

// A wide read whose pool has fewer free connections than it has extra parts takes some, is
// refused the next, and gives back all it took: every connection back in the pool, no mark left
// holding one, and every slot of searchKindScanSlots free, so a refused reservation leaves nothing
// behind for the next search. The pool has one connection more than the read has extra parts and
// the test holds two, so each of the read's acquires is granted but the last; the trace shows that
// order, so the test reads the path where the refusal comes while the read holds connections.
func TestAPartlyRefusedKindScanAcquireGivesBackEverySlotAndConnection(t *testing.T) {
	// Not parallel: it needs and checks all of searchKindScanSlots.
	kinds := (&server{}).prepareSearchKindRead(t.Context(), searchParameters{text: "sextant", viewer: everyProjectViewer})
	if kinds == nil {
		t.Fatal("the wide search prepared no kind scans")
	}
	testcleanup.Add(t, kinds.close)
	extra := len(kinds.marks)
	if extra < 2 {
		t.Fatalf("the wide search has %d extra part(s); want two or more, so one acquire can be granted before one is refused", extra)
	}
	const held = 2
	trace := &kindScanAcquireTrace{}
	limited := kindScanAcquirePool(t, storetest.Open(t), trace, extra+1, held)
	mark := trace.recorded()
	if acquired, err := kinds.acquire(limited.Pool); acquired || err != nil {
		t.Fatalf("the read's acquire on a pool with %d free connections for %d extra parts answered acquired=%t err=%v; want it refused, with no error",
			extra-1, extra, acquired, err)
	}
	acquires := trace.since(mark)
	granted := slices.IndexFunc(acquires, func(acquire kindScanAcquire) bool { return acquire.err != nil })
	if len(acquires) != extra || granted != extra-1 {
		t.Fatalf("the read made the acquires %+v; want %d granted, then one refused", acquires, extra-1)
	}
	if inUse := limited.Pool.Stat().AcquiredConns(); inUse != held {
		t.Errorf("the pool has %d connections in use after the refused acquire, want the %d the test holds", inUse, held)
	}
	for _, mark := range kinds.marks {
		if poolguard.HoldsPooledConnection(mark) {
			t.Error("the refused acquire left a kind scan's connection mark held")
		}
	}
	if !searchKindScanSlots.TryAcquire(searchKindScanConnections) {
		t.Fatal("the refused acquire kept slots of searchKindScanSlots")
	}
	searchKindScanSlots.Release(searchKindScanConnections)
}

// splitBatchStatements is backendStatements that records each statement of a batch that opens a
// transaction, a simple-protocol message that starts with a begin and holds more statements after
// it, as a statement of its own, in the batch's order. Each extra kind scan's open batch is one
// (searchKindOpenStart). Postgres runs the batch's statements in that order, inside the
// transaction its begin opens, so unboundedBecause reads the settings the batch makes after its
// begin as it reads settings sent on their own.
type splitBatchStatements struct{ backendStatements }

func (s *splitBatchStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !searchTransactionBegins(data.SQL) || !strings.Contains(data.SQL, "; ") {
		s.record(conn, data.SQL)
		return ctx
	}
	for statement := range strings.SplitSeq(data.SQL, "; ") {
		s.record(conn, statement)
	}
	return ctx
}

// splitBoundLeft says why the statement at position at of seen, a statement of a split read, did
// not run under what the search's bound had left, and is empty when it did: each
// statement_timeout its transaction set on its backend after its begin is at most the bound
// (SearchStatementBound), and the newest, the one it ran under, is 1 ms to the bound less 1 ms.
// The split writes each setting from what the bound has left when it sends the statement
// (store.StatementTimeoutSetting), and the plan took time before that, so a setting of the whole
// bound is a fresh bound, which leaves that time unpaid, and one above it outlasts the search.
func splitBoundLeft(seen []backendStatement, at int) string {
	const prefix = "set local statement_timeout = "
	bound := SearchStatementBound.Milliseconds()
	pid := seen[at].pid
	var settings []string // newest first
	for earlier := at - 1; earlier >= 0; earlier-- {
		if seen[earlier].pid != pid {
			continue
		}
		text := strings.TrimSpace(seen[earlier].sql)
		if searchTransactionBegins(text) || searchTransactionEnds(text) {
			break
		}
		parts := strings.Split(text, "; ")
		for i := len(parts) - 1; i >= 0; i-- {
			if part := strings.TrimSpace(parts[i]); strings.HasPrefix(part, prefix) {
				settings = append(settings, part)
			}
		}
	}
	if len(settings) == 0 {
		return fmt.Sprintf("its transaction on backend %d set no statement_timeout before it", pid)
	}
	for i, setting := range settings {
		limit := bound
		if i == 0 {
			limit = bound - 1
		}
		if milliseconds, err := strconv.ParseInt(strings.TrimPrefix(setting, prefix), 10, 64); err != nil || milliseconds < 1 || milliseconds > limit {
			return fmt.Sprintf("its transaction on backend %d ran %q, newest first; want each statement_timeout at most %d ms, and the newest, which it ran under, of 1 to %d ms",
				pid, settings, bound, bound-1)
		}
	}
	return ""
}

// TestEverySplitSearchStatementRunsInsideItsBoundedTransaction holds the split form of the wide
// bm25 read to R1, as TestEverySearchStatementRunsInsideItsBoundedTransaction holds the one
// statement, which that test runs inline (server.searchKindScansInline). Every statement the split
// runs must run inside a transaction that set the search's client-connection check after its
// begin (unboundedBecause) and under what the search's bound had left (splitBoundLeft): each
// kind's part on an extra connection, inside the transaction its open batch begins, so the batch
// is held through the scan it opens, since the check there comes from the batch alone; the first
// kind's part and the local part on the search's own connection; and the merge.
//
// It runs the same fixture's searches of each set of kinds whose wide read splits, two kinds or
// more (prepareSearchKindRead), by keywords only and by meaning over every project, the two shapes
// that read wide. Each search must run each of its set's parts once, the merge once and one open
// batch for each extra part, and not the one statement, so a fixture that stopped splitting fails
// rather than passing on statements it never ran. Every part text of every such set, named by the
// first set that builds it, and the merge must run inside their bounded transaction in one search.
// searchNoKind, which no request names, reads set 0's parts (searchKinds.candidateKinds).
func TestEverySplitSearchStatementRunsInsideItsBoundedTransaction(t *testing.T) {
	// Not parallel: every search here must split, so each needs free slots of searchKindScanSlots, the process-wide cap other tests' searches draw on.
	embedder := &fakeEmbedder{}
	statements := &splitBatchStatements{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: statements})
	issue := createInteractionIssue(t, handler, "BOUND", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	RefreshEverySearchTermStats(context.Background(), database.Pool)
	awaitBackgroundWrites(t, served)
	warmKindScanPool(t, database, 8)

	const merge = "the merge"
	type splitSet struct {
		set   searchKinds
		parts []string
		extra int
		wide  string
	}
	texts := map[string]string{searchKindMergeSQL: merge}
	var sets []splitSet
	for set := range searchKinds(len(searchStatementsByKinds)) {
		if set == searchNoKind {
			continue
		}
		parts := searchWideKindParts(searchParameters{kinds: set})
		if len(parts.kinds) < 2 {
			continue
		}
		split := splitSet{set: set, extra: len(parts.kinds) - 1, wide: bm25ReadOn(searchParameters{kinds: set}, searchBM25Wide)}
		for i, part := range parts.kinds {
			split.parts = append(split.parts, part.sql)
			if texts[part.sql] == "" {
				texts[part.sql] = fmt.Sprintf("set %d kind part %d", set, i)
			}
		}
		if parts.local.sql != "" {
			split.parts = append(split.parts, parts.local.sql)
			if texts[parts.local.sql] == "" {
				texts[parts.local.sql] = fmt.Sprintf("set %d local part", set)
			}
		}
		sets = append(sets, split)
	}
	if len(sets) == 0 {
		t.Fatal("no set of kinds splits its wide read, so this test holds nothing")
	}

	covered := map[string]bool{}
	for _, split := range sets {
		kinds := searchKindsAsked(split.set)
		for _, shape := range []struct {
			name, path string
			query      url.Values
		}{
			{"keyword, keywords only", "/api/v1/search/results", url.Values{"q": {"lighthouse"}, "kind": kinds, "keywords_only": {"true"}}},
			{"meaning, every project", "/api/v1/search", url.Values{"q": {"lighthouse"}, "kind": kinds}},
		} {
			t.Run(fmt.Sprintf("set %d, kind %s, %s", split.set, strings.Join(kinds, " and "), shape.name), func(t *testing.T) {
				mark := len(statements.statements())
				if response := searchResponseOn(t, handler, shape.path, shape.query.Encode()); response.Degraded != "" {
					t.Fatalf("the search answered degraded %q, want it whole: the fixture no longer reaches this shape", response.Degraded)
				}
				seen := statements.statements()
				ran := map[string]int{}
				opens, wide := 0, 0
				for at := mark; at < len(seen); at++ {
					sql := seen[at].sql
					switch {
					case strings.HasPrefix(sql, "set transaction snapshot "):
						opens++
						continue
					case sql == split.wide:
						wide++
						continue
					}
					name, ok := texts[sql]
					if !ok {
						continue
					}
					ran[name]++
					why := unboundedBecause(seen, at, true, searchClientConnectionCheck)
					if why == "" {
						why = splitBoundLeft(seen, at)
					}
					if why != "" {
						t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
					} else {
						covered[name] = true
					}
				}
				want := map[string]int{merge: 1}
				for _, part := range split.parts {
					want[texts[part]]++
				}
				if !maps.Equal(ran, want) || opens != split.extra || wide != 0 {
					t.Fatalf("the search ran %v, %d open batch(es) and the one statement %d time(s); want %v, %d open batches and not the one statement",
						ran, opens, wide, want, split.extra)
				}
			})
		}
	}
	for _, name := range texts {
		if !covered[name] {
			t.Errorf("%s ran inside its bounded transaction in none of this test's searches, so nothing here holds it to its bound", name)
		}
	}
}

// A read that failed before it chose a path records no path: searchBM25Path's zero value is
// searchBM25Wide, whose name is "wide", and the share read answers that zero with its error
// (searchBM25PathFor), so the plan has to say whether it ever read one. The route that publishes a
// search's record says the path is absent where the read failed before choosing
// (route_api_v2_search-records+get.go), and a reader of those records measures each path's cost by
// that name, so a failure recorded as "wide" moves a cost onto a path the search never took. The
// control is the second arm, a failure after the path is read, which must still record that path:
// it shows the first arm's empty name is this failure's own and not an empty name for every failure.
func TestAReadThatFailedBeforeItsPathRecordsNoPath(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	endSearchStatementsAt(t, served, time.Minute)
	// The engine is given, so the plan's first statement is the share read that chooses the path.
	engine := searchEngine{ranked: "sextant", nodes: 1}
	parameters := searchParameters{text: "sextant", project: "P", engine: &engine, limit: searchDefaultLimit, viewer: everyProjectViewer}
	for _, test := range []struct {
		name       string
		beforePlan bool
	}{
		{"before the path is read", true},
		{"after the path is read", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tx, err := served.beginKeywordRead(ctx, parameters, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			// A cancelled context fails the next statement, so cancelling before the plan fails its
			// share read, and cancelling after it fails the read's own statement.
			if test.beforePlan {
				cancel()
			}
			plan := planBM25(ctx, tx, parameters, nil, database.Pool)
			want := ""
			if !test.beforePlan {
				if plan.err != nil {
					t.Fatalf("the plan failed, so this arm read no path: %v", plan.err)
				}
				want = plan.path.String()
				if want == "" {
					t.Fatal("the plan's path has no name, so this arm holds nothing")
				}
				cancel()
			} else if plan.err == nil {
				t.Fatal("the plan answered no error, so this arm read a path after all")
			}
			read, err := readBM25Planned(ctx, tx, parameters, time.Minute, plan)
			if err == nil {
				t.Fatal("the read answered no error, so this arm measured no failed read")
			}
			if read.path != want {
				t.Errorf("a read that failed %s recorded path %q; want %q", test.name, read.path, want)
			}
		})
	}
}

// searchPlanShareKey marks the context of the one search a searchPlanShareTracer watches, so the
// statements it records are that search's own and not the server's background work, whose
// related-item check reads the same fill progress.
type searchPlanShareKey struct{}

// searchPlanShareTracer records every statement the marked search starts after its plan's share
// read (searchBM25ProjectShares), and where fail is set it cancels the search's context as that
// read starts, so the plan fails there.
type searchPlanShareTracer struct {
	fail   bool
	mu     sync.Mutex
	cancel context.CancelFunc
	shared bool
	after  []string
}

func (s *searchPlanShareTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(searchPlanShareKey{}) == nil {
		return ctx
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.shared:
		s.after = append(s.after, data.SQL)
	case data.SQL == searchBM25ProjectShares:
		s.shared = true
		if s.fail {
			s.cancel()
		}
	}
	return ctx
}

func (*searchPlanShareTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A meaning search whose plan failed reads no fill progress (embeddingProjectKeysFilled): the
// plan's error is the search's answer (readBM25Planned), and the progress read would run on the
// transaction the failure aborted, log a warning for a failure that was the plan's, and hold a
// reserved split's extra connections across its lock wait. The control is the same search with
// the plan answering, which must read the progress, so the first arm's absence is the failure's
// own and not a search that never reads it.
func TestAMeaningSearchWhosePlanFailedReadsNoFillProgress(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{true, false} {
		name := "the plan answered"
		if fail {
			name = "the plan failed at its share read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trace := &searchPlanShareTracer{fail: fail}
			// The embedder answers the page's vector set (runMeaningSearch reads its identity), which
			// only a search whose plan answered reaches.
			_, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace, embedder: &fakeEmbedder{}})
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), searchPlanShareKey{}, true))
			defer cancel()
			trace.mu.Lock()
			trace.cancel = cancel
			trace.mu.Unlock()
			// One project, unfiltered: the search the progress read is for, and one whose path
			// the share read chooses.
			parameters := searchParameters{text: "sextant", project: "P", limit: searchDefaultLimit, viewer: everyProjectViewer}
			_, err := served.runMeaningSearch(withHeldViewer(ctx, parameters.viewer), parameters, readyEmbedding(queryVector()))
			trace.mu.Lock()
			shared, after := trace.shared, slices.Clone(trace.after)
			trace.mu.Unlock()
			if !shared {
				t.Fatal("the search ran no share read, so this arm holds nothing")
			}
			read := slices.Contains(after, embeddingProjectKeysFilledSavepoint)
			if fail {
				if err == nil {
					t.Fatal("the search answered no error, so its plan did not fail")
				}
				if read {
					t.Errorf("a search whose plan failed read the fill's progress after it: %q", after)
				}
				return
			}
			if err != nil {
				t.Fatalf("the search failed: %v", err)
			}
			if !read {
				t.Errorf("a search whose plan answered read no fill progress, so the failed arm's absence shows nothing: %q", after)
			}
		})
	}
}
