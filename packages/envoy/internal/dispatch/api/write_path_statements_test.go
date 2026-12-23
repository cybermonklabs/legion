package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// writePathCount is what one write sent on its request: its round trips, where a query, a copy
// and a whole batch are one each, and its statements, where each statement of a batch is one.
type writePathCount struct {
	roundTrips, statements int
}

// writePathCloseDocuments is how many documents the close-docs-50 row's issue holds.
const writePathCloseDocuments = 50

// writePathRig is a server on a database of its own whose pool, and the cookie lookup's, count
// what each measured request sends (writePathTracer), with a person signed in by a real cookie.
type writePathRig struct {
	database  *store.Store
	handler   http.Handler
	documents *docs.Service
	cookie    *http.Cookie
}

// signedIn serves a setup request as the signed-in person, with the cookie the measured requests
// carry.
func (rig *writePathRig) signedIn() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		r.AddCookie(rig.cookie)
		rig.handler.ServeHTTP(w, r)
	})
}

// createAsSession files an issue of body as the agent session, outside any measured request, and
// answers its key.
func (rig *writePathRig) createAsSession(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	body["force"] = true
	body["actor"] = map[string]any{"kind": "session", "id": session}
	response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", body)
	if response.Code != http.StatusCreated {
		t.Fatalf("create an issue as %s: status=%d body=%s", session, response.Code, response.Body.String())
	}
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
	if key == "" {
		t.Fatalf("the create as %s answered no key: %s", session, response.Body.String())
	}
	return key
}

// measure serves one write as the signed-in person's browser sends it, with its cookie, its login
// header and a request key of its own, and answers what the request sent and its body. It waits
// out the work the server runs past its requests before the write, so none of it runs beside the
// write, and after it, so the next write starts on a quiet database.
func (rig *writePathRig) measure(t *testing.T, name, method, path string, body any, status int) (writePathCount, []byte) {
	t.Helper()
	awaitQuietDatabase(t, rig.database, false)
	request := newDispatchRequest(t, method, path, body, "")
	request.AddCookie(rig.cookie)
	request.Header.Set(contracts.DispatchLoginHeader, signedInLogin)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	trace := &writePathTrace{}
	request = request.WithContext(context.WithValue(t.Context(), writePathTraceKey{}, trace))
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s: status=%d, want %d; body=%s", name, response.Code, status, response.Body.String())
	}
	awaitQuietDatabase(t, rig.database, false)
	if resolves := trace.viewerResolves(); resolves != 1 {
		t.Fatalf("%s: the request resolved its caller's viewer %d times, want the sight gate's once", name, resolves)
	}
	return trace.count(), response.Body.Bytes()
}

type writePathTraceKey struct{}

// writePathTrace is what one measured request sent on its own context: the round trips and
// statements it counts, and apart from them each resolve of the caller's viewer sent as a query of
// its own outside a transaction (isViewerResolve), the gate's. A resolve inside a transaction is a
// snapshot's read (snapshotViewerOf) and counts as any other statement. A resolve in a batch counts
// both ways, and fails the measure anyway.
type writePathTrace struct {
	mu       sync.Mutex
	counted  writePathCount
	resolves int
}

// sent records one round trip that carried statements statements, resolves of them the viewer's.
func (trace *writePathTrace) sent(statements, resolves int) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.counted.roundTrips++
	trace.counted.statements += statements
	trace.resolves += resolves
}

// resolved records one resolve of the caller's viewer sent as a query of its own.
func (trace *writePathTrace) resolved() {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.resolves++
}

func (trace *writePathTrace) count() writePathCount {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.counted
}

func (trace *writePathTrace) viewerResolves() int {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.resolves
}

// writePathTracer records each query, copy and batch of a measured request that the access log
// counts: one sent on a context that carries the request's timing (accesslog.TimingOf), which
// work the request detaches (detachedFrom) does not carry.
type writePathTracer struct{}

func writePathTraceOf(ctx context.Context) *writePathTrace {
	trace, _ := ctx.Value(writePathTraceKey{}).(*writePathTrace)
	if trace == nil || accesslog.TimingOf(ctx) == nil {
		return nil
	}
	return trace
}

func (writePathTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if trace := writePathTraceOf(ctx); trace != nil {
		// pgx's status of the connection is the one its last statement left: 'I' outside a
		// transaction, so a resolve on any other is the read a snapshot makes in its own.
		if isViewerResolve(data.SQL) && (conn == nil || conn.PgConn().TxStatus() == 'I') {
			trace.resolved()
		} else {
			trace.sent(1, 0)
		}
	}
	return ctx
}

func (writePathTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (writePathTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if trace := writePathTraceOf(ctx); trace != nil {
		resolves := 0
		for _, queued := range data.Batch.QueuedQueries {
			if isViewerResolve(queued.SQL) {
				resolves++
			}
		}
		trace.sent(len(data.Batch.QueuedQueries), resolves)
	}
	return ctx
}

func (writePathTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (writePathTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (writePathTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	if trace := writePathTraceOf(ctx); trace != nil {
		trace.sent(1, 0)
	}
	return ctx
}

func (writePathTracer) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}
