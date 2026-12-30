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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read a search sends once its page is there runs under what is left of the reads' own bound, at
// least searchAfterPageBound from the page, so PostgreSQL ends one held past it: the search answers
// 503 SEARCH_TIMEOUT, naming the search's own bound (its statement bound and its fallback's), and
// once it has answered the server's pool holds no connection for it, while the lock it waited on is
// still held. The reads of its comment hits stand for the rest (openPageItems): they wait on a lock
// that a connection outside the pool holds on comments, taken in beforeSearchAskStates once the
// search's statement has answered, since that statement reads comments too. The server's clock
// stands still but for beforeSearchAskStates, which moves it past the search's deadline to 200 ms
// before the reads' own bound, so they are sent with those 200 ms. A read sent with the whole
// bound, or with none, still waits for the lock when the test stops waiting.
func TestAHeldSearchReadEndsAtItsOwnBoundAfterThePage(t *testing.T) {
	t.Parallel()
	const bound, fallback, left = 3 * time.Second, time.Second, 200 * time.Millisecond
	const span, passed = bound + fallback, core.SearchAfterPageBoundForTest - left
	if passed <= span {
		t.Fatalf("the clock moves %s, want past the search's %s deadline", passed, span)
	}
	var ahead atomic.Int64
	start := time.Now()
	still := clocktest.WithNow(clock.Real(), func() time.Time { return start.Add(time.Duration(ahead.Load())) })
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: still})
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
			ahead.Store(int64(passed))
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
	before := storetest.AcquiredConns(database)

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
	if after := storetest.AcquiredConns(database); after != before {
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
	const span, passed = bound + fallback, core.SearchAfterPageBoundForTest - left
	if passed <= span {
		t.Fatalf("the clock moves %s, want past the search's %s deadline", passed, span)
	}
	var ahead atomic.Int64
	start := time.Now()
	still := clocktest.WithNow(clock.Real(), func() time.Time { return start.Add(time.Duration(ahead.Load())) })
	const treeRead = "the display trees"
	bounds := &readBounds{pageEndsPastTheDeadline: &pageEndsPastTheDeadline{}, reads: map[string]string{treeRead: texttrees.ReadStatement}}
	bounds.forget()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: still, Tracer: bounds})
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
			ahead.Store(int64(passed))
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
	if tree, sent := bounds.sent[treeRead]; !sent || tree.timeout <= 0 || tree.timeout > left {
		t.Errorf("the read of the held display trees was sent = %t under a limit of %s, want it sent under more than 0 and at most the %s left", sent, tree.timeout, left)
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
	return context.WithValue(ctx, pageStatementKey{}, p.armed.Load() && strings.Contains(data.SQL, core.SearchHeadlineSelectSQLForTest))
}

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

type batchSettingsKey struct{}

type batchSettings struct {
	timeout  time.Duration
	readOnly bool
}

// readBounds records, for each statement that holds one of the fragments in reads, the
// statement_timeout that its batch sets before it.
type readBounds struct {
	*pageEndsPastTheDeadline
	reads map[string]string
	mu    sync.Mutex
	sent  map[string]batchSettings
}

func (p *readBounds) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = map[string]batchSettings{}
}

var planHitReads = map[string]string{
	"which needs the reader sees": `from unnest($1::text[]) with ordinality k(key, ordinality)`,
	"the redrawn headline":        core.ProjectedSearchSnippetSQLForTest,
}

func (p *readBounds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, batchSettingsKey{}, &batchSettings{})
}

func (p *readBounds) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	settings, _ := ctx.Value(batchSettingsKey{}).(*batchSettings)
	if settings == nil {
		return
	}
	if strings.Contains(data.SQL, "set_config('transaction_read_only', 'on', true)") && data.Err == nil {
		settings.readOnly = true
	}
	if strings.Contains(data.SQL, "set_config('statement_timeout'") && len(data.Args) > 0 {
		if ms, err := strconv.Atoi(fmt.Sprint(data.Args[0])); err == nil {
			settings.timeout = time.Duration(ms) * time.Millisecond
		}
	}
	for name, fragment := range p.reads {
		if strings.Contains(data.SQL, fragment) {
			p.mu.Lock()
			p.sent[name] = *settings
			p.mu.Unlock()
		}
	}
}

func (p *readBounds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A plan hit takes two reads after its page: which of the plan's needs its reader sees, and the
// headline of the text he may read. Each is sent under a statement_timeout of at most
// searchAfterPageBound, now in the search's own read-only transaction and at a past time read-only in
// one of its own, and a page that ends as the search's deadline passes (pageEndsPastTheDeadline) still
// answers, its snippet without the need its reader may not see.
//
//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestAPlanHitsReadsAfterItsPageAreBounded(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	reads := &readBounds{pageEndsPastTheDeadline: &pageEndsPastTheDeadline{}, reads: planHitReads}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Settle: time.Hour, Clock: clocktest.WithNow(clock.Real(), reads.now), Tracer: reads,
	})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	producer := rig.Issue(t, apitest.PrivateTestProject, "First producer", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Assembly plan", nil)
	testserver.CreateIssueDocument(t, rig.Handler, producer, "plan.md",
		":::plan_task{#hidden-input role=\"implementer\"}\nPrepare the first input.\n:::\n")
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md",
		":::plan_task{#assemble role=\"implementer\" needs=\"dispatch://"+producer+"/artifact/plan-md#b-hidden-input\"}\n"+
			"Record the orrery ledger before assembly.\n:::\n")
	testserver.SettleServed(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)

	const path = "/api/v1/search/results?q=orrery&kind=document&keywords_only=true"
	for _, at := range []struct {
		name, path   string
		ownReadsOnly bool
	}{{"now", path, false}, {"at a past time", testserver.WithAsOf(t, path, cut), true}} {
		t.Run(at.name, func(t *testing.T) {
			reads.ahead.Store(0)
			reads.forget()
			reads.armed.Store(true)
			response := rig.Serve(rig.Caller.Presenting(t, http.MethodGet, at.path, apitest.ScopedToken, nil))
			reads.armed.Store(false)
			if reads.ahead.Load() == 0 {
				t.Fatalf("the search answered %d %s and no page's statement ended, so its deadline never passed", response.Code, response.Body)
			}
			apitest.RequireTaken(t, "search past its deadline", response, http.StatusOK)
			hit := apitest.SearchResultOf(apitest.DecodeBody[displaymodel.SearchResponse](t, response), "document", plan.ID)
			if hit == nil || !strings.Contains(hit.Snippet, "ledger before assembly.") || strings.Contains(hit.Snippet, producer) {
				t.Errorf("the search answered %s, want the plan %s with its prose and without the need of %s", response.Body, plan.ID, producer)
			}
			for name := range planHitReads {
				sent := reads.sent[name]
				if sent.timeout <= 0 || sent.timeout > core.SearchAfterPageBoundForTest {
					t.Errorf("the read of %s was sent under a statement_timeout of %s, want one of at most %s", name, sent.timeout, core.SearchAfterPageBoundForTest)
				}
				if sent.readOnly != at.ownReadsOnly {
					t.Errorf("the read of %s made its own transaction read-only: %t, want %t", name, sent.readOnly, at.ownReadsOnly)
				}
			}
		})
	}
}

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
