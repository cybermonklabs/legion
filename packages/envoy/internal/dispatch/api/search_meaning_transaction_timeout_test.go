package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A search by meaning gets no 25P04 under a login's default transaction_timeout, at the present
// and at a cut. The default of the test's login on its own database is 1 s, set before the
// server's store connects, so every connection of that store logs in with it: a statement of 1.5 s
// on that store ends in SQLSTATE 25P04. A search by meaning whose meaning statement a lock holds
// 1.5 s past its start answers 200 with the issue it finds, and the same search at a cut answers
// 200 at the cut, unmarked, since each meaning transaction sets its own transaction_timeout, to 0
// and then searchTransactionMargin past its statements' bound (searchScanSettings): in its one
// Exec of settings at the present, in an Exec of its own each at a cut. The lock's own transaction
// sets 0 the same way.
func TestASearchByMeaningGetsNoTransactionTimeoutUnderALoginDefault(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	const hold = 1500 * time.Millisecond
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		hedgeQuery:                      queryVector(),
	}}
	raw := storetest.Open(t)
	ctx := context.Background()
	var name string
	if err := raw.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := raw.Pool.Exec(ctx, `alter role current_user in database `+pgx.Identifier{name}.Sanitize()+` set transaction_timeout = '1s'`); err != nil {
		t.Fatalf("set the login's default transaction_timeout on the test's database: %v", err)
	}
	opened, err := store.Open(ctx, raw.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the server's store: %v", err)
	}
	testcleanup.Add(t, opened.Pool.Close)
	var timeout string
	if err := opened.Pool.QueryRow(ctx, `select current_setting('transaction_timeout')`).Scan(&timeout); err != nil || timeout != "1s" {
		t.Fatalf("the server's store logs in with transaction_timeout %q (%v), want the login's default of 1s", timeout, err)
	}
	var pgErr *pgconn.PgError
	if _, err := opened.Pool.Exec(ctx, `select pg_sleep($1::float8)`, hold.Seconds()); !errors.As(err, &pgErr) || pgErr.Code != "25P04" {
		t.Fatalf("a statement of %s on the server's store answered %v, want SQLSTATE 25P04", hold, err)
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{store: opened, embedder: embedder})
	database.TextVersionsReachMargin = asOfReachMargin
	issue := createInteractionIssue(t, handler, "TIMEOUT", title, spec)
	processAllPending(t, database, embedder)
	held := func(request *http.Request) *httptest.ResponseRecorder {
		t.Helper()
		release := holdLock(t, raw, "set local transaction_timeout = 0; lock table embeddings in access exclusive mode")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			answered <- recorder
		}()
		awaitLockWaiters(t, raw, 1)
		testwait.Span(t, hold, "the embeddings table is held this long, past the login's 1 s transaction_timeout, the stimulus the search's own timeout is measured against; nothing of the search shows the hold has lasted it")
		release()
		return testwait.Receive(t, "the search by meaning to answer", answered)
	}
	requireSearchAnswered(t, held(aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery)), "", issue.Key)

	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	query := url.Values{"q": {hedgeQuery}, asOfParameter: {cut.String()}}.Encode()
	answered := held(aliceSearch(t.Context(), "/api/v1/search/results", query))
	if answered.Code != http.StatusOK || answered.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the search by meaning at the cut %s answered %d with %s %q: %s, want 200 at the cut", cut, answered.Code,
			contracts.DispatchAsOfHeader, answered.Header().Get(contracts.DispatchAsOfHeader), answered.Body.String())
	}
	if result := decodeBody[displaymodel.SearchResponse](t, answered); result.Degraded != "" {
		t.Errorf("the search by meaning at the cut answered degraded %q, want its meaning statement's answer", result.Degraded)
	}
}
