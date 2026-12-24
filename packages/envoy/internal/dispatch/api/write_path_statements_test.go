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

type writePathCount struct {
	roundTrips, statements int
}

const writePathCloseDocuments = 50

type writePathRig struct {
	database  *store.Store
	handler   http.Handler
	documents *docs.Service
	cookie    *http.Cookie
}

func (rig *writePathRig) signedIn() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		r.AddCookie(rig.cookie)
		rig.handler.ServeHTTP(w, r)
	})
}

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

type writePathTrace struct {
	mu       sync.Mutex
	counted  writePathCount
	resolves int
}

func (trace *writePathTrace) sent(statements, resolves int) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.counted.roundTrips++
	trace.counted.statements += statements
	trace.resolves += resolves
}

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
