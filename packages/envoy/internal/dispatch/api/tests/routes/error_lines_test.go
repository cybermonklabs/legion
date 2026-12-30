//go:build testhooks

package routes_test

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldPipe struct {
	*io.PipeWriter
	held    *atomic.Bool
	entered chan struct{}
}

func (p heldPipe) Write(line []byte) (int, error) {
	if !p.held.Load() {
		return len(line), nil
	}
	select {
	case p.entered <- struct{}{}:
	default:
	}
	return p.PipeWriter.Write(line)
}

func blockableLines(t *testing.T, registry *metrics.Registry, maxLines, maxBytes int) (reader *io.PipeReader, lines *accesslog.Lines, block func()) {
	t.Helper()
	reader, output := io.Pipe()
	held, entered := &atomic.Bool{}, make(chan struct{}, 1)
	lines = accesslog.NewLines(heldPipe{PipeWriter: output, held: held, entered: entered}, registry, maxLines, maxBytes)
	logtest.SetDefault(t, slog.NewTextHandler(heldPipe{PipeWriter: output, held: held}, nil))
	requests := lines.Writer(accesslog.RequestLine)
	t.Cleanup(accesslog.SetOutput(requests))
	t.Cleanup(func() {
		_ = reader.Close()
		lines.Close(time.Second)
	})
	return reader, lines, func() {
		held.Store(true)
		_, _ = io.WriteString(requests, "held\n")
		testwait.Receive(t, "the pipe writer to block", entered)
	}
}

func TestAFullErrorQueueDelaysNeitherFailuresNorHealthyRequests(t *testing.T) {
	registry := metrics.New()
	reader, lines, block := blockableLines(t, registry, 2, 8192)
	block()
	requestWriter, errorWriter := lines.Writer(accesslog.RequestLine), lines.Writer(accesslog.ErrorLine)
	logger := slog.New(slog.NewTextHandler(errorWriter, nil))
	_, _ = io.WriteString(errorWriter, "queued error\n")
	_, _ = io.WriteString(requestWriter, "queued request\n")
	served := api.NewServerForTest(core.ServerFieldsForTest{})
	mux := http.NewServeMux()
	mux.HandleFunc("/failure", func(w http.ResponseWriter, r *http.Request) {
		api.ServerWriteHandlerErrorForTest(served, w, r, errors.New("a handler fixture failed"))
	})
	mux.HandleFunc("/panic-before", func(http.ResponseWriter, *http.Request) { panic("before header") })
	mux.HandleFunc("/panic-after", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "partial\n")
		_ = http.NewResponseController(w).Flush()
		panic("after header")
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.Handle("/metrics", registry.Handler())
	logged := accesslog.Handler("/fixture", mux, nil)
	listener := httptest.NewServer(httpanswer.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logged.ServeHTTP(w, r.WithContext(errorlines.WithLogger(r.Context(), logger)))
	}), httpanswer.Options{Logger: logger, Metrics: registry}))
	defer func() {
		_ = reader.Close()
		listener.Close()
	}()
	client := listener.Client()
	client.Timeout = time.Second
	for _, row := range []struct {
		path    string
		status  int
		aborted bool
	}{{"/failure", 500, false}, {"/panic-before", 500, false}, {"/panic-after", 202, true}, {"/ok", 200, false}} {
		response, err := client.Get(listener.URL + row.path)
		if err != nil {
			t.Fatalf("%s waited for stderr or failed: %v", row.path, err)
		}
		_, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if errors.Is(readErr, context.DeadlineExceeded) {
			t.Fatalf("%s waited for stderr to end its answer: %v", row.path, readErr)
		}
		if response.StatusCode != row.status || (readErr != nil) != row.aborted {
			t.Fatalf("%s status=%d body error=%v, want status %d aborted=%t", row.path, response.StatusCode, readErr, row.status, row.aborted)
		}
	}
	response, err := client.Get(listener.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []string{
		`envoy_dispatch_access_lines_total{kind="error",outcome="dropped"} 3`,
		`envoy_dispatch_access_lines_total{kind="request",outcome="dropped"} 4`,
	} {
		if !strings.Contains(string(text), sample+"\n") {
			t.Errorf("/metrics has no %s:\n%s", sample, text)
		}
	}
	testwait.Until(t, "the metrics request's access line to be counted before reopening output", func() (string, bool) {
		text := string(registry.Text(accesslog.LinesMetric))
		return text, strings.Contains(text, `envoy_dispatch_access_lines_total{kind="request",outcome="dropped"} 5`+"\n")
	})
	scanner := bufio.NewScanner(reader)
	for index, want := range []string{"held", `level=WARN msg="dispatch: access lines dropped" request=5 error=3 search_write=0`, "queued error", "queued request"} {
		if !scanner.Scan() {
			t.Fatalf("output ended before line %d: %v", index, scanner.Err())
		}
		if got := scanner.Text(); !strings.HasSuffix(got, want) {
			t.Fatalf("output line %d=%q, want suffix %q", index, got, want)
		}
	}
}

type uploadTail struct {
	io.ReadCloser
	left  int64
	ended func()
}

func (b *uploadTail) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	if b.left == 0 && b.ended != nil {
		b.ended()
		b.ended = nil
	}
	return n, err
}

func keepSpooledUpload(t *testing.T, spool string) {
	t.Helper()
	spooled, err := filepath.Glob(filepath.Join(spool, "multipart-*"))
	if err != nil || len(spooled) != 1 {
		t.Errorf("the upload's spooled files: %v (%v), want one", spooled, err)
		return
	}
	if err := errors.Join(os.Remove(spooled[0]), os.MkdirAll(filepath.Join(spooled[0], "kept"), 0o700)); err != nil {
		t.Errorf("replace the upload's spooled file: %v", err)
	}
}

func refuseRows(t *testing.T, database *store.Store, event, table, when string) {
	t.Helper()
	for _, statement := range []string{
		fmt.Sprintf(`create function refuse_%[2]s() returns trigger language plpgsql as $$
		begin raise exception '%[2]s refuses the %[1]s'; end $$`, event, table),
		fmt.Sprintf(`create trigger refuse_%[2]s before %[1]s on %[2]s for each row when (%[3]s) execute function refuse_%[2]s()`, event, table, when),
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make %s refuse each %s: %v", table, event, err)
		}
	}
}

func takeAwayAfterStep(t *testing.T, database *store.Store, served *api.ServerForTest, step int, table string) {
	t.Helper()
	*api.ServerStatusChangeAfterStepForTest(served) = func(ctx context.Context, done int) {
		if done != step {
			return
		}
		if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`alter table %[1]s rename to %[1]s_away`, table)); err != nil {
			t.Errorf("take away %s after step %d: %v", table, step, err)
		}
	}
}

func createParentAndChild(t *testing.T, setup http.Handler) {
	t.Helper()
	for _, issue := range []map[string]any{
		{"project": "TEST", "title": "Harvest rota"},
		{"project": "TEST", "title": "Count the empty crates", "parent": "TEST-1"},
	} {
		apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, setup, http.MethodPost, "/api/v1/issues", issue, "alice"))
	}
}

type blockableServer struct {
	mux    *http.ServeMux
	served *api.ServerForTest
	errors *slog.Logger
	reader *io.PipeReader
	block  func()
}

func newBlockableServer(t *testing.T, registry *metrics.Registry, database *store.Store, deps core.Deps) blockableServer {
	t.Helper()
	reader, lines, block := blockableLines(t, registry, 64, 64<<10)
	text := func(kind accesslog.LineKind) *slog.Logger {
		return slog.New(slog.NewTextHandler(lines.Writer(kind), nil))
	}
	opened, err := store.Open(t.Context(), database.Pool.Config().ConnString(), store.WithSearchWriteLog(text(accesslog.SearchWriteLine)))
	if err != nil {
		t.Fatalf("open the server's store on the queued lines: %v", err)
	}
	t.Cleanup(opened.Pool.Close)
	server := blockableServer{mux: http.NewServeMux(), errors: text(accesslog.ErrorLine), reader: reader, block: block}
	t.Cleanup(pmdoc.LogPanicsTo(server.errors))
	deps.Store, deps.Logger, deps.ErrorLines, deps.SearchItemsWorkerRuns = opened, nil, server.errors, true
	server.served = api.RegisterForTest(server.mux, t.Context(), deps)
	*api.ServerDuplicateBoundForTest(server.served) = apitest.NearCopyVerdictBound(t)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, server.served) })
	return server
}

func TestASearchableWriteWaitsForNoStderr(t *testing.T) {
	setup, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	apitest.CreateDuplicateTestProject(t, setup, "TEST")
	registry := metrics.New()
	server := newBlockableServer(t, registry, database, deps)
	server.block()
	listener := httptest.NewServer(server.mux)
	defer func() {
		_ = server.reader.Close()
		listener.Close()
	}()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.URL+"/api/v1/issues",
		strings.NewReader(`{"project":"TEST","title":"Orchard pickers cannot log a crate"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	client := listener.Client()
	client.Timeout = 10 * time.Second
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("the write waited for stderr or failed: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("the write answered %d, want 201", response.StatusCode)
	}

	logged := &logtest.Buffer{}
	go func() { _, _ = io.Copy(logged, server.reader) }()
	written := []string{`kind=issue id=TEST-1`, `kind=document id=[0-9a-f-]{36}`}
	for _, item := range written {
		want := regexp.MustCompile(`^time=\S+ level=INFO msg="` + store.SearchWriteCommittedLine + `" ` + item + ` committed_at=\S+Z$`)
		testwait.Next(t, "the committed write's line of "+item, logged.Stream(), want.MatchString)
	}
	testwait.Until(t, "each line to be counted under its own kind", func() (string, bool) {
		text := string(registry.Text(accesslog.LinesMetric))
		return text, strings.Contains(text, fmt.Sprintf(`envoy_dispatch_access_lines_total{kind="search_write",outcome="written"} %d`+"\n", len(written)))
	})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) and sets the process-wide TMPDIR.
func TestAServerErrorWithASecondFailureWaitsForNoStderr(t *testing.T) {
	const keptUpload = `msg="dispatch: remove a multipart upload's spooled files" error="remove \S+/multipart-\d+: directory not empty"`
	for _, row := range []struct {
		name, method, path, key, invocation string
		body                                string
		fail                                func(t *testing.T, setup http.Handler, database *store.Store, served *api.ServerForTest)
		line                                string
	}{
		{
			name: "request key release", path: "/api/v1/projects", key: "release-fails",
			body: `{"key":"OTHER","name":"Other project"}`,
			fail: func(t *testing.T, _ http.Handler, database *store.Store, _ *api.ServerForTest) {
				refuseRows(t, database, "insert", "projects", "true")
				refuseRows(t, database, "delete", "request_keys", "true")
			},
			line: `msg="dispatch: release a keyed request's key" error=".*request_keys refuses the delete.*"`,
		},
		{
			name: "near-copy check", path: "/api/v1/issues",
			body: `{"project":"TEST","title":"Orchard pickers cannot log a crate"}`,
			fail: func(t *testing.T, _ http.Handler, database *store.Store, _ *api.ServerForTest) {
				if _, err := database.Pool.Exec(t.Context(), `alter table search_word_counts rename to search_word_counts_away`); err != nil {
					t.Fatalf("take away the table the near-copy check reads: %v", err)
				}
				refuseRows(t, database, "insert", "issues", "true")
			},
			line: `msg="dispatch: the near-copy check failed" project=TEST read_ms=\d+ read_stage=terms error="near-copy read, step terms: .*search_word_counts.*"`,
		},
		{
			name: "closed issue's ask sweep", path: "/api/v1/issues/TEST-1/status-change",
			body: `{"status":"done","include_children":true}`,
			fail: func(t *testing.T, setup http.Handler, database *store.Store, served *api.ServerForTest) {
				createParentAndChild(t, setup)
				refuseRows(t, database, "insert", "comments", "new.issue_key = 'TEST-1'")
				takeAwayAfterStep(t, database, served, 1, "asks")
			},
			line: `msg="dispatch: sweep the ask blocks of a closed issue" issue=TEST-1 error="read the issue's asks: .*asks.*"`,
		},
		{
			name: "invocation's step read", method: http.MethodPatch, path: "/api/v2/issues/TEST-1", key: "close-rota", invocation: "harvest",
			body: `{"status":"done","include_children":true}`,
			fail: func(t *testing.T, setup http.Handler, database *store.Store, served *api.ServerForTest) {
				createParentAndChild(t, setup)
				takeAwayAfterStep(t, database, served, 0, "request_invocation_steps")
			},
			line: `msg="dispatch: read durable invocation steps for a refusal" error=".*request_invocation_steps.*"`,
		},
		{
			name: "panic on a document's text", path: "/api/v1/projects/TEST/artifacts",
			body: `{"name":"rota.md","content":"# Rota\n\nThe reader breaks on this line.\n"}`,
			fail: func(t *testing.T, _ http.Handler, _ *store.Store, _ *api.ServerForTest) {
				t.Cleanup(pmdoc.PanicOnTextForTest("The reader breaks on this line."))
			},
			line: `msg="pmdoc: reading markdown panicked" panic="a test panics on the text The reader breaks on this line\." stack=.*recoverPanic.*`,
		},
		{name: "v1 upload cleanup", path: "/api/v1/projects/TEST/artifacts", line: keptUpload},
		{name: "v2 upload cleanup", path: "/api/v2/projects/TEST/artifacts", line: keptUpload},
	} {
		t.Run(row.name, func(t *testing.T) {
			setup, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
			apitest.CreateDuplicateTestProject(t, setup, "TEST")
			registry := metrics.New()
			server := newBlockableServer(t, registry, database, deps)

			var handler http.Handler = server.mux
			var body io.Reader = strings.NewReader(row.body)
			contentType := "application/json"
			if row.fail != nil {
				row.fail(t, setup, database, server.served)
			} else {
				spool := t.TempDir()
				t.Setenv("TMPDIR", spool)
				upload, uploadType, err := apitest.MultipartUpload(map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", make([]byte, 2<<20))
				if err != nil {
					t.Fatal(err)
				}
				body, contentType = upload, uploadType
				handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r.Body = &uploadTail{ReadCloser: r.Body, left: r.ContentLength, ended: func() { keepSpooledUpload(t, spool) }}
					server.mux.ServeHTTP(w, r)
				})
			}
			server.block()
			listener := httptest.NewServer(httpanswer.Wrap(handler, httpanswer.Options{Logger: server.errors, Metrics: registry}))
			defer func() {
				_ = server.reader.Close()
				listener.Close()
			}()
			request, err := http.NewRequestWithContext(t.Context(), cmp.Or(row.method, http.MethodPost), listener.URL+row.path, body)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", contentType)
			request.Header.Set("X-Dispatch-User", "alice")
			if row.key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, row.key)
			}
			if row.invocation != "" {
				request.Header.Set(contracts.DispatchInvocationIDHeader, row.invocation)
				request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
			}
			client := listener.Client()
			client.Timeout = 10 * time.Second
			response, sendErr := client.Do(request)

			logged := &logtest.Buffer{}
			go func() { _, _ = io.Copy(logged, server.reader) }()
			want := regexp.MustCompile(`^time=\S+ level=ERROR ` + row.line + `$`)
			line := testwait.Next(t, "the second failure's ERROR line", logged.Stream(), want.MatchString)
			if sendErr != nil {
				t.Fatalf("the answer waited for stderr to take %s: %v", line, sendErr)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusInternalServerError {
				t.Fatalf("%s answered %d, want 500", row.path, response.StatusCode)
			}
		})
	}
}

func TestHandlerErrorUsesTheRequestLoggerWithoutChangingItsText(t *testing.T) {
	direct, queued := &logtest.Buffer{}, &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(direct, nil))
	logger := slog.New(slog.NewTextHandler(queued, nil))
	served := api.NewServerForTest(core.ServerFieldsForTest{})
	request := httptest.NewRequest(http.MethodGet, "/error", nil)
	request = request.WithContext(errorlines.WithLogger(request.Context(), logger))
	api.ServerWriteHandlerErrorForTest(served, httptest.NewRecorder(), request, fmt.Errorf("fixture: %w", context.DeadlineExceeded))
	if got := queued.String(); !strings.Contains(got, `level=ERROR msg="dispatch: API handler failed" error.sentinel="context deadline exceeded" error.types=`) {
		t.Errorf("the request logger lost the existing ERROR text: %s", got)
	}
	if got := direct.String(); got != "" {
		t.Errorf("the request still wrote directly: %s", got)
	}
}
