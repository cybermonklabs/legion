package api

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
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	const span, passed = bound + fallback, searchAfterPageBound - left
	if passed <= span {
		t.Fatalf("the clock moves %s, want past the search's %s deadline", passed, span)
	}
	var ahead atomic.Int64
	start := time.Now()
	still := clocktest.WithNow(clock.Real(), func() time.Time { return start.Add(time.Duration(ahead.Load())) })
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{clock: still})
	issue := createInteractionIssue(t, handler, "HELD", "Lighthouse keeper roster", "The keeper logs the tide.")
	comment := searchComment(t, handler, issue.Key, "alice", "The lighthouse lamp needs a new wick.")
	query := keywords("wick").Encode()
	if healthy := searchResponseOn(t, handler, "/api/v1/search/results", query); !answerHoldsHit(healthy, "comment", comment) {
		t.Fatalf("the search before any read was held answered %+v, want the comment %s", healthy.Results, comment)
	}

	endSearchStatementsAt(t, served, bound)
	budget := served.searchFallbackBudget
	served.searchFallbackBudget = fallback
	testcleanup.Add(t, func() { served.searchFallbackBudget = budget })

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
	served.beforeSearchAskStates = take
	testcleanup.Add(t, func() { served.beforeSearchAskStates = nil })
	served.detached.Wait()
	before := database.Pool.Stat().AcquiredConns()

	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, aliceSearch(context.Background(), "/api/v1/search/results", query))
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
	served.detached.Wait()
	if after := database.Pool.Stat().AcquiredConns(); after != before {
		t.Errorf("the pool holds %d connections once the search answered, with the lock on %s still held, want the %d it held before the search: "+
			"a statement of the search still holds one", after, table, before)
	}
	release()
	requireSearchTimedOut(t, answer, span, comment)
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
	return context.WithValue(ctx, pageStatementKey{}, p.armed.Load() && strings.Contains(data.SQL, searchHeadlineSelectSQL))
}

func (p *pageEndsPastTheDeadline) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if page, _ := ctx.Value(pageStatementKey{}).(bool); page && data.Err == nil {
		p.ahead.Store(int64(time.Minute))
	}
}

func requireTheFallbacksPagePastTheDeadline(t *testing.T, past bool) {
	t.Helper()
	page := &pageEndsPastTheDeadline{}
	w := newSearchAtCutWorldWith(t, testServerOptions{clock: clocktest.WithNow(clock.Real(), page.now), tracer: page},
		"SPENT", "Celestial navigation device maintenance", "Routine upkeep notes.")
	comment := w.comment(t, "The navigation lamp needs a new wick.")
	query := url.Values{"q": {"navigation"}}
	if past {
		cut := w.cut(t)
		w.fill(t, cut)
		query.Set(asOfParameter, cut.String())
	}
	w.served.searchFallbackBudget = 5 * time.Second
	w.served.meaningStatementBound = 50 * time.Millisecond
	page.armed.Store(true)
	release := holdMeaningStatements(t, w.database)
	answer := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search/results", query.Encode()))
	release()
	if page.ahead.Load() == 0 {
		t.Fatalf("the search answered %d %s and no page's statement ended, so its deadline never passed", answer.Code, answer.Body.String())
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("the search lost the page its fallback had found: it answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	response := decodeBody[displaymodel.SearchResponse](t, answer)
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

type planReadBounds struct {
	*pageEndsPastTheDeadline
	mu   sync.Mutex
	sent map[string]batchSettings
}

var planHitReads = map[string]string{
	"which needs the reader sees": `from unnest($1::text[]) with ordinality k(key, ordinality)`,
	"the redrawn headline":        projectedSearchSnippetSQL,
}

func (p *planReadBounds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, batchSettingsKey{}, &batchSettings{})
}

func (p *planReadBounds) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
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
	for name, fragment := range planHitReads {
		if strings.Contains(data.SQL, fragment) {
			p.mu.Lock()
			p.sent[name] = *settings
			p.mu.Unlock()
		}
	}
}

func (p *planReadBounds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A plan hit takes two reads after its page: which of the plan's needs its reader sees, and the
// headline of the text he may read. Each is sent under a statement_timeout of at most
// searchAfterPageBound, now in the search's own read-only transaction and at a past time read-only in
// one of its own, and a page that ends as the search's deadline passes (pageEndsPastTheDeadline) still
// answers, its snippet without the need its reader may not see.
//
//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestAPlanHitsReadsAfterItsPageAreBounded(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	reads := &planReadBounds{pageEndsPastTheDeadline: &pageEndsPastTheDeadline{}}
	rig := newPrivateProjectRig(t, testServerOptions{
		settle: time.Hour, clock: clocktest.WithNow(clock.Real(), reads.now), tracer: reads,
	})
	rig.database.TextVersionsReachMargin = asOfReachMargin
	producer := rig.issue(t, privateTestProject, "First producer", nil)
	consumer := rig.issue(t, brokerTestProject, "Assembly plan", nil)
	createIssueDocument(t, rig.handler, producer, "plan.md",
		":::plan_task{#hidden-input role=\"implementer\"}\nPrepare the first input.\n:::\n")
	plan := createIssueDocument(t, rig.handler, consumer, "plan.md",
		":::plan_task{#assemble role=\"implementer\" needs=\"dispatch://"+producer+"/artifact/plan-md#b-hidden-input\"}\n"+
			"Record the orrery ledger before assembly.\n:::\n")
	settleServed(t, rig.served)
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	fillTextVersionsPast(t, rig.database, cut)
	rig.makePrivate(t)
	settleServed(t, rig.served)

	const path = "/api/v1/search/results?q=orrery&kind=document&keywords_only=true"
	for _, at := range []struct {
		name, path   string
		ownReadsOnly bool
	}{{"now", path, false}, {"at a past time", withAsOf(t, path, cut), true}} {
		t.Run(at.name, func(t *testing.T) {
			reads.ahead.Store(0)
			reads.sent = map[string]batchSettings{}
			reads.armed.Store(true)
			response := rig.serve(rig.caller.presenting(t, http.MethodGet, at.path, scopedToken, nil))
			reads.armed.Store(false)
			if reads.ahead.Load() == 0 {
				t.Fatalf("the search answered %d %s and no page's statement ended, so its deadline never passed", response.Code, response.Body)
			}
			requireTaken(t, "search past its deadline", response, http.StatusOK)
			hit := searchResultOf(decodeBody[displaymodel.SearchResponse](t, response), "document", plan.ID)
			if hit == nil || !strings.Contains(hit.Snippet, "ledger before assembly.") || strings.Contains(hit.Snippet, producer) {
				t.Errorf("the search answered %s, want the plan %s with its prose and without the need of %s", response.Body, plan.ID, producer)
			}
			for name := range planHitReads {
				sent := reads.sent[name]
				if sent.timeout <= 0 || sent.timeout > searchAfterPageBound {
					t.Errorf("the read of %s was sent under a statement_timeout of %s, want one of at most %s", name, sent.timeout, searchAfterPageBound)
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
