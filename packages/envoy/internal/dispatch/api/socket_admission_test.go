package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sentStatement is one statement a store's connection sent, with its arguments, and where the
// store prepared it on its own and that prepare failed (store.Pipeline at a cut), the prepare's
// error: the statement then ran no further, and its arguments were never sent.
type sentStatement struct {
	sql        string
	args       []any
	prepareErr error
}

// statementCounter records every statement the connections of one store send, a pipeline's one
// by one (pgx.QueryTracer and pgx.BatchTracer), and a statement whose own prepare failed
// (pgx.PrepareTracer), which no batch then sends, so each statement counts once whether its
// prepare or its batch ends it and a test counts the statements of some text a request sent. It
// is installed on the store's connection configuration, and every pool the store opens later is
// opened from a copy of it, so it sees the shared pool and the rooms pool alike.
type statementCounter struct {
	mu   sync.Mutex
	sent []sentStatement
}

func (c *statementCounter) record(statements ...sentStatement) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, statements...)
}

func (c *statementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.record(sentStatement{sql: data.SQL, args: data.Args})
	return context.WithValue(ctx, statementCounterQueryKey{}, true)
}

func (c *statementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *statementCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		c.record(sentStatement{sql: queued.SQL, args: queued.Arguments})
	}
	return ctx
}

func (c *statementCounter) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *statementCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// statementCounterPrepareKey carries a prepare's text from TracePrepareStart to its
// TracePrepareEnd, which pgx calls with the context TracePrepareStart answered.
type statementCounterPrepareKey struct{}

// statementCounterQueryKey marks the context of a query TraceQueryStart counted.
type statementCounterQueryKey struct{}

// TracePrepareStart marks a prepare made on its own. A prepare pgx makes inside a query is that
// query's description, which TraceQueryStart counted, so its failure is no statement of its own.
func (c *statementCounter) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	if _, inQuery := ctx.Value(statementCounterQueryKey{}).(bool); inQuery {
		return ctx
	}
	return context.WithValue(ctx, statementCounterPrepareKey{}, data.SQL)
}

func (c *statementCounter) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	if sql, alone := ctx.Value(statementCounterPrepareKey{}).(string); alone && data.Err != nil {
		c.record(sentStatement{sql: sql, prepareErr: data.Err})
	}
}

// mark is where the statements recorded from now on start, for a later count since it.
func (c *statementCounter) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

// count is how many statements sent since mark contain text and name first as their first
// argument.
func (c *statementCounter) count(since int, text, first string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, statement := range c.sent[since:] {
		if strings.Contains(statement.sql, text) && len(statement.args) > 0 && fmt.Sprint(statement.args[0]) == first {
			count++
		}
	}
	return count
}

// statementCounter counts a statement whose prepare failed once: one pgx prepares inside a query,
// which the query counted as it started, and one a pipeline at a cut prepares on its own
// (store.Pipeline), which no batch then sends.
func TestTheStatementCounterCountsAStatementWhosePrepareFailedOnce(t *testing.T) {
	t.Parallel()
	counter := &statementCounter{}
	database := storetest.TracedStore(t, storetest.Open(t), counter)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `select no_such_column_at_present where $1::text = ''`, "first"); !store.ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("the query of no column answered %v, want its prepare's 42703", err)
	}
	atCut := asof.WithCut(ctx, databaseCut(t, database))
	tx, err := database.Pool.Begin(atCut)
	if err != nil {
		t.Fatalf("begin at the cut: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	batch := &pgx.Batch{}
	batch.Queue(`select no_such_column_at_a_cut from comments`)
	if err := store.Pipeline(atCut, tx, batch); !store.ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("the pipeline of no column answered %v, want its prepare's 42703", err)
	}
	counter.mu.Lock()
	defer counter.mu.Unlock()
	for _, text := range []string{"no_such_column_at_present", "no_such_column_at_a_cut"} {
		if sent := countContaining(counter.sent, text); sent != 1 {
			t.Errorf("the counter recorded the statement of %s %d times, want once: %+v", text, sent, counter.sent)
		}
	}
}

// countContaining is how many of sent hold text.
func countContaining(sent []sentStatement, text string) int {
	count := 0
	for _, statement := range sent {
		if strings.Contains(statement.sql, text) {
			count++
		}
	}
	return count
}

// The statements a socket's admission sends for the document's issue (docs.Service.issueOpen) and,
// with cookie identity, for the caller's session (peoplestore.PgSessionStore.CurrentSessionGeneration,
// which identity.CookieIdentity.Login reads once per resolution of the caller).
const (
	issueReadText = "coalesce(i.closed_at is null, true)"
	actorReadText = "from user_sessions where login"
	signedInLogin = "alice@d.example"
)

// A browser opens a document's socket on every page load and every reconnect, and an eviction or a
// deploy reconnects every browser of a room at once. Admitting one reads what it needs once: the
// document's issue once and the caller once, whether the room is warm or cold and with the
// Hocuspocus authentication frame the provider sends once the socket is open.
func TestASocketOpenReadsTheIssueAndTheCallerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	counter := &statementCounter{}
	counted := storetest.TracedStore(t, storetest.Open(t), counter)
	// No heartbeat resolves the caller again while the test counts.
	handler, _, cookie, request, documentService := newCookieServerOn(t, counted, time.Hour)
	if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Socket admission", "spec": "Before.\n"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	room := issue.PrimaryArtifactID
	// The issue's creation may have loaded the document's room; the first socket opens it cold.
	if err := documentService.Evict(ctx, room); err != nil {
		t.Fatalf("evict the document's room: %v", err)
	}

	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	schemaVersion := strconv.Itoa(pmdoc.SchemaVersion())
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + room + "?schema_version=" + schemaVersion
	header := http.Header{"Cookie": []string{cookie.Name + "=" + cookie.Value}}
	for _, open := range []string{"a cold open", "a warm open"} {
		since := counter.mark()
		peer := docstest.Dial(t, url, header, room, crdt.New())
		// docspeer's Authenticate waits under a bound of its own, so it is handed one no run reaches,
		// and the room's answer is waited for here instead, whose one bound is the test binary's
		// deadline (testwait.Receive). The peer's close at the test's end ends a call still waiting.
		type authenticated struct {
			scope string
			err   error
		}
		answered := make(chan authenticated, 1)
		go func() {
			scope, err := peer.Authenticate(schemaVersion, math.MaxInt64)
			answered <- authenticated{scope, err}
		}()
		reply := testwait.Receive(t, open+": the room's answer to the socket's auth token", answered)
		scope, err := reply.scope, reply.err
		if err != nil || scope != "read-write" {
			t.Fatalf("%s: the socket is authenticated %q (%v), want read-write", open, scope, err)
		}
		if reads := counter.count(since, issueReadText, room); reads != 1 {
			t.Errorf("%s read the document's issue %d times, want once", open, reads)
		}
		if reads := counter.count(since, actorReadText, signedInLogin); reads != 1 {
			t.Errorf("%s resolved the caller %d times, want once", open, reads)
		}
	}
}
