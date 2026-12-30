//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGithub "github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
	if _, err := tx.Exec(context.Background(), `lock table issues, messages in access exclusive mode`); err != nil {
		t.Fatalf("lock the issues and messages tables: %v", err)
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
		{"the v2 issue read", "/api/v2/issues/" + key},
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

func TestEachDeclaredReadBoundEndsAfterTheBoundItCovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		declared, after time.Duration
	}{
		{"the issue read at a past time", api.IssueReadAtCutReadBoundForTest, api.IssueReadAtCutStatementTimeoutForTest + httpanswer.OwnBoundMargin},
		{"the priority read", api.PriorityReadBoundForTest, api.PriorityReadStatementTimeoutForTest + httpanswer.OwnBoundMargin},
		{"the file-store open", core.FileOpenReadBoundForTest, files.OpenTimeout + httpanswer.OwnBoundMargin},
		{"the forward-merge read", api.ServerForwardMergeBoundForTest(testserver.DirectServer(core.Deps{})), conflicts.ClientTimeout + httpanswer.OwnBoundMargin},
		{"the snippet read", apiMoveGithub.SnippetReadBoundForTest, store.GitHubSnippetReadTimeout + httpanswer.OwnBoundMargin},
		{"the token refresh of a snippet read", apiMoveGithub.SnippetRefreshReadBoundForTest, githuboauth.Timeout + httpanswer.OwnBoundMargin},
		{"the agents' pods read", api.AgentPodsReadBoundForTest, 30*time.Second + httpanswer.OwnBoundMargin},
		{"the issue read", api.IssueReadReadBoundForTest, 2 * 33252 * time.Millisecond},
		{"the issue listing at a past time", api.IssueListingAtCutReadBoundForTest, 2 * 38109 * time.Millisecond},
		{"the comments at a past time", api.CommentsAtCutReadBoundForTest, 2 * 58839 * time.Millisecond},
		{"the check results", api.CheckResultsReadBoundForTest, 2 * 103685 * time.Millisecond},
		{"the references", api.ReferencesReadBoundForTest, 2 * 22161 * time.Millisecond},
		{"the merge bot's shadow", api.MergeBotShadowReadBoundForTest, 2 * 50326 * time.Millisecond},
		{"a document version by id", core.ArtifactVersionReadBoundsForTest["/api/v1/artifacts/{id}/versions/{number}"], 2 * 36985 * time.Millisecond},
		{"an issue's document version", core.ArtifactVersionReadBoundsForTest["/api/v1/issues/{key}/artifacts/{slug}/versions/{number}"], 2 * 29345 * time.Millisecond},
	} {
		if row.declared < row.after {
			t.Errorf("%s declares %s, before %s", row.name, row.declared, row.after)
		}
	}
}

func TestEachGETOperationListsTheReadDeadline(t *testing.T) {
	t.Parallel()
	_, document := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	checked := 0
	for path, operations := range document.Paths {
		operation, ok := operations["get"]
		if !ok || operation.RefusalCodes == nil {
			continue
		}
		checked++
		if status := fmt.Sprint(operation.RefusalCodes[apicode.RequestTimeout.Name()]); status != "503" {
			t.Errorf("GET %s lists %s at %s, want 503", path, apicode.RequestTimeout.Name(), status)
		}
	}
	if checked == 0 {
		t.Fatal("no GET operation lists x-refusal-codes")
	}
}
