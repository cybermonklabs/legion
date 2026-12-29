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
	sql  string
	args []any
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
	return ctx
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

func TestALimitedMemberOpensOnlyTheSocketsContentTheyMayRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, sessions, cookie, request, _ := newCookieServerOn(t, database, 0)
	create := func(project string) (string, string) {
		t.Helper()
		if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}); response.Code != http.StatusCreated {
			t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
		}
		response := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": project + " socket"})
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
		}
		issue := decodeBody[struct {
			Key  string `json:"key"`
			Room string `json:"primary_artifact_id"`
		}](t, response)
		return issue.Key, issue.Room
	}
	public, room := create("TEST")
	hidden, hiddenRoom := create("HIDE")
	const limited = "rita@d.example"
	seedMember(t, database, Deps{Events: events.NewBroker()}, limited, "restricted", "TEST")
	generation, err := sessions.EnsureSession(t.Context(), limited)
	if err != nil {
		t.Fatal(err)
	}
	limitedCookie, err := http.ParseSetCookie(auth.IssueSessionCookie(limited, generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	base := "ws" + strings.TrimPrefix(server.URL, "http")
	header := http.Header{"Cookie": {limitedCookie.Name + "=" + limitedCookie.Value}}
	for _, credential := range []http.Header{
		{"Cookie": {cookie.Name + "=" + cookie.Value}}, header,
	} {
		path := "/ws/doc/" + room + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
		connection, answer, err := dialLive(t, gws.DefaultDialer, base+path, credential)
		if err != nil {
			t.Fatalf("permitted document socket: response=%+v error=%v", answer, err)
		}
		_ = connection.Close()
	}
	for _, target := range []string{hiddenRoom, missingDocument} {
		status, _, _ := documentSocketAnswer(t, base+"/ws/doc/"+target, header)
		if status != http.StatusNotFound {
			t.Fatalf("limited reader's document %s answered %d, want 404", target, status)
		}
	}
	client := openLiveSocketAt(t, gws.DefaultDialer, base+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", header).servedBy(database).read()
	since := eventHead(t, database)
	subscribeEvents(t, client, "events", &since)
	privateID := seedEvents(t, database, hidden, 1, 0)
	publicID := seedEvents(t, database, public, 1, 0)
	for {
		_, event := nextEvent(t, client, "events")
		if event.ID == privateID || event.IssueKey != nil && *event.IssueKey == hidden {
			t.Fatalf("limited member received hidden event %+v", event)
		}
		if event.ID == publicID {
			break
		}
	}
}
