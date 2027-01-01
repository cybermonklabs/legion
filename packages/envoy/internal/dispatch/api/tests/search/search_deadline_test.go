//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A read a search sends once its page is there runs under what is left of the reads' own bound, at
// least searchAfterPageBound from the page, so PostgreSQL ends one held past it: the search answers
// 503 SEARCH_TIMEOUT, naming the search's own bound (its statement bound and its fallback's), and
// once it has answered the server's pool holds no connection for it, while the lock it waited on is
// still held. The reads of its comment hits stand for the rest (openPageItems): they wait on a lock
// that a connection outside the pool holds on comments, taken in BeforeSearchAskStatesForAPI once the
// search's statement has answered, since that statement reads comments too. The server's clock
// stands still but for BeforeSearchAskStatesForAPI, which moves it past the search's deadline to 200 ms
// before the reads' own bound, so they are sent with those 200 ms. A read sent with the whole
// bound, or with none, still waits for the lock when the test stops waiting.
func TestAHeldSearchReadEndsAtItsOwnBoundAfterThePage(t *testing.T) {
	t.Parallel()
	const bound, fallback, left = 3 * time.Second, time.Second, 200 * time.Millisecond
	const span, passed = bound + fallback, searchkit.SearchAfterPageBoundForTest - left
	if passed <= span {
		t.Fatalf("the clock moves %s, want past the search's %s deadline", passed, span)
	}
	var still clockAhead
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: still.clock()})
	issue := apitest.CreateInteractionIssue(t, handler, "HELD", "Lighthouse keeper roster", "The keeper logs the tide.")
	comment := apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse lamp needs a new wick.")
	query := apitest.Keywords("wick").Encode()
	if healthy := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", query); !answerHoldsHit(healthy, "comment", comment) {
		t.Fatalf("the search before any read was held answered %+v, want the comment %s", healthy.Results, comment)
	}

	testserver.EndSearchStatementsAt(t, served, bound)
	budget := (*api.ServerSearchFallbackBudgetForTest(served))
	(*api.ServerSearchFallbackBudgetForTest(served)) = fallback
	testcleanup.Add(t, func() { (*api.ServerSearchFallbackBudgetForTest(served)) = budget })

	const table = "comments"
	var held atomic.Pointer[tableHold]
	take := func(ctx context.Context) error {
		hold, err := holdTableOutsideThePool(ctx, database, table)
		if err == nil {
			held.Store(hold)
			still.ahead.Store(int64(passed))
		}
		return err
	}
	release := func() {
		if hold := held.Load(); hold != nil {
			hold.release()
		}
	}
	testcleanup.Add(t, release)
	(*api.ServerBeforeSearchAskStatesForTest(served)) = take
	testcleanup.Add(t, func() { (*api.ServerBeforeSearchAskStatesForTest(served)) = nil })
	api.ServerDetachedForTest(served).Wait()
	before := database.Pool.Stat().AcquiredConns()

	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, apitest.AliceSearch(context.Background(), "/api/v1/search/results", query))
		answers <- recorder
	}()
	answer, answered := testwait.Within(answers, span)
	if !answered {
		release()
		late := testwait.Receive(t, "the search to answer once the lock was let go", answers)
		t.Fatalf("the search whose read of %s waited on a lock with %s of its bound left had not answered after %s; "+
			"it answered %d only once the lock was let go", table, left, span, late.Code)
	}
	if held.Load() == nil {
		t.Fatalf("the search answered %d %s before it read %s, so no read of it waited", answer.Code, answer.Body.String(), table)
	}
	api.ServerDetachedForTest(served).Wait()
	if after := database.Pool.Stat().AcquiredConns(); after != before {
		t.Errorf("the pool holds %d connections once the search answered, with the lock on %s still held, want the %d it held before the search: "+
			"a statement of the search still holds one", after, table, before)
	}
	release()
	apitest.RequireSearchTimedOut(t, answer, span, comment)
}

// The display trees of a page are read under what is left of the reads' own bound too, and the search
// does without that read: with text_trees held it builds the trees itself. A read sent with no bound
// still waits for the lock when the test stops waiting. Every idle connection prepares the read before
// the hold, since pgx prepares a statement that is new on a connection before it sends its bound.
//
//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest).
func TestASearchWhoseDisplayTreesAreHeldAnswersWithinTheReadsBound(t *testing.T) {
	const bound, fallback, left = 3 * time.Second, time.Second, 200 * time.Millisecond
	const span, passed = bound + fallback, searchkit.SearchAfterPageBoundForTest - left
	if passed <= span {
		t.Fatalf("the clock moves %s, want past the search's %s deadline", passed, span)
	}
	var still clockAhead
	const treeRead = "the display trees"
	bounds := &readBounds{pageEndsPastTheDeadline: &pageEndsPastTheDeadline{}, reads: map[string]string{treeRead: texttrees.ReadStatement}}
	bounds.forget()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: still.clock(), Tracer: bounds})
	issue := apitest.CreateInteractionIssue(t, handler, "TREES", "Lighthouse keeper roster", "The keeper logs the tide.")
	ask := apitest.CreateSearchAsk(t, handler, issue.Key, "Does the lighthouse lamp need a new wick?")
	apitest.AnswerSearchAsk(t, handler, ask, map[string]any{"text": "It needs a **new** wick."})
	search := func() *http.Request {
		request := apitest.AliceSearch(context.Background(), "/api/v1/search/results", apitest.Keywords("wick").Encode())
		request.Header.Set(texttrees.Header, "1")
		return request
	}
	if healthy := apitest.SearchBeforeTheBinaryDeadline(t, handler, search()); healthy.Code != http.StatusOK {
		t.Fatalf("the search before anything was held answered %d %s, want 200", healthy.Code, healthy.Body.String())
	}
	testserver.EndSearchStatementsAt(t, served, bound)
	*api.ServerSearchFallbackBudgetForTest(served) = fallback
	api.ServerDetachedForTest(served).Wait()
	prepareTheTreeReadOnEveryIdleConnection(t, database)

	var held atomic.Pointer[tableHold]
	release := func() {
		if hold := held.Load(); hold != nil {
			hold.release()
		}
	}
	testcleanup.Add(t, release)
	*api.ServerBeforeSearchAskStatesForTest(served) = func(ctx context.Context) error {
		hold, err := holdTableOutsideThePool(ctx, database, "text_trees")
		if err == nil {
			held.Store(hold)
			still.ahead.Store(int64(passed))
			bounds.forget()
		}
		return err
	}
	pmdoc.ForgetDisplayTreesForTest()

	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, search())
		answers <- recorder
	}()
	answer, answered := testwait.Within(answers, span)
	if !answered {
		release()
		late := testwait.Receive(t, "the search to answer once the lock was let go", answers)
		t.Fatalf("the search whose read of the display trees waited on a lock with %s of its bound left had not answered after %s; "+
			"it answered %d only once the lock was let go", left, span, late.Code)
	}
	if held.Load() == nil {
		t.Fatalf("the search answered %d %s before it read its asks, so nothing held the trees", answer.Code, answer.Body.String())
	}
	release()
	if answer.Code != http.StatusOK {
		t.Fatalf("the search whose display trees were held answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	// model.AskAnswer decodes itself, so a decoded displaymodel.SearchResponse has no tree of an answer.
	type treedHit struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Ask  struct {
			Answer struct {
				TextTree struct {
					Type string `json:"type"`
				} `json:"text_tree"`
			} `json:"answer"`
		} `json:"ask"`
	}
	read := apitest.DecodeBody[struct {
		Results []treedHit `json:"results"`
	}](t, answer)
	if !slices.ContainsFunc(read.Results, func(hit treedHit) bool {
		return hit.Kind == "ask" && hit.ID == ask && hit.Ask.Answer.TextTree.Type == "doc"
	}) {
		t.Errorf("the search answered %s, want the ask %s with the tree of its answer", answer.Body.String(), ask)
	}
	bounds.mu.Lock()
	defer bounds.mu.Unlock()
	if bound, sent := bounds.sent[treeRead]; !sent || bound <= 0 || bound > left {
		t.Errorf("the read of the held display trees was sent = %t under a limit of %s, want it sent under more than 0 and at most the %s left", sent, bound, left)
	}
}

func prepareTheTreeReadOnEveryIdleConnection(t *testing.T, database *store.Store) {
	t.Helper()
	for range database.Pool.Stat().IdleConns() {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("take an idle connection: %v", err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if _, err := texttrees.ReadKeysOn(t.Context(), tx, []texttrees.Key{{Mode: pmdoc.DisplayLatest}}); err != nil {
			t.Fatalf("prepare the read of the display trees: %v", err)
		}
	}
}

// A search whose stages used its whole deadline still answers the page they found: the reads after
// the page have a bound of their own from the moment the page is there. The meaning statement
// waits on a lock on embeddings (holdMeaningStatements) until its bound ends it, the keyword
// fallback finds the page, and the server's clock passes the search's deadline as that page's
// statement ends (pageEndsPastTheDeadline).
func TestASearchWhoseStagesUsedItsDeadlineAnswersItsPage(t *testing.T) {
	t.Parallel()
	requireTheFallbacksPagePastTheDeadline(t, false)
}

// A search at a past time answers its fallback's page past its deadline too, marked
// meaning_timeout, though its embedding, its meaning statement and its fallback follow each other
// inside that one deadline (TestASearchWhoseStagesUsedItsDeadlineAnswersItsPage).
func TestAPastTimeSearchWhoseStagesUsedItsDeadlineAnswersItsPage(t *testing.T) {
	t.Parallel()
	requireTheFallbacksPagePastTheDeadline(t, true)
}

type pageStatementKey struct{}

type pageEndsPastTheDeadline struct {
	armed atomic.Bool
	ahead atomic.Int64
}

func (p *pageEndsPastTheDeadline) now() time.Time {
	return time.Now().Add(time.Duration(p.ahead.Load()))
}

func (p *pageEndsPastTheDeadline) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, pageStatementKey{}, p.armed.Load() && strings.Contains(data.SQL, searchkit.SearchHeadlineSelectSQLForTest))
}

func (*pageEndsPastTheDeadline) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *pageEndsPastTheDeadline) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.TraceQueryEnd(p.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL}), conn, pgx.TraceQueryEndData{CommandTag: data.CommandTag, Err: data.Err})
}

func (*pageEndsPastTheDeadline) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (p *pageEndsPastTheDeadline) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if page, _ := ctx.Value(pageStatementKey{}).(bool); page && data.Err == nil {
		p.ahead.Store(int64(time.Minute))
	}
}

func requireTheFallbacksPagePastTheDeadline(t *testing.T, past bool) {
	t.Helper()
	page := &pageEndsPastTheDeadline{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Clock: clocktest.WithNow(clock.Real(), page.now), Tracer: page},
		"SPENT", "Celestial navigation device maintenance", "Routine upkeep notes.")
	comment := w.Comment(t, "The navigation lamp needs a new wick.")
	query := url.Values{"q": {"navigation"}}
	if past {
		cut := w.Cut(t)
		w.Fill(t, cut)
		query.Set(core.AsOfParameterForTest, cut.String())
	}
	(*api.ServerSearchFallbackBudgetForTest(w.served)) = 5 * time.Second
	w.served.MeaningStatementBound = 50 * time.Millisecond
	page.armed.Store(true)
	release := apitest.HoldMeaningStatements(t, w.database)
	answer := apitest.SearchBeforeTheBinaryDeadline(t, w.handler, apitest.AliceSearch(t.Context(), "/api/v1/search/results", query.Encode()))
	release()
	if page.ahead.Load() == 0 {
		t.Fatalf("the search answered %d %s and no page's statement ended, so its deadline never passed", answer.Code, answer.Body.String())
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("the search lost the page its fallback had found: it answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	response := apitest.DecodeBody[displaymodel.SearchResponse](t, answer)
	if response.Degraded != contracts.SearchDegradedMeaningTimeout || !answerHoldsHit(response, "comment", comment) {
		t.Fatalf("the search answered %+v marked %q, want the comment %s marked %q",
			response.Results, response.Degraded, comment, contracts.SearchDegradedMeaningTimeout)
	}
}

type batchTimeoutKey struct{}

// readBounds records, for each statement that holds one of the fragments in reads, the
// statement_timeout that its batch sets before it.
type readBounds struct {
	*pageEndsPastTheDeadline
	reads map[string]string
	mu    sync.Mutex
	sent  map[string]time.Duration
}

func (p *readBounds) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = map[string]time.Duration{}
}

func (p *readBounds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, batchTimeoutKey{}, new(time.Duration))
}

func (p *readBounds) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.pageEndsPastTheDeadline.TraceBatchQuery(ctx, conn, data)
	timeout, _ := ctx.Value(batchTimeoutKey{}).(*time.Duration)
	if timeout == nil {
		return
	}
	if strings.Contains(data.SQL, "set_config('statement_timeout'") && len(data.Args) > 0 {
		if ms, err := strconv.Atoi(fmt.Sprint(data.Args[0])); err == nil {
			*timeout = time.Duration(ms) * time.Millisecond
		}
	}
	for name, fragment := range p.reads {
		if strings.Contains(data.SQL, fragment) {
			p.mu.Lock()
			p.sent[name] = *timeout
			p.mu.Unlock()
		}
	}
}

func (p *readBounds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func answerHoldsHit(response displaymodel.SearchResponse, kind, id string) bool {
	return slices.ContainsFunc(response.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == kind && hit.ID == id })
}

type tableHold struct {
	conn *pgx.Conn
	tx   pgx.Tx
	once sync.Once
}

func holdTableOutsideThePool(ctx context.Context, database *store.Store, table string) (*tableHold, error) {
	conn, err := database.Pool.Dedicated(ctx, "search deadline test lock")
	if err != nil {
		return nil, fmt.Errorf("open a connection to hold %s on: %w", table, err)
	}
	tx, err := conn.Begin(ctx)
	if err == nil {
		_, err = tx.Exec(ctx, "lock table "+pgx.Identifier{table}.Sanitize()+" in access exclusive mode")
	}
	if err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("hold %s: %w", table, err)
	}
	return &tableHold{conn: conn, tx: tx}, nil
}

func (h *tableHold) release() {
	h.once.Do(func() {
		_ = h.tx.Rollback(context.Background())
		_ = h.conn.Close(context.Background())
	})
}
