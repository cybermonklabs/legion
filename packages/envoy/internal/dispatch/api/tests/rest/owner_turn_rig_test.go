//go:build testhooks

package rest_test

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const turnPoolSize = 10

type turnCallKey struct{}

type turnCall struct {
	turnRequest

	response *httptest.ResponseRecorder
	done     chan struct{}
	holds    *commitHold

	acquiring int
	conns     map[uint32]*turnTransaction
	gaveBack  bool
}

type turnTransaction struct {
	reads         bool
	locks, locked bool
	asked         bool
	rolledBack    bool
}

type turnRequest struct {
	name, method, target string
	body                 any
	login, key           string
	file                 string
	request              *http.Request
	run                  func(context.Context) error
}

type commitHold struct {
	before       string
	reached, let chan struct{}
	reach, free  sync.Once
}

func (h *commitHold) release() { h.free.Do(func() { close(h.let) }) }

type turnObserver struct {
	mu    sync.Mutex
	byPID map[uint32]*turnCall
	steps uint64
}

func turnCallOf(ctx context.Context) *turnCall {
	call, _ := ctx.Value(turnCallKey{}).(*turnCall)
	return call
}

func (o *turnObserver) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if call := turnCallOf(ctx); call != nil {
		o.mu.Lock()
		call.acquiring++
		o.steps++
		o.mu.Unlock()
	}
	return ctx
}

func (o *turnObserver) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	call := turnCallOf(ctx)
	if call == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	call.acquiring--
	o.steps++
	if data.Err == nil && data.Conn != nil {
		pid := data.Conn.PgConn().PID()
		call.conns[pid] = &turnTransaction{}
		o.byPID[pid] = call
	}
}

func (o *turnObserver) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	o.mu.Lock()
	defer o.mu.Unlock()
	pid := data.Conn.PgConn().PID()
	call := o.byPID[pid]
	if call == nil {
		return
	}
	o.steps++
	switch transaction := call.conns[pid]; {
	case transaction.rolledBack && !transaction.reads:
		call.gaveBack = true
	case transaction.asked:
		call.gaveBack = false
	}
	delete(call.conns, pid)
	delete(o.byPID, pid)
}

func (o *turnObserver) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	o.sent(conn, data.SQL)
	return ctx
}

func (o *turnObserver) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	o.ended(conn, data.Err)
}

func (o *turnObserver) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			o.sent(conn, queued.SQL)
		}
	}
	return ctx
}

func (*turnObserver) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (o *turnObserver) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	o.ended(conn, data.Err)
}

func (o *turnObserver) sent(conn *pgx.Conn, sql string) {
	statement := strings.ToLower(strings.TrimSpace(sql))
	var hold *commitHold
	o.mu.Lock()
	if call := o.byPID[conn.PgConn().PID()]; call != nil {
		o.steps++
		if call.holds != nil && call.holds.before != "" && strings.Contains(statement, call.holds.before) {
			hold = call.holds
		}
		transaction := call.conns[conn.PgConn().PID()]
		transaction.asked = transaction.asked || strings.Contains(statement, "owner_lock('") || strings.Contains(statement, "advisory_xact_lock")
		switch {
		case strings.HasPrefix(statement, "begin"):
			transaction.reads = strings.Contains(statement, "read only")
		case strings.HasPrefix(statement, "commit"):
			if !transaction.reads && call.holds != nil && call.holds.before == "" {
				hold = call.holds
			}
		case statement == "rollback":
			transaction.rolledBack = true
		case strings.Contains(statement, "owner_lock('exclusive'"), strings.Contains(statement, "pg_advisory_xact_lock"):
			transaction.locks = true
		}
	}
	o.mu.Unlock()
	if hold != nil {
		hold.reach.Do(func() { close(hold.reached) })
		<-hold.let
	}
}

func (o *turnObserver) ended(conn *pgx.Conn, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	pid := conn.PgConn().PID()
	call := o.byPID[pid]
	if call == nil {
		return
	}
	o.steps++
	if call.conns[pid].locks {
		call.conns[pid].locks, call.conns[pid].locked = false, err == nil
	}
}

func (o *turnObserver) stepsSoFar() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.steps
}

func (o *turnObserver) forgetWait(call *turnCall) {
	o.mu.Lock()
	defer o.mu.Unlock()
	call.gaveBack = false
}

func (o *turnObserver) holdsLock(call *turnCall) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, transaction := range call.conns {
		if transaction.locked {
			return true
		}
	}
	return false
}

func (o *turnObserver) inMemory(call *turnCall) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return call.gaveBack && len(call.conns) == 0
}

type turnProcess struct {
	application   string
	handler       http.Handler
	served        *api.ServerForTest
	documents     *docs.Service
	subscribe     func() (<-chan model.Event, func())
	store         *store.Store
	seen          *store.Store
	observer      *turnObserver
	metrics       *metrics.Registry
	requests      *accesslog.Observer
	holds         []*commitHold
	documentClock *clocktest.Fake
}

func newTurnProcess(t *testing.T, database *store.Store, application string, connections int32) *turnProcess {
	t.Helper()
	return newTurnProcessOf(t, database, application, connections, testserver.TestServerOptions{})
}

func newTurnProcessOf(t *testing.T, database *store.Store, application string, connections int32, options testserver.TestServerOptions) *turnProcess {
	t.Helper()
	observer := &turnObserver{byPID: map[uint32]*turnCall{}}
	pooled := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = connections, 0, 0
		config.ConnConfig.RuntimeParams["application_name"] = application
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, observer)
	})
	options.Store, options.TestHooks, options.DocumentTestHooks = pooled, true, true
	if options.DocumentClock == nil {
		options.Settle = time.Hour
	}
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, options)
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's documents are a %T, want a *docs.Service", deps.Docs)
	}
	registry := metrics.New()
	return &turnProcess{
		application: application, handler: handler, served: served, documents: documents, subscribe: deps.Events.Subscribe,
		store: pooled, seen: database, observer: observer,
		metrics: registry, requests: accesslog.NewObserver(registry, []accesslog.TimedRoute{{Method: http.MethodPost}}),
	}
}

func (p *turnProcess) connectEditor(t *testing.T, document string) *apitest.SyncedPeer {
	t.Helper()
	sockets := &apitest.ServedSockets{Finished: map[string]chan struct{}{}}
	server := httptest.NewServer(sockets.Serve(p.handler.ServeHTTP))
	testcleanup.Add(t, server.Close)
	editor := &apitest.SyncedPeer{
		WsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + document, Sockets: sockets,
		Headers: apitest.AsUser("alice"), ArtifactID: document, Doc: crdt.New(),
	}
	editor.Connect(t)
	testcleanup.Add(t, editor.Close)
	return editor
}

func (p *turnProcess) send(t *testing.T, request turnRequest) *turnCall {
	t.Helper()
	return p.start(t, &turnCall{turnRequest: request})
}

func (p *turnProcess) sendAll(t *testing.T, requests []turnRequest) []*turnCall {
	t.Helper()
	calls := make([]*turnCall, len(requests))
	for index, request := range requests {
		calls[index] = p.send(t, request)
	}
	return calls
}

func (p *turnProcess) sendHeld(t *testing.T, request turnRequest) *turnCall {
	t.Helper()
	return p.sendHeldBefore(t, "", request)
}

func (p *turnProcess) sendHeldBefore(t *testing.T, statement string, request turnRequest) *turnCall {
	t.Helper()
	hold := &commitHold{before: strings.ToLower(statement), reached: make(chan struct{}), let: make(chan struct{})}
	p.holds = append(p.holds, hold)
	call := p.start(t, &turnCall{turnRequest: request, holds: hold})
	select {
	case <-hold.reached:
	case <-call.done:
		t.Fatalf("%s answered before its commit, or the statement at which it is held: %s", call.name, call.answer())
	case <-testwait.Context(t).Done():
		t.Fatalf("%s neither answered nor reached its commit, or the statement at which it is held", call.name)
	}
	return call
}

func (p *turnProcess) start(t *testing.T, call *turnCall) *turnCall {
	t.Helper()
	if call.run != nil {
		return p.write(t, call, call.run)
	}
	request := call.request
	if request == nil {
		request = apitest.NewDispatchRequest(t, call.method, call.target, call.body, cmp.Or(call.login, "alice"))
	}
	if call.file != "" {
		body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": call.file}, call.file, "text/plain", []byte("the text of "+call.file))
		if err != nil {
			t.Fatal(err)
		}
		request.Body, request.ContentLength = io.NopCloser(body), int64(body.Len())
		request.Header.Set("Content-Type", bodyType)
	}
	if call.key != "" {
		request.Header.Set("Idempotency-Key", call.key)
	}
	request = request.WithContext(accesslog.WithObserver(context.WithValue(request.Context(), turnCallKey{}, call), p.requests))
	return p.follow(t, call, func() { p.handler.ServeHTTP(call.response, request) })
}

func (p *turnProcess) run(t *testing.T, name string, write func(ctx context.Context) error) *turnCall {
	t.Helper()
	return p.write(t, &turnCall{turnRequest: turnRequest{name: name}}, write)
}

func (p *turnProcess) write(t *testing.T, call *turnCall, write func(ctx context.Context) error) *turnCall {
	t.Helper()
	return p.follow(t, call, func() {
		if err := write(context.WithValue(context.Background(), turnCallKey{}, call)); err != nil {
			http.Error(call.response, err.Error(), http.StatusInternalServerError)
		}
	})
}

func (p *turnProcess) follow(t *testing.T, call *turnCall, serve func()) *turnCall {
	t.Helper()
	call.response, call.done = httptest.NewRecorder(), make(chan struct{})
	call.conns = map[uint32]*turnTransaction{}
	go func() {
		defer close(call.done)
		serve()
	}()
	testcleanup.Add(t, func() {
		for _, hold := range p.holds {
			hold.release()
		}
		testwait.ReceiveInCleanup(t, call.name+" to return", call.done)
	})
	return call
}

func (c *turnCall) answered() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *turnCall) answer() string {
	return fmt.Sprintf("%d %s", c.response.Code, strings.TrimSpace(c.response.Body.String()))
}

type turnCount struct {
	Answered      int
	AtLock        int
	ForConnection int
	InMemory      int
	Running       []string
}

func (n turnCount) String() string {
	return fmt.Sprintf("%d wait at a lock with a connection, %d wait for a connection, %d wait in memory with none, %d answered, %d still run %v",
		n.AtLock, n.ForConnection, n.InMemory, n.Answered, len(n.Running), n.Running)
}

func (p *turnProcess) count(t *testing.T, calls []*turnCall) turnCount {
	t.Helper()
	before := p.observer.stepsSoFar()
	rows, err := p.seen.Pool.Query(testwait.ReadingContext(t), `
		select pid::bigint from pg_locks
		where locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())`)
	if err != nil {
		t.Fatalf("read who waits at a lock: %v", err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read who waits at a lock: %v", err)
	}
	p.observer.mu.Lock()
	defer p.observer.mu.Unlock()
	if p.observer.steps != before {
		waiting = nil
	}
	var count turnCount
	pool := p.store.Pool.Stat()
	exhausted := pool.AcquiredConns() == pool.MaxConns()
	quiet := 0
	for _, call := range calls {
		if !call.answered() && len(call.conns) == 0 && call.acquiring == 0 {
			quiet++
		}
	}
	allInMemory := p.store.Pool.WritersInMemoryForTest() >= quiet
	for _, call := range calls {
		atLock := false
		for pid := range call.conns {
			atLock = atLock || slices.Contains(waiting, int64(pid))
		}
		switch {
		case call.answered():
			count.Answered++
		case atLock:
			count.AtLock++
		case len(call.conns) == 0 && call.acquiring == 0 && (call.gaveBack || allInMemory):
			count.InMemory++
		case call.acquiring > 0 && exhausted:
			count.ForConnection++
		default:
			count.Running = append(count.Running, call.name)
		}
	}
	return count
}

func (p *turnProcess) awaitPlaces(t *testing.T, what string, calls ...*turnCall) turnCount {
	t.Helper()
	return testwait.Until(t, what, func() (turnCount, bool) {
		count := p.count(t, calls)
		return count, len(count.Running) == 0
	})
}

func (p *turnProcess) awaitOneAtLock(t *testing.T, what string, calls ...*turnCall) {
	t.Helper()
	testwait.Until(t, what, func() (turnCount, bool) {
		count := p.count(t, calls)
		return count, count.AtLock == 1 && count.InMemory == len(calls)-1
	})
}

func (p *turnProcess) requireAnswered(t *testing.T, call *turnCall, when string) {
	t.Helper()
	testwait.Until(t, call.name+" to answer "+when, func() (string, bool) {
		if call.answered() {
			return "", true
		}
		return fmt.Sprintf("%s\n%s", p.count(t, []*turnCall{call}), whoWaitsForWhom(t, p.seen)), false
	})
	requireTurnsSucceed(t, call)
}

func requireTurnsSucceed(t *testing.T, calls ...*turnCall) {
	t.Helper()
	for _, call := range calls {
		testwait.Receive(t, call.name+" to answer once the lock is free", call.done)
		if call.response.Code < 200 || call.response.Code > 299 {
			t.Errorf("%s was refused once the lock was free: %s", call.name, call.answer())
		}
	}
}

func turnComment(issue, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/comments",
		body: map[string]any{"body": name},
	}
}

func turnDocumentComment(artifactID, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/artifacts/" + artifactID + "/comments",
		body: map[string]any{"body": name},
	}
}

func turnAsk(issue, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/asks",
		body: map[string]any{"question": name},
	}
}

func turnMessage(issue, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/messages",
		body: map[string]any{"body": name},
	}
}

func turnReview(artifactID, name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/artifacts/" + artifactID + "/reviews",
		body: map[string]any{"state": "changes_requested", "reason": name},
	}
}

func turnEdit(artifactID, paragraph string) turnRequest {
	return turnRequest{
		name: "edit of " + paragraph + " in " + artifactID, method: http.MethodPost, target: "/api/v2/artifacts/" + artifactID + "/edits",
		body: map[string]any{"ops": []map[string]string{{"op": "replace", "find": paragraph, "with": paragraph + ", edited"}}},
	}
}

func turnVersion(artifactID, summary string) turnRequest {
	return turnRequest{
		name: summary + " of " + artifactID, method: http.MethodPost, target: "/api/v2/artifacts/" + artifactID + "/versions",
		body: map[string]any{"summary": summary},
	}
}

func turnUpload(target, name, content string) turnRequest {
	return turnRequest{
		name: "upload of " + name + ", " + strings.TrimSpace(content), method: http.MethodPost, target: target + "/artifacts",
		body: map[string]any{"name": name, "content": content},
	}
}

func turnReplacement(t *testing.T, handler http.Handler, target, name, content string) turnRequest {
	t.Helper()
	upload := turnUpload(target, name, content)
	upload.body.(map[string]any)["precondition"] = apitest.UploadBaseNamed(t, handler, upload.target, name)
	return upload
}

func turnRename(artifactID, name string) turnRequest {
	return turnRequest{
		name: "rename to " + name, method: http.MethodPatch, target: "/api/v2/artifacts/" + artifactID,
		body: map[string]any{"name": name},
	}
}

func turnFile(name string) turnRequest {
	return turnRequest{
		name: "file " + name, method: http.MethodPost, target: "/api/v1/agents/" + apitest.AgentSession + "/artifacts", file: name,
	}
}

func turnRequests(count int, request func(index int) turnRequest) []turnRequest {
	requests := make([]turnRequest, count)
	for index := range requests {
		requests[index] = request(index)
	}
	return requests
}
