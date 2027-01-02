//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A keyword search of the present sent to GET /api/v1/search opens the transaction its keyword
// statement runs in with the same BEGIN SQL BeginKeywordRead sends, so the repeatable read, read only
// snapshot TestASearchOfThePresentReadsOneReadOnlySnapshot finds in that method is the route's. Before
// that statement it sends in that transaction each statement the method sends after its BEGIN: the
// scan's settings, the statement bound among them.
func TestAKeywordSearchOpensItsSnapshotWithBeginKeywordRead(t *testing.T) {
	t.Parallel()
	trace := &searchBeginTrace{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: trace})
	testserver.EndSearchStatementsAt(t, served, time.Hour)
	apitest.CreateInteractionIssue(t, handler, "KBEGIN", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	query := url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}
	parameters := searchParametersOf(t, served.Server, query)
	response := serveSearchRoute(t, handler, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, "alice"))
	openings := trace.routeOpenings(t, "the keyword statement", searchStatementUnknown(parameters, response), searchkit.SearchParametersKeywordStatementForTest(parameters))
	want := trace.methodOpening(t, "beginKeywordRead", func(ctx context.Context) (pgx.Tx, error) {
		return api.ServerBeginKeywordReadForTest(served, ctx, parameters, api.ServerStatementBoundForTest(served))
	})
	requireTheMethodsOpening(t, "GET /api/v1/search?keywords_only=true", "the keyword statement", openings, "beginKeywordRead", want)
}

// A search of the present sent to GET /api/v1/search that runs its meaning statement opens that
// statement's transaction with the same BEGIN SQL BeginMeaningRead sends, so the repeatable read,
// read only snapshot TestASearchOfThePresentReadsOneReadOnlySnapshot finds in that method is the
// route's. Before that statement it sends in that transaction each statement the method sends after
// its BEGIN: the scan's settings, the statement bound among them. A search that answers degraded or
// with an error after it sent that statement is put to the test as well. When the route never sent
// the meaning statement, or no send of it completed or was ended by Postgres with SQLSTATE 57014,
// the test fails and says the result is unknown.
func TestAMeaningSearchOpensItsSnapshotWithBeginMeaningRead(t *testing.T) {
	t.Parallel()
	trace := &searchBeginTrace{}
	now := time.Now()
	still := clocktest.WithNow(clock.Real(), func() time.Time { return now })
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock:             still,
		Tracer:            trace,
		SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}},
	})
	testserver.EndSearchStatementsAt(t, served, time.Hour)
	apitest.CreateInteractionIssue(t, handler, "MBEGIN", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	query := url.Values{"q": {"lighthouse"}}
	parameters := searchParametersOf(t, served.Server, query)
	response := serveSearchRoute(t, handler, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, "alice"))
	meaning := searchkit.SearchStatementsMeaningForTest(searchkit.SearchParametersStatementsForTest(parameters))
	openings := trace.routeOpenings(t, "the meaning statement", searchStatementUnknown(parameters, response), meaning)
	want := trace.methodOpening(t, "beginMeaningRead", func(ctx context.Context) (pgx.Tx, error) {
		bound, _ := api.ServerSearchBoundsForTest(served, ctx)
		return api.ServerBeginMeaningReadForTest(served, ctx, parameters, bound)
	})
	requireTheMethodsOpening(t, "GET /api/v1/search", "the meaning statement", openings, "beginMeaningRead", want)
}

// A related-item check sent to POST /api/v1/projects/{key}/related opens the present-time
// transaction of its meaning statement, and that of its read of other projects' answered questions,
// with the same BEGIN SQL BeginMeaningScan sends, so the repeatable read, read only snapshot
// TestASearchOfThePresentReadsOneReadOnlySnapshot finds in that method is each read's. Before each
// read it sends in that read's transaction each statement the method sends after its BEGIN: the
// scan's settings, the statement bound among them. The read of other projects runs in a worker that
// logs its failure and leaves the answer's search as it is, so a read whose statement the trace does
// not hold, sent on the check's own context and answered by Postgres, fails the test and says the
// result is unknown. A second project gives that read a project to read, and each read runs its
// meaning queue in its own transaction, whose locks go in one batch before the read.
func TestARelatedCheckOpensItsMeaningSnapshotsWithBeginMeaningScan(t *testing.T) {
	t.Parallel()
	trace := &searchBeginTrace{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Tracer:            trace,
		SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}, RelatedBound: apitest.PastTheRun},
	})
	testserver.EndSearchStatementsAt(t, served, time.Hour)
	apitest.CreateSuggestionProject(t, handler, "RBEGIN")
	apitest.CreateSuggestionProject(t, handler, "RBOTHER")
	apitest.CreateSearchIssue(t, handler, "RBEGIN", "Harbour crane rota drifts", "The crane rota slips by one shift each month.")
	waitForReads := (*api.ServerReadWorkersForTest(served)).Wait
	testwait.Returns(t, "the read workers of the issue's writes", waitForReads)
	response := serveSearchRoute(t, handler, apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/projects/RBEGIN/related", map[string]any{
		"title": "Harbour crane rota", "text": "The crane rota slips.",
	}, "alice"))
	testwait.Returns(t, "the check's read workers", waitForReads)
	unknown := fmt.Sprintf("the check answered %d %s", response.Code, response.Body.String())
	want := trace.methodOpening(t, "beginMeaningScan", func(ctx context.Context) (pgx.Tx, error) {
		return api.ServerBeginMeaningScanForTest(served, ctx)
	})
	for _, read := range []struct {
		name string
		sqls []string
	}{
		{"the check's meaning statement", []string{searchkit.RelatedMeaningPlainForTest, searchkit.RelatedMeaningExcludingForTest}},
		{"the check's read of other projects' answered questions", []string{searchkit.RelatedOtherProjectsBoundSQLForTest}},
	} {
		t.Run(read.name, func(t *testing.T) {
			requireTheMethodsOpening(t, "POST /api/v1/projects/RBEGIN/related", read.name,
				trace.routeOpenings(t, read.name, unknown, read.sqls...), "beginMeaningScan", want)
		})
	}
}

type routeSearchRead struct{}

type methodSearchRead struct{}

type searchBeginStatementKey struct{}

type searchBeginBatchKey struct{}

type searchBeginStatement struct {
	conn          *pgx.Conn
	sql           string
	txStatus      byte
	stringMode    string
	batched       bool
	hasRewriter   bool
	route, method bool
	answered      bool
	err           error
}

func (s searchBeginStatement) reachedPostgres() bool {
	return s.answered && (s.err == nil || searchkit.SearchStatementEnded(s.err))
}

type searchBeginBatch struct {
	queued []*searchBeginStatement
	next   int
}

type searchOpening struct {
	begin string
	after []string
}

type searchBeginTrace struct {
	mu   sync.Mutex
	seen []*searchBeginStatement
}

func (s *searchBeginTrace) record(ctx context.Context, conn *pgx.Conn, sql string, args []any, batched bool, stringMode string) *searchBeginStatement {
	backend := conn.PgConn()
	statement := &searchBeginStatement{
		conn: conn, sql: sql, txStatus: backend.TxStatus(), batched: batched,
		stringMode: stringMode,
		hasRewriter: slices.ContainsFunc(args, func(arg any) bool {
			_, rewrites := arg.(pgx.QueryRewriter)
			return rewrites
		}),
		route: ctx.Value(routeSearchRead{}) != nil, method: ctx.Value(methodSearchRead{}) != nil,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, statement)
	return statement
}

func (s *searchBeginTrace) answer(statement *searchBeginStatement, sql string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	statement.sql, statement.answered, statement.err = sql, true, err
}

func (s *searchBeginTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	mode := conn.PgConn().ParameterStatus("standard_conforming_strings")
	return context.WithValue(ctx, searchBeginStatementKey{}, s.record(ctx, conn, data.SQL, data.Args, false, mode))
}

func (s *searchBeginTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if statement, ok := ctx.Value(searchBeginStatementKey{}).(*searchBeginStatement); ok {
		s.answer(statement, statement.sql, data.Err)
	}
}

func (s *searchBeginTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	batch := &searchBeginBatch{}
	mode := conn.PgConn().ParameterStatus("standard_conforming_strings")
	for _, queued := range data.Batch.QueuedQueries {
		batch.queued = append(batch.queued, s.record(ctx, conn, queued.SQL, queued.Arguments, true, mode))
		if mode != "on" || !keepsItsStringMode(queued.SQL) {
			mode = ""
		}
	}
	return context.WithValue(ctx, searchBeginBatchKey{}, batch)
}

var stringModeKeepingCalls = []string{"any", "all", "in", "exists"}

func keepsItsStringMode(sql string) bool {
	if len(pgmigrate.Statements(sql)) != 1 || endsOrSetsATransaction(sql) {
		return false
	}
	tokens := pgmigrate.Tokens(sql)
	var before pgmigrate.Token
	for token, first := tokens.Next(), true; token.Kind != pgmigrate.TokenEnd; token, first = tokens.Next(), false {
		switch {
		case first && !token.IsWord(sql, "select"),
			token.Kind == pgmigrate.TokenQuoted,
			token.Kind == pgmigrate.TokenOpen && before.Kind == pgmigrate.TokenWord && !before.IsWord(sql, stringModeKeepingCalls...):
			return false
		}
		before = token
	}
	return true
}

func (s *searchBeginTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if batch, ok := ctx.Value(searchBeginBatchKey{}).(*searchBeginBatch); ok && batch.next < len(batch.queued) {
		s.answer(batch.queued[batch.next], data.SQL, data.Err)
		batch.next++
	}
}

func (s *searchBeginTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *searchBeginTrace) statements() []searchBeginStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make([]searchBeginStatement, len(s.seen))
	for at, statement := range s.seen {
		seen[at] = *statement
	}
	return seen
}

func (s *searchBeginTrace) routeOpenings(t *testing.T, name, unknown string, sqls ...string) []searchOpening {
	t.Helper()
	seen := s.statements()
	var openings []searchOpening
	reached := false
	var last error
	for at, statement := range seen {
		if !statement.route || !slices.Contains(sqls, statement.sql) {
			continue
		}
		if statement.batched {
			t.Fatalf("UNKNOWN: the route sent %s in a batch, whose statements the trace does not place in a transaction", name)
		}
		switch statement.txStatus {
		case 'T':
		case 'E':
			t.Fatalf("the route sent %s in a failed transaction, where Postgres refuses to run it: its connection's transaction status was 'E' when it was sent", name)
		default:
			t.Fatalf("the route ran %s outside a transaction: its connection's transaction status was %q when it was sent", name, statement.txStatus)
		}
		reached = reached || statement.reachedPostgres()
		last = statement.err
		openings = append(openings, openingOf(t, seen, at, name))
	}
	if len(openings) == 0 {
		t.Fatalf("UNKNOWN: the route did not send %s on its own context (%s), so its transaction was not put to the test", name, unknown)
	}
	if !reached {
		t.Fatalf("UNKNOWN: none of the route's %d sends of %s completed or was ended by Postgres as query_canceled (%s; the last one answered %v)",
			len(openings), name, unknown, last)
	}
	return openings
}

func openingOf(t *testing.T, seen []searchBeginStatement, at int, name string) searchOpening {
	t.Helper()
	statement := seen[at]
	opener := at - 1
	for opener >= 0 && (seen[opener].conn != statement.conn || seen[opener].txStatus != 'I') {
		opener--
	}
	if opener < 0 {
		t.Fatalf("UNKNOWN: the route ran %s in a transaction the trace did not see begin", name)
	}
	if !seen[opener].route || seen[opener].batched {
		t.Fatalf("UNKNOWN: the transaction the route ran %s in was opened by %q, which the route did not send on its own context outside a batch",
			name, seen[opener].sql)
	}
	requireSearchStringMode(t, name, seen[opener])
	requireSearchStringMode(t, name, statement)
	opening := searchOpening{begin: seen[opener].sql}
	for _, between := range seen[opener+1 : at] {
		if between.conn != statement.conn {
			continue
		}
		requireSearchStringMode(t, name, between)
		if endsOrSetsATransaction(between.sql) {
			t.Fatalf("the route sent %q after its BEGIN %q and before %s, so that BEGIN is not shown to be the one %s ran under",
				between.sql, seen[opener].sql, name, name)
		}
		opening.after = append(opening.after, between.sql)
	}
	return opening
}

func requireSearchStringMode(t *testing.T, name string, statement searchBeginStatement) {
	t.Helper()
	if statement.hasRewriter {
		t.Fatalf("UNKNOWN: the SQL can be rewritten after the trace starts when sending %q in the transaction of %s", statement.sql, name)
	}
	if statement.batched && statement.stringMode == "" {
		t.Fatalf("UNKNOWN: a batch before %s had unobserved per-statement string modes", name)
	}
	switch statement.stringMode {
	case "on":
	case "off":
		t.Fatalf("the transaction of %s sent %q with standard_conforming_strings=off on its PostgreSQL connection",
			name, statement.sql)
	default:
		t.Fatalf("UNKNOWN: the PostgreSQL connection of %s reported standard_conforming_strings=%q when sending %q",
			name, statement.stringMode, statement.sql)
	}
	if statement.batched && len(pgmigrate.Statements(statement.sql)) != 1 {
		t.Fatalf("UNKNOWN: a batch entry before %s did not contain exactly one SQL command: %q", name, statement.sql)
	}
}

var transactionBoundaries = []string{"begin", "start", "commit", "end", "abort"}

var searchSnapshotSettings = []string{"transaction_isolation", "transaction_deferrable", "standard_conforming_strings"}

func endsOrSetsATransaction(sql string) bool {
	if pgmigrate.LeavesReadOnly(sql) != "" {
		return true
	}
	tokens := pgmigrate.Tokens(sql)
	first, opener := true, ""
	for token := tokens.Next(); token.Kind != pgmigrate.TokenEnd; token = tokens.Next() {
		if token.Kind == pgmigrate.TokenSemicolon && token.Depth == 0 {
			first, opener = true, ""
			continue
		}
		word := ""
		if token.Kind == pgmigrate.TokenWord {
			word = strings.ToLower(sql[token.Start:token.End])
		}
		name, named := token.Name(sql)
		switch {
		case first && slices.Contains(transactionBoundaries, word),
			opener == "prepare" && word == "transaction",
			opener == "set" && token.Kind == pgmigrate.TokenQuoted && !named,
			opener == "set" && slices.Contains(searchSnapshotSettings, strings.ToLower(name)):
			return true
		case opener == "set" && (word == "session" || word == "local"):
			continue
		}
		opener = ""
		if first {
			opener = word
		}
		first = false
	}
	return false
}

func (s *searchBeginTrace) methodOpening(t *testing.T, method string, begin func(context.Context) (pgx.Tx, error)) searchOpening {
	t.Helper()
	ctx := context.WithValue(testwait.Context(t), methodSearchRead{}, true)
	from := len(s.statements())
	tx, err := begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction with %s: %v", method, err)
	}
	opened := len(s.statements())
	conn := store.ConnForTest(tx)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the transaction %s opened: %v", method, err)
	}
	var begins []searchBeginStatement
	var after []string
	for _, statement := range s.statements()[from:opened] {
		if !statement.method || statement.conn != conn {
			continue
		}
		requireSearchStringMode(t, method, statement)
		switch {
		case apitest.SearchTransactionBegins(statement.sql):
			begins = append(begins, statement)
		case len(begins) > 0:
			after = append(after, statement.sql)
		}
	}
	if len(begins) != 1 || begins[0].batched {
		t.Fatalf("UNKNOWN: the trace saw %d BEGINs %s sent on the connection it returned, want one, outside a batch",
			len(begins), method)
	}
	return searchOpening{begin: begins[0].sql, after: after}
}

func requireTheMethodsOpening(t *testing.T, route, name string, openings []searchOpening, method string, want searchOpening) {
	t.Helper()
	for _, opening := range openings {
		if opening.begin != want.begin {
			t.Errorf("%s opened the transaction of %s with %q, want the BEGIN SQL %s sends, %q", route, name, opening.begin, method, want.begin)
		}
		for _, sql := range want.after {
			if !slices.Contains(opening.after, sql) {
				t.Errorf("%s sent no %q in the transaction of %s between its BEGIN and that statement; %s sends it after its BEGIN",
					route, sql, name, method)
			}
		}
	}
}

func serveSearchRoute(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	return apitest.ServeSearch(handler, request.WithContext(context.WithValue(testwait.Context(t), routeSearchRead{}, true)))
}

func searchParametersOf(t *testing.T, served *core.Server, query url.Values) searchkit.SearchParameters {
	t.Helper()
	read, err := searchkit.ServerSearchReadForTest(served, testwait.Context(t), served.Deps.Store.Pool)
	if err != nil {
		t.Fatalf("read the search's ranker and missing indexes: %v", err)
	}
	kinds, known := search.ParseSearchKindsForTest(query["kind"])
	if !known {
		t.Fatalf("the test's search names an unknown kind: %q", query["kind"])
	}
	parameters := searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text:           query.Get("q"),
		Kinds:          kinds,
		KeywordsOnly:   query.Get("keywords_only") == "true",
		Limit:          searchkit.SearchDefaultLimit,
		Viewer:         apitest.EveryProjectViewer,
		MissingIndexes: read.Missing,
	})
	*searchkit.SearchParametersBuiltinForTest(parameters) = read.Builtin
	return *parameters
}

func searchStatementUnknown(parameters searchkit.SearchParameters, response *httptest.ResponseRecorder) string {
	missing := *searchkit.SearchParametersMissingIndexesForTest(&parameters)
	builtin := *searchkit.SearchParametersBuiltinForTest(&parameters)
	return fmt.Sprintf("the statement was built for kinds %d, missing indexes %d and builtin ranker %t as read before the search; the route answered %d %s",
		parameters.Kinds, missing, builtin, response.Code, response.Body.String())
}

// The check that no statement between a route's BEGIN and its search statement ends that
// transaction, changes one of its modes (isolation level, read only or deferrable) or changes the
// string mode finds those statements with standard_conforming_strings on. The search's own
// transaction settings pass. default_transaction_isolation and default_transaction_deferrable change
// only later transactions. A Unicode-escaped setting name may name a mode the lexer cannot identify.
func TestTheBeginTraceFindsAStatementThatEndsOrSetsItsTransaction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql  string
		ends bool
	}{
		{strings.Join(searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, searchkit.SearchStatementBoundForAPI), "; "), false},
		{strings.Join(searchkit.SearchScanSettingsForTest(*searchkit.SearchKeywordScanForTest, searchkit.SearchStatementBoundForAPI), "; "), false},
		{searchkit.SearchBM25ReadPlanSettingsForTest, false},
		{"set local transaction_timeout = 5", false},
		{"savepoint s; set local statement_timeout = 1000", false},
		{"rollback to savepoint s; release savepoint s", false},
		{"select 'a; commit ;b'", false},
		{"/* a /* b */ commit; */ select 1", false},
		{"select 1 -- why\r", false},
		{"select $$; set transaction read write$$", false},
		{"set default_transaction_isolation = 'read committed'", false},
		{"set local default_transaction_deferrable to on", false},
		{"select 'set transaction_isolation = 1'", false},
		{`select 1 as U&"transaction\005Fisolation"`, false},
		{`set local "statement_timeout" = 1000`, false},
		{`set search_path = U&"x"`, false},
		{"rollback", true},
		{"commit; begin isolation level repeatable read read write", true},
		{"/* retry */ commit and chain", true},
		{"prepare transaction 'p'", true},
		{"set /* outer /* inner */ still a comment */ transaction read write", true},
		{"set -- why\r transaction read write", true},
		{"set session characteristics as transaction read write", true},
		{"set transaction_read_only=off", true},
		{"select $$'$$; set transaction read write", true},
		{`select E'\''; set transaction read write`, true},
		{`select 1 as "it's"; set transaction read write`, true},
		{"set transaction_isolation = 'read committed'", true},
		{"set local transaction_isolation to 'read committed'", true},
		{"set session TRANSACTION_ISOLATION = 'read committed'", true},
		{`set local /* c */ "Transaction_Isolation" to 'read committed'`, true},
		{`set local U&"transaction\005Fisolation" = 'read committed'`, true},
		{`set local U&"transaction\005Fread_only" = off`, true},
		{`set local U&"transaction\005Fdeferrable" = on`, true},
		{"set local statement_timeout = 1000; set transaction_isolation = 'read committed'", true},
		{"set transaction_deferrable = on", true},
		{"set local transaction_deferrable to on", true},
		{`set session "TRANSACTION_DEFERRABLE" = on`, true},
		{"set local standard_conforming_strings = off", true},
		{`select 1; set session "standard_conforming_strings" to on`, true},
		{"select 1; commit", true},
		{"select 1; prepare transaction 'p'", true},
		{"select 1; set local transaction_deferrable to on", true},
	} {
		if got := endsOrSetsATransaction(row.sql); got != row.ends {
			t.Errorf("endsOrSetsATransaction(%q) = %t, want %t", row.sql, got, row.ends)
		}
	}
}

// The trace of a batch takes the string mode that a batch entry runs under from the connection
// before the batch, which Postgres reports again only after the whole batch. It gives that mode to
// an entry when each entry before it in the batch is one select that calls no function but any,
// all, in or exists, such as the locks of the meaning queue: every other entry may change the
// mode, and the entries after it run under a mode the trace did not observe.
func TestABatchEntryKeepsTheStringModeOnlyAsASelectThatCallsNoFunction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql   string
		keeps bool
	}{
		{searchkit.MeaningVectorLocksSQLForTest, true},
		{"select 1 from public.embeddings limit 0", true},
		{"select 1 from public.graph_nodes where kind in ('ask') and exists (select 1) limit 0", true},
		{"set local standard_conforming_strings = off", false},
		{"select set_config('standard_conforming_strings', 'off', true)", false},
		{"select set_config($1, $2, true)", false},
		{"select pg_catalog.set_config('standard_conforming_strings', 'off', true)", false},
		{`select "set_config"('standard_conforming_strings', 'off', true)`, false},
		{"select /* c */ set_config /* c */ ('standard_conforming_strings', 'off', true)", false},
		{"select public.anything()", false},
		{"reset standard_conforming_strings", false},
		{"reset all", false},
		{"do $$ begin perform set_config('standard_conforming_strings', 'off', true); end $$", false},
		{"call anything()", false},
		{"select 1; set local standard_conforming_strings = off", false},
		{"savepoint s", false},
		{"set local statement_timeout = 1000", false},
	} {
		if got := keepsItsStringMode(row.sql); got != row.keeps {
			t.Errorf("keepsItsStringMode(%q) = %t, want %t", row.sql, got, row.keeps)
		}
	}
}
