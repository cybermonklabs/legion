package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A statement a search sends outside its stages' transactions runs under what is left of the
// search's deadline (searchReads), so PostgreSQL ends one held past it: the search answers 503
// SEARCH_TIMEOUT within its deadline, naming the search's own bound (its statement bound and its
// fallback's), and once it has answered the server's pool holds no connection for it, while the
// lock it waited on is still held. Two reads stand for the rest: the search items fill's record,
// read before the search's statement (searchItemsReady), and its hits' authors, read after it
// (attachItemAuthors). Each waits on a lock that a connection outside the pool holds on the one
// table it reads: search_items_fill, taken before the search, and comments, taken in
// beforeSearchAskStates once the search's statement has answered, since that statement reads
// comments too. A read sent on the pool with no bound of its own waits for the lock past the
// deadline, and the search answers only once the test lets the lock go.
func TestAHeldSearchReadEndsAtTheSearchsDeadline(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HELD", "Lighthouse keeper roster", "The keeper logs the tide.")
	comment := searchComment(t, handler, issue.Key, "alice", "The lighthouse lamp needs a new wick.")
	query := keywords("wick").Encode()
	if healthy := searchResponseOn(t, handler, "/api/v1/search/results", query); !searchFound(healthy, "comment", comment) {
		t.Fatalf("the search before any read was held answered %+v, want the comment %s", healthy.Results, comment)
	}

	const bound, fallback = 3 * time.Second, time.Second
	endSearchStatementsAt(t, served, bound)
	budget := served.searchFallbackBudget
	served.searchFallbackBudget = fallback
	testcleanup.Add(t, func() { served.searchFallbackBudget = budget })
	span := bound + fallback

	for _, row := range []struct {
		name, table string
		inHook      bool
	}{
		{"the search items fill's record, read before the search's statement", "search_items_fill", false},
		{"the hits' authors, read after the search's statement", "comments", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var held atomic.Pointer[tableHold]
			take := func(ctx context.Context) error {
				hold, err := holdTableOutsideThePool(ctx, database, row.table)
				if err == nil {
					held.Store(hold)
				}
				return err
			}
			release := func() {
				if hold := held.Load(); hold != nil {
					hold.release()
				}
			}
			testcleanup.Add(t, release)
			served.searchItemsFilled.Store(false)
			if row.inHook {
				served.beforeSearchAskStates = take
				testcleanup.Add(t, func() { served.beforeSearchAskStates = nil })
			} else if err := take(t.Context()); err != nil {
				t.Fatal(err)
			}
			served.detached.Wait()
			before := database.Pool.Stat().AcquiredConns()

			answers := make(chan *httptest.ResponseRecorder, 1)
			started := time.Now()
			go func() {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, aliceSearch(context.Background(), "/api/v1/search/results", query))
				answers <- recorder
			}()
			answer, answered := testwait.Within(answers, span+testwait.LateSlack)
			if !answered {
				release()
				late := testwait.Receive(t, "the search to answer once the lock was let go", answers)
				t.Fatalf("the search whose read of %s waited on a lock had not answered %s after it began, past its %s deadline and %s of slack; "+
					"it answered %d only once the lock was let go", row.table, time.Since(started).Round(time.Millisecond), span, testwait.LateSlack, late.Code)
			}
			if held.Load() == nil {
				t.Fatalf("the search answered %d %s before it read %s, so no read of it waited", answer.Code, answer.Body.String(), row.table)
			}
			served.detached.Wait()
			if after := database.Pool.Stat().AcquiredConns(); after != before {
				t.Errorf("the pool holds %d connections once the search answered, with the lock on %s still held, want the %d it held before the search: "+
					"a statement of the search still holds one", after, row.table, before)
			}
			release()
			requireSearchTimedOut(t, answer, span, comment)
		})
	}
}

// A search whose meaning stage ran out its bound and whose keyword fallback then answered reads
// its hits' authors under what the search's deadline, its statement bound and its fallback's,
// has left: where those two stages have used it up, the read is not sent and the search answers
// 503 SEARCH_TIMEOUT naming that bound, where a search whose reads after its statement had no
// bound of their own answered the fallback's page, marked meaning_timeout. The meaning statement
// waits on a lock on embeddings (holdMeaningStatements) until its bound ends it, and the fallback
// has 5 s, so a loaded machine's keyword read still answers inside it; the server's clock is the
// real one with an offset that beforeSearchAskStates moves to the search's whole bound once the
// fallback has answered. A 503 naming the meaning statement's bound instead would be that
// statement's own, with no fallback page behind it.
func TestASearchWhoseStagesUsedItsDeadlineAnswersTimedOut(t *testing.T) {
	t.Parallel()
	var ahead atomic.Int64
	moved := clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) })
	const query = "navigation"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: moved})
	issue := createInteractionIssue(t, handler, "SPENT", "Celestial navigation device maintenance", "Routine upkeep notes.")
	comment := searchComment(t, handler, issue.Key, "alice", "The navigation lamp needs a new wick.")

	const bound, fallback = 100 * time.Millisecond, 5 * time.Second
	endSearchStatementsAt(t, served, bound)
	budget := served.searchFallbackBudget
	served.searchFallbackBudget = fallback
	testcleanup.Add(t, func() { served.searchFallbackBudget = budget })
	span := bound + fallback
	served.beforeSearchAskStates = func(context.Context) error {
		ahead.Store(int64(span))
		return nil
	}
	testcleanup.Add(t, func() { served.beforeSearchAskStates = nil })
	release := holdMeaningStatements(t, database)
	answer := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(t.Context(), "/api/v1/search", "q="+query))
	release()
	if ahead.Load() == 0 {
		t.Fatalf("the search answered %d %s before it read its hits' details, so no fallback page reached them", answer.Code, answer.Body.String())
	}
	requireSearchTimedOut(t, answer, span, comment)
}

func searchFound(response displaymodel.SearchResponse, kind, id string) bool {
	return slices.ContainsFunc(response.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == kind && hit.ID == id })
}

// tableHold is an access exclusive lock on one table, held on a connection outside the server's
// pool, so the pool's counts leave it out.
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
