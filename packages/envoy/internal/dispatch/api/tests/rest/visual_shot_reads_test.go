//go:build testhooks

// visual_shot_reads_test.go holds the server to what the browser suite's visual review relies on:
// the pages it draws read one corpus every row shares, and the reads write nothing a later row
// would draw. The rows themselves stop every write their pages send (packages/dispatch/e2e/
// visual-guard.ts). What a page cannot stop is a write the server makes while it answers, so this
// test sends each API read, each sign-in read and each live view those pages make
// (testdata/visual-shot-reads.json, which a visual row fails without), and reads every statement
// each one ran through read_only_token_test.go's tracer of a request's statements
// (markedStatements, writesOf). A write to any table its channel does not allow fails the test, by
// the read or view and the table. It opens and closes a document's room as a page does too, and
// holds the room to writing nothing.
package rest_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var shotWriteChannels = map[string]map[string]string{
	shotReadChannel: {
		"text_trees": "the display-tree cache a read with Dispatch-Trees: 1 fills, built from what Dispatch holds",
	},
	shotLiveChannel: {
		"event_horizon": "the event log's shared safe horizon the event feed reads up to, persisted at most once an interval: a cursor, which no page draws",
	},
	shotAuthChannel: {},
	shotRoomChannel: {},
}

const (
	shotReadChannel = "read"
	shotLiveChannel = "live view"
	shotRoomChannel = "room"
	shotAuthChannel = "sign-in read"
)

var visualShotReadsFile = filepath.Join("../../testdata", "visual-shot-reads.json")

type visualShotList struct {
	Reads []string `json:"reads"`
	Live  []string `json:"live"`
	Auth  []string `json:"auth"`
}

func visualShotReads(t *testing.T) visualShotList {
	t.Helper()
	data, err := os.ReadFile(visualShotReadsFile)
	if err != nil {
		t.Fatalf("read %s: %v", visualShotReadsFile, err)
	}
	var list visualShotList
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("decode %s: %v", visualShotReadsFile, err)
	}
	if len(list.Reads) == 0 || len(list.Live) == 0 || len(list.Auth) == 0 {
		t.Fatalf("%s names %d reads, %d live views and %d sign-in reads: the test would hold nothing of a part it names none of", visualShotReadsFile, len(list.Reads), len(list.Live), len(list.Auth))
	}
	return list
}

type shotStatements struct {
	testserver.MarkedStatements
	watching atomic.Bool
	mu       sync.Mutex
	watched  []string
}

func (s *shotStatements) observe(statement string) {
	if !s.watching.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watched = append(s.watched, statement)
}

func (s *shotStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.observe(data.SQL)
	return s.MarkedStatements.TraceQueryStart(ctx, conn, data)
}

func (s *shotStatements) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.observe(data.SQL)
	s.MarkedStatements.TraceBatchQuery(ctx, conn, data)
}

func (s *shotStatements) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	s.observe("insert into " + data.TableName.Sanitize() + " (copy from)")
	return s.MarkedStatements.TraceCopyFromStart(ctx, conn, data)
}

func (s *shotStatements) Watch() {
	s.mu.Lock()
	s.watched = nil
	s.mu.Unlock()
	s.watching.Store(true)
}

func (s *shotStatements) stop() []string {
	s.watching.Store(false)
	s.mu.Lock()
	defer s.mu.Unlock()
	watched := s.watched
	s.watched = nil
	return watched
}

func shotWriteViolations(channel, what string, statements []string) (violations []string, written map[string]bool) {
	allowed := shotWriteChannels[channel]
	written = map[string]bool{}
	for _, statement := range statements {
		writes, readable := apitest.WritesOf(statement)
		if !readable {
			violations = append(violations, what+" ran a write this test cannot read a table for: "+statementLine(statement))
		}
		for _, write := range writes {
			_, table, _ := strings.Cut(write, " ")
			written[table] = true
			if _, cached := allowed[table]; !cached {
				violations = append(violations, what+" wrote "+table+": "+statementLine(statement))
			}
		}
	}
	return violations, written
}

func statementLine(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}

type shotCorpus struct {
	project, issue, spec, ask, broadcast, priority string
	runbook, runbookSlug                           string
	statements                                     []string
}

func shotReadPaths(c shotCorpus) map[string]string {
	return map[string]string{
		"/api/v1/agents":                              "/api/v1/agents",
		"/api/v1/agents/pods":                         "/api/v1/agents/pods?id=planner",
		"/api/v1/agents/states":                       "/api/v1/agents/states?id=planner",
		"/api/v1/agents/{session_id}/messages":        "/api/v1/agents/planner/messages",
		"/api/v1/artifacts/{id}":                      "/api/v1/artifacts/" + c.spec,
		"/api/v1/artifacts/{id}/asks":                 "/api/v1/artifacts/" + c.runbook + "/asks",
		"/api/v1/artifacts/{id}/blocks":               "/api/v1/artifacts/" + c.spec + "/blocks",
		"/api/v1/artifacts/{id}/comments":             "/api/v1/artifacts/" + c.runbook + "/comments",
		"/api/v1/artifacts/{id}/subscribers":          "/api/v1/artifacts/" + c.runbook + "/subscribers",
		"/api/v1/artifacts/{id}/text":                 "/api/v1/artifacts/" + c.spec + "/text",
		"/api/v1/asks/{id}":                           "/api/v1/asks/" + c.ask,
		"/api/v1/broadcasts":                          "/api/v1/broadcasts",
		"/api/v1/broadcasts/{id}":                     "/api/v1/broadcasts/" + c.broadcast,
		"/api/v1/credential-grants":                   "/api/v1/credential-grants?approver=me",
		"/api/v1/credential-requests":                 "/api/v1/credential-requests?approver=me",
		"/api/v1/credentials/capabilities":            "/api/v1/credentials/capabilities",
		"/api/v1/inbox":                               "/api/v1/inbox",
		"/api/v1/issues":                              "/api/v1/issues",
		"/api/v1/issues/{key}":                        "/api/v1/issues/" + c.issue,
		"/api/v1/issues/{key}/artifacts":              "/api/v1/issues/" + c.issue + "/artifacts",
		"/api/v1/issues/{key}/asks":                   "/api/v1/issues/" + c.issue + "/asks?thread=1",
		"/api/v1/issues/{key}/comments":               "/api/v1/issues/" + c.issue + "/comments",
		"/api/v1/issues/{key}/coverage":               "/api/v1/issues/" + c.issue + "/coverage",
		"/api/v1/issues/{key}/decisions":              "/api/v1/issues/" + c.issue + "/decisions",
		"/api/v1/issues/{key}/events":                 "/api/v1/issues/" + c.issue + "/events",
		"/api/v1/issues/{key}/handoffs":               "/api/v1/issues/" + c.issue + "/handoffs",
		"/api/v1/issues/{key}/map":                    "/api/v1/issues/" + c.issue + "/map",
		"/api/v1/issues/{key}/references":             "/api/v1/issues/" + c.issue + "/references?versions=latest",
		"/api/v1/issues/{key}/results":                "/api/v1/issues/" + c.issue + "/results",
		"/api/v1/issues/{key}/subscribers":            "/api/v1/issues/" + c.issue + "/subscribers",
		"/api/v1/issues/{key}/summary":                "/api/v1/issues/" + c.issue + "/summary",
		"/api/v1/me/agent-tokens":                     "/api/v1/me/agent-tokens",
		"/api/v1/me/agents/state":                     "/api/v1/me/agents/state",
		"/api/v1/me/agreements":                       "/api/v1/me/agreements?limit=200",
		"/api/v1/me/answers":                          "/api/v1/me/answers",
		"/api/v1/me/asks/by-session":                  "/api/v1/me/asks/by-session",
		"/api/v1/me/asks/waiting-count":               "/api/v1/me/asks/waiting-count",
		"/api/v1/me/documents/{id}/read":              "/api/v1/me/documents/" + c.spec + "/read",
		"/api/v1/me/replies":                          "/api/v1/me/replies",
		"/api/v1/me/state":                            "/api/v1/me/state",
		"/api/v1/people/{login}/nodes":                "/api/v1/people/" + shotPerson + "/nodes?limit=50&offset=0",
		"/api/v1/priorities":                          "/api/v1/priorities",
		"/api/v1/priorities/{id}/history":             "/api/v1/priorities/" + c.priority + "/history",
		"/api/v1/projects":                            "/api/v1/projects",
		"/api/v1/projects/{key}/architecture-sources": "/api/v1/projects/" + c.project + "/architecture-sources",
		"/api/v1/projects/{key}/artifacts/{slug}":     "/api/v1/projects/" + c.project + "/artifacts/" + c.runbookSlug,
		"/api/v1/projects/{key}/asks/waiting-count":   "/api/v1/projects/" + c.project + "/asks/waiting-count",
		"/api/v1/projects/{key}/legion/daemon":        "/api/v1/projects/" + c.project + "/legion/daemon",
		"/api/v1/reference-reads":                     shotReferenceReads(c),
		"/api/v1/references":                          "/api/v1/references?to=dispatch://" + c.issue,
		"/api/v1/signins":                             "/api/v1/signins",
		"/api/v1/whoami":                              "/api/v1/whoami",
		"/api/v2/issues/{key}/comments":               "/api/v2/issues/" + c.issue + "/comments?limit=200&offset=0",
		"/api/v2/me":                                  "/api/v2/me",
		"/api/v2/me/inbox":                            "/api/v2/me/inbox",
		"/api/v2/me/push":                             "/api/v2/me/push",
		"/api/v2/projects":                            "/api/v2/projects?include=default_assignee&limit=200&offset=0",
		"/api/v2/projects/{key}/artifacts":            "/api/v2/projects/" + c.project + "/artifacts?issue=none&limit=200&offset=0",
		"/api/v2/reference-targets":                   strings.Replace(apitest.ReferenceTargetsOf(c.statements...), "/api/v1/", "/api/v2/", 1),
		"/api/v2/settings/delivery":                   "/api/v2/settings/delivery",
	}
}

func shotReferenceReads(c shotCorpus) string {
	return apitest.ReferenceReadsOf("v1",
		"/api/v1/asks/"+c.ask,
		"/api/v1/issues/"+c.issue+"/summary",
		"/api/v1/references?to=dispatch://"+c.issue,
		"/api/v1/references/questions?id="+c.spec+"&kind=artifact",
		"/api/v1/projects/"+c.project+"/artifacts/"+c.runbookSlug+"/summary",
	)
}

func shotRead(t *testing.T, handler http.Handler, served *api.ServerForTest, statements *shotStatements, cookie *http.Cookie, target string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	statements.Take()
	ctx := context.WithValue(context.Background(), apitest.CountedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.AddCookie(cookie)
	request.Header.Set(texttrees.Header, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	testwait.Returns(t, "the work the read of "+target+" detached to end", api.ServerDetachedForTest(served).Wait)
	return response, statements.Take()
}

func requireEveryMemberAnswered(t *testing.T, target string, response *httptest.ResponseRecorder) {
	t.Helper()
	_, rawQuery, _ := strings.Cut(target, "?")
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatalf("GET %s: parse the query: %v", target, err)
	}
	answer := apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, response)
	if len(answer.Items) != len(query["read"]) {
		t.Errorf("GET %s: answered %d members, want one per read it names, %d: %s", target, len(answer.Items), len(query["read"]), response.Body.String())
	}
	for _, member := range answer.Items {
		if member.Status != http.StatusOK {
			t.Errorf("GET %s: the member %s answered status=%d body=%s, want 200: a refused member's handler never ran, so its writes went unchecked", target, member.Read, member.Status, member.Body)
		}
	}
}

func settlementsOwed(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select artifact_id::text from doc_settlements_pending order by 1`)
	if err != nil {
		t.Fatalf("read the settlements owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the settlements owed: %v", err)
	}
	return owed
}

const shotPerson = "alice@d.example"

func shotSignIn(t *testing.T, database, traced *store.Store) (identity.CookieIdentity, *http.Cookie) {
	t.Helper()
	generation, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(context.Background(), shotPerson)
	if err != nil {
		t.Fatalf("establish %s's session: %v", shotPerson, err)
	}
	apitest.SeedPeople(t, database, shotPerson)
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(shotPerson, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(traced.Pool)}, cookie
}

func asShotPerson(t *testing.T, handler http.Handler, cookie *http.Cookie) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch login := r.Header.Get("X-Dispatch-User"); login {
		case "":
		case "alice":
			r.Header.Del("X-Dispatch-User")
			r.AddCookie(cookie)
		default:
			t.Errorf("the corpus wrote as %s, whom the test signs in no session for", login)
		}
		handler.ServeHTTP(w, r)
	})
}

func buildShotCorpus(t *testing.T, handler http.Handler) shotCorpus {
	t.Helper()
	nonce := rand.Text()
	full := testserver.BuildFullIssueRead(t, handler)
	corpus := shotCorpus{project: "BATCH", issue: full.Key, ask: full.OpenAsk}
	corpus.spec = apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+full.Key, nil, "alice")).PrimaryArtifactID
	if corpus.spec == "" {
		t.Fatalf("%s holds no spec", full.Key)
	}
	for _, block := range apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+corpus.spec+"/blocks", nil, "alice")) {
		corpus.statements = append(corpus.statements, refs.BlockRef("dispatch://"+corpus.issue+"/spec", block.ID))
	}
	slices.Sort(corpus.statements)
	if len(corpus.statements) < 2 {
		t.Fatalf("%s's spec holds %d blocks, want two at least: a list of decision cards reads several statements in its one batch", corpus.issue, len(corpus.statements))
	}
	named := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.ReferenceTargetsOf(corpus.statements...), nil, "alice")
	if named.Code != http.StatusOK {
		t.Fatalf("read the names of %s's blocks: status=%d body=%s", corpus.issue, named.Code, named.Body.String())
	}
	targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, named).Targets
	if len(targets) != len(corpus.statements) {
		t.Fatalf("the batch of %d statements answered %d members: %#v", len(corpus.statements), len(targets), targets)
	}
	for _, target := range targets {
		if target.Gone || target.Name == "" {
			t.Fatalf("the batch names %s, which names no block that stands: %#v", target.Ref, target)
		}
	}

	sent := apitest.PostBroadcast(t, handler, map[string]any{
		"body": "Hold the **deploy** and report, run " + nonce + ".", "delivery": "steer", "session_ids": []string{"planner"},
	}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send the broadcast: status=%d body=%s", sent.Code, sent.Body.String())
	}
	corpus.broadcast = apitest.DecodeBody[apitest.BroadcastResponse](t, sent).ID

	priority := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{
		"title": "Local testing is one command",
	}, "alice")
	if priority.Code != http.StatusCreated && priority.Code != http.StatusOK {
		t.Fatalf("write the priority: status=%d body=%s", priority.Code, priority.Body.String())
	}
	corpus.priority = apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, priority).ID

	runbook := testserver.CreateProjectDocument(t, handler, corpus.project, "Runbook.md", "# Runbook\n\nRestart the **listener** first, run "+nonce+".\n")
	corpus.runbook, corpus.runbookSlug = runbook.ID, runbook.Slug
	return corpus
}

func shotLiveViews(issue string) map[string]core.LiveView {
	from, to := apitest.PipelineFixtureTime(26, 0, 0), apitest.PipelineFixtureTime(33, 0, 0)
	at := apitest.PipelineFixtureTime(32, 12, 0)
	return map[string]core.LiveView{
		core.DeliveryLiveTimelineForTest: {DeliveryLiveView: testserver.TimelineRange(from, to, "")},
		core.DeliveryLiveMeasuresForTest: {DeliveryLiveView: testserver.MeasuresRange(from, to, "")},
		core.DeliveryLivePipelineForTest: {DeliveryLiveView: testserver.LivePipelineView(&at)},
		core.LegionIssueViewForTest:      {DeliveryLiveView: core.DeliveryLiveView{Kind: core.LegionIssueViewForTest, Issue: apitest.IssueMember(issue)}},
		access.LiveEventsViewForTest:     testserver.EventsView(),
	}
}

func shotAuthReads(served *api.ServerForTest, cookies identity.CookieIdentity, cookie *http.Cookie) map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		"/auth/whoami": func(ctx context.Context) error {
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/auth/whoami", nil)
			request.AddCookie(cookie)
			if _, err := cookies.Login(request); err != nil {
				return err
			}
			_, err := api.ServerEventFeedHeadForTest(served, ctx)
			return err
		},
	}
}

func liveAnswer(t *testing.T, client *testserver.SocketClient, sub string) {
	t.Helper()
	for {
		switch frame := client.Next(t, "the first answer of "+sub).(type) {
		case core.DeliveryLiveSnapshot:
			if frame.Sub == sub {
				return
			}
		case access.LiveEventsStart:
			if frame.Sub == sub {
				return
			}
		case dispatchwire.LiveError:
			if frame.Sub == sub || frame.Sub == "" {
				t.Fatalf("the live view %s was refused: %s %s", sub, frame.Code, frame.Message)
			}
		}
	}
}

// TestTheVisualShotReadsWriteOnlyTheirCaches holds what the server writes while it answers the
// visual review's pages, on each way they reach it, to the tables shotWriteChannels allows that
// way. It sends every route the list names (testdata/visual-shot-reads.json) at a corpus of the
// shape the visual seed writes, as the dashboard sends it - signed in, with Dispatch-Trees: 1, on a
// server whose listener roster is read uncached as the suite's is - and reads every statement each
// read runs and every statement the work it detaches runs. It subscribes each live view kind the
// list names on GET /ws/live, one at a time over the pipeline fixture, and reads every statement
// the pool runs from the subscribe to the view's first answer. It opens the spec's room as a page
// does and closes it, once the service owes no settlement, and reads every statement the pool runs
// meanwhile.
//
// Its positive controls: every read answers 200 and the reads store a display tree between them;
// every live view answers, and the delivery views read the deploy runs; the room's load is seen;
// and two planted writes are named - a write run inside one listed read, by that read and its
// table, and a person's edit in the room, by the room and the table it appends to - so a tracer
// that saw nothing, or a check that names nothing, cannot pass.
func TestTheVisualShotReadsWriteOnlyTheirCaches(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	statements := &shotStatements{}
	traced := storetest.TracedStore(t, database, statements)
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/interests/" {
			return false
		}
		core.WriteJSON(w, http.StatusOK, []map[string]any{})
		return true
	})
	broker := apitest.NewFakeBrokerRig(t)
	cookies, cookie := shotSignIn(t, database, traced)
	// The server's document service runs on serverClock, a fake only the waits for nothing owed
	// below move, so each settlement the corpus's writes arm runs in such a wait.
	serverClock := clocktest.New(time.Now())
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:                  traced,
		EnvoyURL:               listener.URL,
		AgentSecretsURL:        broker.Server.URL,
		ListenerRosterUncached: true,
		Identity:               cookies,
		DocumentClock:          serverClock,
	})
	// noneOwed reads the documents owed a settlement, for the waits that move the document clocks
	// until no document is owed one, as the visual seed waits before any row draws.
	noneOwed := func() ([]string, bool) {
		owed := settlementsOwed(t, database)
		return owed, len(owed) == 0
	}
	corpus := buildShotCorpus(t, asShotPerson(t, handler, cookie))
	paths := shotReadPaths(corpus)
	views := shotLiveViews(corpus.issue)

	listed := visualShotReads(t)
	authReads := shotAuthReads(served, cookies, cookie)
	apitest.AwaitSettledOn(t, "the server's document service to owe no document a settlement (the documents owed one)", noneOwed, serverClock)
	api.ServerDetachedForTest(served).Wait()
	if _, err := database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("empty the display-tree cache: %v", err)
	}

	written := map[string]map[string]bool{}
	record := func(channel string, seen map[string]bool) {
		if written[channel] == nil {
			written[channel] = map[string]bool{}
		}
		for table := range seen {
			written[channel][table] = true
		}
	}
	for _, route := range listed.Auth {
		read, held := authReads[route]
		if !held {
			continue
		}
		statements.Watch()
		if err := read(context.Background()); err != nil {
			t.Errorf("the sign-in read %s: %v", route, err)
		}
		testwait.Returns(t, "the work the sign-in read "+route+" detached to end", api.ServerDetachedForTest(served).Wait)
		ran := statements.stop()
		if !slices.ContainsFunc(ran, func(statement string) bool { return strings.Contains(statement, "from user_sessions") }) {
			t.Errorf("the tracer saw no read of user_sessions among the %d statements %s ran: the cookie's resolution ran on a pool it does not watch", len(ran), route)
		}
		if !slices.ContainsFunc(ran, func(statement string) bool { return strings.Contains(statement, "pg_current_xact_id()") }) {
			t.Errorf("the tracer saw no mark of the event log among the %d statements %s ran: it did not see the feed's head", len(ran), route)
		}
		violations, seen := shotWriteViolations(shotAuthChannel, "GET "+route, ran)
		for _, violation := range violations {
			t.Error(violation)
		}
		record(shotAuthChannel, seen)
	}

	for _, pattern := range listed.Reads {
		target, held := paths[pattern]
		if !held {
			continue
		}
		response, ran := shotRead(t, handler, served, statements, cookie, target)
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d body=%s, want 200: the read must answer for its statements to be its handler's", target, response.Code, response.Body.String())
			continue
		}
		if pattern == "/api/v1/reference-reads" {
			requireEveryMemberAnswered(t, target, response)
		}
		violations, seen := shotWriteViolations(shotReadChannel, "GET "+pattern, ran)
		for _, violation := range violations {
			t.Error(violation)
		}
		record(shotReadChannel, seen)
	}
	if !written[shotReadChannel]["text_trees"] {
		t.Error("no read stored a display tree: the tracer saw none of the detached writes it exists to see")
	}

	planted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := traced.Pool.Exec(r.Context(), `update projects set name = name where key = $1`, corpus.project); err != nil {
			t.Errorf("plant a write in the read: %v", err)
		}
		handler.ServeHTTP(w, r)
	})
	if _, ran := shotRead(t, planted, served, statements, cookie, "/api/v1/projects"); !slices.ContainsFunc(
		violationsOnly(shotWriteViolations(shotReadChannel, "GET /api/v1/projects", ran)),
		func(violation string) bool {
			return strings.HasPrefix(violation, "GET /api/v1/projects wrote projects: ")
		},
	) {
		t.Errorf("a write planted in GET /api/v1/projects was not named by the read and its table among %d statements: %v", len(ran), ran)
	}

	apitest.SeedPipelineFixture(t, database, apitest.PipelineSettings())
	apitest.UpsertPR(t, database, apitest.HubPR(1, apitest.PipelineFixtureTime(32, 10, 0)))
	socketServer := httptest.NewServer(handler)
	testcleanup.Add(t, socketServer.Close)
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(socketServer.URL, "http")+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", http.Header{"Cookie": {cookie.String()}}).ServedBy(database).Read()
	runsRead := false
	for _, kind := range listed.Live {
		view, held := views[kind]
		if !held {
			continue
		}
		statements.Watch()
		client.Send(t, access.LiveSubscribe{Type: "subscribe", Sub: kind, View: view})
		liveAnswer(t, client, kind)
		testwait.Returns(t, "the work the live view "+kind+" detached to end", api.ServerDetachedForTest(served).Wait)
		ran := statements.stop()
		violations, seen := shotWriteViolations(shotLiveChannel, "the live view "+kind, ran)
		for _, violation := range violations {
			t.Error(violation)
		}
		record(shotLiveChannel, seen)
		runsRead = runsRead || slices.ContainsFunc(ran, func(statement string) bool {
			return strings.Contains(statement, "delivery_runs")
		})
		client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: kind})
	}
	if !runsRead {
		t.Error("no live view read delivery_runs: the tracer saw none of the delivery views' work")
	}

	roomClock := clocktest.New(time.Now())
	documents := docs.New(docs.Deps{Store: traced, Identity: cookies, Clock: roomClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documents) })
	sockets := &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	roomServer := httptest.NewServer(sockets.Serve(documents.ServeHTTP))
	testcleanup.Add(t, roomServer.Close)
	statements.Watch()
	page := &apitest.SyncedPeer{
		WsURL: "ws" + strings.TrimPrefix(roomServer.URL, "http") + "/ws/doc/" + corpus.spec, Sockets: sockets,
		Headers: http.Header{"Cookie": {cookie.String()}}, ArtifactID: corpus.spec, Doc: crdt.New(),
	}
	page.Connect(t)
	page.CloseAndWait(t)
	testwait.Returns(t, "the work the room's open and close detached to end", api.ServerDetachedForTest(served).Wait)
	apitest.AwaitSettledOn(t, "the room's open and close to leave no document owed a settlement (the documents owed one)", noneOwed, serverClock, roomClock)
	watched := statements.stop()
	if len(watched) == 0 {
		t.Error("the tracer saw no statement while the room loaded: it did not see the room")
	}
	violations, seen := shotWriteViolations(shotRoomChannel, "the spec's room", watched)
	for _, violation := range violations {
		t.Error(violation)
	}
	record(shotRoomChannel, seen)

	stored := apitest.StoredUpdateCount(t, database, corpus.spec)
	statements.Watch()
	page.Connect(t)
	page.AppendParagraph(t, "A keystroke the visual guard would have stopped.")
	page.CloseAndWait(t)
	apitest.AwaitStoredUpdates(t, database, corpus.spec, stored+1)
	testwait.Returns(t, "the work the room's keystroke and close detached to end", api.ServerDetachedForTest(served).Wait)
	// settleLastPeer took the settlement timer the keystroke armed on roomClock and settled before
	// the close returned; this wait checks that no document is still owed a settlement.
	apitest.AwaitSettledOn(t, "the room's keystroke to leave no document owed a settlement (the documents owed one)", noneOwed, serverClock, roomClock)
	edited := statements.stop()
	if !slices.ContainsFunc(violationsOnly(shotWriteViolations(shotRoomChannel, "the spec's room", edited)), func(violation string) bool {
		return strings.HasPrefix(violation, "the spec's room wrote doc_updates: ")
	}) {
		t.Errorf("a person's edit in the room was not named by the room and doc_updates among %d statements", len(edited))
	}

	t.Logf("tables written, by channel: %v", written)
}

func violationsOnly(violations []string, _ map[string]bool) []string {
	return violations
}
