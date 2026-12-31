//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const secondConnection = "set transaction snapshot"

func answerOnTwoConnections(t *testing.T, served *api.ServerForTest, handler http.Handler, statements *apitest.StatementCounter, target string) *httptest.ResponseRecorder {
	t.Helper()
	wait := api.ServerSearchBesideWaitForTest(served)
	was := *wait
	*wait = apitest.PastTheRun
	defer func() { *wait = was }()
	const most = 50
	for range most {
		mark := statements.Mark()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if statements.Containing(mark, secondConnection) == 1 {
			return response
		}
	}
	t.Fatalf("GET %s read on one connection %d times", target, most)
	return nil
}

func requireSameAnswerOnTwoConnections(t *testing.T, served *api.ServerForTest, handler http.Handler, statements *apitest.StatementCounter, target string, one *httptest.ResponseRecorder) displaymodel.SearchResponse {
	t.Helper()
	two := answerOnTwoConnections(t, served, handler, statements, target)
	read := func(response *httptest.ResponseRecorder) displaymodel.SearchResponse {
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		answer.TookMS, answer.SearchID = 0, ""
		return answer
	}
	got, want := read(two), read(one)
	if two.Code != one.Code || !reflect.DeepEqual(got, want) {
		t.Errorf("GET %s on two connections answers %d %+v, want the answer on one: %d %+v", target, two.Code, got, one.Code, want)
	}
	if got, want := two.Header().Get(contracts.DispatchAsOfAbsentHeader), one.Header().Get(contracts.DispatchAsOfAbsentHeader); got != want {
		t.Errorf("GET %s on two connections names %q as absent, want %q", target, got, want)
	}
	return got
}

func holdConnections(t *testing.T, pool *store.Pool, count int) (release func()) {
	t.Helper()
	held := make([]*pgxpool.Conn, 0, count)
	release = func() {
		for _, conn := range held {
			conn.Release()
		}
	}
	for range count {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			release()
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	return release
}

type textsPlannedAhead struct {
	*apitest.StatementCounter
	mu    sync.Mutex
	texts strings.Builder
}

func (p *textsPlannedAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, store.PlansAhead) {
		conn.PgConn().Frontend().Trace(p, pgproto3.TracerOptions{SuppressTimestamps: true})
	}
	return p.StatementCounter.TraceQueryStart(ctx, conn, data)
}

func (p *textsPlannedAhead) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	conn.PgConn().Frontend().Untrace()
	p.StatementCounter.TraceQueryEnd(ctx, conn, data)
}

func (p *textsPlannedAhead) Write(message []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.texts.Write(message)
}

func newBesideWorld(t *testing.T, project string) (w *searchAtCutWorld, statements *textsPlannedAhead, cut asof.Cut) {
	t.Helper()
	statements = &textsPlannedAhead{StatementCounter: &apitest.StatementCounter{}}
	w = newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: apitest.PastTheRun}, project, "Trim the "+searchAtCutQuery, "The trimming notes of a lantern.")
	w.Comment(t, `it's a lantern: $1 and \' "$2" -- E'\\'`)
	w.Message(t, "The lantern keeper's rota.")
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut = w.Cut(t)
	w.Fill(t, cut)
	return w, statements, cut
}

func TestASearchAtACutOnTwoConnectionsAnswersAsOnOne(t *testing.T) {
	t.Parallel()
	w, statements, cut := newBesideWorld(t, "BESIDE")
	both := func(t *testing.T, query url.Values) displaymodel.SearchResponse {
		t.Helper()
		target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
		mark := statements.Mark()
		one := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		if one.Code != http.StatusOK || statements.Containing(mark, secondConnection) != 0 {
			t.Fatalf("GET %s on one connection answered %d %s and took %d more", target, one.Code, one.Body.String(), statements.Containing(mark, secondConnection))
		}
		return requireSameAnswerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target, one)
	}
	for name, query := range map[string]url.Values{
		"words that end a string, escape and name arguments": {"q": {`it's $1 \' "lantern" -- E'\\'`}},
		"one project":                {"q": {"lantern"}, "project": {"BESIDE"}},
		"one kind with a vector":     {"q": {"lantern"}, "kind": {"message"}},
		"a document and a comment":   {"q": {"lantern"}, "kind": {"document", "issue"}},
		"no word of the project":     {"q": {"zeppelin"}},
		"a word and an issue's key":  {"q": {"lantern BESIDE-1"}},
		"a page past the last":       {"q": {"lantern"}, "offset": {"90"}},
		"a phrase and a word to not": {"q": {`"lantern keeper" -rota`}},
	} {
		t.Run(name, func(t *testing.T) {
			if answer := both(t, query); answer.Degraded != "" || len(answer.Results) == 0 && query.Get("offset") == "" && query.Get("q") != "zeppelin" {
				t.Errorf("the search answers %+v, want results of its words and its meaning", answer)
			}
		})
	}
	t.Run("the embedder is down", func(t *testing.T) {
		w.embedder.Err = errors.New("the model service refused the query")
		defer func() { w.embedder.Err = nil }()
		if answer := both(t, url.Values{"q": {"lantern"}}); answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || len(answer.Results) == 0 {
			t.Errorf("the search answers %+v, want what its words alone find", answer)
		}
	})
	t.Run("a NUL byte", func(t *testing.T) {
		target := testserver.WithAsOf(t, "/api/v1/search/results?q=lantern%00", cut)
		one := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		wait := api.ServerSearchBesideWaitForTest(w.served)
		defer func(was time.Duration) { *wait = was }(*wait)
		*wait = apitest.PastTheRun
		two := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		if one.Code != http.StatusBadRequest || two.Code != one.Code || two.Body.String() != one.Body.String() {
			t.Errorf("a query with a NUL byte answers %d %s on one connection and %d %s on two, want one refusal", one.Code, one.Body.String(), two.Code, two.Body.String())
		}
	})
	planned := statements.texts.String()
	if !strings.Contains(planned, "websearch_to_tsquery") {
		t.Error("no text of a statement planned ahead was kept")
	}
	for _, word := range []string{"lantern", "zeppelin", "keeper", "rota", "BESIDE-1"} {
		if strings.Contains(planned, word) {
			t.Errorf("the text of a statement planned ahead holds the search's %q, and PostgreSQL logs the text of a statement that fails", word)
		}
	}
	testserver.AwaitBackgroundWrites(t, w.served)
	noted := testserver.SearchRecordsWhere(t, w.database, "steps @> $1::jsonb", `[{"name":"second_connection","outcome":"ok"}]`)
	if took := statements.Containing(0, secondConnection); len(noted) != took || took == 0 {
		t.Errorf("%d records say that their search got a second connection, want %d", len(noted), took)
	}
}

func TestASearchAtACutReadsOnOneConnectionWhereNoOtherIsFree(t *testing.T) {
	t.Parallel()
	w, statements, cut := newBesideWorld(t, "FULL")
	target := testserver.WithAsOf(t, "/api/v1/search/results?q=lantern", cut)
	want := answerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target)
	(*api.ServerSearchBesideWaitForTest(w.served)) = 20 * time.Millisecond
	defer holdConnections(t, w.database.Pool, int(w.database.Pool.Stat().MaxConns())-1)()
	mark := statements.Mark()
	var response *httptest.ResponseRecorder
	testwait.Returns(t, "the search on the pool's last connection to answer", func() {
		response = apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
	})
	if took := statements.Containing(mark, secondConnection); took != 0 {
		t.Errorf("a search took %d more connections of a pool that had one left", took)
	}
	got, whole := apitest.DecodeBody[displaymodel.SearchResponse](t, response), apitest.DecodeBody[displaymodel.SearchResponse](t, want)
	got.TookMS, whole.TookMS, got.SearchID, whole.SearchID = 0, 0, "", ""
	if len(got.Results) == 0 || !reflect.DeepEqual(got, whole) {
		t.Errorf("the search on the pool's last connection answers %+v, want %+v", got, whole)
	}
}

func TestASearchAtACutThatEndsEarlyLeavesNoReadOfItsConnections(t *testing.T) {
	t.Parallel()
	w, statements, cut := newBesideWorld(t, "LEAVES")
	query := url.Values{"q": {"lantern"}, core.AsOfParameterForTest: {cut.String()}}.Encode()
	(*api.ServerSearchBesideWaitForTest(w.served)) = apitest.PastTheRun
	testserver.AwaitBackgroundWrites(t, w.served)
	const theLockAndTheSearch = 1 + 2
	requireNoneOpen := func(t *testing.T) {
		t.Helper()
		testserver.AwaitBackgroundWrites(t, w.served)
		testwait.Until(t, "the search to leave no connection in use and no transaction open", func() (string, bool) {
			if held := w.database.Pool.Stat().AcquiredConns(); held != 0 {
				return fmt.Sprintf("%d connections are in use", held), false
			}
			var open string
			if err := w.database.Pool.QueryRow(context.Background(), `select coalesce(string_agg(format('%s, waiting on %s, since %s: %s', state, coalesce(wait_event, 'nothing'), xact_start, left(query, 200)), '; '), '') from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid() and backend_type = 'client backend' and (state like 'idle in transaction%' or state = 'active' and query like '%meaning_%')`).Scan(&open); err != nil {
				t.Fatal(err)
			}
			return "still open: " + open, open == ""
		})
	}
	search := func(ctx context.Context) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			w.handler.ServeHTTP(recorder, apitest.AliceSearch(ctx, "/api/v1/search/results", query))
			answered <- recorder
		}()
		return answered
	}
	awaitBothHeld := func(t *testing.T, mark int) {
		t.Helper()
		testwait.Eventually(t, "both connections to wait for the embeddings", func() bool {
			return statements.Containing(mark, store.PlansAhead) >= 2 && w.database.Pool.Stat().AcquiredConns() >= 2
		})
	}
	t.Run("its client leaves", func(t *testing.T) {
		holdConnections(t, w.database.Pool, theLockAndTheSearch)()
		release := apitest.HoldMeaningStatements(t, w.database)
		held := w.database.Pool.Stat().AcquiredConns()
		ctx, leave := context.WithCancel(t.Context())
		mark := statements.Mark()
		answered := search(ctx)
		awaitBothHeld(t, mark)
		leave()
		testwait.Receive(t, "the search whose client left to end", answered)
		testwait.Eventually(t, "the search to give both connections back while the embeddings are held", func() bool { return w.database.Pool.Stat().AcquiredConns() <= held })
		release()
		requireNoneOpen(t)
	})
	t.Run("its meaning runs out of time", func(t *testing.T) {
		w.served.MeaningStatementBound = 100 * time.Millisecond
		defer func() { w.served.MeaningStatementBound = 0 }()
		holdConnections(t, w.database.Pool, theLockAndTheSearch)()
		release := apitest.HoldMeaningStatements(t, w.database)
		mark := statements.Mark()
		answer := testwait.Receive(t, "the search past its meaning's bound to answer", search(t.Context()))
		release()
		if took := statements.Containing(mark, secondConnection); took != 1 {
			t.Errorf("the search took %d more connections, want 1", took)
		}
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, answer)
		if answer.Code != http.StatusOK || found.Degraded != contracts.SearchDegradedMeaningTimeout || len(found.Results) == 0 {
			t.Errorf("the search answers %d %+v, want what its words alone find, marked %q", answer.Code, found, contracts.SearchDegradedMeaningTimeout)
		}
		requireNoneOpen(t)
	})
}
