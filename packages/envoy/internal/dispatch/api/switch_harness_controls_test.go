//go:build switchharness

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

type switchHarnessBucketFault struct {
	key     string
	fail    bool
	reached chan struct{}
	release chan struct{}
	once    sync.Once
	wire    *testnats.Withheld
}

type switchHarnessBucketControl struct {
	ctx      context.Context
	proxy    *testnats.Proxy
	deleting bool
	mu       sync.Mutex
	fault    *switchHarnessBucketFault
}

func (c *switchHarnessBucketControl) arm(key string, fail bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ctx.Err(); err != nil {
		return err
	}
	if c.fault != nil {
		return errors.New("release the existing bucket fault before arming another")
	}
	fault := &switchHarnessBucketFault{key: key, fail: fail, reached: make(chan struct{}), release: make(chan struct{})}
	c.fault = fault
	prefix := "$KV." + privatebucket.Bucket + "."
	fault.wire = c.proxy.ControlPublications(prefix, func(publication testnats.Publication) testnats.PublicationControl {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.fault != fault || fault.key != "" && publication.Subject != prefix+fault.key {
			return testnats.PublicationControl{}
		}
		operation := publication.Header("KV-Operation")
		if deleting := operation == "DEL" || operation == "PURGE"; deleting != c.deleting {
			return testnats.PublicationControl{}
		}
		fault.once.Do(func() { close(fault.reached) })
		if fault.fail {
			return testnats.PublicationControl{ExpectedStream: "switch_harness_rejected_private_bucket"}
		}
		return testnats.PublicationControl{Hold: true}
	})
	return nil
}

func (c *switchHarnessBucketControl) Hold(key string) error { return c.arm(key, false) }
func (c *switchHarnessBucketControl) Fail(key string) error { return c.arm(key, true) }

func (c *switchHarnessBucketControl) Release() {
	c.mu.Lock()
	fault := c.fault
	if fault != nil {
		close(fault.release)
		c.fault = nil
	}
	c.mu.Unlock()
	if fault != nil {
		if c.ctx.Err() != nil {
			c.proxy.Close()
		}
		fault.wire.Release()
	}
}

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

type switchHarnessBucketControls struct {
	Writes     *switchHarnessBucketControl
	Deletes    *switchHarnessBucketControl
	connection func() *nats.Conn
}

func newSwitchHarnessBusClient(t testing.TB, ctx context.Context, direct *bus.Client, target string, options ...bus.ConnectOption) (*bus.Client, *switchHarnessBucketControls) {
	t.Helper()
	uri, err := url.Parse(target)
	if err != nil || uri.Scheme != "nats" || uri.Host == "" {
		t.Fatal("bucket fault controls require one plaintext nats:// fixture URL")
	}
	requireSwitchHarnessPlaintextHub(t, direct.Connection())
	proxy := testnats.StartProxy(t, target)
	client, err := bus.Connect([]string{proxy.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the controlled private bucket client: %v", err)
	}
	closeClient := func() {
		proxy.Close()
		client.Close()
	}
	stop := context.AfterFunc(ctx, closeClient)
	testcleanup.Add(t, func() {
		stop()
		closeClient()
	})
	requireSwitchHarnessPlaintextHub(t, client.Connection())
	controls := &switchHarnessBucketControls{
		Writes:     &switchHarnessBucketControl{ctx: ctx, proxy: proxy},
		Deletes:    &switchHarnessBucketControl{ctx: ctx, proxy: proxy, deleting: true},
		connection: direct.Connection,
	}
	return client, controls
}

func requireSwitchHarnessPlaintextHub(t testing.TB, conn *nats.Conn) {
	t.Helper()
	if conn == nil || !conn.IsConnected() {
		t.Fatal("bucket fault controls require a connected disposable NATS fixture")
	}
	uri, err := url.Parse(conn.ConnectedUrl())
	_, tlsErr := conn.TLSConnectionState()
	if err != nil || uri.Scheme != "nats" || tlsErr == nil || conn.Opts.Secure || conn.Opts.TLSConfig != nil {
		t.Fatal("bucket fault controls require actual plaintext NATS, not TLS or WebSocket transport")
	}
	if conn.ConnectedClusterName() != "" || len(conn.Servers()) != 1 || len(conn.DiscoveredServers()) != 0 {
		t.Fatal("bucket fault controls require an unclustered fixture without advertised alternate client URLs")
	}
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
	_ pgx.QueryTracer       = (*switchHarnessDatabasePause)(nil)
	_ pgx.BatchTracer       = (*switchHarnessDatabasePause)(nil)
	_ pgxpool.AcquireTracer = (*switchHarnessDatabasePause)(nil)
	_ pgxpool.ReleaseTracer = (*switchHarnessDatabasePause)(nil)
)

func TestSwitchHarnessBucketControlsHoldFailReleaseRealWritesAndDeletes(t *testing.T) {
	t.Parallel()
	for _, opener := range []string{"Ensure", "Open"} {
		t.Run(opener, func(t *testing.T) {
			hub := startAccessBucketHubFixture(t)
			real := hub.connect(t, "writer")
			target, options := hub.connection(t, "writer")
			controlled, controls := newSwitchHarnessBusClient(t, t.Context(), real, target, options...)
			defer controls.Writes.Release()
			defer controls.Deletes.Release()
			client := privatebucket.NewClient(controlled)
			connection := client.Current()
			if connection != client.Current() {
				t.Fatal("the privatebucket client changed connection identity without reconnecting")
			}
			var handle privatebucket.Handle
			var err error
			if opener == "Ensure" {
				handle, err = connection.Ensure(t.Context(), 1)
			} else {
				if _, err := real.JS().CreateKeyValue(privatebucket.KeyValueConfig(1)); err != nil {
					t.Fatal(err)
				}
				handle, err = connection.Open(t.Context())
			}
			if err != nil {
				t.Fatalf("privatebucket.Current().%s: %v", opener, err)
			}
			observer, err := real.JS().KeyValue(privatebucket.Bucket)
			if err != nil {
				t.Fatal(err)
			}
			read := func(t *testing.T, key string, want []byte, revision uint64) {
				t.Helper()
				entry, err := observer.Get(key)
				if want == nil {
					if !errors.Is(err, nats.ErrKeyNotFound) {
						t.Fatalf("actual NATS Get(%q) = %v, %v; want deleted", key, entry, err)
					}
					t.Logf("actual NATS Get(%q) = %v", key, err)
					return
				}
				if err != nil {
					t.Fatalf("actual NATS Get(%q): %v", key, err)
				}
				t.Logf("actual NATS Get(%q): value=%q revision=%d", key, entry.Value(), entry.Revision())
				if !bytes.Equal(entry.Value(), want) || revision != 0 && entry.Revision() != revision {
					t.Fatalf("actual NATS Get(%q): value=%q revision=%d; want value=%q revision=%d (zero accepts any)", key, entry.Value(), entry.Revision(), want, revision)
				}
			}
			for _, mutation := range []struct {
				name, key     string
				before, after []byte
				deleting      bool
			}{
				{name: "put_data", key: "CONTROL", before: []byte("before"), after: []byte("after")},
				{name: "put_key_list", key: privatebucket.KeyListKey, before: []byte(`{"key":"key-list","keys":[]}`), after: []byte(`{"key":"key-list","keys":["CONTROL"]}`)},
				{name: "delete_data", key: "CONTROL", before: []byte("before"), deleting: true},
			} {
				t.Run(mutation.name, func(t *testing.T) {
					for _, fault := range []string{"hold_release", "fail"} {
						t.Run(fault, func(t *testing.T) {
							revision, err := observer.Put(mutation.key, mutation.before)
							if err != nil {
								t.Fatal(err)
							}
							read(t, mutation.key, mutation.before, revision)
							ctx := testwait.Context(t)
							control := controls.Writes
							if mutation.deleting {
								control = controls.Deletes
							}
							defer control.Release()
							mutate := func(ctx context.Context, key string) error {
								if mutation.deleting {
									return handle.Delete(ctx, key)
								}
								_, err := handle.Put(ctx, key, mutation.after)
								return err
							}
							forwardOtherKey := func() {
								t.Helper()
								if mutation.deleting {
									if _, err := observer.PutString("UNCONTROLLED", "other key"); err != nil {
										t.Fatal(err)
									}
									if err := handle.Delete(ctx, "UNCONTROLLED"); err != nil {
										t.Fatalf("uncontrolled privatebucket.Handle.Delete: %v", err)
									}
									read(t, "UNCONTROLLED", nil, 0)
								} else {
									if _, err := handle.Put(ctx, "UNCONTROLLED", []byte("other key")); err != nil {
										t.Fatalf("uncontrolled privatebucket.Handle.Put: %v", err)
									}
									read(t, "UNCONTROLLED", []byte("other key"), 0)
								}
							}
							if fault == "fail" {
								if err := control.Fail(mutation.key); err != nil {
									t.Fatal(err)
								}
								err := mutate(ctx, mutation.key)
								if err == nil {
									t.Fatalf("privatebucket.Handle mutation ignored armed fail: error=%v; actual NATS %s", err, switchHarnessBucketObservation(observer, mutation.key))
								}
								if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) {
									t.Fatalf("armed fail ended at timeout/cancellation instead of a dependency failure: %v; actual NATS %s", err, switchHarnessBucketObservation(observer, mutation.key))
								}
								if err := control.Wait(ctx); err != nil {
									t.Fatalf("the failed mutation was not observed: %v", err)
								}
								read(t, mutation.key, mutation.before, revision)
								forwardOtherKey()
								control.Release()
								if err := mutate(ctx, mutation.key); err != nil {
									t.Fatalf("released privatebucket.Handle mutation: %v", err)
								}
								read(t, mutation.key, mutation.after, 0)
								return
							}
							if err := control.Hold(mutation.key); err != nil {
								t.Fatal(err)
							}
							returned := make(chan error, 1)
							go func() { returned <- mutate(ctx, mutation.key) }()
							requireSwitchHarnessHeldBucketCall(t, control, returned, observer, mutation.key)
							read(t, mutation.key, mutation.before, revision)
							forwardOtherKey()
							read(t, mutation.key, mutation.before, revision)
							control.Release()
							if err := testwait.Receive(t, "the released privatebucket.Handle mutation", returned); err != nil {
								t.Fatal(err)
							}
							read(t, mutation.key, mutation.after, 0)
						})
					}
				})
			}
			t.Run("put_reconciled", func(t *testing.T) {
				for _, fault := range []string{"hold_release", "fail"} {
					t.Run(fault, func(t *testing.T) {
						revision, err := observer.PutString(privatebucket.ReconciledKey, "before marker")
						if err != nil {
							t.Fatal(err)
						}
						state, err := handle.ReadStreamState(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						defer controls.Writes.Release()
						mutate := func() error {
							return handle.PutReconciled(t.Context(), []byte("after marker"), state.LastSeq)
						}
						if fault == "fail" {
							if err := controls.Writes.Fail(""); err != nil {
								t.Fatal(err)
							}
							if err := mutate(); !errors.Is(err, &nats.APIError{ErrorCode: 10060}) {
								t.Fatalf("reconciled marker server refusal = %v", err)
							}
							if err := controls.Writes.Wait(testwait.Context(t)); err != nil {
								t.Fatal(err)
							}
						} else {
							if err := controls.Writes.Hold(""); err != nil {
								t.Fatal(err)
							}
							returned := make(chan error, 1)
							go func() { returned <- mutate() }()
							requireSwitchHarnessHeldBucketCall(t, controls.Writes, returned, observer, privatebucket.ReconciledKey)
							read(t, privatebucket.ReconciledKey, []byte("before marker"), revision)
							controls.Writes.Release()
							if err := testwait.Receive(t, "the released reconciled marker", returned); err != nil {
								t.Fatal(err)
							}
							read(t, privatebucket.ReconciledKey, []byte("after marker"), 0)
							return
						}
						read(t, privatebucket.ReconciledKey, []byte("before marker"), revision)
						controls.Writes.Release()
						if err := mutate(); err != nil {
							t.Fatal(err)
						}
						read(t, privatebucket.ReconciledKey, []byte("after marker"), 0)
					})
				}
			})
			t.Run("raw_generation_write", func(t *testing.T) {
				if err := controls.Writes.Fail(""); err != nil {
					t.Fatal(err)
				}
				defer controls.Writes.Release()
				mux := http.NewServeMux()
				installSwitchHarnessDependencyControls(mux, controls)
				wire := []byte(`{"key":"CONTROL","slack_channels":[],"people":[],"private_since":"2026-11-29T14:49:17.123456Z"}`)
				answer := httptest.NewRecorder()
				mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/harness/bucket/projects/CONTROL", bytes.NewReader(wire)))
				if answer.Code != http.StatusOK {
					t.Fatalf("raw-generation dependency write = HTTP %d: %s", answer.Code, answer.Body.String())
				}
				var result struct {
					Revision uint64 `json:"revision"`
				}
				if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil || result.Revision == 0 {
					t.Fatalf("raw-generation write revision = %d, %v", result.Revision, err)
				}
				read(t, "CONTROL", wire, result.Revision)
			})
			t.Run("permission_refusal", func(t *testing.T) {
				revision, err := observer.PutString("CONTROL", "before permission refusal")
				if err != nil {
					t.Fatal(err)
				}
				denied := hub.connect(t, "putdenied")
				target, options := hub.connection(t, "putdenied")
				deniedControlled, _ := newSwitchHarnessBusClient(t, t.Context(), denied, target, options...)
				deniedBucket, err := privatebucket.NewClient(deniedControlled).Current().Open(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := deniedBucket.Put(t.Context(), "CONTROL", []byte("hub must refuse")); !privatebucket.Refused(err) {
					t.Fatalf("the real NATS permission refusal = %v", err)
				}
				read(t, "CONTROL", []byte("before permission refusal"), revision)
			})
		})
	}
}

func requireSwitchHarnessHeldBucketCall(t *testing.T, control *switchHarnessBucketControl, returned <-chan error, observer nats.KeyValue, key string) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	observed := make(chan error, 1)
	go func() { observed <- control.Wait(ctx) }()
	select {
	case err := <-returned:
		t.Fatalf("privatebucket.Handle mutation completed before hold release: error=%v; actual NATS %s", err, switchHarnessBucketObservation(observer, key))
	case err := <-observed:
		if err != nil {
			t.Fatalf("waiting for the privatebucket.Handle mutation to reach its hold: %v; actual NATS %s", err, switchHarnessBucketObservation(observer, key))
		}
	case <-ctx.Done():
		t.Fatalf("no hold acknowledgement or mutation result: %v; actual NATS %s", ctx.Err(), switchHarnessBucketObservation(observer, key))
	}
	select {
	case err := <-returned:
		t.Fatalf("the observed privatebucket.Handle mutation completed before hold release: error=%v; actual NATS %s", err, switchHarnessBucketObservation(observer, key))
	default:
	}
}

func switchHarnessBucketObservation(observer nats.KeyValue, key string) string {
	entry, err := observer.Get(key)
	if err != nil {
		return fmt.Sprintf("Get(%q): %v", key, err)
	}
	return fmt.Sprintf("Get(%q): value=%q revision=%d", key, entry.Value(), entry.Revision())
}

func TestSwitchHarnessBucketControlsForwardOnlyTheDriversExactProjectRecord(t *testing.T) {
	t.Parallel()
	hub := startAccessBucketHubFixture(t)
	real := hub.connect(t, "writer")
	target, options := hub.connection(t, "writer")
	_, controls := newSwitchHarnessBusClient(t, t.Context(), real, target, options...)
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
	hub := startAccessBucketHubFixture(t)
	real := hub.connect(t, "writer")
	target, options := hub.connection(t, "writer")
	controlled, controls := newSwitchHarnessBusClient(t, t.Context(), real, target, options...)
	defer controls.Writes.Release()
	defer controls.Deletes.Release()
	other, err := controlled.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: "switch_harness_other", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		kv, err := controlled.JS().CreateKeyValue(privatebucket.KeyValueConfig(1))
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
			if err := write(); !errors.Is(err, &nats.APIError{ErrorCode: 10060}) {
				t.Fatalf("armed %s = %v", name, err)
			}
		}
		if _, err := other.PutString("CONTROL", "uncontrolled bucket"); err != nil {
			t.Fatal(err)
		}
		controls.Writes.Release()
		revision, err := kv.Create("CONTROL", []byte("created"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Create("CONTROL", []byte("duplicate")); err == nil {
			t.Fatal("the controlled client replaced the hub's duplicate-Create refusal")
		}
		updated, err := kv.Update("CONTROL", []byte("updated"), revision)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Update("CONTROL", []byte("stale CAS"), revision); err == nil {
			t.Fatal("the controlled client replaced the hub's stale-revision refusal")
		}
		if err := controls.Deletes.Fail("CONTROL"); err != nil {
			t.Fatal(err)
		}
		if err := kv.Purge("CONTROL", nats.LastRevision(updated)); !errors.Is(err, &nats.APIError{ErrorCode: 10060}) {
			t.Fatalf("armed Purge = %v", err)
		}
		controls.Deletes.Release()
		if err := kv.Delete("CONTROL", nats.LastRevision(revision)); err == nil {
			t.Fatal("the controlled client lost Delete's real revision fence")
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
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hub := startAccessBucketHubFixture(t)
	real := hub.connect(t, "writer")
	target, options := hub.connection(t, "writer")
	controlled, controls := newSwitchHarnessBusClient(t, ctx, real, target, options...)
	handle, err := privatebucket.NewClient(controlled).Current().Ensure(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	observer, err := real.JS().KeyValue(privatebucket.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := observer.PutString("CONTROL", "before cancellation")
	if err != nil {
		t.Fatal(err)
	}
	control := controls.Writes
	defer control.Release()
	if err := control.Hold("CONTROL"); err != nil {
		t.Fatal(err)
	}
	if err := control.Fail("OTHER"); err == nil {
		t.Fatal("an armed hold was silently replaced")
	}
	returned := make(chan error, 1)
	go func() {
		_, err := handle.Put(t.Context(), "CONTROL", []byte("must not reach the server"))
		returned <- err
	}()
	requireSwitchHarnessHeldBucketCall(t, control, returned, observer, "CONTROL")
	if _, err := handle.Put(t.Context(), "OTHER", []byte("uncontrolled")); err != nil {
		t.Fatalf("a key outside the hold was changed: %v", err)
	}
	cancel()
	if err := testwait.Receive(t, "the lifetime-cancelled dependency invocation", returned); !errors.Is(err, nats.ErrConnectionClosed) &&
		!errors.Is(err, nats.ErrDisconnected) && !errors.Is(err, bus.ErrRequestLostWithConnection) && !errors.Is(err, context.Canceled) {
		t.Fatalf("the lifetime-cancelled dependency invocation did not end with its lost connection: %v", err)
	}
	control.Release()
	if err := control.Wait(context.Background()); err == nil {
		t.Fatal("an unarmed control reported a dependency invocation")
	}
	entry, err := observer.Get("CONTROL")
	if err != nil || entry.Revision() != revision || string(entry.Value()) != "before cancellation" {
		t.Fatalf("lifetime cancellation forwarded held socket work: %v, %v", entry, err)
	}
	other, err := observer.Get("OTHER")
	if err != nil || string(other.Value()) != "uncontrolled" {
		t.Fatalf("lifetime cancellation changed another key: %v, %v", other, err)
	}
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
