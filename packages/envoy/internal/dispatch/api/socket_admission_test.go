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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type sentStatement struct {
	sql        string
	args       []any
	prepareErr error
}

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

type statementCounterPrepareKey struct{}

type statementCounterQueryKey struct{}

// TracePrepareStart marks a prepare made on its own, a statement no batch sends once its prepare
// fails. A prepare pgx makes inside a query is that query's description, which TraceQueryStart
// counted, so its failure is no statement of its own.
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
func (c *statementCounter) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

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

const (
	issueReadText = "coalesce(i.closed_at is null, true)"
	actorReadText = "from user_sessions where login"
	signedInLogin = "alice@d.example"
)

// A browser opens a document's socket on every page load and every reconnect, and an eviction or a
// deploy reconnects every browser of a room at once. Admitting one reads what it needs once: the
// document's issue once, whether the room is warm or cold and with the Hocuspocus authentication
// frame the provider sends once the socket is open, the caller once, by the socket's credential
// rule, whose caller the sight gate behind it reads to refuse a restricted member at the upgrade,
// and what that caller sees once, since the check behind the gate reads the viewer the gate
// carried (documentSocketViewer, roomReadBy, viewerAt).
// If this test fails because it is brittle, delete it.
func TestASocketOpenReadsTheIssueAndTheCallerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	counter := &statementCounter{}
	counted := storetest.TracedStore(t, storetest.Open(t), counter)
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
			t.Errorf("%s resolved the caller %d times, want once: the credential rule's", open, reads)
		}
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
