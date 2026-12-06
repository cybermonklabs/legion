//go:build ciexchange || switchharness

package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

var errSwitchHarnessBucketFault = errors.New("switch harness: private bucket dependency fault")

type switchHarnessBucketFault struct {
	key     string
	fail    bool
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

// A control acts only before a real bucket mutation. It neither supplies a bucket
// read nor changes any authorization answer. An empty key selects every key.
type switchHarnessBucketControl struct {
	ctx   context.Context
	mu    sync.Mutex
	fault *switchHarnessBucketFault
}

func (c *switchHarnessBucketControl) arm(key string, fail bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fault != nil {
		return errors.New("release the existing bucket fault before arming another")
	}
	c.fault = &switchHarnessBucketFault{key: key, fail: fail, reached: make(chan struct{}), release: make(chan struct{})}
	return nil
}

func (c *switchHarnessBucketControl) Hold(key string) error { return c.arm(key, false) }
func (c *switchHarnessBucketControl) Fail(key string) error { return c.arm(key, true) }

func (c *switchHarnessBucketControl) Release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fault != nil {
		close(c.fault.release)
		c.fault = nil
	}
}

// Wait acknowledges an actual call reaching the armed mutation, not a stored
// value, revision, membership count or switch decision.
func (c *switchHarnessBucketControl) Wait(ctx context.Context) error {
	c.mu.Lock()
	fault := c.fault
	c.mu.Unlock()
	if fault == nil {
		return errors.New("no bucket fault is armed")
	}
	select {
	case <-fault.reached:
		return nil
	case <-fault.release:
		select {
		case <-fault.reached:
			return nil
		default:
			return errors.New("bucket fault was released before its call was observed")
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *switchHarnessBucketControl) before(key string) error {
	c.mu.Lock()
	fault := c.fault
	c.mu.Unlock()
	if fault == nil || fault.key != "" && fault.key != key {
		return nil
	}
	fault.once.Do(func() { close(fault.reached) })
	if fault.fail {
		return errSwitchHarnessBucketFault
	}
	select {
	case <-fault.release:
		return nil
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

type switchHarnessBucketControls struct {
	Writes     *switchHarnessBucketControl
	Deletes    *switchHarnessBucketControl
	connection func() *nats.Conn
}

type switchHarnessBusClient struct {
	*bus.Client
	controls *switchHarnessBucketControls
	mu       sync.Mutex
	js       *switchHarnessJetStream
}

// The wrapper retains the client's actual NATS connection, including for raw
// stale-generation writes. Only the private bucket's mutation methods are wrapped.
func newSwitchHarnessBusClient(ctx context.Context, real *bus.Client) (*switchHarnessBusClient, *switchHarnessBucketControls) {
	controls := &switchHarnessBucketControls{
		Writes:     &switchHarnessBucketControl{ctx: ctx},
		Deletes:    &switchHarnessBucketControl{ctx: ctx},
		connection: real.Connection,
	}
	return &switchHarnessBusClient{Client: real, controls: controls}, controls
}

func (c *switchHarnessBusClient) JS() nats.JetStreamContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	real := c.Client.JS()
	if real == nil {
		return nil
	}
	// privatebucket.Client keeps each Connection's identity stable until the bus replaces it.
	// Preserve the wrapped JetStream context until the actual context changes.
	if c.js == nil || c.js.JetStreamContext != real {
		c.js = &switchHarnessJetStream{JetStreamContext: real, controls: c.controls}
	}
	return c.js
}

type switchHarnessJetStream struct {
	nats.JetStreamContext
	controls *switchHarnessBucketControls
}

func (js *switchHarnessJetStream) wrap(bucket string, kv nats.KeyValue, err error) (nats.KeyValue, error) {
	if err != nil || bucket != privatebucket.Bucket {
		return kv, err
	}
	return &switchHarnessKeyValue{KeyValue: kv, controls: js.controls}, nil
}

func (js *switchHarnessJetStream) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := js.JetStreamContext.KeyValue(bucket)
	return js.wrap(bucket, kv, err)
}

func (js *switchHarnessJetStream) CreateKeyValue(config *nats.KeyValueConfig) (nats.KeyValue, error) {
	kv, err := js.JetStreamContext.CreateKeyValue(config)
	if err != nil {
		return kv, err
	}
	return js.wrap(config.Bucket, kv, nil)
}

type switchHarnessKeyValue struct {
	nats.KeyValue
	controls *switchHarnessBucketControls
}

func (kv *switchHarnessKeyValue) Put(key string, value []byte) (uint64, error) {
	if err := kv.controls.Writes.before(key); err != nil {
		return 0, err
	}
	return kv.KeyValue.Put(key, value)
}

func (kv *switchHarnessKeyValue) PutString(key, value string) (uint64, error) {
	if err := kv.controls.Writes.before(key); err != nil {
		return 0, err
	}
	return kv.KeyValue.PutString(key, value)
}

func (kv *switchHarnessKeyValue) Create(key string, value []byte) (uint64, error) {
	if err := kv.controls.Writes.before(key); err != nil {
		return 0, err
	}
	return kv.KeyValue.Create(key, value)
}

func (kv *switchHarnessKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	if err := kv.controls.Writes.before(key); err != nil {
		return 0, err
	}
	return kv.KeyValue.Update(key, value, revision)
}

func (kv *switchHarnessKeyValue) Delete(key string, options ...nats.DeleteOpt) error {
	if err := kv.controls.Deletes.before(key); err != nil {
		return err
	}
	return kv.KeyValue.Delete(key, options...)
}

func (kv *switchHarnessKeyValue) Purge(key string, options ...nats.DeleteOpt) error {
	if err := kv.controls.Deletes.before(key); err != nil {
		return err
	}
	return kv.KeyValue.Purge(key, options...)
}

// The rig registers these routes only in process-proof mode. No control sets
// state, completeness, counts, fences or grants; every read remains a real read.
func installSwitchHarnessDependencyControls(mux *http.ServeMux, controls *switchHarnessBucketControls) {
	for operation, control := range map[string]*switchHarnessBucketControl{"writes": controls.Writes, "deletes": controls.Deletes} {
		for _, action := range []string{"hold", "fail", "wait", "release"} {
			mux.HandleFunc("POST /harness/bucket/"+operation+"/"+action, func(w http.ResponseWriter, r *http.Request) {
				var err error
				switch action {
				case "hold", "fail":
					var input struct {
						Key string `json:"key"`
					}
					if err = decodeJSON(r, &input); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					if action == "hold" {
						err = control.Hold(input.Key)
					} else {
						err = control.Fail(input.Key)
					}
				case "wait":
					err = control.Wait(r.Context())
				case "release":
					control.Release()
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusConflict)
					return
				}
				WriteJSON(w, http.StatusOK, map[string]string{"operation": operation, "control": action})
			})
		}
	}
	mux.HandleFunc("POST /harness/bucket/projects/{key}", controls.putProject)
}

// putProject forwards a driver's exact, validated wire record through the actual
// connection. A stale private_since is input, never inferred from Dispatch state.
func (c *switchHarnessBucketControls) putProject(w http.ResponseWriter, r *http.Request) {
	conn := c.connection()
	if conn == nil {
		http.Error(w, "the real NATS connection is unavailable", http.StatusServiceUnavailable)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, min(maxJSONRequestBytes, conn.MaxPayload())))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	key := r.PathValue("key")
	value, err := privatebucket.Decode(key, data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, project := value.(privatebucket.Project); !project {
		http.Error(w, "the dependency write requires a project record", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), privatebucket.WriteTimeout)
	defer cancel()
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, privatebucket.Bucket)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	revision, _, err := bus.Bounded(ctx, conn, func() (uint64, error) { return kv.Put(key, data) })
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"key": key, "revision": revision})
}

type switchHarnessForegroundKey struct{}
type switchHarnessDedicatedKey struct{}
type switchHarnessDatabaseWorkKey struct{ query, batch bool }

// A foreground mark expires when its HTTP handler returns, so a worker retaining
// the request's context does not bypass the pause after that request has ended.
type switchHarnessForeground struct {
	pause  *switchHarnessDatabasePause
	active atomic.Bool
}

// The tracer is shared by the system, request and copied worker pools. It counts
// background acquisitions and operations until they finish. Only acquisitions
// and hijacked-socket operations are gated: pooled transactions can always end.
type switchHarnessDatabasePause struct {
	mu      sync.Mutex
	active  int
	waiting int
	resume  chan struct{}
	drained chan struct{}
	held    map[*pgx.Conn]switchHarnessDatabaseConnection
}

type switchHarnessDatabaseConnection struct {
	pool        *pgxpool.Pool
	acquisition bool
	dedicated   bool
}

func newSwitchHarnessDatabasePause() *switchHarnessDatabasePause {
	return &switchHarnessDatabasePause{held: make(map[*pgx.Conn]switchHarnessDatabaseConnection)}
}

func (p *switchHarnessDatabasePause) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreground := &switchHarnessForeground{pause: p}
		foreground.active.Store(true)
		defer foreground.active.Store(false)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), switchHarnessForegroundKey{}, foreground)))
	})
}

// Dedicated marks Listener/Dedicated acquisitions whose connections are hijacked
// and therefore never report TraceRelease. Their individual operations, not their
// idle socket lifetime, count as database work. Mark before calling Pool.Listener.
func (p *switchHarnessDatabasePause) Dedicated(ctx context.Context) context.Context {
	return context.WithValue(ctx, switchHarnessDedicatedKey{}, p)
}

func (p *switchHarnessDatabasePause) start(ctx context.Context, key switchHarnessDatabaseWorkKey, conn *pgx.Conn) context.Context {
	if foreground, _ := ctx.Value(switchHarnessForegroundKey{}).(*switchHarnessForeground); foreground != nil && foreground.pause == p && foreground.active.Load() {
		return ctx
	}
	p.mu.Lock()
	for {
		acquisition := !key.query && !key.batch
		gated := acquisition || p.hijackedLocked(conn)
		if p.resume == nil || !gated {
			p.active++
			p.mu.Unlock()
			return context.WithValue(ctx, key, p)
		}
		p.signalDrainedLocked()
		resume := p.resume
		p.waiting++
		p.mu.Unlock()
		select {
		case <-resume:
		case <-ctx.Done():
			p.mu.Lock()
			p.waiting--
			p.mu.Unlock()
			return ctx
		}
		p.mu.Lock()
		p.waiting--
	}
}

// pgxpool emits no callback for Hijack. A retained acquisition on a source pool
// holding no acquired connections is no longer pool-owned. Release removes normal
// records before returning their connection, so this cannot classify a pooled
// transaction as dedicated, even when its last statement is between queries.
func (p *switchHarnessDatabasePause) hijackedLocked(conn *pgx.Conn) bool {
	held, found := p.held[conn]
	if !found {
		return false
	}
	if !held.dedicated && held.pool != nil && held.pool.Stat().AcquiredConns() == 0 {
		held.dedicated = true
		if held.acquisition {
			held.acquisition = false
			p.active--
		}
		p.held[conn] = held
	}
	return held.dedicated
}

func (p *switchHarnessDatabasePause) findHijacksLocked() {
	for conn := range p.held {
		p.hijackedLocked(conn)
	}
	p.signalDrainedLocked()
}

func (p *switchHarnessDatabasePause) finishLocked() {
	p.active--
	p.signalDrainedLocked()
}

func (p *switchHarnessDatabasePause) signalDrainedLocked() {
	if p.active == 0 && p.drained != nil {
		close(p.drained)
		p.drained = nil
	}
}

func (p *switchHarnessDatabasePause) Pause(ctx context.Context) error {
	p.mu.Lock()
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	if p.resume != nil {
		p.mu.Unlock()
		return errors.New("database scheduling is already paused")
	}
	resume, drained := make(chan struct{}), make(chan struct{})
	p.resume, p.drained = resume, drained
	p.findHijacksLocked()
	p.mu.Unlock()
	// Hijack has no notification to wait on. The ticker observes only connection
	// ownership while draining, never SQL text, policy or an authorization result.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-drained:
			p.mu.Lock()
			stillPaused := p.resume == resume
			p.mu.Unlock()
			if !stillPaused {
				return errors.New("database scheduling resumed before its drain completed")
			}
			return nil
		case <-resume:
			return errors.New("database scheduling resumed before its drain completed")
		case <-ticker.C:
			p.mu.Lock()
			if p.resume == resume {
				p.findHijacksLocked()
			}
			p.mu.Unlock()
		case <-ctx.Done():
			p.mu.Lock()
			if p.resume == resume {
				p.resume, p.drained = nil, nil
				close(resume)
			}
			p.mu.Unlock()
			return ctx.Err()
		}
	}
}

func (p *switchHarnessDatabasePause) Resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.resume != nil {
		close(p.resume)
		p.resume, p.drained = nil, nil
	}
}

// schedulingState is what a real-clock row waits on: whether a pause is armed,
// the background work it still drains and the background calls it holds.
func (p *switchHarnessDatabasePause) schedulingState() (armed bool, active, waiting int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.resume != nil, p.active, p.waiting
}

func (p *switchHarnessDatabasePause) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return p.start(ctx, switchHarnessDatabaseWorkKey{}, nil)
}

func (p *switchHarnessDatabasePause) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	p.mu.Lock()
	defer p.mu.Unlock()
	counted := ctx.Value(switchHarnessDatabaseWorkKey{}) == p
	dedicated := ctx.Value(switchHarnessDedicatedKey{}) == p
	if data.Conn != nil {
		p.held[data.Conn] = switchHarnessDatabaseConnection{pool: pool, acquisition: counted && !dedicated, dedicated: dedicated}
	}
	if counted && (data.Conn == nil || dedicated) {
		p.finishLocked()
	}
}

func (p *switchHarnessDatabasePause) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	p.mu.Lock()
	defer p.mu.Unlock()
	held, found := p.held[data.Conn]
	if found {
		delete(p.held, data.Conn)
		if held.acquisition {
			p.finishLocked()
		}
	}
}

func (p *switchHarnessDatabasePause) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return p.start(ctx, switchHarnessDatabaseWorkKey{query: true}, conn)
}

func (p *switchHarnessDatabasePause) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	p.endOperation(ctx, switchHarnessDatabaseWorkKey{query: true})
}

// BatchTracer keeps storetest.Traced from wrapping away AcquireTracer and
// ReleaseTracer. All background batches count; only hijacked sockets are gated.
func (p *switchHarnessDatabasePause) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return p.start(ctx, switchHarnessDatabaseWorkKey{batch: true}, conn)
}

func (*switchHarnessDatabasePause) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (p *switchHarnessDatabasePause) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	p.endOperation(ctx, switchHarnessDatabaseWorkKey{batch: true})
}

func (p *switchHarnessDatabasePause) endOperation(ctx context.Context, key switchHarnessDatabaseWorkKey) {
	if ctx.Value(key) == p {
		p.mu.Lock()
		p.finishLocked()
		p.mu.Unlock()
	}
}

var (
	_ access.BusClient      = (*privatebucket.Client)(nil)
	_ nats.JetStreamContext = (*switchHarnessJetStream)(nil)
	_ nats.KeyValue         = (*switchHarnessKeyValue)(nil)
	_ pgx.QueryTracer       = (*switchHarnessDatabasePause)(nil)
	_ pgx.BatchTracer       = (*switchHarnessDatabasePause)(nil)
	_ pgxpool.AcquireTracer = (*switchHarnessDatabasePause)(nil)
	_ pgxpool.ReleaseTracer = (*switchHarnessDatabasePause)(nil)
)

func TestSwitchHarnessBucketControlsHoldFailReleaseRealWritesAndDeletes(t *testing.T) {
	t.Parallel()
	real, denied := startAccessBucketHub(t)
	wrapped, controls := newSwitchHarnessBusClient(t.Context(), real)
	defer controls.Writes.Release()
	defer controls.Deletes.Release()
	if wrapped.Connection() != real.Connection() || wrapped.JS() != wrapped.JS() || wrapped.Connected() != real.Connected() || wrapped.ConnectsBySeed() != real.ConnectsBySeed() {
		t.Fatal("the dependency wrapper replaced the connection or its live identity")
	}
	kv, err := bus.EnsureKeyValue(t.Context(), wrapped.Connection(), wrapped.JS(), privatebucket.KeyValueConfig(1))
	if err != nil {
		t.Fatal(err)
	}
	observer, err := real.JS().KeyValue(privatebucket.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	read := func(want string) {
		t.Helper()
		entry, err := observer.Get("CONTROL")
		if err != nil || string(entry.Value()) != want {
			t.Fatalf("actual NATS value = %v, %v; want %q", entry, err, want)
		}
	}
	if _, err := observer.PutString("CONTROL", "before"); err != nil {
		t.Fatal(err)
	}
	if err := controls.Writes.Hold("CONTROL"); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { _, err := kv.Put("CONTROL", []byte("after")); written <- err }()
	observed := make(chan error, 1)
	go func() { observed <- controls.Writes.Wait(t.Context()) }()
	if err := testwait.Receive(t, "the actual Put to reach its hold", observed); err != nil {
		t.Fatal(err)
	}
	read("before")
	if _, err := kv.Put("UNCONTROLLED", []byte("other key")); err != nil {
		t.Fatal(err)
	}
	controls.Writes.Release()
	if err := testwait.Receive(t, "the released real Put", written); err != nil {
		t.Fatal(err)
	}
	read("after")
	if err := controls.Writes.Fail("CONTROL"); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("CONTROL", []byte("not stored")); !errors.Is(err, errSwitchHarnessBucketFault) {
		t.Fatalf("failed Put = %v", err)
	}
	read("after")
	// Raw writes still use the real connection and are not made by a fake bucket.
	rawJS, err := wrapped.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	rawBucket, err := rawJS.KeyValue(privatebucket.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawBucket.PutString("CONTROL", "raw generation"); err != nil {
		t.Fatal(err)
	}
	read("raw generation")
	controls.Writes.Release()
	if err := controls.Deletes.Fail("CONTROL"); err != nil {
		t.Fatal(err)
	}
	if err := kv.Delete("CONTROL"); !errors.Is(err, errSwitchHarnessBucketFault) {
		t.Fatalf("failed Delete = %v", err)
	}
	read("raw generation")
	controls.Deletes.Release()
	if err := controls.Deletes.Hold("CONTROL"); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- kv.Delete("CONTROL") }()
	go func() { observed <- controls.Deletes.Wait(t.Context()) }()
	if err := testwait.Receive(t, "the actual Delete to reach its hold", observed); err != nil {
		t.Fatal(err)
	}
	read("raw generation")
	controls.Deletes.Release()
	if err := testwait.Receive(t, "the released real Delete", deleted); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.Get("CONTROL"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("actual NATS read after Delete = %v", err)
	}
	deniedWrapped, _ := newSwitchHarnessBusClient(t.Context(), denied)
	deniedBucket, err := deniedWrapped.JS().KeyValue(privatebucket.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deniedBucket.Put("CONTROL", []byte("hub must refuse")); err == nil {
		t.Fatal("the wrapper replaced the actual NATS permission refusal")
	}
}

func TestSwitchHarnessBucketControlsForwardOnlyTheDriversExactProjectRecord(t *testing.T) {
	t.Parallel()
	real, _ := startAccessBucketHub(t)
	_, controls := newSwitchHarnessBusClient(t.Context(), real)
	observer, err := real.JS().CreateKeyValue(privatebucket.KeyValueConfig(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := controls.Writes.Fail(""); err != nil {
		t.Fatal(err)
	}
	defer controls.Writes.Release()
	mux := http.NewServeMux()
	installSwitchHarnessDependencyControls(mux, controls)
	// These are driver-supplied bytes, including the earlier generation's time.
	wire := []byte(`{"key":"CONTROL","slack_channels":["C0123ABC"],"people":["a@example.com"],"private_since":"2026-11-29T14:49:17.123456Z"}`)
	request := httptest.NewRequest(http.MethodPost, "/harness/bucket/projects/CONTROL", bytes.NewReader(wire))
	answer := httptest.NewRecorder()
	mux.ServeHTTP(answer, request)
	if answer.Code != http.StatusOK {
		t.Fatalf("actual dependency write = HTTP %d: %s", answer.Code, answer.Body.String())
	}
	entry, err := observer.Get("CONTROL")
	if err != nil || !bytes.Equal(entry.Value(), wire) {
		t.Fatalf("actual NATS record = %v, %v; want the driver's exact bytes", entry, err)
	}
	for _, invalid := range [][]byte{
		[]byte(`{"key":"OTHER","slack_channels":[],"people":[],"private_since":"2026-11-29T14:49:17.123456Z"}`),
		[]byte(`{"key":"CONTROL","slack_channels":[],"people":[]}`),
		[]byte(`{"key":"CONTROL","slack_channels":[],"people":[],"private_since":"2026-11-29T14:49:17.123456Z","state":"private"}`),
	} {
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/harness/bucket/projects/CONTROL", bytes.NewReader(invalid)))
		if answer.Code != http.StatusBadRequest {
			t.Fatalf("invalid dependency record = HTTP %d: %s", answer.Code, answer.Body.String())
		}
	}
	after, err := observer.Get("CONTROL")
	if err != nil || after.Revision() != entry.Revision() || !bytes.Equal(after.Value(), wire) {
		t.Fatalf("invalid input changed the actual NATS record: %v, %v", after, err)
	}
}

func TestSwitchHarnessBucketControlsSurviveRealBucketRecreationAndKeepCASOutcomes(t *testing.T) {
	t.Parallel()
	real, _ := startAccessBucketHub(t)
	wrapped, controls := newSwitchHarnessBusClient(t.Context(), real)
	defer controls.Writes.Release()
	defer controls.Deletes.Release()
	other, err := wrapped.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: "switch_harness_other", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		kv, err := wrapped.JS().CreateKeyValue(privatebucket.KeyValueConfig(1))
		if err != nil {
			t.Fatal(err)
		}
		if err := controls.Writes.Fail(""); err != nil {
			t.Fatal(err)
		}
		for name, write := range map[string]func() error{
			"PutString": func() error { _, err := kv.PutString("CONTROL", "refused"); return err },
			"Create":    func() error { _, err := kv.Create("CONTROL", []byte("refused")); return err },
			"Update":    func() error { _, err := kv.Update("CONTROL", []byte("refused"), 0); return err },
		} {
			if err := write(); !errors.Is(err, errSwitchHarnessBucketFault) {
				t.Fatalf("armed %s = %v", name, err)
			}
		}
		// A different bucket is not controlled, even with an all-key fault armed.
		if _, err := other.PutString("CONTROL", "uncontrolled bucket"); err != nil {
			t.Fatal(err)
		}
		controls.Writes.Release()
		revision, err := kv.Create("CONTROL", []byte("created"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Create("CONTROL", []byte("duplicate")); err == nil {
			t.Fatal("the wrapper replaced the hub's duplicate-Create refusal")
		}
		updated, err := kv.Update("CONTROL", []byte("updated"), revision)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Update("CONTROL", []byte("stale CAS"), revision); err == nil {
			t.Fatal("the wrapper replaced the hub's stale-revision refusal")
		}
		if err := controls.Deletes.Fail("CONTROL"); err != nil {
			t.Fatal(err)
		}
		if err := kv.Purge("CONTROL", nats.LastRevision(updated)); !errors.Is(err, errSwitchHarnessBucketFault) {
			t.Fatalf("armed Purge = %v", err)
		}
		controls.Deletes.Release()
		if err := kv.Delete("CONTROL", nats.LastRevision(revision)); err == nil {
			t.Fatal("the wrapper lost Delete's real revision fence")
		}
		if err := kv.Purge("CONTROL", nats.LastRevision(updated)); err != nil {
			t.Fatal(err)
		}
		if err := real.JS().DeleteKeyValue(privatebucket.Bucket); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSwitchHarnessBucketControlsCancelHeldCallsWithoutChangingOtherKeys(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		control := &switchHarnessBucketControl{ctx: ctx}
		defer control.Release()
		if err := control.Hold("CONTROL"); err != nil {
			t.Fatal(err)
		}
		if err := control.Fail("OTHER"); err == nil {
			t.Fatal("an armed hold was silently replaced")
		}
		returned := make(chan error, 1)
		go func() { returned <- control.before("CONTROL") }()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, returned, "a held dependency invocation")
		if err := control.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if err := control.before("OTHER"); err != nil {
			t.Fatalf("a key outside the hold was changed: %v", err)
		}
		cancel()
		if err := testwait.Receive(t, "the lifetime-cancelled dependency invocation", returned); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled dependency invocation = %v", err)
		}
		control.Release()
		if err := control.Wait(context.Background()); err == nil {
			t.Fatal("an unarmed control reported a dependency invocation")
		}
	})
}

func TestSwitchHarnessDatabasePauseDrainsAcquisitionsAndLeavesTransactionsAndHTTPUntouched(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		p := newSwitchHarnessDatabasePause()
		defer p.Resume()
		ctx := context.Background()
		conn := &pgx.Conn{}
		acquiring := p.TraceAcquireStart(ctx, nil, pgxpool.TraceAcquireStartData{})
		paused := make(chan error, 1)
		go func() { paused <- p.Pause(ctx) }()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, paused, "an acquisition still in flight")
		p.TraceAcquireEnd(acquiring, nil, pgxpool.TraceAcquireEndData{Conn: conn})
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, paused, "a pooled transaction not yet released")
		committed := make(chan error, 1)
		go func() {
			query := p.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: "commit"})
			p.TraceQueryEnd(query, conn, pgx.TraceQueryEndData{})
			committed <- nil
		}()
		testwait.Receive(t, "an in-flight pooled transaction to finish while draining", committed)
		p.TraceRelease(nil, pgxpool.TraceReleaseData{Conn: conn})
		if err := testwait.Receive(t, "Pause to drain the released transaction", paused); err != nil {
			t.Fatal(err)
		}
		started := make(chan error, 1)
		go func() {
			acquired := p.TraceAcquireStart(ctx, nil, pgxpool.TraceAcquireStartData{})
			p.TraceAcquireEnd(acquired, nil, pgxpool.TraceAcquireEndData{Err: context.Canceled})
			started <- nil
		}()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, started, "background work started during the pause")
		var retained context.Context
		handler := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			retained = r.Context()
			if got := p.TraceAcquireStart(retained, nil, pgxpool.TraceAcquireStartData{}); got != retained {
				t.Fatal("foreground HTTP acquisition was changed")
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("actual handler refusal"))
		}))
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/", nil))
		if answer.Code != http.StatusForbidden || answer.Body.String() != "actual handler refusal" {
			t.Fatal("scheduling middleware changed the HTTP outcome")
		}
		detached := make(chan error, 1)
		go func() {
			acquired := p.TraceAcquireStart(retained, nil, pgxpool.TraceAcquireStartData{})
			p.TraceAcquireEnd(acquired, nil, pgxpool.TraceAcquireEndData{Err: context.Canceled})
			detached <- nil
		}()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, detached, "work retaining an ended HTTP request's context")
		p.Resume()
		testwait.Receive(t, "the background acquisition to resume", started)
		testwait.Receive(t, "the detached acquisition to resume", detached)
		if err := p.Pause(ctx); err != nil {
			t.Fatalf("failed acquisitions remained active: %v", err)
		}
	})
}

func requireHarnessSchedulingBlocked(t testing.TB, returned <-chan error, what string) {
	t.Helper()
	select {
	case err := <-returned:
		t.Fatalf("scheduling returned under %s: %v", what, err)
	default:
	}
}

func TestSwitchHarnessDatabasePauseDrainsDedicatedStatementsNotIdleListenerLifetime(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		p := newSwitchHarnessDatabasePause()
		defer p.Resume()
		ctx := context.Background()
		conn := &pgx.Conn{}
		acquired := p.TraceAcquireStart(p.Dedicated(ctx), nil, pgxpool.TraceAcquireStartData{})
		p.TraceAcquireEnd(acquired, nil, pgxpool.TraceAcquireEndData{Conn: conn})
		query := p.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: "listen actual_channel"})
		paused := make(chan error, 1)
		go func() { paused <- p.Pause(ctx) }()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, paused, "a dedicated statement still in flight")
		p.TraceQueryEnd(query, conn, pgx.TraceQueryEndData{})
		if err := testwait.Receive(t, "Pause to drain the statement without waiting for the idle listener socket", paused); err != nil {
			t.Fatal(err)
		}
		queried := make(chan error, 1)
		go func() {
			query := p.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: "unlisten actual_channel"})
			p.TraceQueryEnd(query, conn, pgx.TraceQueryEndData{})
			queried <- nil
		}()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, queried, "a new statement on a hijacked socket")
		p.Resume()
		testwait.Receive(t, "the dedicated statement to resume", queried)
		batch := p.TraceBatchStart(ctx, conn, pgx.TraceBatchStartData{})
		go func() { paused <- p.Pause(ctx) }()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, paused, "a dedicated batch still in flight")
		p.TraceBatchEnd(batch, conn, pgx.TraceBatchEndData{})
		if err := testwait.Receive(t, "Pause to drain the dedicated batch", paused); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSwitchHarnessDatabasePauseCancellationResumesBlockedBackgroundWork(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		p := newSwitchHarnessDatabasePause()
		defer p.Resume()
		ctx := context.Background()
		conn := &pgx.Conn{}
		acquired := p.TraceAcquireStart(ctx, nil, pgxpool.TraceAcquireStartData{})
		p.TraceAcquireEnd(acquired, nil, pgxpool.TraceAcquireEndData{Conn: conn})
		pauseCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		paused := make(chan error, 1)
		go func() { paused <- p.Pause(pauseCtx) }()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, paused, "a live pooled connection")
		cancel()
		if err := testwait.Receive(t, "the cancelled Pause", paused); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Pause = %v", err)
		}
		next := p.TraceAcquireStart(ctx, nil, pgxpool.TraceAcquireStartData{})
		p.TraceAcquireEnd(next, nil, pgxpool.TraceAcquireEndData{Err: context.Canceled})
		p.TraceRelease(nil, pgxpool.TraceReleaseData{Conn: conn})
		if err := p.Pause(ctx); err != nil {
			t.Fatal(err)
		}
		cancelled, cancelAcquire := context.WithCancel(ctx)
		cancelAcquire()
		returned := p.TraceAcquireStart(cancelled, nil, pgxpool.TraceAcquireStartData{})
		if returned != cancelled {
			t.Fatal("the scheduling pause changed a cancelled acquisition context")
		}
		p.TraceAcquireEnd(returned, nil, pgxpool.TraceAcquireEndData{Err: context.Canceled})
	})
}

func TestSwitchHarnessDatabasePauseCountsBackgroundQueriesBeforeOwnershipIsKnown(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		p := newSwitchHarnessDatabasePause()
		defer p.Resume()
		ctx := context.Background()
		query := p.TraceQueryStart(ctx, &pgx.Conn{}, pgx.TraceQueryStartData{})
		paused := make(chan error, 1)
		go func() { paused <- p.Pause(ctx) }()
		synctest.Wait()
		requireHarnessSchedulingBlocked(t, paused, "a query started before its socket's ownership was known")
		p.TraceQueryEnd(query, nil, pgx.TraceQueryEndData{})
		if err := testwait.Receive(t, "the already-running query to drain", paused); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSwitchHarnessDatabasePauseRecognizesRealHijacksFromBackgroundAndHTTP(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, foreground := range []bool{false, true} {
		name := "background"
		if foreground {
			name = "HTTP"
		}
		t.Run(name, func(t *testing.T) {
			p := newSwitchHarnessDatabasePause()
			traced := storetest.Traced(t, database.Pool, p, nil)
			var pooled *pgxpool.Conn
			var err error
			if foreground {
				handler := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					pooled, err = traced.Acquire(r.Context())
				}))
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
			} else {
				pooled, err = traced.Acquire(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
			var conn *pgx.Conn
			t.Cleanup(func() {
				if conn != nil {
					_ = conn.Close(context.Background())
				} else {
					pooled.Release()
				}
			})
			if foreground {
				conn = pooled.Hijack()
			}
			// A real pgx pool cannot run inside a synctest bubble: puddle's WaitGroup is
			// shared with the pool's own goroutines. This row waits on the pause's state.
			defer p.Resume()
			paused := make(chan error, 1)
			go func() { paused <- p.Pause(context.Background()) }()
			if !foreground {
				active := testwait.Until(t, "Pause to arm while the real pool still owns the connection", func() (int, bool) {
					armed, active, _ := p.schedulingState()
					return active, armed
				})
				if active == 0 {
					t.Fatal("Pause armed with no background acquisition left to drain")
				}
				requireHarnessSchedulingBlocked(t, paused, "a connection still owned by its real pool")
				conn = pooled.Hijack()
			}
			if err := testwait.Receive(t, "Pause to recognize the actual Hijack without a release callback", paused); err != nil {
				t.Fatal(err)
			}
			queried := make(chan error, 1)
			go func() {
				query := p.TraceQueryStart(context.Background(), conn, pgx.TraceQueryStartData{})
				p.TraceQueryEnd(query, conn, pgx.TraceQueryEndData{})
				queried <- nil
			}()
			testwait.Until(t, "the background call on the hijacked socket to wait for Resume", func() (int, bool) {
				_, _, waiting := p.schedulingState()
				return waiting, waiting == 1
			})
			requireHarnessSchedulingBlocked(t, queried, "background work on the recognized hijacked socket")
			p.Resume()
			testwait.Receive(t, "the hijacked socket's work to resume", queried)
			var got int
			if err := conn.QueryRow(t.Context(), "select 41::int").Scan(&got); err != nil || got != 41 {
				t.Fatalf("the actual query after Resume = %d, %v; want 41, nil", got, err)
			}
		})
	}
}
