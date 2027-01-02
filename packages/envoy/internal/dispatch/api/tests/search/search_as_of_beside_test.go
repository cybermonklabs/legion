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
	"slices"
	"strconv"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	firstSnapshot    = "pg_export_snapshot"
	secondConnection = "set transaction snapshot"
	readBound        = "set local statement_timeout"
	wordsMemory      = "set local work_mem = '64MB'"
	heldRanking      = "json_to_recordset"
)

func answerOnTwoConnections(t *testing.T, served *api.ServerForTest, handler http.Handler, statements *apitest.StatementCounter, target string) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	untilOnTwoConnections(t, served, statements, apitest.PastTheRun, func() {
		response = apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	})
	return response
}

func untilOnTwoConnections(t *testing.T, served *api.ServerForTest, statements *apitest.StatementCounter, longest time.Duration, search func()) {
	t.Helper()
	wait := api.ServerSearchBesideWaitForTest(served)
	was := *wait
	*wait = longest
	defer func() { *wait = was }()
	const most = 50
	for range most {
		mark := statements.Mark()
		search()
		if statements.Containing(mark, secondConnection) == 1 {
			return
		}
	}
	t.Fatalf("the search read on one connection %d times", most)
}

func requireSameAnswerOnTwoConnections(t *testing.T, served *api.ServerForTest, handler http.Handler, statements *apitest.StatementCounter, target string, one *httptest.ResponseRecorder) displaymodel.SearchResponse {
	t.Helper()
	return requireSameSearchAnswer(t, target, answerOnTwoConnections(t, served, handler, statements, target), one)
}

func requireSameSearchAnswer(t *testing.T, target string, two, one *httptest.ResponseRecorder) displaymodel.SearchResponse {
	t.Helper()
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
			store.ReleaseAsNew(t.Context(), conn)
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

func lendFirst(t *testing.T, w *searchAtCutWorld, pid uint32) {
	t.Helper()
	awaitHeld := func(count int32) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("the pool to have %d connections in use", count), func() bool {
			return w.database.Pool.Stat().AcquiredConns() == count
		})
	}
	testserver.AwaitBackgroundWrites(t, w.served)
	awaitHeld(0)
	var last *pgxpool.Conn
	for _, conn := range w.database.Pool.AcquireAllIdle(t.Context()) {
		if conn.Conn().PgConn().PID() == pid {
			last = conn
			continue
		}
		store.ReleaseAsNew(t.Context(), conn)
	}
	if last == nil {
		t.Fatalf("connection %d is not idle in the pool", pid)
	}
	awaitHeld(1)
	store.ReleaseAsNew(t.Context(), last)
	awaitHeld(0)
}

type textsPlannedAhead struct {
	*apitest.StatementCounter
	mu       sync.Mutex
	texts    strings.Builder
	planners []uint32
	second   *pgx.Conn
	firsts   []uint32
	seconds  []uint32
	hooks    besideHooks
}

type besideHooks struct {
	onFirst, onSecond func(conn *pgx.Conn, sql string)
	secondFailed      func()
}

func (p *textsPlannedAhead) hook(hooks besideHooks) (unhook func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hooks = hooks
	return func() { p.hook(besideHooks{}) }
}

func (p *textsPlannedAhead) searched() (firsts, seconds []uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.firsts), slices.Clone(p.seconds)
}

func (p *textsPlannedAhead) plannedOn() []uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Compact(slices.Sorted(slices.Values(p.planners)))
}

func (p *textsPlannedAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = p.StatementCounter.TraceQueryStart(ctx, conn, data)
	p.starts(conn, data.SQL)
	return ctx
}

func (p *textsPlannedAhead) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	ctx = p.StatementCounter.TraceBatchStart(ctx, conn, data)
	for _, queued := range data.Batch.QueuedQueries {
		p.starts(conn, queued.SQL)
	}
	return ctx
}

func (p *textsPlannedAhead) starts(conn *pgx.Conn, sql string) {
	p.mu.Lock()
	switch {
	case strings.HasPrefix(sql, store.PlansAhead):
		p.planners = append(p.planners, conn.PgConn().PID())
		conn.PgConn().Frontend().Trace(p, pgproto3.TracerOptions{SuppressTimestamps: true})
	case strings.Contains(sql, firstSnapshot):
		p.second, p.firsts = nil, append(p.firsts, conn.PgConn().PID())
	case strings.Contains(sql, secondConnection):
		p.second, p.seconds = conn, append(p.seconds, conn.PgConn().PID())
	case conn == p.second && strings.HasPrefix(sql, "begin"):
		p.second = nil
	}
	var hook func(*pgx.Conn, string)
	switch p.second {
	case nil:
	case conn:
		hook = p.hooks.onSecond
	default:
		hook = p.hooks.onFirst
	}
	p.mu.Unlock()
	if hook != nil {
		hook(conn, sql)
	}
}

func (p *textsPlannedAhead) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if !conn.PgConn().IsClosed() {
		conn.PgConn().Frontend().Untrace()
	}
	p.StatementCounter.TraceQueryEnd(ctx, conn, data)
	p.ends(conn, data.Err)
}

func (p *textsPlannedAhead) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.StatementCounter.TraceBatchEnd(ctx, conn, data)
	p.ends(conn, data.Err)
}

func (p *textsPlannedAhead) ends(conn *pgx.Conn, err error) {
	p.mu.Lock()
	failed := p.hooks.secondFailed
	if err == nil || p.second != conn {
		failed = nil
	}
	p.mu.Unlock()
	if failed != nil {
		failed()
	}
}

func (p *textsPlannedAhead) Write(message []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.texts.Write(message)
}

func newBesideWorld(t *testing.T, project string, more ...func(w *searchAtCutWorld)) (w *searchAtCutWorld, statements *textsPlannedAhead, cut asof.Cut) {
	t.Helper()
	statements = &textsPlannedAhead{StatementCounter: &apitest.StatementCounter{}}
	w = newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: apitest.PastTheRun}, project, "Trim the "+searchAtCutQuery, "The trimming notes of a lantern.")
	w.Comment(t, `it's a lantern: $1 and \' "$2" -- E'\\'`)
	apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the lantern keeper hold the rota?")
	for _, write := range more {
		write(w)
	}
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
		"one project":                        {"q": {"lantern"}, "project": {"BESIDE"}},
		"one kind with a vector":             {"q": {"lantern"}, "kind": {"ask"}},
		"a document, a comment and an issue": {"q": {"lantern"}, "kind": {"document", "comment", "issue"}},
		"no word of the project":             {"q": {"zeppelin"}},
		"a word and an issue's key":          {"q": {"lantern BESIDE-1"}},
		"a page past the last":               {"q": {"lantern"}, "offset": {"90"}},
		"a phrase and a word to not":         {"q": {`"lantern keeper" -rota`}},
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
	for name, query := range map[string]url.Values{"by meaning": meaning("lantern"), "by words alone": apitest.Keywords("lantern")} {
		t.Run(name, func(t *testing.T) {
			target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
			want := answerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target)
			(*api.ServerSearchBesideWaitForTest(w.served)) = 20 * time.Millisecond
			testserver.AwaitBackgroundWrites(t, w.served)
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
		})
	}
}

const documentsOfLanterns = `
	with document as (
		insert into artifacts (project_key, slug, name, kind, created_by, created_at)
		select $1, 'lantern-' || lanterns.n, 'lantern-' || lanterns.n || '.md', 'doc', '{"kind":"user","id":"alice"}', now() - lanterns.n * interval '1 minute'
		from unnest($2::int[]) with ordinality as lanterns (times, n)
		returning id, slug, created_at
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select document.id, 1, repeat('lantern ', lanterns.times) || 'lies aft.', document.created_at
	from document join unnest($2::int[]) with ordinality as lanterns (times, n) on document.slug = 'lantern-' || lanterns.n`

// TestASearchForWordsAloneAtACutOnTwoConnectionsAnswersAsOnOne: a search for words alone at a past time
// that ranks its documents on a second connection answers each page as on one connection: the same
// results in the same order, with the same total and the same reach. More documents and more comments
// hold the word than the hundred of each kind that the pages can reach. Ten of each share the rank at that
// border and eight stand below it, so the total counts texts that no page holds. A project that the reader
// may not see holds as many documents. A search that a status, an author or a time narrows takes no second
// connection.
func TestASearchForWordsAloneAtACutOnTwoConnectionsAnswersAsOnOne(t *testing.T) {
	t.Parallel()
	const below, atTheBorder, above = 8, 10, contracts.SearchKindDepth - 6
	times := slices.Concat(slices.Repeat([]int{1}, below), slices.Repeat([]int{2}, atTheBorder), slices.Repeat([]int{3}, above))
	w, statements, cut := newBesideWorld(t, "ALONE", func(w *searchAtCutWorld) {
		apitest.CreateInteractionIssue(t, w.handler, "ALONEH", "Trim the other lantern", "The other notes of a lantern.")
		for _, count := range times {
			w.Comment(t, strings.TrimSpace(strings.Repeat("lantern ", count)))
		}
		for _, project := range []string{"ALONE", "ALONEH"} {
			apitest.SeedExec(t, w.database, "the documents of "+project, documentsOfLanterns, project, times)
		}
		storetest.MakeVersionWords(t, w.database)
		testserver.MakeProjectPrivateFor(t, w.database, *api.ServerDepsForTest(w.served), "ALONEH", "bob")
	})
	onOne := func(t *testing.T, query url.Values, offset int) (target string, one *httptest.ResponseRecorder) {
		t.Helper()
		query.Set("limit", strconv.Itoa(searchkit.SearchMaxLimit))
		query.Set("offset", strconv.Itoa(offset))
		target = testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
		mark := statements.Mark()
		one = apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		if took := statements.Containing(mark, secondConnection); one.Code != http.StatusOK || took != 0 {
			t.Fatalf("GET %s on one connection answers %d %s and took %d more", target, one.Code, one.Body.String(), took)
		}
		return target, one
	}
	for name, search := range map[string]struct {
		query   url.Values
		finds   bool
		outside int
	}{
		"every kind":                 {apitest.Keywords("lantern"), true, 2 * (len(times) - contracts.SearchKindDepth)},
		"one project":                {url.Values{"q": {"lantern"}, "keywords_only": {"true"}, "project": {"ALONE"}}, true, 2 * (len(times) - contracts.SearchKindDepth)},
		"documents and issues":       {url.Values{"q": {"lantern"}, "keywords_only": {"true"}, "kind": {"document", "issue"}}, true, len(times) - contracts.SearchKindDepth},
		"documents and comments":     {url.Values{"q": {"lantern"}, "kind": {"document", "comment"}}, true, 2 * (len(times) - contracts.SearchKindDepth)},
		"a word and an issue's key":  {apitest.Keywords("lantern ALONE-1"), true, 0},
		"a phrase and a word to not": {apitest.Keywords(`"lantern keeper" -wick`), true, 0},
		"no word of the project":     {apitest.Keywords("zeppelin"), false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			found := 0
			for offset := 0; ; offset += searchkit.SearchMaxLimit {
				target, one := onOne(t, search.query, offset)
				page := requireSameAnswerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target, one)
				if len(page.Results) > 0 {
					found += len(page.Results)
					continue
				}
				if found != page.Reachable || found > 0 != search.finds || page.Total-page.Reachable < search.outside {
					t.Errorf("the pages hold %d results, of %d in reach and %d in all, want each in reach, results: %t, and at least %d out of reach", found, page.Reachable, page.Total, search.finds, search.outside)
				}
				return
			}
		})
	}
	t.Run("a project that its reader may not see", func(t *testing.T) {
		hidden := apitest.Keywords("lantern")
		hidden.Set("project", "ALONEH")
		if answer := w.searchAt(t, hidden, cut); len(answer.Results) != 0 || answer.Total != 0 {
			t.Errorf("the search answers %+v, want nothing of a project that its reader may not see", answer.Results)
		}
	})
	for name, filter := range map[string]url.Values{
		"a status":  {"status": {"triage"}},
		"an author": {"author": {"alice"}},
		"a time":    {"updated_since": {cut.Time().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}},
	} {
		t.Run("narrowed by "+name, func(t *testing.T) {
			query := apitest.Keywords("lantern")
			for key, values := range filter {
				query[key] = values
			}
			target, one := onOne(t, query, searchkit.SearchMaxLimit)
			wait := api.ServerSearchBesideWaitForTest(w.served)
			defer func(was time.Duration) { *wait = was }(*wait)
			*wait = apitest.PastTheRun
			mark := statements.Mark()
			requireSameSearchAnswer(t, target, apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"), one)
			if took := statements.Containing(mark, secondConnection); took != 0 {
				t.Errorf("GET %s took %d more connections, want none", target, took)
			}
		})
	}
}

func requireSearchLeavesNoneOpen(t *testing.T, w *searchAtCutWorld) {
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

func TestASearchAtACutThatEndsEarlyLeavesNoReadOfItsConnections(t *testing.T) {
	t.Parallel()
	w, statements, cut := newBesideWorld(t, "LEAVES")
	query := url.Values{"q": {"lantern"}, core.AsOfParameterForTest: {cut.String()}}.Encode()
	(*api.ServerSearchBesideWaitForTest(w.served)) = apitest.PastTheRun
	testserver.AwaitBackgroundWrites(t, w.served)
	const theLockAndTheSearch = 1 + 2
	search := func(ctx context.Context, more ...string) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			w.handler.ServeHTTP(recorder, apitest.AliceSearch(ctx, "/api/v1/search/results", query+strings.Join(more, "")))
			answered <- recorder
		}()
		return answered
	}
	t.Run("its client leaves", func(t *testing.T) {
		holdConnections(t, w.database.Pool, theLockAndTheSearch)()
		holder, err := w.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(t.Context(), `lock table embeddings in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		ctx, leave := context.WithCancel(t.Context())
		answered := search(ctx)
		both := testwait.Until(t, "both connections of the search to plan a read of the embeddings", func() ([]uint32, bool) {
			planners := statements.plannedOn()
			return planners, len(planners) == 2
		})
		storetest.WaitForEachQueuedBehind(t, holder, both[0], both[1])
		leave()
		testwait.Receive(t, "the search whose client left to end", answered)
		testwait.Eventually(t, "the search to give both connections back while the embeddings are held", func() bool { return w.database.Pool.Stat().AcquiredConns() <= 1 })
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireSearchLeavesNoneOpen(t, w)
	})
	t.Run("the client of a search for words alone leaves", func(t *testing.T) {
		holdConnections(t, w.database.Pool, theLockAndTheSearch)()
		holder, err := w.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(t.Context(), `lock table search_text_versions in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		_, before := statements.searched()
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		answered := search(ctx, "&keywords_only=true")
		second := testwait.Until(t, "the search to take its second connection", func() (uint32, bool) {
			_, seconds := statements.searched()
			return seconds[len(seconds)-1], len(seconds) > len(before)
		})
		firsts, _ := statements.searched()
		storetest.WaitForEachQueuedBehind(t, holder, firsts[len(firsts)-1], second)
		leave()
		testwait.Receive(t, "the search whose client left to end", answered)
		testwait.Eventually(t, "the search to give both connections back while the texts are held", func() bool { return w.database.Pool.Stat().AcquiredConns() <= 1 })
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireSearchLeavesNoneOpen(t, w)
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
		requireSearchLeavesNoneOpen(t, w)
	})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestASearchAtACutGoesOnWhereItsSecondConnectionFails(t *testing.T) {
	w, statements, cut := newBesideWorld(t, "FAILS")
	target := testserver.WithAsOf(t, "/api/v1/search/results?q=lantern", cut)
	breakAt := func(at, sql string) func(*pgx.Conn, string) {
		return func(conn *pgx.Conn, statement string) {
			if strings.Contains(statement, at) {
				_, _ = conn.PgConn().Exec(context.Background(), sql).ReadAll()
			}
		}
	}
	logged := func(records *logtest.Recorder, message string) (count int) {
		for _, record := range records.Records() {
			if record.Message == message {
				count++
			}
		}
		return count
	}
	for name, breaks := range map[string]func(*pgx.Conn, string){
		"its BEGIN, after the longest wait for a connection": breakAt(secondConnection, `begin; select pg_sleep(0.1)`),
		"a setting of its transaction":                       breakAt(readBound, `select 1 / 0`),
	} {
		t.Run(name, func(t *testing.T) {
			one := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			defer statements.hook(besideHooks{onSecond: breaks})()
			var two *httptest.ResponseRecorder
			untilOnTwoConnections(t, w.served, statements.StatementCounter, 50*time.Millisecond, func() {
				two = apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
			})
			if answer := requireSameSearchAnswer(t, target, two, one); len(answer.Results) == 0 {
				t.Errorf("the search answers %d %s, want results", two.Code, two.Body.String())
			}
			requireSearchLeavesNoneOpen(t, w)
			if failed := testserver.SearchRecordsWhere(t, w.database, "id = $1::uuid and steps @> $2::jsonb",
				apitest.DecodeBody[displaymodel.SearchResponse](t, two).SearchID, `[{"name":"second_connection","outcome":"failed"}]`); len(failed) != 1 {
				t.Errorf("%d records say that the search's second connection failed, want 1", len(failed))
			}
			if warned := logged(records, "dispatch search: a search at a past time got no second connection and reads on one"); warned != 1 {
				t.Errorf("the search warned %d times that it reads on one connection, want once", warned)
			}
		})
	}
	answersAsBefore := func(t *testing.T, fail func() (repair func()), connections int, warning string) {
		t.Helper()
		one := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		wait := api.ServerSearchBesideWaitForTest(w.served)
		defer func(was time.Duration) { *wait = was }(*wait)
		*wait = apitest.PastTheRun
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		defer fail()()
		mark := statements.Mark()
		two := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		if answer := requireSameSearchAnswer(t, target, two, one); len(answer.Results) == 0 {
			t.Errorf("the search answers %d %s, want results", two.Code, two.Body.String())
		}
		if took := statements.Containing(mark, secondConnection); took != connections {
			t.Errorf("the search took %d more connections, want %d", took, connections)
		}
		if warned := logged(records, warning); warned != 1 {
			t.Errorf("the search warned %d times %q, want once", warned, warning)
		}
		requireSearchLeavesNoneOpen(t, w)
	}
	t.Run("the export of its snapshot", func(t *testing.T) {
		answersAsBefore(t, func() func() {
			w.served.MeaningArmsExport = "select pg_export_snapshot_missing()"
			return func() { w.served.MeaningArmsExport = "" }
		}, 0, searchkit.MeaningArmsExportFailedLineForTest)
	})
	t.Run("the end of the connection that its page does not need", func(t *testing.T) {
		var once sync.Once
		breaks := func(conn *pgx.Conn, sql string) {
			if sql == "rollback" {
				once.Do(func() { _ = conn.PgConn().Close(context.Background()) })
			}
		}
		answersAsBefore(t, func() func() { return statements.hook(besideHooks{onFirst: breaks, onSecond: breaks}) }, 1,
			"dispatch search: a search at a past time did not end the connection that its page does not need")
	})
	t.Run("a read of its own, beside an embedder that is down", func(t *testing.T) {
		w.embedder.Err = errors.New("the model service refused the query")
		defer func() { w.embedder.Err = nil }()
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		failed := make(chan struct{})
		defer statements.hook(besideHooks{
			onFirst: func(_ *pgx.Conn, sql string) {
				if sql == wordsMemory {
					testwait.Receive(t, "the second connection's read to fail", failed)
				}
			},
			onSecond:     breakAt(wordsMemory, `select 1 / 0`),
			secondFailed: sync.OnceFunc(func() { close(failed) }),
		})()
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, answerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target))
		if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || len(answer.Results) == 0 {
			t.Errorf("the search answers %+v, want what its words alone find", answer)
		}
		if warned := logged(records, "dispatch search: the second connection of a search at a past time failed"); warned != 1 {
			t.Errorf("the search warned %d times that its second connection failed, want once", warned)
		}
		requireSearchLeavesNoneOpen(t, w)
	})
}

func TestASearchAtACutThatPanicsLeavesNoneOfItsConnectionsOpen(t *testing.T) {
	t.Parallel()
	w, statements, cut := newBesideWorld(t, "PANICS")
	target := testserver.WithAsOf(t, "/api/v1/search/results?q=lantern", cut)
	one := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
	requireSameAnswerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target, one)
	for _, at := range []struct {
		name, statement    string
		secondPlansThePage bool
	}{
		{name: "in its page, which its second connection planned", statement: heldRanking, secondPlansThePage: true},
		{name: "in a read of its second connection", statement: wordsMemory},
		{name: "while its second connection opens", statement: readBound},
	} {
		t.Run(at.name, func(t *testing.T) {
			before, seconds := statements.searched()
			theLastSecond := seconds[len(seconds)-1]
			lendFirst(t, w, theLastSecond)
			planned := make(chan struct{})
			unhook := statements.hook(besideHooks{
				onFirst: func(_ *pgx.Conn, sql string) {
					if at.secondPlansThePage && sql == wordsMemory {
						testwait.Receive(t, "the second connection to plan the page", planned)
					}
				},
				onSecond: func(_ *pgx.Conn, sql string) {
					switch {
					case !strings.Contains(sql, at.statement):
					case strings.HasPrefix(sql, store.PlansAhead):
						close(planned)
					default:
						panic(at.name)
					}
				},
			})
			var raised any
			untilOnTwoConnections(t, w.served, statements.StatementCounter, apitest.PastTheRun, func() {
				defer func() { raised = recover() }()
				apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
			})
			unhook()
			if raised != at.name {
				t.Errorf("the search's own goroutine raised %v, want %q", raised, at.name)
			}
			if firsts, _ := statements.searched(); firsts[len(before)] != theLastSecond {
				t.Errorf("the search opened on connection %d, want %d, the second one of the search before it", firsts[len(before)], theLastSecond)
			}
			requireSearchLeavesNoneOpen(t, w)
			requireSameAnswerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target, one)
		})
	}
}

func TestTheSecondConnectionOfASearchAtACutGetsTheTimeItsBeginLeft(t *testing.T) {
	t.Parallel()
	w, statements, cut := newBesideWorld(t, "BEGINS")
	target := testserver.WithAsOf(t, "/api/v1/search/results?q=lantern", cut)
	const slow = 300 * time.Millisecond
	var bound time.Duration
	defer statements.hook(besideHooks{onSecond: func(conn *pgx.Conn, sql string) {
		if strings.Contains(sql, secondConnection) {
			_, _ = conn.PgConn().Exec(context.Background(), fmt.Sprintf(`select pg_sleep(%f)`, slow.Seconds())).ReadAll()
		}
		if left, ok := strings.CutPrefix(sql, readBound+" = "); ok && bound == 0 {
			milliseconds, err := strconv.Atoi(left)
			if err != nil {
				t.Error(err)
			}
			bound = time.Duration(milliseconds) * time.Millisecond
		}
	}})()
	answerOnTwoConnections(t, w.served, w.handler, statements.StatementCounter, target)
	if whole, _ := searchkit.Of(w.served.Server).SearchBoundsAtACut(); bound == 0 || bound > whole-slow {
		t.Errorf("the second connection of a search of %s has a time limit of %s after a BEGIN of %s, want what the BEGIN left", whole, bound, slow)
	}
}
