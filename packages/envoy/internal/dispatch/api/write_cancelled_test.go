package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// acquireWatch counts the acquires of a pool that have begun and not yet ended
// (pgxpool.AcquireTracer, which pgxpool reads off the connection tracer), so a test can wait
// until a request is inside the pool's queue rather than sleep for a guess. pgx takes the same
// tracer for statements, where this one counts nothing.
type acquireWatch struct{ started, ended atomic.Int64 }

func (w *acquireWatch) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	w.started.Add(1)
	return ctx
}

func (w *acquireWatch) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
	w.ended.Add(1)
}

func (w *acquireWatch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (w *acquireWatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// queued is how many acquires of the pool have not been answered yet.
func (w *acquireWatch) queued() int64 { return w.started.Load() - w.ended.Load() }

// seedCancelledWriteIssue creates the project and the issue whose spec the writes below edit,
// and answers the issue's key and the id of its spec, with every write those requests left
// running waited out, so a fingerprint taken next reads a database at rest.
func seedCancelledWriteIssue(t *testing.T, handler http.Handler, served *server) (issueKey, artifactID string) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue", "spec": "before",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	awaitBackgroundWrites(t, served)
	return issue.Key, issue.PrimaryArtifactID
}

// editRequest is the one edit of artifactID these tests send, ready to be served on a context of
// the caller's own: `before` replaced with `after`, as `dispatch doc-edit` sends it.
func editRequest(t *testing.T, artifactID string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	})
	if err != nil {
		t.Fatalf("encode the edit: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	return request
}

// editRoute is the route editRequest is sent to.
const editRoute = "POST /api/v1/artifacts/{id}/edits"

// routeServed is a mux serving served's route named route ("<method> <pattern>") alone, its
// handler wrapped by wrap, so a test serves the route on a request context it marks itself where
// routeContext would mark it begun now (markedSince).
func routeServed(t *testing.T, served *server, route string, wrap func(http.HandlerFunc) http.HandlerFunc) *http.ServeMux {
	t.Helper()
	return serveRouteAlone(t, served, route, func(row apiRoute) http.HandlerFunc { return wrap(row.Handler) })
}

// keyedRouteServed is routeServed with the route's handler behind the keyed layer, as
// routeHandler mounts it (keyedWrites), inside wrap: a request that carries an Idempotency-Key is
// judged by its key, and its run keeps the mark wrap puts on its context.
func keyedRouteServed(t *testing.T, served *server, route string, wrap func(http.HandlerFunc) http.HandlerFunc) *http.ServeMux {
	t.Helper()
	return serveRouteAlone(t, served, route, func(row apiRoute) http.HandlerFunc {
		return wrap(served.keyedWrites(row, row.Handler))
	})
}

// serveRouteAlone is a mux serving served's route named route alone, through the handler mount
// builds from its row.
func serveRouteAlone(t *testing.T, served *server, route string, mount func(apiRoute) http.HandlerFunc) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	mounted := false
	for _, row := range served.routes() {
		if row.Method+" "+row.Pattern == route {
			mounted = true
			mux.HandleFunc(route, mount(row))
		}
	}
	if !mounted {
		t.Fatalf("the server serves no %s", route)
	}
	return mux
}

// markedSince is a wrap of routeServed: the route's handler inside compressAnswers, on the
// request's context with its transaction tracking and marked as a caller's request begun ago
// (docs.CallerRequestSinceForTest), where routeContext would mark it begun now. A test takes a
// request to or near its write-request bound by that mark rather than by the clock.
func markedSince(ago time.Duration) func(http.HandlerFunc) http.HandlerFunc {
	return func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			marked := docs.CallerRequestSinceForTest(poolguard.WithTransactionTracking(r.Context()), ago)
			compressAnswers(handler)(w, r.WithContext(marked))
		}
	}
}

// serveWhileCancelled serves request on a context the caller ends: it starts the request, waits
// for waiting to report it held up, ends its context - which is what net/http does to a request
// whose client closed its connection, and the `dispatch` command closes its own at the
// 60-second deadline it gives every call (packages/envoy-client's DISPATCH_TOOL_DEADLINE_MS,
// whose AbortSignal aborts the fetch) - and answers what the server wrote.
func serveWhileCancelled(t *testing.T, handler http.Handler, request *http.Request, waiting func()) *httptest.ResponseRecorder {
	t.Helper()
	ended, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request.WithContext(ended))
		responses <- recorder
	}()
	waiting()
	endRequest()
	return awaitResponse(t, responses)
}

// requireDocServiceUnavailable fails unless the answer is the busy refusal whose contract is
// that the caller repeats the same call.
func requireDocServiceUnavailable(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	code := apicode.DocServiceUnavailable.V1Name()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("%s answered status=%d body=%s, want %d %s",
			what, response.Code, response.Body.String(), http.StatusServiceUnavailable, code)
	}
}

// requireEditedOnce fails unless artifactID's text holds what one application of the edit above
// leaves: the word it wrote and not the word it replaced.
func requireEditedOnce(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), "after") || strings.Contains(text.Body.String(), "before") {
		t.Fatalf("the document reads status=%d body=%s, want the edit applied exactly once", text.Code, text.Body.String())
	}
}

// requireRetryEditsOnce repeats the refused call, as the busy refusal's contract says its caller
// may, and fails unless the retry is answered 200 and the edit then stands applied exactly once
// (requireEditedOnce).
func requireRetryEditsOnce(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	}, "alice")
	if retry.Code != http.StatusOK {
		t.Fatalf("the retry answered status=%d body=%s, want %d", retry.Code, retry.Body.String(), http.StatusOK)
	}
	requireEditedOnce(t, handler, artifactID)
}

// A write whose request ends while it waits for one of the shared pool's connections is answered
// 503 DOC_SERVICE_UNAVAILABLE - the busy refusal whose contract is that the caller repeats the
// same call - and not the 500 that tells a caller the server faulted. The request's own end is
// not a fault of the server's, and the write never ran: it never held a connection, so it never
// opened a transaction, and the database is exactly as it was.
//
// A burst of concurrent API writes to large documents meets this wherever a request waits: 247 of
// 320 writes of one drive were answered 500, with `begin transaction: context canceled`, bare
// `context canceled` and `begin document load`, each write under the 60 seconds the `dispatch`
// command gives a call.
func TestAWriteWhoseRequestEndsWhileItWaitsForAConnectionIsDocServiceUnavailable(t *testing.T) {
	t.Parallel()
	watch := &acquireWatch{}
	// One connection for the whole server, so a request that needs the database while another
	// transaction holds it waits in the pool's queue, as a write of a burst waits for the shared
	// pool (store.sharedPoolSize).
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = watch
	})
	// The settlement of the document the seed writes would queue for that one connection under
	// the transaction held below, so it is put beyond the test's end.
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour})
	_, artifactID := seedCancelledWriteIssue(t, handler, served)
	before := databaseFingerprint(t, database)

	held, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("hold the pool's one connection: %v", err)
	}
	defer held.Rollback(context.Background())
	queued := watch.queued()
	cancelledAcquires := database.Pool.Stat().CanceledAcquireCount()

	response := serveWhileCancelled(t, handler, editRequest(t, artifactID), func() {
		testwait.Until(t, "the write to queue for the pool's one connection (the acquires waiting)", func() (int64, bool) {
			waiting := watch.queued()
			return waiting, waiting > queued
		})
	})
	requireDocServiceUnavailable(t, "a write whose request ended while it waited for a connection", response)
	if database.Pool.Stat().CanceledAcquireCount() == cancelledAcquires {
		t.Fatal("no acquire of the pool ended with the request, so the write did not wait for a connection")
	}
	if err := held.Rollback(context.Background()); err != nil {
		t.Fatalf("release the pool's one connection: %v", err)
	}
	assertUnchanged(t, "a write whose request ended while it waited for a connection", before, databaseFingerprint(t, database))

	// The caller repeats the call, as the refusal's contract says it may, and the edit applies.
	requireRetryEditsOnce(t, handler, artifactID)
}

// The same refusal for a write whose request ends inside its own transaction, waiting for the
// owner's row: every API write to a document takes that row so the owner cannot close under it,
// and a burst of writes to one owner's documents queues on it. The transaction the write had
// opened rolls back with the request - it commits on that request's context - so the document
// holds no new version and the stored history no new update, and the caller's retry applies the
// edit exactly once.
func TestAWriteWhoseRequestEndsWhileItWaitsForTheOwnersRowIsDocServiceUnavailable(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issueKey, artifactID := seedCancelledWriteIssue(t, handler, served)
	before := databaseFingerprint(t, database)

	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction holding the owner's row: %v", err)
	}
	defer holder.Rollback(context.Background())
	var held string
	if err := holder.QueryRow(context.Background(),
		`select key from issues where key = $1 for update`, issueKey).Scan(&held); err != nil {
		t.Fatalf("hold the owner's row: %v", err)
	}

	response := serveWhileCancelled(t, handler, editRequest(t, artifactID), func() {
		waitForDatabaseLocks(t, holder, 1)
	})
	requireDocServiceUnavailable(t, "a write whose request ended while it waited for the owner's row", response)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the owner's row: %v", err)
	}
	assertUnchanged(t, "a write whose request ended while it waited for the owner's row", before, databaseFingerprint(t, database))

	requireRetryEditsOnce(t, handler, artifactID)
}

// The same refusal for a write the server's own bound ends while its request is still live: the
// store puts docs.WriteRequestBound on the owner locks a caller's write waits for and Join on its
// document operations, each from its request's start, and a write that bound ends is answered 503
// DOC_SERVICE_UNAVAILABLE as one its request's end cuts short is. A request that has spent the
// whole bound meets it at the first of those, the issue's owner lock, before Join. The error the
// bound leaves carries context.DeadlineExceeded and nothing that says whose deadline it was, as a
// bound a handler puts on one of its own waits would leave, which stays a 500; what makes this one
// the call's is the bound passed on the call the request runs on
// (docs.WriteRequestBoundPassed, endedWithACancelledContext). The refusal writes one WARN line
// naming that bound, since nothing else an operator reads tells it from a failed room: its
// request line reads 503 as the room's does.
//
// The request is taken past the bound by its mark rather than by the clock, as the write-bound
// tests take theirs (docs.CallerRequestSinceForTest): the edit route's handler runs inside
// compressAnswers, on the request's context marked as begun docs.WriteRequestBound ago where
// routeContext would mark it begun now.
func TestAWriteTheWholeWriteBoundEndsWhileItsRequestIsLiveIsDocServiceUnavailable(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	_, artifactID := seedCancelledWriteIssue(t, handler, served)
	before := databaseFingerprint(t, database)

	pastTheBound := routeServed(t, served, editRoute, markedSince(docs.WriteRequestBound))
	logged := captureLog(t)
	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	response := httptest.NewRecorder()
	pastTheBound.ServeHTTP(response, editRequest(t, artifactID).WithContext(request))
	requireDocServiceUnavailable(t, "a write whose request had spent the whole-write bound", response)
	if warned := boundEndedLines(logged); len(warned) != 1 || !strings.Contains(warned[0], fmt.Sprintf(" bound=%q", callWriteBound)) {
		t.Fatalf("logged %q for a write the whole-write bound ended, want one WARN line naming %q", warned, callWriteBound)
	}
	assertUnchanged(t, "a write whose request had spent the whole-write bound", before, databaseFingerprint(t, database))

	requireRetryEditsOnce(t, handler, artifactID)
}

// The same refusal, at the same bound, for a write that waits on its owner's lock before its
// document work: the issue's owner lock, which every edit takes before it joins the document
// service (requireOpenOwnerStatus, store.LockOwnerAndRead), held here by another writer of the
// issue. The store waits for a caller's read-phase owner locks no later than its write-request
// bound, from the same start as the bound Join puts on its document work
// (store.WithCallerWriteDeadline, which docs.CallerRequestSinceForTest marks as
// docs.WithCallerRequest does), so the edit is answered when that bound passes, not when the other
// writer lets the lock go. Its transaction, which had written nothing that took effect, rolls
// back, and the caller's retry applies the edit exactly once.
//
// The proof is the order of events and not how long the answer took: the answer comes while the
// lock is still held, which a wait that ended with the lock alone could not give. The request is
// marked as begun the bound less a few seconds ago, so it queues on the lock with that much of the
// bound still ahead; its answer comes no earlier than the bound, a lower bound alone. It runs
// beside the package's other tests: it reads no line of the shared logger, and load moves its
// answer later, which a lower bound allows, as long as the edit still reaches the lock in the time
// left of the bound when it is marked (left, below); an edit that reaches the lock after that is
// answered before it waits, and the test fails.
func TestAWriteThatWaitsOnItsOwnersLockIsAnsweredAtTheWriteRequestBound(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issueKey, artifactID := seedCancelledWriteIssue(t, handler, served)
	before := databaseFingerprint(t, database)

	// The edit route's handler inside compressAnswers, on the request's context as the test marks
	// it, where routeContext would mark it begun now.
	edits := routeServed(t, served, editRoute, compressAnswers)

	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction holding the issue's owner lock: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), holder, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	// What is left of the bound when the request is marked: time for the edit to reach the lock
	// and queue on it on a runner the package's parallel tests load, which the test then waits out.
	const left = 5 * time.Second
	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	marking := time.Now()
	marked := docs.CallerRequestSinceForTest(poolguard.WithTransactionTracking(request), docs.WriteRequestBound-left)
	edit := editRequest(t, artifactID).WithContext(marked)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		edits.ServeHTTP(recorder, edit)
		responses <- recorder
	}()
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the edit", responses); answered {
		t.Fatalf("the edit was answered %d %s before it waited on the issue's owner lock", early.Code, early.Body.String())
	}
	response := testwait.Receive(t, "the edit's answer while the issue's owner lock is still held", responses)
	since := time.Since(marking)

	requireDocServiceUnavailable(t, "a write that waited on its owner's lock past its write-request bound", response)
	if since < left {
		t.Fatalf("the edit was answered %s after its request was marked, before the %s of its write-request bound left then: something other than that bound ended its wait", since, left)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of the issue's owner lock: %v", err)
	}
	assertUnchanged(t, "a write that waited on its owner's lock past its write-request bound", before, databaseFingerprint(t, database))

	requireRetryEditsOnce(t, handler, artifactID)
}
