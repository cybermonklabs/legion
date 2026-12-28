package api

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
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A keyword search of the present sent to GET /api/v1/search opens the transaction its keyword
// statement runs in with the same BEGIN SQL beginKeywordRead sends, so the repeatable read, read only
// snapshot TestASearchOfThePresentReadsOneReadOnlySnapshot finds in that method is the route's.
func TestAKeywordSearchOpensItsSnapshotWithBeginKeywordRead(t *testing.T) {
	t.Parallel()
	trace := &searchBeginTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	endSearchStatementsAt(t, served, time.Hour)
	createInteractionIssue(t, handler, "KBEGIN", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	query := url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}
	parameters := searchParametersOf(t, served, query)
	response := serveSearchRoute(handler, newDispatchRequest(t, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, "alice"))
	begins := trace.routeBegins(t, "the keyword statement", searchStatementUnknown(parameters, response), parameters.keywordStatement())
	want := trace.methodBegin(t, "beginKeywordRead", func(ctx context.Context) (pgx.Tx, error) {
		return served.beginKeywordRead(ctx, parameters, served.statementBound())
	})
	requireTheMethodsBegin(t, "GET /api/v1/search?keywords_only=true", "the keyword statement", begins, "beginKeywordRead", want)
}

// A search of the present sent to GET /api/v1/search that runs its meaning statement opens that
// statement's transaction with the same BEGIN SQL beginMeaningRead sends, so the repeatable read,
// read only snapshot TestASearchOfThePresentReadsOneReadOnlySnapshot finds in that method is the
// route's. A search that answers degraded or with an error after it sent that statement is put to the
// test as well. The result is unknown only when the route never sent the meaning statement, or when
// no send of it completed or was ended by Postgres with SQLSTATE 57014.
func TestAMeaningSearchOpensItsSnapshotWithBeginMeaningRead(t *testing.T) {
	t.Parallel()
	trace := &searchBeginTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &fakeEmbedder{}, tracer: trace})
	endSearchStatementsAt(t, served, time.Hour)
	createInteractionIssue(t, handler, "MBEGIN", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	query := url.Values{"q": {"lighthouse"}}
	parameters := searchParametersOf(t, served, query)
	response := serveSearchRoute(handler, newDispatchRequest(t, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, "alice"))
	meaning, _ := meaningStatementFor(parameters.statements(), parameters.project, parameters.filtered())
	begins := trace.routeBegins(t, "the meaning statement", searchStatementUnknown(parameters, response), meaning)
	want := trace.methodBegin(t, "beginMeaningRead", func(ctx context.Context) (pgx.Tx, error) {
		bound, _ := served.searchBounds(ctx)
		return served.beginMeaningRead(ctx, parameters, bound)
	})
	requireTheMethodsBegin(t, "GET /api/v1/search", "the meaning statement", begins, "beginMeaningRead", want)
}

// A related-item check sent to POST /api/v1/projects/{key}/related opens the present-time
// transaction of its meaning statement, and that of its read of other projects' answered questions,
// with the same BEGIN SQL beginMeaningScan sends, so the repeatable read, read only snapshot
// TestASearchOfThePresentReadsOneReadOnlySnapshot finds in that method is each read's. The read of
// other projects runs in a worker that logs its failure and leaves the answer's search as it is, so
// each read is put to the test only when the trace holds its statement, sent on the check's own
// context and answered by Postgres.
func TestARelatedCheckOpensItsMeaningSnapshotsWithBeginMeaningScan(t *testing.T) {
	t.Parallel()
	trace := &searchBeginTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &fakeEmbedder{}, tracer: trace, relatedBound: pastTheRun})
	endSearchStatementsAt(t, served, time.Hour)
	createSuggestionProject(t, handler, "RBEGIN")
	createSearchIssue(t, handler, "RBEGIN", "Harbour crane rota drifts", "The crane rota slips by one shift each month.")
	testwait.Returns(t, "the read workers of the issue's writes", served.readWorkers.Wait)
	response := serveSearchRoute(handler, newDispatchRequest(t, http.MethodPost, "/api/v1/projects/RBEGIN/related", map[string]any{
		"title": "Harbour crane rota", "text": "The crane rota slips.",
	}, "alice"))
	testwait.Returns(t, "the check's read workers", served.readWorkers.Wait)
	unknown := fmt.Sprintf("the check answered %d %s", response.Code, response.Body.String())
	want := trace.methodBegin(t, "beginMeaningScan", served.beginMeaningScan)
	meaning := relatedMeaningStatementFor("RBEGIN")
	for _, read := range []struct {
		name string
		sqls []string
	}{
		{"the check's meaning statement", []string{meaning.plain, meaning.excluding}},
		{"the check's read of other projects' answered questions", []string{relatedOtherProjectsSQL}},
	} {
		t.Run(read.name, func(t *testing.T) {
			requireTheMethodsBegin(t, "POST /api/v1/projects/RBEGIN/related", read.name,
				trace.routeBegins(t, read.name, unknown, read.sqls...), "beginMeaningScan", want)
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
	batched       bool
	route, method bool
	answered      bool
	err           error
}

func (s searchBeginStatement) reachedPostgres() bool {
	return s.answered && (s.err == nil || searchStatementEnded(s.err))
}

type searchBeginBatch struct {
	queued []*searchBeginStatement
	next   int
}

type searchBeginTrace struct {
	mu   sync.Mutex
	seen []*searchBeginStatement
}

func (s *searchBeginTrace) record(ctx context.Context, conn *pgx.Conn, sql string, batched bool) *searchBeginStatement {
	statement := &searchBeginStatement{conn: conn, sql: sql, txStatus: conn.PgConn().TxStatus(), batched: batched,
		route: ctx.Value(routeSearchRead{}) != nil, method: ctx.Value(methodSearchRead{}) != nil}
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
	return context.WithValue(ctx, searchBeginStatementKey{}, s.record(ctx, conn, data.SQL, false))
}

func (s *searchBeginTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if statement, ok := ctx.Value(searchBeginStatementKey{}).(*searchBeginStatement); ok {
		s.answer(statement, statement.sql, data.Err)
	}
}

func (s *searchBeginTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	batch := &searchBeginBatch{}
	for _, queued := range data.Batch.QueuedQueries {
		batch.queued = append(batch.queued, s.record(ctx, conn, queued.SQL, true))
	}
	return context.WithValue(ctx, searchBeginBatchKey{}, batch)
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

func (s *searchBeginTrace) routeBegins(t *testing.T, name, unknown string, sqls ...string) []string {
	t.Helper()
	seen := s.statements()
	var begins []string
	reached := false
	var last error
	for at, statement := range seen {
		if !statement.route || !slices.Contains(sqls, statement.sql) {
			continue
		}
		if statement.batched {
			t.Fatalf("UNKNOWN: the route sent %s in a batch, whose statements the trace does not place in a transaction", name)
		}
		if statement.txStatus != 'T' {
			t.Fatalf("the route ran %s outside an open transaction: its connection's transaction status was %q when it was sent", name, statement.txStatus)
		}
		reached = reached || statement.reachedPostgres()
		last = statement.err
		begins = append(begins, openerOf(t, seen, at, name).sql)
	}
	if len(begins) == 0 {
		t.Fatalf("UNKNOWN: the route sent no %s on its own context (%s), so its transaction was not put to the test", name, unknown)
	}
	if !reached {
		t.Fatalf("UNKNOWN: none of the route's %d sends of %s completed or was ended by Postgres with SQLSTATE 57014 (%s; the last one answered %v)",
			len(begins), name, unknown, last)
	}
	return begins
}

func openerOf(t *testing.T, seen []searchBeginStatement, at int, name string) searchBeginStatement {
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
	for _, between := range seen[opener+1 : at] {
		if between.conn == statement.conn && endsOrSetsATransaction(between.sql) {
			t.Fatalf("the route sent %q after its BEGIN %q and before %s, so that BEGIN is not shown to be the one %s ran under",
				between.sql, seen[opener].sql, name, name)
		}
	}
	return seen[opener]
}

var (
	transactionSettings   = []string{"transaction", "transaction_read_only", "transaction_isolation", "transaction_deferrable", "characteristics"}
	transactionBoundaries = []string{"begin", "start", "commit", "end", "rollback", "abort"}
)

func sqlCode(sql string) string {
	var code strings.Builder
	depth := 0
	for at := 0; at < len(sql); at++ {
		switch rest := sql[at:]; {
		case depth > 0 && strings.HasPrefix(rest, "*/"):
			depth--
			at++
			code.WriteByte(' ')
		case strings.HasPrefix(rest, "/*"):
			depth++
			at++
		case depth > 0:
		case strings.HasPrefix(rest, "--"):
			end := strings.IndexAny(rest, "\r\n")
			if end < 0 {
				end = len(rest)
			}
			at += end
			code.WriteByte(' ')
		case rest[0] == '\'':
			end := 1
			for end < len(rest) && (rest[end] != '\'' || strings.HasPrefix(rest[end:], "''")) {
				if rest[end] == '\'' {
					end++
				}
				end++
			}
			at += end
			code.WriteByte(' ')
		default:
			code.WriteByte(sql[at])
		}
	}
	return code.String()
}

func sqlCommandWords(sql string) [][]string {
	var commands [][]string
	for _, command := range strings.Split(sqlCode(strings.ToLower(sql)), ";") {
		words := strings.FieldsFunc(command, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' })
		words = slices.DeleteFunc(words, func(word string) bool { return word == "local" || word == "session" })
		if len(words) > 0 {
			commands = append(commands, words)
		}
	}
	return commands
}

func endsOrSetsATransaction(sql string) bool {
	for _, words := range sqlCommandWords(sql) {
		switch {
		case slices.Contains(transactionBoundaries, words[0]):
			if !slices.Contains(words, "to") {
				return true
			}
		case words[0] == "set" || words[0] == "prepare":
			if len(words) > 1 && slices.Contains(transactionSettings, words[1]) {
				return true
			}
		}
	}
	return false
}

func opensATransaction(sql string) bool {
	commands := sqlCommandWords(sql)
	return len(commands) > 0 && (commands[0][0] == "begin" || commands[0][0] == "start")
}

func (s *searchBeginTrace) methodBegin(t *testing.T, method string, begin func(context.Context) (pgx.Tx, error)) string {
	t.Helper()
	ctx := context.WithValue(t.Context(), methodSearchRead{}, true)
	from := len(s.statements())
	tx, err := begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction with %s: %v", method, err)
	}
	conn := tx.Conn()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the transaction %s opened: %v", method, err)
	}
	var begins []searchBeginStatement
	for _, statement := range s.statements()[from:] {
		if statement.method && statement.conn == conn && statement.txStatus == 'I' && opensATransaction(statement.sql) {
			begins = append(begins, statement)
		}
	}
	if len(begins) != 1 || begins[0].batched {
		t.Fatalf("UNKNOWN: the trace saw %d BEGINs %s sent outside a transaction on the connection it returned, want one, outside a batch",
			len(begins), method)
	}
	return begins[0].sql
}

func requireTheMethodsBegin(t *testing.T, route, name string, begins []string, method, want string) {
	t.Helper()
	for _, begin := range begins {
		if begin != want {
			t.Errorf("%s opened the transaction of %s with %q, want the BEGIN SQL %s sends, %q", route, name, begin, method, want)
		}
	}
}

func serveSearchRoute(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), routeSearchRead{}, true)))
	return response
}

func searchParametersOf(t *testing.T, served *server, query url.Values) searchParameters {
	t.Helper()
	read, err := served.searchRead(t.Context())
	if err != nil {
		t.Fatalf("read the search's ranker and missing indexes: %v", err)
	}
	kinds, known := parseSearchKinds(query["kind"])
	if !known {
		t.Fatalf("the test's search names an unknown kind: %q", query["kind"])
	}
	return searchParameters{text: query.Get("q"), kinds: kinds, keywordsOnly: query.Get("keywords_only") == "true",
		limit: searchDefaultLimit, viewer: everyProjectViewer, builtin: read.Builtin, missingIndexes: read.Missing}
}

func searchStatementUnknown(parameters searchParameters, response *httptest.ResponseRecorder) string {
	return fmt.Sprintf("the statement was built for kinds %d, missing indexes %d and builtin ranker %t as read before the search; the route answered %d %s",
		parameters.kinds, parameters.missingIndexes, parameters.builtin, response.Code, response.Body.String())
}
