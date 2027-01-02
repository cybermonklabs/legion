//go:build testhooks

package requests_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func requireNoErrorLine(t *testing.T, logged *apitest.LogBuffer) {
	t.Helper()
	if lines := logged.Lines("level=ERROR"); lines != "" {
		t.Errorf("the read deadline wrote ERROR lines:\n%s", lines)
	}
}

func requireStatementGone(t *testing.T, database *store.Store, what, query string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		var left int
		if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&left); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d statements are still in pg_stat_activity a second after the 503", what, left)
		}
		pause := time.NewTimer(20 * time.Millisecond)
		<-pause.C
	}
}

func holdReadLocks(t *testing.T, database *store.Store) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), `lock table issues, comments in access exclusive mode`); err != nil {
		t.Fatalf("lock the issues and comments tables: %v", err)
	}
}

type deadlineStatement struct {
	ctx   context.Context
	pid   uint32
	ended bool
	err   error
}

type deadlineStatements struct {
	mu      sync.Mutex
	started map[*pgx.Conn]*deadlineStatement
	all     []*deadlineStatement
}

func (s *deadlineStatements) start(ctx context.Context, conn *pgx.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	statement := &deadlineStatement{ctx: ctx, pid: conn.PgConn().PID()}
	if s.started == nil {
		s.started = map[*pgx.Conn]*deadlineStatement{}
	}
	s.started[conn] = statement
	s.all = append(s.all, statement)
}

func (s *deadlineStatements) end(conn *pgx.Conn, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if statement := s.started[conn]; statement != nil {
		statement.ended, statement.err = true, err
		delete(s.started, conn)
	}
}

func (s *deadlineStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.start(ctx, conn)
	return ctx
}

func (s *deadlineStatements) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	s.end(conn, data.Err)
}

func (s *deadlineStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	s.start(ctx, conn)
	return ctx
}

func (s *deadlineStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *deadlineStatements) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	s.end(conn, data.Err)
}

func (s *deadlineStatements) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started, s.all = nil, nil
}

func (s *deadlineStatements) cut() []int32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var pids []int32
	for _, statement := range s.all {
		if !errors.Is(context.Cause(statement.ctx), accesslog.ErrReadDeadline) || (statement.ended && statement.err == nil) {
			continue
		}
		pids = append(pids, int32(statement.pid))
	}
	return pids
}

func requireCutStatementsGone(t *testing.T, database *store.Store, what string, statements *deadlineStatements) {
	t.Helper()
	pids := statements.cut()
	if len(pids) == 0 {
		t.Fatalf("%s: the read deadline cut no statement that the request started", what)
	}
	deadline := time.Now().Add(time.Second)
	for {
		var left []string
		rows, err := database.Pool.Query(context.Background(), `select pid::text || ' ' || coalesce(wait_event_type, '') || ': ' || query
			from pg_stat_activity where pid = any($1) and state = 'active'`, pids)
		if err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		for rows.Next() {
			var statement string
			if err := rows.Scan(&statement); err != nil {
				t.Fatalf("read pg_stat_activity: %v", err)
			}
			left = append(left, statement)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: statements that the read deadline cut are still active in pg_stat_activity a second after the 503: %s", what, strings.Join(left, "; "))
		}
		pause := time.NewTimer(20 * time.Millisecond)
		<-pause.C
	}
}

func TestAReadInAStatementPastTheDefaultEndsTheStatementAndAnswersTheReadDeadline(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			logged, logger := apitest.ServerLog()
			_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
			marker := "read-deadline-" + uuid.NewString()
			handler := accesslog.HandlerOn("/sleeps", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := database.Pool.Exec(r.Context(), "select pg_sleep(30) -- "+marker)
				served.WriteHandlerError(w, r, err)
			}), nil, logger, nil)
			server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}, Logger: logger})
			answer := apitest.ReadThroughBoundary(t, server, method, "/sleeps")
			apitest.RequireReadTimeoutAnswer(t, answer, apitest.ApiReadBound, method == http.MethodHead)
			requireStatementGone(t, database, "the pg_sleep", `select count(*) from pg_stat_activity where query like '%' || $1 || '%' and pid <> pg_backend_pid()`, marker)
			apitest.RequireReadDeadlineLine(t, apitest.AccessLineOf(t, logged, method, "/sleeps"))
			requireNoErrorLine(t, logged)
		})
	}
}

func TestARealReadWaitingOnALockEndsAtTheDefault(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	statements := &deadlineStatements{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger, Tracer: statements})
	key := testserver.FileIssue(t, handler)
	asOf := time.Now().UTC().Format(time.RFC3339)
	for _, row := range []struct {
		name, path string
	}{
		{"the v2 references read of an issue", "/api/v2/issues/" + key + "/references"},
		{"the messages read at a past time", "/api/v1/issues/" + key + "/messages?as_of=" + url.QueryEscape(asOf)},
		{"a read of several records", apitest.ReferenceReadsOf("v2", "/api/v1/issues/"+key+"/summary")},
	} {
		t.Run(row.name, func(t *testing.T) {
			holdReadLocks(t, database)
			server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}, Logger: logger})
			statements.reset()
			answer := apitest.ReadThroughBoundary(t, server, http.MethodGet, row.path)
			apitest.RequireReadTimeoutAnswer(t, answer, apitest.ApiReadBound, false)
			requireCutStatementsGone(t, database, row.name, statements)
			path, _, _ := strings.Cut(row.path, "?")
			apitest.RequireReadDeadlineLine(t, apitest.AccessLineOf(t, logged, http.MethodGet, path))
		})
	}
	requireNoErrorLine(t, logged)
}

func TestADocumentSocketWhoseRoomReadTheDefaultEndsWritesNoErrorLine(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	statements := &deadlineStatements{}
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Logger: logger, Tracer: statements})
	server, _ := apitest.AnswerSocketServer(t, rig.Handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}, Logger: logger})
	apitest.LockArtifacts(t, rig.Database)
	path := "/ws/doc/" + rig.Private.Document
	status, heard, code := apitest.DocumentSocketAnswer(t, "ws"+strings.TrimPrefix(server.URL, "http")+path, http.Header{"X-Dispatch-User": {apitest.BrokerTestPerson}})
	if status != http.StatusServiceUnavailable || code != apicode.RequestTimeout.Name() {
		t.Fatalf("a document socket whose room read waits past the default answered %d %s, want 503 %s", status, heard, apicode.RequestTimeout.Name())
	}
	requireCutStatementsGone(t, rig.Database, "the room read", statements)
	apitest.RequireReadDeadlineLine(t, apitest.AccessLineOf(t, logged, http.MethodGet, path))
	requireNoErrorLine(t, logged)
}

func TestAHandlerThatAnswersItsOwnErrorAfterTheDefaultKeepsItsErrorLine(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	handler := accesslog.HandlerOn("/own-error", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pause := time.NewTimer(apitest.ApiReadBound + apitest.ApiReadBound/2)
		<-pause.C
		served.WriteHandlerError(w, r, errors.New("the read's own failure"))
	}), nil, logger, nil)
	server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}, Logger: logger})
	answer := apitest.ReadThroughBoundary(t, server, http.MethodGet, "/own-error")
	if answer.Status != http.StatusServiceUnavailable {
		t.Fatalf("an own error after the default answered %d %q, want the 503", answer.Status, answer.Body)
	}
	apitest.RequireReadDeadlineLine(t, apitest.AccessLineOf(t, logged, http.MethodGet, "/own-error"))
	if lines := logged.Lines("level=ERROR"); !strings.Contains(lines, `msg="dispatch: API handler failed"`) || !strings.Contains(lines, "route=/own-error") {
		t.Errorf("the handler's own error wrote no ERROR line: %s", logged.String())
	}
}

type slowOpenFiles struct {
	*filestest.Memory
	delay time.Duration
	opens atomic.Int32
}

func (f *slowOpenFiles) Get(ctx context.Context, sha string) (*files.Object, error) {
	f.opens.Add(1)
	pause := time.NewTimer(f.delay)
	defer pause.Stop()
	select {
	case <-pause.C:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return f.Memory.Get(ctx, sha)
}

func TestAFileVersionWhoseOpenOutlivesTheDefaultSendsItsFile(t *testing.T) {
	t.Parallel()
	stored := &slowOpenFiles{Memory: filestest.NewMemory()}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: stored})
	issue := testserver.FileIssue(t, handler)
	content := apitest.PngBytes(strings.Repeat("x", 4096))
	upload := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "slow.png"}, "slow.png", "image/png", content, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", upload.Code, upload.Body.String())
	}
	file := apitest.DecodeBody[apitest.Uploaded](t, upload).Artifact
	stored.delay = 2 * apitest.ApiReadBound
	for _, path := range []string{"/api/v1/artifacts/" + file.ID + "/versions/1", "/api/v2/artifacts/" + file.ID + "/versions/1"} {
		server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}})
		before := stored.opens.Load()
		answer := apitest.ReadThroughBoundary(t, server, http.MethodGet, path)
		if answer.Status != http.StatusOK || !bytes.Equal(answer.Body, content) {
			t.Errorf("%s with a %s file-store open answered %d with %d of %d bytes, want the whole file", path, stored.delay, answer.Status, len(answer.Body), len(content))
		}
		if stored.opens.Load() == before {
			t.Errorf("%s never opened the file store, so it does not show the open's bound", path)
		}
	}
}

// A stream that sends nothing for longer than a read may take goes on, and the JSON read of the same
// address ends at that bound.
func TestASilentStreamOutlivesTheBoundThatEndsItsJSONRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	definition, ask := rig.StoppedDefinition(), rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(ask)
	server, _ := apitest.AnswerSocketServer(t, rig.Handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}})
	for _, row := range []struct{ name, path, id, runs, writes, locks string }{
		{"a rewrite", "/api/v2/asks/" + ask + "/rewrite", ask,
			`update ask_rewrites set heartbeat_at = now() + interval '1 hour' where ask_id = $1::uuid`,
			`update ask_rewrites set draft = 'The store' where ask_id = $1::uuid`,
			`lock table asks in access exclusive mode`},
		{"a definition", "/api/v2/definitions/" + definition, definition,
			`update definitions set heartbeat_at = now() + interval '1 hour' where id = $1::uuid`,
			`update definitions set draft = '{"definitions": []}' where id = $1::uuid`,
			`lock table definitions in access exclusive mode`},
	} {
		t.Run(row.name, func(t *testing.T) {
			apitest.SeedExec(t, rig.Database, "the run of "+row.name, row.runs, row.id)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+row.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("Accept", apitest.EventStream)
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			silent := time.NewTimer(2 * apitest.ApiReadBound)
			<-silent.C
			apitest.SeedExec(t, rig.Database, "the draft of "+row.name, row.writes, row.id)
			line, err := bufio.NewReader(response.Body).ReadString('\n')
			_ = response.Body.Close()
			if err != nil || response.StatusCode != http.StatusOK || line != "event: draft\n" {
				t.Fatalf("the stream that was silent for %s answered %d and then sent %q, %v, want 200 and the draft", 2*apitest.ApiReadBound, response.StatusCode, line, err)
			}
			tx, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := tx.Exec(t.Context(), row.locks); err != nil {
				t.Fatal(err)
			}
			apitest.RequireReadTimeoutAnswer(t, apitest.ReadThroughBoundary(t, server, http.MethodGet, row.path), apitest.ApiReadBound, false)
		})
	}
}

func TestAReadMayTakeTwiceItsLongestLoggedTime(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: statements})
	issue := testserver.FileIssue(t, handler)
	upload := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "slow.md"}, "slow.md", "text/markdown", []byte("# Slow\n"), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", upload.Code, upload.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}](t, upload).Artifact
	const versionStatement = "where v.artifact_id = $1::uuid and v.number = $2"
	past := url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, row := range []struct {
		path, statement, holds string
		logged                 time.Duration
	}{
		{"/api/v1/artifacts/" + document.ID + "/versions/1", versionStatement, "# Slow", 36985 * time.Millisecond},
		{"/api/v1/issues/" + issue + "/artifacts/" + document.Slug + "/versions/1", versionStatement, "# Slow", 29345 * time.Millisecond},
		{"/api/v1/artifacts/" + document.ID + "/text?as_of=" + past, "from artifact_versions v where v.artifact_id = $1 and", "# Slow", 26795 * time.Millisecond},
		{"/api/v1/issues/" + issue, "from design_gates where issue = $1", document.ID, 33927 * time.Millisecond},
		{"/api/v1/people/alice/nodes", "select 1 from placed counted", "alice", 27470 * time.Millisecond},
		{"/api/v1/references?to=" + url.QueryEscape("dispatch://"+issue), "from graph_edges g where g.to_kind = ", "", 28787 * time.Millisecond},
		{"/api/v2/artifacts/" + document.ID + "/versions/1", versionStatement, "# Slow", 36985 * time.Millisecond},
		{"/api/v2/artifacts/" + document.ID + "?include=text&as_of=" + past, "from artifact_versions v where v.artifact_id = $1 and", "# Slow", 26795 * time.Millisecond},
		{"/api/v2/artifacts/" + document.ID + "?version=1&include=text", versionStatement, "# Slow", 36985 * time.Millisecond},
		{"/api/v2/artifacts/" + document.ID + "?version=1&include=text&as_of=" + past, versionStatement, "# Slow", 36985 * time.Millisecond},
		{"/api/v2/artifacts/" + document.ID + "?include=blocks&as_of=" + past, "from artifact_versions v where v.artifact_id = $1 and", `"blocks":`, 26795 * time.Millisecond},
		{"/api/v2/issues/" + issue + "?include=design_gates", "from design_gates where issue = $1", document.ID, 33927 * time.Millisecond},
		{"/api/v2/issues?as_of=" + past, "matched) as total, (select count(*) from fetched)", `"items":`, 38 * time.Second},
		{"/api/v2/projects/" + strings.SplitN(issue, "-", 2)[0] + "/issues?as_of=" + past, "matched) as total, (select count(*) from fetched)", `"items":`, 38 * time.Second},
		{"/api/v2/nodes?person=alice", "select 1 from placed counted", `"items":`, 27470 * time.Millisecond},
		{"/api/v2/references?to=" + url.QueryEscape("dispatch://"+issue), "from graph_edges g where g.to_kind = ", "", 28787 * time.Millisecond},
	} {
		request := apitest.NewDispatchRequest(t, http.MethodGet, row.path, nil, "alice")
		response := statements.Read(t, handler, request, map[string]time.Duration{row.statement: 2 * row.logged})
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), row.holds) {
			t.Errorf("GET %s, one statement of which takes %s, answered %d %s, want 200 with %q", row.path, 2*row.logged, response.Code, response.Body.String(), row.holds)
		}
	}
}

// TestAnArtifactReadWithNoVersionAndNoPastContentsEndsAtTheDefault: a longer bound belongs to the
// request that needs it, not to the address.
func TestAnArtifactReadWithNoVersionAndNoPastContentsEndsAtTheDefault(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: statements})
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+testserver.FileIssue(t, handler), "plain.md", "# Plain\n").Artifact.ID
	const bound = 20 * time.Second
	past := url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, query := range []string{"", "?include=text", "?include=blocks", "?include=text,blocks", "?as_of=" + past} {
		read := func(takes time.Duration) *httptest.ResponseRecorder {
			request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/artifacts/"+document+query, nil, "alice")
			return statements.Read(t, handler, request, map[string]time.Duration{"coalesce(artifact_deletions.delete_count, 0)": takes})
		}
		if whole := read(bound - time.Millisecond); whole.Code != http.StatusOK {
			t.Errorf("GET %s, whose row is read right before the %s bound, answered %d %s, want 200", query, bound, whole.Code, whole.Body.String())
		}
		if cut := read(bound); cut.Code != http.StatusServiceUnavailable || !strings.Contains(cut.Body.String(), bound.String()) {
			t.Errorf("GET %s, whose row takes the whole %s bound, answered %d %s, want 503 and the bound's name", query, bound, cut.Code, cut.Body.String())
		}
	}
}

func TestTheV2ReadsThatCompareAnIssuesChecksEndAtTheirOwnBound(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: statements})
	issue := testserver.FileIssue(t, handler)
	const bound = 208 * time.Second
	for _, row := range []struct{ path, statement string }{
		{"/api/v2/issues/" + issue + "/checks", ", issue_repo.own, issue_repo.resolved"},
		{"/api/v2/issues/" + issue + "/close", checkkit.VerificationDocumentQuery},
		{"/api/v2/issues/" + issue + "?include=close", checkkit.VerificationDocumentQuery},
	} {
		requireReadBound(t, handler, statements, issue, row.path, row.statement, bound)
	}
}

func TestAnIssueReadThatComparesNoCheckKeepsItsOwnBound(t *testing.T) {
	t.Parallel()
	statements := &apitest.SlowStatements{Clock: clocktest.New(time.Now())}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: statements})
	issue := testserver.FileIssue(t, handler)
	for _, row := range []struct{ query, statement string }{
		{"?include=collaborators", "select assignee from issues where key = $1"},
		{"?include=coverage", "select coalesce((select a.id::text from artifacts a where a.issue_key = $1 and a.is_primary), '')"},
		{"?include=verification,pull_requests", "select h.repo, h.number, h.state, h.head_sha"},
	} {
		requireReadBound(t, handler, statements, issue, "/api/v2/issues/"+issue+row.query, row.statement, 90*time.Second)
	}
}

func requireReadBound(t *testing.T, handler http.Handler, statements *apitest.SlowStatements, issue, path, statement string, bound time.Duration) {
	t.Helper()
	read := func(takes time.Duration) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice")
		return statements.Read(t, handler, request, map[string]time.Duration{statement: takes})
	}
	if whole := read(bound - time.Millisecond); whole.Code != http.StatusOK || !strings.Contains(whole.Body.String(), issue) {
		t.Errorf("GET %s, one statement of which ends right before the %s bound, answered %d %s, want 200 with the issue", path, bound, whole.Code, whole.Body.String())
	}
	if cut := read(bound); cut.Code != http.StatusServiceUnavailable || !strings.Contains(cut.Body.String(), bound.String()) {
		t.Errorf("GET %s, one statement of which takes the whole %s bound, answered %d %s, want 503 and the bound's name", path, bound, cut.Code, cut.Body.String())
	}
}

func TestEachGETOperationListsTheReadDeadline(t *testing.T) {
	t.Parallel()
	_, document := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	checked := 0
	for path, operations := range document.Paths {
		operation, ok := operations["get"]
		if !ok {
			continue
		}
		checked++
		if status := fmt.Sprint(operation.RefusalCodes[apicode.RequestTimeout.Name()]); status != "503" {
			t.Errorf("GET %s lists %s at %s, want 503", path, apicode.RequestTimeout.Name(), status)
		}
	}
	if checked == 0 {
		t.Fatal("the /api/v2 document has no GET operation")
	}
}
