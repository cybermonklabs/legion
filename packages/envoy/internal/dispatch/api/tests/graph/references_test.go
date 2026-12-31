//go:build testhooks

package graph_test

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestIssueReferencesClosureDepthViaAndETag(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	diagram := testserver.CreateProjectDocument(t, handler, "OPS", "Diagram PNG", "# Diagram\n")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design\ndispatch://OPS/artifact/diagram-png\n")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "dispatch://CORE/artifact/design-notes")

	var crossProjectReferences int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'artifact' and to_id = $2
	`, design.ID, diagram.RefKey).Scan(&crossProjectReferences); err != nil {
		t.Fatalf("read cross-project reference: %v", err)
	}
	if crossProjectReferences != 1 {
		t.Fatalf("cross-project reference rows = %d; want 1", crossProjectReferences)
	}

	first := apitest.IssueReferencesRequest(t, handler, issue.Key, "")
	if first.Code != http.StatusOK {
		t.Fatalf("get issue references: status=%d body=%s", first.Code, first.Body.String())
	}
	firstValue := apitest.DecodeBody[model.IssueReferences](t, first)
	if firstValue.Truncated || len(firstValue.Members) != 1 {
		t.Fatalf("issue references = %#v; want one untruncated member, Design notes, and not Diagram PNG two hops away", firstValue)
	}
	firstMember := firstValue.Members[0]
	if firstMember.Artifact.ID != design.ID || firstMember.Depth != 1 || firstMember.Via != (model.ReferenceVia{Kind: "comment", ID: comment.ID}) {
		t.Fatalf("reference member = %#v; want Design notes at depth 1 through comment %q", firstMember, comment.ID)
	}
	firstETag := first.Header().Get("ETag")
	if firstETag == "" {
		t.Fatal("issue references response has no ETag")
	}

	notModified := apitest.IssueReferencesRequest(t, handler, issue.Key, firstETag)
	if notModified.Code != http.StatusNotModified || notModified.Body.Len() != 0 || notModified.Header().Get("ETag") != firstETag {
		t.Fatalf("conditional issue references: status=%d etag=%q body=%q", notModified.Code, notModified.Header().Get("ETag"), notModified.Body.String())
	}

	updated := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Design\nNo references\n",
		"precondition": apitest.UploadBase(t, handler, design.ID),
	}, "alice")
	if updated.Code != http.StatusCreated {
		t.Fatalf("update Design notes: status=%d body=%s", updated.Code, updated.Body.String())
	}
	second := apitest.IssueReferencesRequest(t, handler, issue.Key, firstETag)
	if second.Code != http.StatusOK {
		t.Fatalf("read changed issue references: status=%d body=%s", second.Code, second.Body.String())
	}
	secondValue := apitest.DecodeBody[model.IssueReferences](t, second)
	if secondValue.Truncated || len(secondValue.Members) != 1 || secondValue.Members[0].Artifact.ID != design.ID || secondValue.Members[0].Depth != 1 {
		t.Fatalf("references after a new version of Design notes = %#v; want only Design notes, at depth 1", secondValue)
	}
	if second.Header().Get("ETag") == firstETag {
		t.Fatal("reference ETag did not change after linked document version changed")
	}
}

func TestIssueReferencesExcludeOwnArtifactsAndDanglingTargets(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, "dispatch://"+issue.Key+"/spec dispatch://CORE/artifact/ghost")

	response := apitest.IssueReferencesRequest(t, handler, issue.Key, "")
	if response.Code != http.StatusOK {
		t.Fatalf("get issue references: status=%d body=%s", response.Code, response.Body.String())
	}
	value := apitest.DecodeBody[model.IssueReferences](t, response)
	if value.Truncated || len(value.Members) != 0 {
		t.Fatalf("issue references = %#v; want no own or dangling artifacts", value)
	}
}

// If this test fails because it is brittle, delete it.
func TestIssueReferencesVersionsAllIsTheFullAnswerAndOtherValuesAreRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	seedReferenceDocumentHistory(t, database, design.ID, 4, 0, `{"kind":"human","id":"alice"}`)
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, "dispatch://CORE/artifact/"+design.Slug)

	plain := apitest.IssueReferencesRequest(t, handler, issue.Key, "")
	if plain.Code != http.StatusOK {
		t.Fatalf("get issue references: status=%d body=%s", plain.Code, plain.Body.String())
	}
	if members := apitest.DecodeBody[model.IssueReferences](t, plain).Members; len(members) != 1 || len(members[0].Artifact.Versions) != 4 {
		t.Fatalf("issue references members = %#v; want Design notes with 4 versions", members)
	}
	all := apitest.IssueReferencesQueryRequest(t, handler, issue.Key, "versions=all", "")
	if all.Code != plain.Code ||
		all.Header().Get("ETag") != plain.Header().Get("ETag") ||
		all.Header().Get("Content-Type") != plain.Header().Get("Content-Type") ||
		!bytes.Equal(all.Body.Bytes(), plain.Body.Bytes()) {
		t.Fatalf("versions=all: status=%d etag=%q type=%q body=%s\nwant status=%d etag=%q type=%q body=%s",
			all.Code, all.Header().Get("ETag"), all.Header().Get("Content-Type"), all.Body.String(),
			plain.Code, plain.Header().Get("ETag"), plain.Header().Get("Content-Type"), plain.Body.String())
	}

	for _, query := range []string{"versions=bogus", "versions=latest&versions=bogus", "versions=all&versions=latest"} {
		refused := apitest.IssueReferencesQueryRequest(t, handler, issue.Key, query, "")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_QUERY"`) {
			t.Fatalf("%s: status=%d body=%s; want 400 INVALID_QUERY", query, refused.Code, refused.Body.String())
		}
	}
}

func TestArtifactReferencesListOutgoingAndReferencedBy(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	diagram := testserver.CreateProjectDocument(t, handler, "OPS", "Diagram PNG", "# Diagram\n")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design\ndispatch://OPS/artifact/diagram-png\n")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "dispatch://CORE/artifact/design-notes")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+design.ID+"/references", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("get artifact references: status=%d body=%s", response.Code, response.Body.String())
	}
	value := apitest.DecodeBody[model.ArtifactReferences](t, response)
	if len(value.Outgoing) != 1 || value.Outgoing[0].Kind != "artifact" || value.Outgoing[0].ToID != diagram.RefKey || value.Outgoing[0].Artifact == nil || value.Outgoing[0].Artifact.ID != diagram.ID {
		t.Fatalf("outgoing references = %#v; want resolved Diagram PNG", value.Outgoing)
	}
	if len(value.ReferencedBy) != 1 || value.ReferencedBy[0].Kind != "comment" || value.ReferencedBy[0].ID != comment.ID || value.ReferencedBy[0].IssueKey == nil || *value.ReferencedBy[0].IssueKey != issue.Key {
		t.Fatalf("referenced by = %#v; want issue comment %q", value.ReferencedBy, comment.ID)
	}
}

func TestArtifactReferencesCutAnExcerptAroundADashboardURL(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design\n")
	words := strings.Repeat("x", 229)
	citer := apitest.CreateReferenceAPIComment(t, handler, issue.Key,
		words+" "+apitest.TestServerURL+"/issues/"+issue.Key+" follows dispatch://CORE/artifact/design-notes")
	quoter := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See dispatch://"+issue.Key+"/comment/"+citer.ID)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+design.ID+"/references", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("get artifact references: status=%d body=%s", response.Code, response.Body.String())
	}
	referencedBy := apitest.DecodeBody[model.ArtifactReferences](t, response).ReferencedBy
	if len(referencedBy) != 1 || referencedBy[0].ID != citer.ID {
		t.Fatalf("referenced by = %#v; want the citing comment alone", referencedBy)
	}
	if got := referencedBy[0].Excerpt; got != words {
		t.Errorf("the citing comment's excerpt through the document's references = %q; want %q, the dashboard URL the cut falls inside left out whole", got, words)
	}
	outgoing := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + quoter.ID}})
	if len(outgoing.Edges) != 1 || outgoing.Edges[0].Node.ID != citer.ID || outgoing.Edges[0].Excerpt == nil {
		t.Fatalf("outgoing edges = %#v; want one mention of the citing comment with an excerpt", outgoing.Edges)
	}
	if got := outgoing.Edges[0].Excerpt.Text; got != words {
		t.Errorf("the citing comment's excerpt through the graph read = %q; want %q", got, words)
	}
}

func TestAReferencesAnswerWithoutTheTreesHeaderIsTheBytesBefore(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "LEGION")
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	legion := apitest.CreateReferenceAPIIssue(t, handler, "LEGION")
	acme := apitest.CreateReferenceAPIIssue(t, handler, "ACME")
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+legion.Key+"/asks", map[string]any{
		"question": "Ship the **reference** graph?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	askRef := "dispatch://" + legion.Key + "/ask/" + apitest.DecodeBody[model.Ask](t, askResponse).ID
	messageResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+acme.Key+"/messages", map[string]any{
		"body": "Decided in " + askRef + ".", "actor": apitest.SessionActor(),
	})
	if messageResponse.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", messageResponse.Code, messageResponse.Body.String())
	}
	messageRef := "dispatch://" + acme.Key + "/message/" + apitest.DecodeBody[model.Message](t, messageResponse).ID

	for _, query := range []url.Values{{"to": {askRef}}, {"from": {messageRef}}} {
		response := apitest.TreesRequest(t, handler, "/api/v1/references?"+query.Encode(), false)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/references?%s: status=%d body=%s", query.Encode(), response.Code, response.Body.String())
		}
		var before struct {
			Node         json.RawMessage   `json:"node"`
			Edges        []model.GraphEdge `json:"edges"`
			UnknownKinds []string          `json:"unknown_kinds,omitempty"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &before); err != nil {
			t.Fatalf("decode GET /api/v1/references?%s: %v", query.Encode(), err)
		}
		if len(before.Edges) != 1 || before.Edges[0].Excerpt == nil {
			t.Fatalf("GET /api/v1/references?%s edges = %#v; want the one mention with its excerpt", query.Encode(), before.Edges)
		}
		var want bytes.Buffer
		if err := json.NewEncoder(&want).Encode(before); err != nil {
			t.Fatalf("encode the answer as it was written before: %v", err)
		}
		if !bytes.Equal(response.Body.Bytes(), want.Bytes()) {
			t.Errorf("GET /api/v1/references?%s without the trees header =\n\t%s\nwant the bytes model.GraphEdge writes\n\t%s",
				query.Encode(), response.Body.String(), want.String())
		}
	}
}

func TestIssueReferencesRejectUnauthenticatedRequest(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, target := range []string{"/api/v1/issues/CORE-1/references", "/api/v1/issues/CORE-1/references?versions=bogus"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"code":"NO_IDENTITY"`) {
			t.Fatalf("unauthenticated %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
	}
}

func TestIssueReferencesRefuseAtTheClosureBound(t *testing.T) {
	t.Parallel()
	trace := &closureReadTrace{}
	fake := clocktest.New(time.Now())
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Clock: fake, Tracer: trace, GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	if response := apitest.IssueReferencesRequest(t, handler, issue.Key, ""); response.Code != http.StatusOK {
		t.Fatalf("references before the lock: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	apitest.HoldLock(t, database, "lock table refs in access exclusive mode")
	acquired := database.Pool.Stat().AcquiredConns()
	held, release := trace.holdBegin(t)
	answered := apitest.StartRead(t, handler, "/api/v1/issues/"+issue.Key+"/references")
	awaitReadHeld(t, held, answered, "the read's transaction to be held before it begins")
	fake.Advance(issues.ReferencesClosureBoundForTest - readBoundLeft)
	release()
	response := testwait.Receive(t, fmt.Sprintf("the answer of references past the bound while refs stays locked, its read bound by a %s statement_timeout", readBoundLeft), answered)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("references past the bound: status=%d body=%s, want 503", response.Code, response.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.ApiErrorBody](t, response); refusal.Code != "REFERENCES_TIMEOUT" || !strings.Contains(refusal.Error, issues.ReferencesClosureBoundForTest.String()) {
		t.Errorf("references past the bound answered %s, want REFERENCES_TIMEOUT naming the %s bound", response.Body.String(), issues.ReferencesClosureBoundForTest)
	}
	requireReadEndedAtItsBudget(t, trace, "references past the bound")
	type freed struct {
		AcquiredConns int32
		LockWaiters   int
	}
	testwait.Until(t, fmt.Sprintf("the read to give its connection back and its backend to stop waiting: the pool's acquired connections down to the %d it held before the request, and no backend of the test's database waiting on a lock", acquired), func() (freed, bool) {
		reading := freed{AcquiredConns: database.Pool.Stat().AcquiredConns(), LockWaiters: apitest.LockWaiters(t, database)}
		return reading, reading.AcquiredConns <= acquired && reading.LockWaiters == 0
	})
}

const readBoundLeft = 200 * time.Millisecond

func awaitReadHeld(t *testing.T, held <-chan struct{}, answered <-chan *httptest.ResponseRecorder, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		select {
		case early := <-answered:
			t.Fatalf("the read answered (status=%d body=%s) before %s", early.Code, early.Body.String(), what)
		default:
		}
		select {
		case <-held:
			return "held", true
		default:
			return "not held", false
		}
	})
}

type closureReadTrace struct {
	mu              sync.Mutex
	conn            *pgx.Conn
	budgets         []string
	rolledBack      bool
	err             error
	hold, beginHold *readHold
}

type readHold struct {
	held, release chan struct{}
	taken         bool
}

func (s *closureReadTrace) holdRead(t *testing.T) (held <-chan struct{}, release func()) {
	hold, held, release := newReadHold(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold = hold
	return held, release
}

func (s *closureReadTrace) holdBegin(t *testing.T) (held <-chan struct{}, release func()) {
	hold, held, release := newReadHold(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beginHold = hold
	return held, release
}

func newReadHold(t *testing.T) (*readHold, <-chan struct{}, func()) {
	hold := &readHold{held: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(hold.release) }) }
	testcleanup.Add(t, release)
	return hold, hold.held, release
}

func (s *closureReadTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	budget := strings.HasPrefix(data.SQL, refs.ClosureTag) && strings.Contains(data.SQL, "set_config('statement_timeout'")
	reading := s.conn != nil && conn == s.conn && !s.rolledBack
	var hold *readHold
	switch {
	case budget && (s.hold != nil || s.beginHold != nil) && (s.conn == nil || reading):
		gave := ""
		if len(data.Args) == 1 {
			gave, _ = data.Args[0].(string)
		}
		s.conn, s.budgets = conn, append(s.budgets, gave)
	case reading && data.SQL == "rollback":
		s.rolledBack = true
	case reading && s.hold != nil && !s.hold.taken:
		hold, s.hold.taken = s.hold, true
	case s.beginHold != nil && !s.beginHold.taken && strings.HasPrefix(data.SQL, "begin") && ctx.Value(apitest.ReadOfTheTest{}) != nil:
		hold, s.beginHold.taken = s.beginHold, true
	}
	s.mu.Unlock()
	if hold != nil {
		close(hold.held)
		select {
		case <-hold.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (s *closureReadTrace) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil || conn != s.conn || s.rolledBack {
		return
	}
	if s.err == nil && data.Err != nil {
		s.err = data.Err
	}
}

type closureReading struct {
	budgets    []string
	rolledBack bool
	err        error
}

func (s *closureReadTrace) Read() closureReading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return closureReading{budgets: slices.Clone(s.budgets), rolledBack: s.rolledBack, err: s.err}
}

func requireReadEndedAtItsBudget(t *testing.T, trace *closureReadTrace, what string) []string {
	t.Helper()
	read := trace.Read()
	switch {
	case len(read.budgets) == 0:
		t.Errorf("%s gave its read no statement_timeout budget on the server's pool (setStatementBudget): the read is not bounded in the database", what)
	case !read.rolledBack:
		t.Errorf("%s never rolled back its read's transaction on the read's connection", what)
	}
	state := store.ReadSQLState(read.err)
	if !state.Is(pgerrcode.QueryCanceled) || !strings.Contains(state.PgError().Message, "statement timeout") {
		t.Errorf("%s ended its read with %v, want Postgres's statement timeout (%s) that its budget sets, not its context", what, read.err, pgerrcode.QueryCanceled)
	}
	return read.budgets
}

func TestIssueReferencesRefuseWhenALaterStatementReachesTheBound(t *testing.T) {
	t.Parallel()
	trace := &closureReadTrace{}
	fake := clocktest.New(time.Now())
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Clock: fake, Tracer: trace, GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	linked := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "CORE", "title": "The issue the comment waits on", "force": true,
	}))
	ask := apitest.CreateReferenceAPIAsk(t, handler, linked.Key, "Is the issue the comment waits on done?")
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, "It waits on dispatch://"+linked.Key+" and dispatch://"+linked.Key+"/ask/"+ask.ID+" here.")
	if response := apitest.IssueReferencesRequest(t, handler, issue.Key, ""); response.Code != http.StatusOK {
		t.Fatalf("references before the lock: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, served)

	apitest.HoldLock(t, database, "lock table events in access exclusive mode")
	acquired := database.Pool.Stat().AcquiredConns()
	held, release := trace.holdRead(t)
	answered := apitest.StartRead(t, handler, "/api/v1/issues/"+issue.Key+"/references")
	awaitReadHeld(t, held, answered, "the read's first statement after its first budget to be held before it is sent")
	fake.Advance(issues.ReferencesClosureBoundForTest - readBoundLeft)
	release()
	response := testwait.Receive(t, "the answer of references with events locked, once a loader's statement reached what was left of the bound", answered)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("references with events locked: status=%d body=%s, want 503", response.Code, response.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.ApiErrorBody](t, response); refusal.Code != "REFERENCES_TIMEOUT" || !strings.Contains(refusal.Error, issues.ReferencesClosureBoundForTest.String()) {
		t.Errorf("references with events locked answered %s, want REFERENCES_TIMEOUT naming the %s bound", response.Body.String(), issues.ReferencesClosureBoundForTest)
	}
	requireReadEndedAtItsBudget(t, trace, "references with events locked")
	testwait.Until(t, fmt.Sprintf("the read to give its connection back: the pool's acquired connections back to the %d it held with events locked", acquired), func() (int32, bool) {
		conns := database.Pool.Stat().AcquiredConns()
		return conns, conns == acquired
	})
}

type recordingTx struct {
	pgx.Tx
	statements []string
}

func (r *recordingTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	r.statements = append(r.statements, sql)
	return r.Tx.Exec(ctx, sql, arguments...)
}

func (r *recordingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.statements = append(r.statements, sql)
	return r.Tx.Query(ctx, sql, args...)
}

func (r *recordingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.statements = append(r.statements, sql)
	return r.Tx.QueryRow(ctx, sql, args...)
}

// If this test fails because it is brittle, delete it.
func TestReferencesBudgetRefusesUnderOneMillisecond(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for attempt := 1; !referencesBudgetCase(t, database); attempt++ {
		if attempt == 5 {
			t.Fatalf("the read of statement_timeout after a budget of 1 ms was cancelled %d times in a row", attempt)
		}
	}
}

func referencesBudgetCase(t *testing.T, database *store.Store) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the budget's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local statement_timeout = '1234ms'"); err != nil {
		t.Fatalf("set the transaction's own statement_timeout: %v", err)
	}
	setting := func() (string, error) {
		var value string
		err := tx.QueryRow(ctx, "select current_setting('statement_timeout')").Scan(&value)
		return value, err
	}

	recorded := &recordingTx{Tx: tx}
	if err := issues.SetStatementBudgetForTest(ctx, recorded, 900*time.Microsecond); !errors.Is(err, issues.ErrClosureBudgetSpentForTest) || !issues.ClosureBoundHitForTest(ctx, err) {
		t.Errorf("with 0.9 ms left the budget answered %v, want the bound's error, %q, which closureBoundHit reads as the bound", err, issues.ErrClosureBudgetSpentForTest)
	}
	if len(recorded.statements) > 0 {
		t.Errorf("with 0.9 ms left the budget sent %q, want no statement", recorded.statements)
	}
	if value, err := setting(); err != nil || value != "1234ms" {
		t.Errorf("statement_timeout after the budget refused 0.9 ms reads %q (%v), want the 1234ms it had", value, err)
	}

	if err := issues.SetStatementBudgetForTest(ctx, tx, time.Millisecond); err != nil {
		t.Fatalf("with 1 ms left the budget answered %v, want the timeout set", err)
	}
	value, err := setting()
	if issues.ClosureBoundHitForTest(ctx, err) {
		return false
	}
	if err != nil || value != "1ms" {
		t.Errorf("statement_timeout after a budget of 1 ms reads %q (%v), want 1ms", value, err)
	}
	return true
}

func fixtureLabel(labels map[string]string, id string) string {
	if label, found := labels[id]; found {
		return label
	}
	return "no node of the fixture"
}

func referenceLinkLine(row model.ReferenceLink, labels map[string]string) string {
	return fmt.Sprintf("%s %s (%s) [%s] via %s %s (%s)", row.Node.Kind, row.Node.ID, fixtureLabel(labels, row.Node.ID),
		strings.Join(row.Kinds, ","), row.Via.Kind, row.Via.ID, fixtureLabel(labels, row.Via.ID))
}

func referenceLinkLines(rows []model.ReferenceLink, labels map[string]string) []string {
	lines := make([]string, len(rows))
	for index, row := range rows {
		lines[index] = referenceLinkLine(row, labels)
	}
	slices.Sort(lines)
	return lines
}

func referenceMemberLines(members []model.ReferenceMember, labels map[string]string) []string {
	lines := make([]string, len(members))
	for index, member := range members {
		lines[index] = fmt.Sprintf("%s (%s) depth %d via %s %s (%s)", member.Artifact.ID, fixtureLabel(labels, member.Artifact.ID),
			member.Depth, member.Via.Kind, member.Via.ID, fixtureLabel(labels, member.Via.ID))
	}
	slices.Sort(lines)
	return lines
}

func shownLines(lines []string) string {
	if len(lines) == 0 {
		return "(none)"
	}
	return strings.Join(lines, "\n\t")
}

func insertRemovedItemBlock(t *testing.T, database *store.Store, kind, id string) {
	t.Helper()
	statements := map[string]string{
		"comment": `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
			values ($1::uuid, 'b9', $2, null, 'paragraph', 'sum', 'A removed block.', 1, now(), now())`,
		"message": `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at, removed_at)
			values ($1::uuid, 'b9', $2, null, 'paragraph', 'sum', 'A removed block.', now(), now(), now())`,
		"ask": `insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
			values ($1::uuid, 'b9', $2, null, 'option', 'sum', 'A removed option.', 1, now(), now())`,
	}
	if _, err := database.Pool.Exec(context.Background(), statements[kind], id, kind+"/"+id+"#b9"); err != nil {
		t.Fatalf("write a removed block of %s %s: %v", kind, id, err)
	}
}

func insertRemovedBlockLink(t *testing.T, database *store.Store, kind, id, toKind, toID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), fmt.Sprintf(`
		insert into %[1]s_block_refs (%[1]s_id, block_id, from_node, to_kind, to_id) values ($1::uuid, 'b9', $2, $3, $4)
	`, kind), id, kind+"/"+id+"#b9", toKind, toID); err != nil {
		t.Fatalf("write a link of the removed block of %s %s: %v", kind, id, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestIssueReferencesLinksListEachNodeOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	createIssue := func(project, title, parent, spec string) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "spec": spec, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, body))
	}
	upload := func(issueKey, name, content string) model.Artifact {
		t.Helper()
		return apitest.UploadDocument(t, handler, "/api/v1/issues/"+issueKey, name, content).Artifact
	}
	message := func(issueKey, body string) model.Message {
		t.Helper()
		return apitest.CreateIssueMessage(t, handler, issueKey, map[string]any{"body": body}, "alice")
	}

	parent := createIssue("CORE", "The parent of the issue whose references are read", "", ":::requirement{#r1}\nThe parent's requirement.\n:::\n")
	design := upload(parent.Key, "design.md", ":::requirement{#r2}\nThe parent's second requirement.\n:::\n")
	issue := createIssue("CORE", "The issue whose references are read", parent.Key, ":::requirement{#r1}\nThe issue's own requirement.\n:::\n")
	issueRef, specRef := "dispatch://"+issue.Key, "dispatch://"+issue.Key+"/spec"
	var specRefKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, issue.PrimaryArtifactID).Scan(&specRefKey); err != nil {
		t.Fatalf("read the ref_key of the issue's spec: %v", err)
	}
	child := createIssue("CORE", "The child of the issue whose references are read", issue.Key, "The child's spec.\n")
	childChecks := upload(child.Key, "checks.md", ":::check{#k1 serves=\""+specRef+"#b-r1\"}\nIt serves the issue's requirement.\n:::\n")

	other := createIssue("OPS", "Another issue the comment links to", "", "Another issue's spec.\n")
	otherRef := "dispatch://" + other.Key
	otherAsk := apitest.CreateReferenceAPIAsk(t, handler, other.Key, "Does another issue's ask settle it?")
	otherComment := apitest.CreateReferenceAPIComment(t, handler, other.Key, "Another issue's comment.")
	otherMessage := message(other.Key, "Another issue's message.")
	second := upload(other.Key, "second.md", ":::requirement{#q1}\nA block of the second document.\n:::\n")
	secondAsk := apitest.CreateReferenceAPIAsk(t, handler, other.Key, "Is this the second ask?")
	secondComment := apitest.CreateReferenceAPIComment(t, handler, other.Key, "The second comment.")
	rested := apitest.CreateReferenceAPIComment(t, handler, other.Key, "The comment the issue's checks rest on.")
	removedTarget := upload(other.Key, "removed-part-target.md", "Only a removed part of the issue's ask links here.\n")

	checks := upload(issue.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+parent.Key+"/spec#b-r1\"}\nIt serves the parent's requirement.\n:::\n\n"+
			":::check{#k2 serves=\"dispatch://"+parent.Key+"/artifact/"+design.Slug+"#b-r2\"}\nIt serves the parent's second requirement.\n:::\n\n"+
			"It rests on "+otherRef+"/comment/"+rested.ID+" here.\n")
	testserver.EditIssueDocument(t, handler, parent.Key, design.Slug, []map[string]any{{"op": "retype", "block": "r2", "type": "callout"}})
	var pointers int
	var targetType string
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from block_refs where artifact_id = $1 and block_id = 'k2' and kind = 'serves' and to_kind = 'block' and to_id = $2),
		       coalesce((select type from document_blocks where node_id = $2), '')
	`, checks.ID, design.RefKey+"#r2").Scan(&pointers, &targetType); err != nil {
		t.Fatalf("read the pointer at the fourth document: %v", err)
	}
	if pointers != 1 || targetType != "callout" {
		t.Fatalf("checks.md's serves pointer at %s#r2 has %d block_refs rows, and its target's block is of type %q; want the row kept and the block a callout, so the pointer is hidden and not dangling",
			design.RefKey, pointers, targetType)
	}

	ask := apitest.CreateReferenceAPIAsk(t, handler, issue.Key, "Which way does the issue go?")
	issueMessage := message(issue.Key, "A message on the issue.")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, strings.Join([]string{
		"It links", otherRef, otherRef + "/ask/" + otherAsk.ID, otherRef + "/comment/" + otherComment.ID,
		otherRef + "/message/" + otherMessage.ID, otherRef + "/spec", otherRef + "/artifact/" + second.Slug + "#b-q1",
		otherRef + "/ask/" + secondAsk.ID + "#b-b1", otherRef + "/comment/" + secondComment.ID + "#b-b1",
		issueRef, specRef, "here.",
	}, " "))
	insertRemovedItemBlock(t, database, "ask", ask.ID)
	insertRemovedBlockLink(t, database, "ask", ask.ID, "artifact", removedTarget.RefKey)
	insertRemovedItemBlock(t, database, "comment", comment.ID)
	insertRemovedItemBlock(t, database, "message", issueMessage.ID)

	citing := createIssue("OPS", "The issue whose content links to the issue whose references are read", "", "The citing issue's spec.\n")
	citesIssue := upload(citing.Key, "cites-the-issue.md", "It cites "+issueRef+" here.\n")
	citesBlock := upload(citing.Key, "cites-a-block.md", "It cites "+specRef+"#b-r1 here.\n")
	citesSpec := apitest.CreateReferenceAPIComment(t, handler, citing.Key, "It cites "+specRef+" here.")
	citesTwo := message(citing.Key, "It cites "+issueRef+"/comment/"+comment.ID+" and "+issueRef+"/ask/"+ask.ID+" here.")
	citesMessage := apitest.CreateReferenceAPIAsk(t, handler, citing.Key, "Does "+issueRef+"/message/"+issueMessage.ID+" settle it?")
	citesPart := apitest.CreateReferenceAPIComment(t, handler, citing.Key, "It cites "+issueRef+"/ask/"+ask.ID+"#b-b2 here.")
	intoRemovedComment := apitest.CreateReferenceAPIComment(t, handler, citing.Key, "It cites "+issueRef+"/comment/"+comment.ID+"#b-b9 here.")
	intoRemovedMessage := message(citing.Key, "It cites "+issueRef+"/message/"+issueMessage.ID+"#b-b9 here.")
	intoRemovedPart := upload(citing.Key, "cites-a-removed-part.md", "It cites "+issueRef+"/ask/"+ask.ID+"#b-b9 here.\n")
	removedSource := apitest.CreateReferenceAPIComment(t, handler, citing.Key, "A comment whose removed block links to the issue's message.")
	insertRemovedItemBlock(t, database, "comment", removedSource.ID)
	insertRemovedBlockLink(t, database, "comment", removedSource.ID, "message", issueMessage.ID)

	labels := map[string]string{
		issue.Key: "the issue", parent.Key: "its parent", child.Key: "its child",
		issue.PrimaryArtifactID: "the issue's spec", specRefKey: "the issue's spec", checks.ID: "the issue's checks",
		ask.ID: "the issue's ask", comment.ID: "the issue's comment", issueMessage.ID: "the issue's message",
		other.Key: "another issue", otherAsk.ID: "its ask", otherComment.ID: "its comment", otherMessage.ID: "its message",
		other.PrimaryArtifactID: "its spec", second.ID: "the second document", secondAsk.ID: "the second ask",
		secondComment.ID: "the second comment", parent.PrimaryArtifactID: "the third document, the parent's spec",
		design.ID: "the fourth document, behind a hidden pointer", rested.ID: "the comment the checks rest on",
		removedTarget.ID: "the target of a removed part's link", childChecks.ID: "the child's checks",
		citesIssue.ID: "a document citing the issue", citesBlock.ID: "a document citing a block of the spec",
		citesSpec.ID: "a comment citing the spec", citesTwo.ID: "a message citing the comment and the ask",
		citesMessage.ID: "an ask citing the message", citesPart.ID: "a comment citing a part of the ask",
		intoRemovedComment.ID: "a comment citing a removed block of the comment",
		intoRemovedMessage.ID: "a message citing a removed block of the message",
		intoRemovedPart.ID:    "a document citing a removed part of the ask",
		removedSource.ID:      "a comment whose removed block cites the message",
	}
	linkRow := func(kind, id string, kinds []string, viaKind, viaID string) model.ReferenceLink {
		return model.ReferenceLink{Node: model.GraphNode{Kind: kind, ID: id}, Kinds: kinds, Via: model.ReferenceVia{Kind: viaKind, ID: viaID}}
	}
	mentions, serves := []string{"mentions"}, []string{"serves"}
	wantLinks := []model.ReferenceLink{
		linkRow("issue", other.Key, mentions, "comment", comment.ID),
		linkRow("ask", otherAsk.ID, mentions, "comment", comment.ID),
		linkRow("comment", otherComment.ID, mentions, "comment", comment.ID),
		linkRow("message", otherMessage.ID, mentions, "comment", comment.ID),
		linkRow("artifact", other.PrimaryArtifactID, mentions, "comment", comment.ID),
		linkRow("artifact", second.ID, mentions, "comment", comment.ID),
		linkRow("ask", secondAsk.ID, mentions, "comment", comment.ID),
		linkRow("comment", secondComment.ID, mentions, "comment", comment.ID),
		linkRow("artifact", parent.PrimaryArtifactID, serves, "artifact", checks.ID),
		linkRow("comment", rested.ID, mentions, "artifact", checks.ID),
	}
	wantLinkedFrom := []model.ReferenceLink{
		linkRow("artifact", citesIssue.ID, mentions, "issue", issue.Key),
		linkRow("artifact", citesBlock.ID, mentions, "artifact", specRefKey),
		linkRow("comment", citesSpec.ID, mentions, "artifact", specRefKey),
		linkRow("message", citesTwo.ID, mentions, "ask", ask.ID),
		linkRow("ask", citesMessage.ID, mentions, "message", issueMessage.ID),
		linkRow("comment", citesPart.ID, mentions, "ask", ask.ID),
		linkRow("artifact", childChecks.ID, serves, "artifact", specRefKey),
	}
	wantMembers := []model.ReferenceMember{
		{Artifact: model.Artifact{ID: other.PrimaryArtifactID}, Depth: 1, Via: model.ReferenceVia{Kind: "comment", ID: comment.ID}},
		{Artifact: model.Artifact{ID: second.ID}, Depth: 1, Via: model.ReferenceVia{Kind: "comment", ID: comment.ID}},
		{Artifact: model.Artifact{ID: parent.PrimaryArtifactID}, Depth: 1, Via: model.ReferenceVia{Kind: "artifact", ID: checks.ID}},
	}
	listedNever := map[[2]string]string{
		{"issue", issue.Key}:                  "the issue itself",
		{"artifact", issue.PrimaryArtifactID}: "the issue's own spec",
		{"artifact", checks.ID}:               "the issue's own checks",
		{"ask", ask.ID}:                       "the issue's own ask",
		{"comment", comment.ID}:               "the issue's own comment",
		{"message", issueMessage.ID}:          "the issue's own message",
		{"issue", parent.Key}:                 "its parent, which only a structural edge joins to it",
		{"issue", child.Key}:                  "its child, which only a structural edge joins to it",
		{"artifact", design.ID}:               "the fourth document, which only a hidden pointer reaches",
		{"artifact", removedTarget.ID}:        "a node only a removed part of the issue's ask links to",
		{"comment", intoRemovedComment.ID}:    "a source whose only link is into a removed block of the issue's comment",
		{"message", intoRemovedMessage.ID}:    "a source whose only link is into a removed block of the issue's message",
		{"artifact", intoRemovedPart.ID}:      "a source whose only link is into a removed part of the issue's ask",
		{"comment", removedSource.ID}:         "a comment whose only link into the issue's content a removed block holds",
	}

	read := func(what string) (*httptest.ResponseRecorder, model.IssueReferences) {
		t.Helper()
		response := apitest.IssueReferencesRequest(t, handler, issue.Key, "")
		if response.Code != http.StatusOK {
			t.Fatalf("references %s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return response, apitest.DecodeBody[model.IssueReferences](t, response)
	}
	first, answer := read("of the fixture")
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(first.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode the answer's fields: %v", err)
	}
	for _, name := range []string{"members", "truncated", "links", "linked_from"} {
		if value, found := fields[name]; !found {
			t.Errorf("the answer has no %s: %s", name, first.Body.String())
		} else if (name == "links" || name == "linked_from") && !bytes.HasPrefix(value, []byte("[")) {
			t.Errorf("the answer's %s is %s, want a list", name, value)
		}
	}
	for _, field := range []struct {
		name       string
		rows, want []model.ReferenceLink
	}{{"links", answer.Links, wantLinks}, {"linked_from", answer.LinkedFrom, wantLinkedFrom}} {
		listed := map[[2]string]bool{}
		for _, row := range field.rows {
			node := [2]string{row.Node.Kind, row.Node.ID}
			if listed[node] {
				t.Errorf("%s lists %s %s (%s) more than once", field.name, node[0], node[1], fixtureLabel(labels, node[1]))
			}
			listed[node] = true
			if why, never := listedNever[node]; never {
				t.Errorf("%s lists %s %s, %s", field.name, node[0], node[1], why)
			}
			if row.Node.Kind == "block" {
				t.Errorf("%s lists the block %s in place of its document or item", field.name, row.Node.ID)
			}
		}
		if got, want := referenceLinkLines(field.rows, labels), referenceLinkLines(field.want, labels); !slices.Equal(got, want) {
			t.Errorf("%s holds\n\t%s\nwant one row for each node at the other end of a link\n\t%s", field.name, shownLines(got), shownLines(want))
		}
	}
	if rows := slices.Concat(answer.Links, answer.LinkedFrom); len(rows) > 0 {
		nodes := make([]string, len(rows))
		for index, row := range rows {
			nodes[index] = row.Node.Ref
		}
		targets, _ := referenceTargets(t, handler, nodes)
		for index, row := range rows {
			if row.Name == "" || row.Name != targets[index].Name {
				t.Errorf("the row of %s %s (%s) is named %q, want the name the graph read gives it, %q",
					row.Node.Kind, row.Node.ID, fixtureLabel(labels, row.Node.ID), row.Name, targets[index].Name)
			}
		}
	}
	if got, want := referenceMemberLines(answer.Members, labels), referenceMemberLines(wantMembers, labels); !slices.Equal(got, want) {
		t.Errorf("members hold\n\t%s\nwant the documents of links, each at depth 1 with its via\n\t%s", shownLines(got), shownLines(want))
	}
	if answer.Truncated {
		t.Error("the answer is truncated; a read of one hop is never cut")
	}

	lastSeq := apitest.IssueLastSeq(t, database, issue.Key)
	later := upload(citing.Key, "links-later.md", "It links "+specRef+" later.\n")
	labels[later.ID] = "a document that links to the spec later"
	linkedLater, afterLink := read("after a later link into the issue's spec")
	if linkedLater.Header().Get("ETag") == first.Header().Get("ETag") {
		t.Errorf("the ETag stayed %s after another document linked to the issue's spec", first.Header().Get("ETag"))
	}
	if seq := apitest.IssueLastSeq(t, database, issue.Key); seq != lastSeq {
		t.Errorf("the later link from another issue's document moved the issue's last_seq from %d to %d", lastSeq, seq)
	}
	if lines, line := referenceLinkLines(afterLink.LinkedFrom, labels), referenceLinkLine(linkRow("artifact", later.ID, mentions, "artifact", specRefKey), labels); !slices.Contains(lines, line) {
		t.Errorf("linked_from after the later link holds\n\t%s\nwant among them\n\t%s", shownLines(lines), line)
	}

	apitest.Succeeded(t, "edit the comment the issue's checks rest on", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+rested.ID, map[string]any{
		"body": "The comment the issue's checks rest on, edited.",
	}, "alice"))
	edited, afterEdit := read("after an edit of the comment the issue's checks link to")
	if edited.Header().Get("ETag") == linkedLater.Header().Get("ETag") {
		t.Errorf("the ETag stayed %s after the comment the issue's checks link to was edited", linkedLater.Header().Get("ETag"))
	}
	if seq := apitest.IssueLastSeq(t, database, issue.Key); seq != lastSeq {
		t.Errorf("the edit of another issue's comment moved the issue's last_seq from %d to %d", lastSeq, seq)
	}
	for _, field := range []struct {
		name          string
		before, after []model.ReferenceLink
	}{{"links", afterLink.Links, afterEdit.Links}, {"linked_from", afterLink.LinkedFrom, afterEdit.LinkedFrom}} {
		if before, after := referenceLinkLines(field.before, labels), referenceLinkLines(field.after, labels); !slices.Equal(before, after) {
			t.Errorf("%s after the comment's edit holds\n\t%s\nwant the rows, kinds and vias it held before\n\t%s", field.name, shownLines(after), shownLines(before))
		}
	}
}

type issueReferencesNameRows struct {
	link, linkedFrom model.ReferenceLink
}

func issueReferencesNameFixture(t *testing.T) (http.Handler, string, issueReferencesNameRows) {
	t.Helper()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	apitest.CreateReferenceAPIProject(t, handler, "SRE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	named := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	other := apitest.CreateReferenceAPIIssue(t, handler, "SRE")
	linkedBody := "Decided in dispatch://" + named.Key + " on **Friday**."
	linked := apitest.CreateReferenceAPIComment(t, handler, other.Key, linkedBody)
	own := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See dispatch://"+other.Key+"/comment/"+linked.ID+" here.")
	citingBody := "dispatch://" + named.Key + " waits on dispatch://" + issue.Key + "."
	citing := apitest.CreateReferenceAPIComment(t, handler, other.Key, citingBody)
	return handler, issue.Key, issueReferencesNameRows{
		link: model.ReferenceLink{
			Node: model.GraphNode{Kind: "comment", ID: linked.ID}, Name: linkedBody,
			Kinds: []string{"mentions"}, Via: model.ReferenceVia{Kind: "comment", ID: own.ID},
		},
		linkedFrom: model.ReferenceLink{
			Node: model.GraphNode{Kind: "comment", ID: citing.ID}, Name: citingBody,
			Kinds: []string{"mentions"}, Via: model.ReferenceVia{Kind: "issue", ID: issue.Key},
		},
	}
}

// If this test fails because it is brittle, delete it.
func TestIssueReferencesRowsCarryTheTreeOfTheirNamesUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, issueKey, want := issueReferencesNameFixture(t)
	target := "/api/v1/issues/" + issueKey + "/references"
	response := apitest.TreesRequest(t, handler, target, true)
	var answer struct {
		Links      []core.ReferenceLinkReadForTest `json:"links"`
		LinkedFrom []core.ReferenceLinkReadForTest `json:"linked_from"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode GET %s with the header: %v", target, err)
	}
	for _, list := range []struct {
		name string
		rows []core.ReferenceLinkReadForTest
		want model.ReferenceLink
	}{{"links", answer.Links, want.link}, {"linked_from", answer.LinkedFrom, want.linkedFrom}} {
		if len(list.rows) != 1 {
			t.Fatalf("%s holds %d rows, want the one comment of the fixture: %s", list.name, len(list.rows), response.Body.String())
		}
		row := list.rows[0]
		if row.Node.Kind != list.want.Node.Kind || row.Node.ID != list.want.Node.ID || row.Name != list.want.Name ||
			!slices.Equal(row.Kinds, list.want.Kinds) || row.Via != list.want.Via {
			t.Fatalf("%s holds %s %s named %q [%s] via %s %s, want %s %s named %q [%s] via %s %s", list.name,
				row.Node.Kind, row.Node.ID, row.Name, strings.Join(row.Kinds, ","), row.Via.Kind, row.Via.ID,
				list.want.Node.Kind, list.want.Node.ID, list.want.Name, strings.Join(list.want.Kinds, ","), list.want.Via.Kind, list.want.Via.ID)
		}
		if row.NameTree == nil {
			t.Fatalf("under the header, the %s row named %q carries no name_tree: %s", list.name, row.Name, response.Body.String())
		}
		got := apitest.SameShape(t, json.RawMessage(row.NameTree))
		wantTree := apitest.SameShape(t, pmdoc.DisplayJSON(row.Name, pmdoc.DisplayLatest))
		if !bytes.Equal(got, wantTree) {
			t.Errorf("the %s row's name_tree is\n\t%s\nwant the tree of its name %q\n\t%s", list.name, got, row.Name, wantTree)
		}
	}
	node, _ := testserver.ReadOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, treePath := range []string{"links.0.name_tree", "linked_from.0.name_tree"} {
		apitest.RequireTreeInAnswerSchema(t, document, "/api/v1/issues/{key}/references", treePath)
	}
}

func TestIssueReferencesAnswerWithoutTheTreesHeaderIsTheBytesBefore(t *testing.T) {
	t.Parallel()
	handler, issueKey, _ := issueReferencesNameFixture(t)
	target := "/api/v1/issues/" + issueKey + "/references"
	response := apitest.TreesRequest(t, handler, target, false)
	var rows struct {
		Links      []map[string]json.RawMessage `json:"links"`
		LinkedFrom []map[string]json.RawMessage `json:"linked_from"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET %s without the header: %v", target, err)
	}
	if len(rows.Links) != 1 || len(rows.LinkedFrom) != 1 {
		t.Fatalf("GET %s without the header holds %d links and %d linked_from, want one of each: %s",
			target, len(rows.Links), len(rows.LinkedFrom), response.Body.String())
	}
	for _, row := range slices.Concat(rows.Links, rows.LinkedFrom) {
		if tree, carried := row["name_tree"]; carried {
			t.Errorf("without the header, the row named %s carries name_tree %s", row["name"], tree)
		}
	}
	var want bytes.Buffer
	if err := json.NewEncoder(&want).Encode(apitest.DecodeBody[model.IssueReferences](t, response)); err != nil {
		t.Fatalf("encode the answer as model.IssueReferences writes it: %v", err)
	}
	if !bytes.Equal(response.Body.Bytes(), want.Bytes()) {
		t.Errorf("GET %s without the trees header =\n\t%s\nwant the bytes model.IssueReferences writes\n\t%s", target, response.Body.String(), want.String())
	}
}

func TestIssueReferencesTreesRequestAndOneWithoutNeverShareAnETag(t *testing.T) {
	t.Parallel()
	handler, issueKey, _ := issueReferencesNameFixture(t)
	target := "/api/v1/issues/" + issueKey + "/references"
	with := apitest.ListETagOf(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true}), "GET "+target+" with trees")
	without := apitest.ListETagOf(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{}), "GET "+target+" without trees")
	if with == without {
		t.Fatalf("GET %s answers one ETag %s for both readings", target, with)
	}
	crossed := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: with})
	if crossed.Code != http.StatusOK {
		t.Errorf("GET %s without trees, holding the trees reading's ETag: status=%d, want 200", target, crossed.Code)
	}
}

func TestReferenceNameReadKeepsTheNodeWithoutEdges(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "NAMES")
	mentioned := apitest.CreateReferenceAPIIssue(t, handler, "NAMES")
	apitest.CreateReferenceAPIProject(t, handler, "CITES")
	source := apitest.CreateReferenceAPIIssue(t, handler, "CITES")
	ref := "dispatch://" + mentioned.Key + "/spec"
	posted := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages",
		map[string]any{"body": "Use the requirements in " + ref, "actor": apitest.SessionActor()})
	if posted.Code != http.StatusCreated {
		t.Fatalf("make backlink: %d %s", posted.Code, posted.Body)
	}
	target := "/api/v1/references?to=" + url.QueryEscape(ref)
	read := func(path string) (json.RawMessage, []json.RawMessage, int) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read reference: %d %s", response.Code, response.Body)
		}
		body := apitest.DecodeBody[struct {
			Node  json.RawMessage   `json:"node"`
			Edges []json.RawMessage `json:"edges"`
		}](t, response)
		return body.Node, body.Edges, response.Body.Len()
	}
	fullNode, fullEdges, fullBytes := read(target)
	if len(fullEdges) != 1 || !strings.Contains(string(fullNode), mentioned.Key) {
		t.Fatalf("control did not read the intended document and its backlink: node=%s edges=%v", fullNode, fullEdges)
	}
	node, edges, size := read(target + "&view=node")
	if !bytes.Equal(node, fullNode) || len(edges) != 0 || size >= fullBytes {
		t.Fatalf("name read got %d edges and %d bytes; want the same node, zero edges and fewer than %d bytes", len(edges), size, fullBytes)
	}
	t.Logf("reference response bytes: full=%d node-only=%d", fullBytes, size)
}

// TestReferenceNodeAnswersTheNodeOfTheNodeOnlyRead: GET /api/v2/reference-node?to= answers, for each
// kind of reference, the bytes that GET /api/v1/references?to=&view=node answers as node, or its
// refusal, to a reader of the private project PRIV and to one who may not read it, with and without
// Dispatch-Trees: 1, and sends no read of the node's edges.
func TestReferenceNodeAnswersTheNodeOfTheNodeOnlyRead(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: counter})
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	apitest.CreateReferenceAPIProject(t, handler, "PRIV")
	issue, block := apitest.CreateShipItSpec(t, handler, "ACME")
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship **it** now."}})
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "It cites `the plan` of dispatch://"+issue.Key)
	ask := apitest.CreateReferenceAPIAsk(t, handler, issue.Key, "Ship dispatch://"+issue.Key+" *today*?")
	message := apitest.DecodeBody[model.Message](t, apitest.Created(t, "a message", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "It is dispatch://" + issue.Key, "actor": apitest.SessionActor()})))
	hidden := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "PRIV", "title": "Private work", "parent": issue.Key}, "alice").Key
	child := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Work under private work", "parent": hidden}, "alice").Key
	hiddenComment := apitest.CreateReferenceAPIComment(t, handler, hidden, "It cites dispatch://"+issue.Key)
	const shared = "c7000003"
	for nth := range 2 {
		apitest.SeedExec(t, database, "a comment whose short id another carries",
			`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			apitest.ChosenID(shared, nth+1), issue.Key, apitest.IdPrefixAuthor, "It shares its prefix.")
	}
	testserver.HideProject(t, database, deps, "PRIV")

	at := "dispatch://" + issue.Key
	const ok, refused, missing, ambiguous = http.StatusOK, http.StatusBadRequest, http.StatusNotFound, http.StatusConflict
	for _, target := range []struct {
		name, ref  string
		alice, bob int
	}{
		{"an issue", at, ok, ok},
		{"an issue, with space around it", " " + at + " ", ok, ok},
		{"an issue under a private one", "dispatch://" + child, ok, ok},
		{"a document", at + "/spec", ok, ok},
		{"a block", block, ok, ok},
		{"a block at version 1", block + "@v1", ok, ok},
		{"a comment", at + "/comment/" + comment.ID, ok, ok},
		{"a block of a comment", at + "/comment/" + comment.ID + "#b-b1", ok, ok},
		{"a comment by its short id", at + "/comment/" + comment.ID[:8], ok, ok},
		{"an ask", at + "/ask/" + ask.ID, ok, ok},
		{"a message", at + "/message/" + message.ID, ok, ok},
		{"a private issue", "dispatch://" + hidden, ok, missing},
		{"a comment of a private issue", "dispatch://" + hidden + "/comment/" + hiddenComment.ID, ok, missing},
		{"an issue nobody holds", "dispatch://ACME-404", missing, missing},
		{"a block the document does not hold", at + "/spec#b-nope", missing, missing},
		{"a short id two comments carry", at + "/comment/" + shared, ambiguous, ambiguous},
		{"no reference", "not a ref", refused, refused},
	} {
		t.Run(target.name, func(t *testing.T) {
			for login, status := range map[string]int{"alice": target.alice, "bob": target.bob} {
				for _, trees := range []bool{false, true} {
					options := apitest.ListReadOptions{Login: login, Trees: trees}
					query := url.Values{"to": {target.ref}}.Encode()
					old := testserver.ListRead(t, handler, "/api/v1/references?view=node&"+query, options)
					got := testserver.ListRead(t, handler, "/api/v2/reference-node?"+query, options)
					if old.Code != status || got.Code != status {
						t.Fatalf("%s, trees %t: status=%d body=%s; the v1 node read %d %s; want %d", login, trees, got.Code, got.Body, old.Code, old.Body, status)
					}
					if status != http.StatusOK {
						oldCode, oldText := testserver.RefusalOf(t, old)
						if code, text := testserver.RefusalOf(t, got); code != oldCode || text != oldText {
							t.Errorf("%s, trees %t: refused %s %q; the v1 node read %s %q", login, trees, code, text, oldCode, oldText)
						}
						continue
					}
					want := apitest.DecodeBody[struct {
						Node json.RawMessage `json:"node"`
					}](t, old).Node
					if body := bytes.TrimSpace(got.Body.Bytes()); !bytes.Equal(body, want) {
						t.Errorf("%s, trees %t: answers\n  %s\nthe v1 node read answers\n  %s", login, trees, body, want)
					}
				}
			}
		})
	}

	edgesRead := func(target string) bool {
		counter.Take()
		if response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Counted: true}); response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body)
		}
		alone, batched := counter.TakeBatched()
		return slices.ContainsFunc(slices.Concat(alone, batched), func(statement string) bool { return strings.Contains(statement, refs.EdgesTag) })
	}
	query := url.Values{"to": {at}}.Encode()
	if !edgesRead("/api/v2/references?" + query) {
		t.Fatal("GET /api/v2/references sent no statement that carries refs.EdgesTag, so the node read below could not show one")
	}
	if edgesRead("/api/v2/reference-node?" + query) {
		t.Error("GET /api/v2/reference-node read the node's edges")
	}
	for _, target := range []string{"/api/v2/reference-node", "/api/v2/reference-node?to=%20"} {
		response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_REFERENCE" {
			t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_REFERENCE", target, response.Code, response.Body)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestReferencesReadBacklinksAcrossProjectsWithProvenance(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateReferenceAPIProject(t, handler, "LEGION")
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	legion := apitest.CreateReferenceAPIIssue(t, handler, "LEGION")
	acme := apitest.CreateReferenceAPIIssue(t, handler, "ACME")
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+legion.Key+"/asks", map[string]any{
		"question": "Ship the reference graph?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, askResponse)
	askRef := "dispatch://" + legion.Key + "/ask/" + ask.ID
	messageResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+acme.Key+"/messages", map[string]any{
		"body": "Decided in " + askRef + ", see also https://example.com/notes", "actor": apitest.SessionActor(),
	})
	if messageResponse.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", messageResponse.Code, messageResponse.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, messageResponse)
	var messageEventID int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where issue_key = $1 and type = 'message.created'
	`, acme.Key).Scan(&messageEventID); err != nil {
		t.Fatalf("read message.created event: %v", err)
	}

	incoming := apitest.GraphEdges(t, handler, url.Values{"to": {askRef}})
	legionKey := legion.Key
	if want := (model.GraphNode{
		Kind: "ask", ID: ask.ID, IssueKey: &legionKey, Project: "LEGION", Ref: askRef,
		MadeBy: []model.Actor{ask.Author}, MadeAt: &ask.CreatedAt, ChangedBy: []model.Actor{ask.Author}, ChangedAt: &ask.CreatedAt,
		Parent: &model.NodeParent{Kind: "issue", ID: legion.Key, Ref: "dispatch://" + legion.Key, NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true})},
		State:  graphstore.StateLive, Visibility: graphstore.VisibilityProject,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: legion.PrimaryArtifactID}),
	}); !reflect.DeepEqual(incoming.Node, want) {
		t.Fatalf("queried node = %#v; want %#v", incoming.Node, want)
	}
	if len(incoming.Edges) != 1 {
		t.Fatalf("incoming edges = %#v; want the ACME message only", incoming.Edges)
	}
	edge := incoming.Edges[0]
	acmeKey := acme.Key
	messageRef := "dispatch://" + acme.Key + "/message/" + message.ID
	wantNode := model.GraphNode{
		Kind: "block", ID: "message/" + message.ID + "#b1", BlockID: "b1", IssueKey: &acmeKey, Project: "ACME", Ref: messageRef + "#b-b1",
		MadeBy: []model.Actor{message.Author}, MadeAt: &message.CreatedAt, ChangedBy: []model.Actor{message.Author}, ChangedAt: &message.CreatedAt,
		Parent: &model.NodeParent{Kind: "message", ID: message.ID, Ref: messageRef,
			NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: acme.PrimaryArtifactID})},
		State: graphstore.StateLive, Visibility: graphstore.VisibilityProject,
	}
	if edge.Kind != "mentions" || edge.Direction != "in" || !reflect.DeepEqual(edge.Node, wantNode) {
		t.Fatalf("backlink edge = %#v; want mentions in from %#v", edge, wantNode)
	}
	if edge.Excerpt == nil || edge.Excerpt.BlockID != "b1" || edge.Excerpt.Text != message.Body {
		t.Fatalf("backlink excerpt = %#v; want the message's one block", edge.Excerpt)
	}
	if edge.SourceSeq == nil || *edge.SourceSeq != messageEventID || !edge.CreatedAt.Equal(message.CreatedAt) {
		t.Fatalf("backlink provenance = seq %v at %v; want event %d at %v", edge.SourceSeq, edge.CreatedAt, messageEventID, message.CreatedAt)
	}

	outgoing := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + acme.Key + "/message/" + message.ID}})
	if len(outgoing.Edges) != 1 || outgoing.Edges[0].Direction != "out" || outgoing.Edges[0].Kind != "mentions" || outgoing.Edges[0].Node.Ref != askRef || outgoing.Edges[0].Node.Kind != "ask" {
		t.Fatalf("outgoing edges = %#v; want one mention of the ask", outgoing.Edges)
	}
	if outgoing.Edges[0].Excerpt == nil || outgoing.Edges[0].Excerpt.Text != ask.Question {
		t.Fatalf("outgoing excerpt = %#v; want the ask question", outgoing.Edges[0].Excerpt)
	}

	if filtered := apitest.GraphEdges(t, handler, url.Values{"to": {askRef}, "kind": {"replies_to,followed_by"}}); len(filtered.Edges) != 0 {
		t.Fatalf("kind filter kept %#v; want no edges", filtered.Edges)
	}
	type knownEdges struct {
		Edges        []model.GraphEdge `json:"edges"`
		UnknownKinds []string          `json:"unknown_kinds"`
	}
	for kinds, wantEdges := range map[string]int{"future": 0, "mentions,future": 1} {
		query := url.Values{"to": {askRef}, "kind": {kinds}}
		response := apitest.GraphRequest(t, handler, query)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/references?%s: status=%d body=%s; want 200", query.Encode(), response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[knownEdges](t, response); len(got.Edges) != wantEdges || !reflect.DeepEqual(got.UnknownKinds, []string{"future"}) {
			t.Fatalf("kind=%s answered %#v; want %d edges and unknown_kinds [future]", kinds, got, wantEdges)
		}
	}
	if response := apitest.GraphRequest(t, handler, url.Values{"to": {askRef}}); strings.Contains(response.Body.String(), "unknown_kinds") {
		t.Fatalf("a read naming no kind answered %s; want no unknown_kinds", response.Body.String())
	}
	apitest.WholeSinceRead(t, "since the introducing event, ?to= "+askRef+", wanting no edges", handler,
		func(bounded http.Handler) model.GraphReferences {
			return apitest.GraphEdges(t, bounded, url.Values{"to": {askRef}, "since": {strconv.FormatInt(messageEventID, 10)}})
		},
		func(read model.GraphReferences) bool { return len(read.Edges) == 0 })
	since := apitest.WholeSinceRead(t, "since the event before the message, ?to= "+askRef+", wanting the message's backlink", handler,
		func(bounded http.Handler) model.GraphReferences {
			return apitest.GraphEdges(t, bounded, url.Values{"to": {askRef}, "since": {strconv.FormatInt(messageEventID-1, 10)}})
		},
		func(read model.GraphReferences) bool { return len(read.Edges) == 1 })
	if since.Edges[0].SourceSeq == nil || *since.Edges[0].SourceSeq != messageEventID {
		t.Fatalf("since the prior event = %#v; want the backlink", since.Edges)
	}

	for name, tc := range map[string]struct {
		query  url.Values
		status int
		code   string
	}{
		"neither to nor from": {url.Values{}, http.StatusBadRequest, "INVALID_REFERENCE"},
		"both to and from":    {url.Values{"to": {askRef}, "from": {askRef}}, http.StatusBadRequest, "INVALID_REFERENCE"},
		"not a reference":     {url.Values{"to": {"LEGION-1 spec"}}, http.StatusBadRequest, "INVALID_REFERENCE"},
		"since not an id":     {url.Values{"to": {askRef}, "since": {"yesterday"}}, http.StatusBadRequest, "INVALID_SINCE"},
		"missing node":        {url.Values{"to": {"dispatch://" + legion.Key + "/ask/00000000-0000-0000-0000-000000000000"}}, http.StatusNotFound, "NOT_FOUND"},
		"missing document":    {url.Values{"from": {"dispatch://LEGION/artifact/ghost"}}, http.StatusNotFound, "NOT_FOUND"},
	} {
		response := apitest.GraphRequest(t, handler, tc.query)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s: status=%d body=%s; want %d %s", name, response.Code, response.Body.String(), tc.status, tc.code)
		}
	}
}

func TestReferencesExcerptsCutNoReferenceInHalf(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "LEGION")
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	legion := apitest.CreateReferenceAPIIssue(t, handler, "LEGION")
	acme := apitest.CreateReferenceAPIIssue(t, handler, "ACME")
	question := strings.Repeat("x", 231)
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+legion.Key+"/asks", map[string]any{
		"question": question + " CORE-1234 or not?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	askRef := "dispatch://" + legion.Key + "/ask/" + apitest.DecodeBody[model.Ask](t, askResponse).ID
	cites := "Decided in " + askRef + " "
	block := cites + strings.Repeat("y", 471-len(cites))
	messageResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+acme.Key+"/messages", map[string]any{
		"body": block + " CORE-1234 follows.", "actor": apitest.SessionActor(),
	})
	if messageResponse.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", messageResponse.Code, messageResponse.Body.String())
	}
	messageRef := "dispatch://" + acme.Key + "/message/" + apitest.DecodeBody[model.Message](t, messageResponse).ID

	outgoing := apitest.GraphEdges(t, handler, url.Values{"from": {messageRef}})
	if len(outgoing.Edges) != 1 || outgoing.Edges[0].Node.Ref != askRef || outgoing.Edges[0].Excerpt == nil {
		t.Fatalf("outgoing edges = %#v; want one mention of the ask with an excerpt", outgoing.Edges)
	}
	if got := outgoing.Edges[0].Excerpt.Text; got != question {
		t.Fatalf("the ask's excerpt = %q; want %q, the key the cut falls inside left out whole", got, question)
	}

	incoming := apitest.GraphEdges(t, handler, url.Values{"to": {askRef}})
	if len(incoming.Edges) != 1 || incoming.Edges[0].Excerpt == nil {
		t.Fatalf("incoming edges = %#v; want the message's block with an excerpt", incoming.Edges)
	}
	if got := incoming.Edges[0].Excerpt.Text; got != block {
		t.Fatalf("the message block's excerpt = %q; want %q, the key the cut falls inside left out whole", got, block)
	}

	design := testserver.CreateProjectDocument(t, handler, "ACME", "Design notes", "# Design\n\n"+block+" CORE-1234 follows.\n")
	mention := documentMention(t, handler, askRef, design.ID, design.RefKey)
	if mention.Excerpt == nil || mention.Excerpt.Text != block {
		t.Fatalf("the document block's excerpt = %#v; want %q, the key the cut falls inside left out whole", mention.Excerpt, block)
	}
}

func TestReferencesKeepTheExcerptOfATextOpeningWithALongURL(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "LEGION")
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	legion := apitest.CreateReferenceAPIIssue(t, handler, "LEGION")
	acme := apitest.CreateReferenceAPIIssue(t, handler, "ACME")
	question := "https://example.com/" + strings.Repeat("x", 300) + " - yes or no?"
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+legion.Key+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	askRef := "dispatch://" + legion.Key + "/ask/" + apitest.DecodeBody[model.Ask](t, askResponse).ID
	messageResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+acme.Key+"/messages", map[string]any{
		"body": "Decided in " + askRef + ".", "actor": apitest.SessionActor(),
	})
	if messageResponse.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", messageResponse.Code, messageResponse.Body.String())
	}
	messageRef := "dispatch://" + acme.Key + "/message/" + apitest.DecodeBody[model.Message](t, messageResponse).ID

	outgoing := apitest.GraphEdges(t, handler, url.Values{"from": {messageRef}})
	if len(outgoing.Edges) != 1 || outgoing.Edges[0].Node.Ref != askRef {
		t.Fatalf("outgoing edges = %#v; want one mention of the ask", outgoing.Edges)
	}
	if excerpt := outgoing.Edges[0].Excerpt; excerpt == nil || excerpt.Text != question[:240] {
		t.Fatalf("the ask's excerpt = %#v; want its first 240 runes, %q", excerpt, question[:240])
	}
}

func cutSinceRead(t *testing.T, fake *clocktest.Fake, handler http.Handler, query url.Values, what string) model.GraphReferences {
	t.Helper()
	return apitest.DecodeBody[model.GraphReferences](t, apitest.CutHorizonRead(t, fake, handler, "/api/v1/references?"+query.Encode(), what))
}

func TestReferencesSinceAnswersAMentionCommittedBeforeTheReadOnAQuietServer(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Clock: clocktest.Held()})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	citingResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": "Rotate the database credentials"}, "alice")
	if citingResponse.Code != http.StatusCreated {
		t.Fatalf("create the citing issue: status=%d body=%s", citingResponse.Code, citingResponse.Body.String())
	}
	citing := apitest.DecodeBody[model.Issue](t, citingResponse)
	targetRef := "dispatch://" + target.Key
	comment := apitest.CreateReferenceAPIComment(t, handler, citing.Key, "Blocked on "+targetRef)

	query := url.Values{"to": {targetRef}, "since": {"0"}}
	apitest.WholeSinceRead(t, "since 0 ?to= "+targetRef+", wanting the mention by comment "+comment.ID, handler,
		func(bounded http.Handler) model.GraphReferences { return apitest.GraphEdges(t, bounded, query) },
		func(read model.GraphReferences) bool {
			return len(read.Edges) == 1 && read.Edges[0].Kind == "mentions" &&
				apitest.BlockOf(read.Edges[0].Node, "comment", comment.ID)
		})

	apitest.CreateReferenceAPIComment(t, handler, citing.Key, "Still waiting on the credentials.")
	newest := apitest.EventHead(t, database)
	rows, _ := apitest.ReadEventLogPage(t, apitest.UnderTheSharedWait(t, "the event log's first page", handler), "")
	if !slices.ContainsFunc(rows, func(row apitest.EventLogRow) bool { return row.ID == newest }) {
		listed := make([]string, len(rows))
		for index, row := range rows {
			listed[index] = fmt.Sprintf("%d %s", row.ID, row.Type)
		}
		t.Fatalf("the event log's first page lists [%s], without event %d, the newest committed before the read: the page waited for a horizon past every event before it, so it owes that one",
			strings.Join(listed, ", "), newest)
	}
}

func mentionOutOfOrder(t *testing.T, handler http.Handler, database *store.Store, broker *events.Broker) (targetRef string, low, high int64, commitLow func()) {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := func(title string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": title}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	target := issue("Ship the widget launch")
	firstIssue := issue("Rotate the database credentials")
	secondIssue := issue("Repaint the office lobby")
	first := apitest.CreateReferenceAPIComment(t, handler, firstIssue.Key, "No reference yet.")
	second := apitest.CreateReferenceAPIComment(t, handler, secondIssue.Key, "No reference yet.")
	targetRef = "dispatch://" + target.Key

	ctx := t.Context()
	mention := func(tx pgx.Tx, issueKey string, comment model.Comment) int64 {
		t.Helper()
		commentID := comment.ID
		found := text.Refs(refs.NewReader(ctx, tx, comment.Author, "comment", commentID, text.Origins{}).Mentions("Now see " + targetRef))
		held, err := refs.HeldTargets(ctx, tx, "comment", commentID)
		if err != nil {
			t.Fatalf("read the references that the comment holds: %v", err)
		}
		replacement, _, err := core.PlanHeldReferencesForTest(ctx, tx, held, "comment", commentID, found, nil)
		if err != nil {
			t.Fatalf("plan comment %s's references: %v", commentID, err)
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			replacement.Queue(b)
			return nil
		}); err != nil {
			t.Fatalf("index comment %s: %v", commentID, err)
		}
		event, err := broker.Append(ctx, tx, model.Event{
			IssueKey: new(issueKey), Type: "comment.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"comment_id": commentID},
		})
		if err != nil {
			t.Fatalf("append comment %s's event: %v", commentID, err)
		}
		if err := refs.Stamp(ctx, tx, "comment", commentID, event.ID); err != nil {
			t.Fatalf("stamp comment %s's mention: %v", commentID, err)
		}
		return event.ID
	}
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lower event's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	low = mention(open, firstIssue.Key, first)
	committed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the higher event's transaction: %v", err)
	}
	defer func() { _ = committed.Rollback(context.Background()) }()
	high = mention(committed, secondIssue.Key, second)
	if err := committed.Commit(ctx); err != nil {
		t.Fatalf("commit the higher event: %v", err)
	}
	if high <= low {
		t.Fatalf("event ids %d (open) and %d (committed) are not out of commit order, so this test proves nothing", low, high)
	}
	return targetRef, low, high, func() {
		t.Helper()
		if err := open.Commit(ctx); err != nil {
			t.Fatalf("commit the lower event: %v", err)
		}
	}
}

func TestReferencesSinceWithholdsEveryMentionAboveAnOpenLowerEvent(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	logged, logger := apitest.ServerLog()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake, Logger: logger})
	targetRef, low, high, commitLow := mentionOutOfOrder(t, handler, database, deps.Events)

	for _, line := range apitest.AccessLines(t, logged) {
		apitest.Carries(t, line, "horizon_wait_ms=0")
	}
	query := url.Values{"to": {targetRef}, "since": {strconv.FormatInt(low-1, 10)}}
	for read := 1; read <= 2; read++ {
		what := fmt.Sprintf("read %d since %d while event %d is open", read, low-1, low)
		before := len(apitest.AccessLines(t, logged))
		if edges := cutSinceRead(t, fake, handler, query, what).Edges; len(edges) != 0 {
			t.Fatalf("%s = %#v; want no mention, not even the committed event %d's", what, edges, high)
		}
		lines := apitest.AccessLines(t, logged)[before:]
		if len(lines) != 1 {
			t.Fatalf("%s wrote %d access-log lines, want 1:\n%s", what, len(lines), strings.Join(lines, "\n"))
		}
		apitest.Carries(t, lines[0], fmt.Sprintf("horizon_wait_ms=%d", core.ReferencesSinceWait.Milliseconds()))
	}

	commitLow()
	read := apitest.WholeSinceRead(t, "since "+strconv.FormatInt(low-1, 10)+" ?to= "+targetRef+", wanting both mentions once the lower event has committed", handler,
		func(bounded http.Handler) model.GraphReferences { return apitest.GraphEdges(t, bounded, query) },
		func(read model.GraphReferences) bool { return len(read.Edges) == 2 })
	var seqs []int64
	for _, edge := range read.Edges {
		if edge.Kind != "mentions" || edge.SourceSeq == nil {
			t.Fatalf("edge %#v; want a mention with its source_seq", edge)
		}
		seqs = append(seqs, *edge.SourceSeq)
	}
	slices.Sort(seqs)
	if !slices.Equal(seqs, []int64{low, high}) {
		t.Fatalf("since %d after both commits answers mentions of events %v; want %d and %d", low-1, seqs, low, high)
	}
}

func TestV2ReferencesAfterAnswersAMentionThatCommitsLateOnceAndInOrder(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	targetRef, low, high, commitLow := mentionOutOfOrder(t, handler, database, deps.Events)

	apitest.RequireLateEventOnceInOrder(t, fake, handler, low, high, commitLow, func(after int64) string {
		return "/api/v2/references?" + url.Values{"to": {targetRef}, "after": {strconv.FormatInt(after, 10)}, "limit": {"1"}}.Encode()
	}, func(response *httptest.ResponseRecorder) []int64 {
		var seqs []int64
		for _, edge := range apitest.DecodeBody[struct{ Items []model.GraphEdge }](t, response).Items {
			if edge.Kind != "mentions" || edge.SourceSeq == nil {
				t.Fatalf("edge %#v; want a mention with its source_seq", edge)
			}
			seqs = append(seqs, *edge.SourceSeq)
		}
		return seqs
	})
}

func TestReferencesIncludeStructuralEdgesAndDocumentBlockExcerpts(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	parent := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	childResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Child work", "parent": parent.Key,
	}, "alice")
	if childResponse.Code != http.StatusCreated {
		t.Fatalf("create child issue: status=%d body=%s", childResponse.Code, childResponse.Body.String())
	}
	child := apitest.DecodeBody[model.Issue](t, childResponse)
	design := testserver.CreateProjectDocument(t, handler, "OPS", "Design notes", "# Design\n\nIntroduction paragraph.\n\nThe plan lives in dispatch://"+parent.Key+" and nowhere else.\n")

	incoming := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + parent.Key}})
	byKind := make(map[string]model.GraphEdge, len(incoming.Edges))
	for _, edge := range incoming.Edges {
		byKind[edge.Kind] = edge
	}
	if len(incoming.Edges) != 3 || len(byKind) != 3 {
		t.Fatalf("issue edges = %#v; want one mention, one child_of, one attached_to", incoming.Edges)
	}
	for index := 1; index < len(incoming.Edges); index++ {
		if incoming.Edges[index].CreatedAt.After(incoming.Edges[index-1].CreatedAt) {
			t.Fatalf("edges are not newest first: %#v", incoming.Edges)
		}
	}
	mention := byKind["mentions"]
	if mention.Node.Kind != "block" || mention.Node.Document != "dispatch://OPS/artifact/design-notes" || mention.Node.Project != "OPS" {
		t.Fatalf("mention node = %#v; want a block of the OPS design document", mention.Node)
	}
	if mention.Excerpt == nil || mention.Excerpt.BlockID == "" || mention.Excerpt.Text != "The plan lives in dispatch://"+parent.Key+" and nowhere else." {
		t.Fatalf("mention excerpt = %#v; want the containing paragraph block with its id", mention.Excerpt)
	}
	if mention.SourceSeq == nil {
		t.Fatalf("document mention has no source_seq: %#v", mention)
	}
	childOf := byKind["child_of"]
	if childOf.Node.Kind != "issue" || childOf.Node.ID != child.Key || childOf.Node.Ref != "dispatch://"+child.Key || childOf.Excerpt == nil || childOf.Excerpt.Text != "Child work" || childOf.SourceSeq != nil {
		t.Fatalf("child_of edge = %#v; want the child issue with its title and no source_seq", childOf)
	}
	attached := byKind["attached_to"]
	if attached.Node.Kind != "artifact" || attached.Node.ID != parent.PrimaryArtifactID || attached.Node.Ref != "dispatch://"+parent.Key+"/spec" || attached.Excerpt == nil || attached.Excerpt.Text != "spec.md" {
		t.Fatalf("attached_to edge = %#v; want the issue's spec", attached)
	}

	outgoing := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://OPS/artifact/design-notes"}})
	if outgoing.Node.Kind != "artifact" || outgoing.Node.ID != design.ID {
		t.Fatalf("document node = %#v; want %s resolved from its ref_key", outgoing.Node, design.ID)
	}
	if len(outgoing.Edges) != 1 || outgoing.Edges[0].Kind != "mentions" || outgoing.Edges[0].Node.Ref != "dispatch://"+parent.Key || outgoing.Edges[0].Excerpt == nil || outgoing.Edges[0].Excerpt.Text != "Reference issue" {
		t.Fatalf("document links = %#v; want one mention of the parent issue with its title", outgoing.Edges)
	}

	spec := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + parent.Key + "/spec"}})
	if len(spec.Edges) != 1 || spec.Edges[0].Kind != "attached_to" || spec.Edges[0].Direction != "out" || spec.Edges[0].Node.Ref != "dispatch://"+parent.Key {
		t.Fatalf("spec links = %#v; want attached_to the issue", spec.Edges)
	}
	specBacklinks := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + parent.Key + "/spec"}})
	if specBacklinks.Node.ID != parent.PrimaryArtifactID || len(specBacklinks.Edges) != 0 {
		t.Fatalf("spec backlinks = %#v; want the spec node with no edges", specBacklinks)
	}
}

// If this test fails because it is brittle, delete it.
func TestReferencesExcerptsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	parent := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	child := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Child **work**", "parent": parent.Key,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create child issue: status=%d body=%s", child.Code, child.Body.String())
	}
	testserver.CreateProjectDocument(t, handler, "OPS", "Design notes", "# Design\n\nThe *plan* lives in dispatch://"+parent.Key+" and nowhere else.\n")

	target := "/api/v1/references?" + url.Values{"to": {"dispatch://" + parent.Key}}.Encode()
	excerpts := func(trees bool) map[string]core.GraphExcerptReadForTest {
		t.Helper()
		var answer struct {
			Edges []struct {
				Kind    string                        `json:"kind"`
				Excerpt *core.GraphExcerptReadForTest `json:"excerpt"`
			} `json:"edges"`
		}
		if err := json.Unmarshal(apitest.TreesRequest(t, handler, target, trees).Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode GET %s (trees=%v): %v", target, trees, err)
		}
		byKind := make(map[string]core.GraphExcerptReadForTest, len(answer.Edges))
		for _, edge := range answer.Edges {
			if edge.Excerpt == nil {
				t.Fatalf("GET %s (trees=%v): the %s edge carries no excerpt", target, trees, edge.Kind)
			}
			byKind[edge.Kind] = *edge.Excerpt
		}
		if len(byKind) != 3 {
			t.Fatalf("GET %s (trees=%v) excerpts = %+v, want a mention, a child_of and an attached_to", target, trees, byKind)
		}
		return byKind
	}

	for kind, excerpt := range excerpts(false) {
		if excerpt.TextTree != nil {
			t.Errorf("without the header, the %s excerpt %q carries a tree %s", kind, excerpt.Text, excerpt.TextTree)
		}
	}
	with := excerpts(true)
	for _, row := range []struct{ name, kind, text string }{
		{"a body's head", "mentions", "The *plan* lives in dispatch://" + parent.Key + " and nowhere else."},
		{"a title", "child_of", "Child **work**"},
		{"a name", "attached_to", "spec.md"},
	} {
		t.Run(row.name, func(t *testing.T) {
			excerpt := with[row.kind]
			if excerpt.Text != row.text {
				t.Fatalf("the %s excerpt = %q, want %q", row.kind, excerpt.Text, row.text)
			}
			want := apitest.SameShape(t, pmdoc.DisplayJSON(excerpt.Text, pmdoc.DisplayLatest))
			if excerpt.TextTree == nil {
				t.Fatalf("under the header, the %s excerpt %q carries no tree", row.kind, excerpt.Text)
			}
			if got := apitest.SameShape(t, json.RawMessage(excerpt.TextTree)); !bytes.Equal(got, want) {
				t.Errorf("the %s excerpt's tree is\n\t%s\nwant the tree of %q\n\t%s", row.kind, got, excerpt.Text, want)
			}
		})
	}
}

func insertUnknownKindEdges(t *testing.T, database *store.Store, edges [][4]string) {
	t.Helper()
	for _, edge := range edges {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4)
		`, edge[0], edge[1], edge[2], edge[3]); err != nil {
			t.Fatalf("insert reference %v: %v", edge, err)
		}
	}
}

func TestReferencesAnswerAroundAnEdgeOfAKindThisBuildCannotAddress(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	comment := apitest.CreateReferenceAPIComment(t, handler, source.Key, "see dispatch://"+target.Key)
	commentRef := "dispatch://" + source.Key + "/comment/" + comment.ID
	insertUnknownKindEdges(t, database, [][4]string{
		{"future", "x#y", "issue", target.Key},
		{"comment", comment.ID, "future", "x#y"},
	})

	incoming := apitest.GraphRequest(t, handler, url.Values{"to": {"dispatch://" + target.Key}})
	if incoming.Code != http.StatusOK {
		t.Errorf("GET references to %s: status=%d body=%s", target.Key, incoming.Code, incoming.Body.String())
	} else {
		edges := apitest.DecodeBody[model.GraphReferences](t, incoming).Edges
		byKind := make(map[string]model.GraphEdge, len(edges))
		for _, edge := range edges {
			byKind[edge.Kind] = edge
		}
		mention, attached := byKind["mentions"], byKind["attached_to"]
		if len(edges) != 2 || !apitest.BlockOf(mention.Node, "comment", comment.ID) || attached.Node.Kind != "artifact" || attached.Node.ID != target.PrimaryArtifactID {
			t.Errorf("backlinks of %s = %#v; want the comment's mention, from its block, and the attached spec, nothing of kind future", target.Key, edges)
		}
	}

	outgoing := apitest.GraphRequest(t, handler, url.Values{"from": {commentRef}})
	if outgoing.Code != http.StatusOK {
		t.Errorf("GET references from %s: status=%d body=%s", commentRef, outgoing.Code, outgoing.Body.String())
	} else {
		edges := apitest.DecodeBody[model.GraphReferences](t, outgoing).Edges
		if len(edges) != 1 || edges[0].Kind != "mentions" || edges[0].Node.Kind != "issue" || edges[0].Node.ID != target.Key {
			t.Errorf("links of %s = %#v; want only the mention of %s, nothing of kind future", commentRef, edges, target.Key)
		}
	}

	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	if count := apitest.DecodeBody[struct {
		ReferencedByCount int `json:"referenced_by_count"`
	}](t, detail).ReferencedByCount; count != 2 {
		t.Errorf("issue %q referenced_by_count = %d; want 2, the edges its panel lists", target.Key, count)
	}
}

func TestArtifactReferencesSkipANodeKindThisBuildCannotAddress(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design\n\nThe plan lives in dispatch://"+issue.Key+" and dispatch://CORE/artifact/missing.\n")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "dispatch://CORE/artifact/design-notes")
	insertUnknownKindEdges(t, database, [][4]string{
		{"artifact", design.ID, "future", "x#y"},
		{"future", "x#y", "artifact", design.RefKey},
	})

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+design.ID+"/references", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("get artifact references: status=%d body=%s", response.Code, response.Body.String())
	}
	value := apitest.DecodeBody[model.ArtifactReferences](t, response)
	if want := []model.OutgoingReference{
		{Kind: "artifact", ToID: "CORE/missing"},
		{Kind: "issue", ToID: issue.Key},
	}; !reflect.DeepEqual(value.Outgoing, want) {
		t.Errorf("outgoing references = %#v; want the unresolved issue and missing document, nothing of kind future", value.Outgoing)
	}
	if len(value.ReferencedBy) != 1 || value.ReferencedBy[0].Kind != "comment" || value.ReferencedBy[0].ID != comment.ID {
		t.Errorf("referenced by = %#v; want only comment %q", value.ReferencedBy, comment.ID)
	}
}

func TestSeededSpecCitationsInMarkdownDelimitersAreDocumentMentions(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "LEGION")
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	sameProject := apitest.CreateReferenceAPIIssue(t, handler, "LEGION")
	otherProject := apitest.CreateReferenceAPIIssue(t, handler, "ACME")
	autolinked := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "LEGION", "title": "Due dates",
		"spec": "Tied to **dispatch://" + sameProject.Key + "** and `dispatch://" + otherProject.Key + "`, " +
			"see <dispatch://" + autolinked.Key + ">.\n",
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue with spec: status=%d body=%s", response.Code, response.Body.String())
	}
	citing := apitest.DecodeBody[model.Issue](t, response)
	specRef := "dispatch://" + citing.Key + "/spec"
	targets := []model.Issue{sameProject, otherProject, autolinked}

	mentioned := map[string]bool{}
	for _, edge := range apitest.GraphEdges(t, handler, url.Values{"from": {specRef}, "kind": {"mentions"}}).Edges {
		mentioned[edge.Node.Ref] = true
	}
	want := map[string]bool{}
	for _, target := range targets {
		want["dispatch://"+target.Key] = true
	}
	if !reflect.DeepEqual(mentioned, want) {
		t.Fatalf("spec mentions = %v; want %v", mentioned, want)
	}
	if fromIssue := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + citing.Key}, "kind": {"mentions"}}); len(fromIssue.Edges) != 0 {
		t.Fatalf("issue node mentions = %#v; want none, the spec document writes them", fromIssue.Edges)
	}
	for _, target := range targets {
		backlinks := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + target.Key}, "kind": {"mentions"}}).Edges
		if len(backlinks) != 1 || backlinks[0].Node.Kind != "block" || backlinks[0].Node.Document != specRef {
			t.Fatalf("%s backlinks = %#v; want one mention from a block of %s", target.Key, backlinks, specRef)
		}
	}
}

func TestCitationsOfAnIDDecodingToNULDoNotFailTheWrite(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	body := "See dispatch://" + target.Key + "/comment/%00, https://dispatch.example/issues/" + target.Key +
		"/comments/%00 and https://dispatch.example/issues/" + target.Key + "/spec?comment=%2500.\n"

	comment := apitest.CreateReferenceAPIComment(t, handler, target.Key, body)
	commentRef := "dispatch://" + target.Key + "/comment/" + comment.ID
	if edges := apitest.GraphEdges(t, handler, url.Values{"from": {commentRef}, "kind": {"mentions"}}).Edges; len(edges) != 0 {
		t.Fatalf("comment mentions = %#v; want none", edges)
	}
	if seeded := apitest.CreateIssueRequest(t, handler, map[string]any{"project": "CORE", "title": "Seeded", "spec": body}); seeded.Code != http.StatusCreated {
		t.Fatalf("create issue whose spec cites a NUL id: status=%d body=%s", seeded.Code, seeded.Body.String())
	}
	plain := apitest.CreateReferenceAPIComment(t, handler, target.Key, "Plain comment.")
	if edit := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+plain.ID, map[string]string{
		"body": body,
	}, "alice"); edit.Code != http.StatusOK {
		t.Fatalf("edit a comment to cite a NUL id: status=%d body=%s", edit.Code, edit.Body.String())
	}
	if _, err := refs.RebuildAll(context.Background(), database.Pool, apitest.TestOrigins); err != nil {
		t.Fatalf("rebuild refs over bodies citing a NUL id: %v", err)
	}
}

type refRow struct {
	FromKind, FromID, ToKind, ToID, Kind string
	SourceSeq                            *int64
	CreatedAt                            string
}

func readRefRows(t *testing.T, database *store.Store) []refRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_kind, from_id, to_kind, to_id, kind, source_seq, created_at::text
		from refs order by from_kind, from_id, to_kind, to_id
	`)
	if err != nil {
		t.Fatalf("read refs: %v", err)
	}
	defer rows.Close()
	var result []refRow
	for rows.Next() {
		var row refRow
		if err := rows.Scan(&row.FromKind, &row.FromID, &row.ToKind, &row.ToID, &row.Kind, &row.SourceSeq, &row.CreatedAt); err != nil {
			t.Fatalf("scan ref: %v", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs: %v", err)
	}
	return result
}

func TestRebuildRefsConvergesOnTheLiveIndex(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	testserver.CreateProjectDocument(t, handler, "OPS", "Diagram", "# Diagram\n")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design\n\nSee dispatch://OPS/artifact/diagram and https://dispatch.example/issues/"+issue.Key+".\n")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "dispatch://CORE/artifact/design-notes and dispatch://"+issue.Key+"/spec")
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Merge dispatch://CORE/artifact/design-notes?", "options": []map[string]string{{"label": "Yes"}},
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Read dispatch://" + issue.Key + "/comment/" + comment.ID, "actor": apitest.SessionActor(),
	}); response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	live := readRefRows(t, database)
	if len(live) != 6 {
		t.Fatalf("live index = %#v; want six edges", live)
	}
	for _, row := range live {
		if row.SourceSeq == nil {
			t.Fatalf("live edge %#v has no source_seq", row)
		}
	}

	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`delete from refs where from_kind = 'comment' and to_kind = 'artifact' and to_id = $1`, []any{issue.Key + "/spec"}},
		{`insert into refs (from_kind, from_id, to_kind, to_id, source_seq) values ('artifact', $1, 'issue', 'ZZZ-9', 1)`, []any{design.ID}},
		{`insert into refs (from_kind, from_id, to_kind, to_id) values ('message', '00000000-0000-0000-0000-000000000000', 'issue', $1)`, []any{issue.Key}},
		{`delete from message_block_state`, nil},
	} {
		if _, err := database.Pool.Exec(context.Background(), statement.sql, statement.args...); err != nil {
			t.Fatalf("doctor refs: %v", err)
		}
	}
	if doctored := readRefRows(t, database); len(doctored) != 7 {
		t.Fatalf("doctored index = %#v; want seven rows", doctored)
	}

	report, err := refs.RebuildAll(context.Background(), database.Pool, apitest.TestOrigins)
	if err != nil {
		t.Fatalf("rebuild refs: %v", err)
	}
	if report != (refs.Rebuild{Documents: 3, Asks: 1, Comments: 1, Messages: 1, Orphans: 1, Edges: 6, BlocksOwed: 3, ItemsOwed: 3}) {
		t.Fatalf("rebuild report = %#v", report)
	}
	var documents, owed int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where b.artifact_id is not null and b.version is null)
		from artifacts a left join document_block_versions b on b.artifact_id = a.id
		where a.kind = 'doc'
	`).Scan(&documents, &owed); err != nil {
		t.Fatalf("read the block index of every document: %v", err)
	}
	if documents != 3 || owed != documents {
		t.Fatalf("after rebuild-refs %d of %d documents are owed a block index, want every one", owed, documents)
	}
	var items, owedItems int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments) + (select count(*) from messages),
		       (select count(*) from comments c join comment_block_state s on s.comment_id = c.id where s.owed_at is not null) +
		       (select count(*) from messages m join message_block_state s on s.message_id = m.id where s.owed_at is not null)
	`).Scan(&items, &owedItems); err != nil {
		t.Fatalf("read the block state of every comment and message: %v", err)
	}
	if items != 2 || owedItems != items {
		t.Fatalf("after rebuild-refs %d of %d comments and messages are owed a block index, want every one", owedItems, items)
	}
	rebuilt := readRefRows(t, database)
	if len(rebuilt) != len(live) {
		t.Fatalf("rebuilt index = %#v; want the live index %#v", rebuilt, live)
	}
	for index, row := range live {
		got := rebuilt[index]
		if got.FromKind != row.FromKind || got.FromID != row.FromID || got.ToKind != row.ToKind || got.ToID != row.ToID || got.Kind != row.Kind {
			t.Fatalf("rebuilt edge %d = %#v; want %#v", index, got, row)
		}
		recreated := row.FromKind == "comment" && row.ToID == issue.Key+"/spec"
		if recreated {
			if got.SourceSeq != nil || got.CreatedAt == row.CreatedAt {
				t.Fatalf("recreated edge %#v kept provenance %#v", got, row)
			}
			continue
		}
		if got.SourceSeq == nil || *got.SourceSeq != *row.SourceSeq || got.CreatedAt != row.CreatedAt {
			t.Fatalf("surviving edge %#v lost provenance %#v", got, row)
		}
	}
	if _, err := refs.RebuildAll(context.Background(), database.Pool, apitest.TestOrigins); err != nil {
		t.Fatalf("second rebuild: %v", err)
	}
	if again := readRefRows(t, database); !reflect.DeepEqual(again, rebuilt) {
		t.Fatalf("second rebuild changed the index: %#v -> %#v", rebuilt, again)
	}
}
