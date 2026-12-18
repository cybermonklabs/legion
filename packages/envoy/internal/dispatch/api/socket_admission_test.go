package api

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sentStatement is one statement a store's connection sent, with its arguments.
type sentStatement struct {
	sql  string
	args []any
}

// statementCounter records every statement the connections of one store send, a pipeline's one
// by one (pgx.QueryTracer and pgx.BatchTracer), so a test counts the statements of some text a
// request sent. Of a request pool's pipeline it records the caller's statements alone
// (store.RequestPipeline), as a pool with no viewer would have sent them, and not the begin, the
// viewer's settings and the commit the pool sends around them. It is installed on the store's
// connection configuration, and every pool the store opens later is opened from a copy of it, so it
// sees the shared pool, the rooms pool and the request pool alike.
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
	return ctx
}

func (c *statementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *statementCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queued, _ := store.RequestPipeline(data.Batch)
	for _, query := range queued {
		c.record(sentStatement{sql: query.SQL, args: query.Arguments})
	}
	return ctx
}

func (c *statementCounter) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *statementCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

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

// countResolves is how many of the statements sent since mark resolve what a caller sees
// (isViewerResolve), whatever their arguments.
func (c *statementCounter) countResolves(since int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, statement := range c.sent[since:] {
		if isViewerResolve(statement.sql) {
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
// document's issue once, whether the room is warm or cold and with the Hocuspocus authentication
// frame the provider sends once the socket is open, the caller once for the document service and
// once for the sight gate in front of it, which refuses a restricted member at the upgrade, and
// what that caller sees once for both, since the check behind the gate reads the viewer the gate
// carried (browserViewer, roomReadBy, viewerAt).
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
		// The document service resolves the cookie's person once to admit the socket, and the sight
		// gate before it once more (browserViewer, holdUntilPrivate), to judge whether that person
		// is a restricted member while what the socket relays is held to no viewer yet.
		if reads := counter.count(since, actorReadText, signedInLogin); reads != 2 {
			t.Errorf("%s resolved the caller %d times, want twice: the sight gate's and the document service's", open, reads)
		}
		// The gate resolves what the caller sees once, and the check of the room's document behind
		// it reads that viewer rather than resolve a second time.
		if resolves := counter.countResolves(since); resolves != 1 {
			t.Errorf("%s resolved what the caller sees %d times, want once: the sight gate's, which the room's check reads", open, resolves)
		}
	}
}

// TestARestrictedMemberIsRefusedEitherSocket: both sockets stand behind the sight gate's
// until-private rule at the upgrade (holdUntilPrivate): a restricted member's cookie is refused
// 403 RESTRICTED_MEMBER on GET /ws/live and on GET /ws/doc/{room} before either socket opens,
// though that member is on the access list of the document's project, and a full member's cookie
// opens both on the same server.
func TestARestrictedMemberIsRefusedEitherSocket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, sessions, cookie, request, _ := newCookieServerOn(t, database, 0)
	if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "A restricted socket"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	room := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
	// A restricted member on TEST's list, made before any request of hers, with a session cookie
	// as her sign-in issues one.
	const restricted = "rita@d.example"
	seedMember(t, database, Deps{Events: events.NewBroker()}, restricted, "restricted", "TEST")
	generation, err := sessions.EnsureSession(context.Background(), restricted)
	if err != nil {
		t.Fatalf("establish %s's session: %v", restricted, err)
	}
	restrictedCookie, err := http.ParseSetCookie(auth.IssueSessionCookie(restricted, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse %s's session cookie: %v", restricted, err)
	}
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	base := "ws" + strings.TrimPrefix(server.URL, "http")
	for _, path := range []string{"/ws/live?" + contracts.LiveSocketWebBuildParam + "=dev", "/ws/doc/" + room + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())} {
		// Control: the full member who made the issue opens the socket.
		opened, answered, err := dialLive(t, gws.DefaultDialer, base+path, http.Header{"Cookie": []string{cookie.Name + "=" + cookie.Value}})
		if err != nil {
			t.Fatalf("GET %s as the full member: response=%#v err=%v, want the socket open", path, answered, err)
		}
		_ = opened.Close()
		connection, response, err := dialLive(t, gws.DefaultDialer, base+path, http.Header{"Cookie": []string{restrictedCookie.Name + "=" + restrictedCookie.Value}})
		if connection != nil {
			_ = connection.Close()
		}
		if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s as a restricted member: response=%#v err=%v, want the handshake refused 403", path, response, err)
		}
		body, readErr := io.ReadAll(response.Body)
		if readErr != nil || !strings.Contains(string(body), `"code":"RESTRICTED_MEMBER"`) {
			t.Errorf("GET %s as a restricted member answered %s (%v), want RESTRICTED_MEMBER", path, body, readErr)
		}
	}
}
