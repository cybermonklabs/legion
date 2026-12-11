package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The probe gates actual leader reads. The production Store.Visit still owns
// pagination, decoding and deciding whether another read may start.
type streamReadProbe struct {
	nats.KeyValue
	kv     bus.KeyValue
	before func(context.Context, string) error
	reads  atomic.Int64
}

func (p *streamReadProbe) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	p.reads.Add(1)
	if p.before != nil {
		if err := p.before(ctx, key); err != nil {
			return nil, err
		}
	}
	return p.kv.NewestFromLeader(ctx, key)
}

type heldStreamProcessor struct {
	admin.Processor
	store *held.Store
}

func (p *heldStreamProcessor) VisitHeldRecords(ctx context.Context, visit func(held.Record) error) error {
	return p.store.Visit(ctx, visit)
}

func streamHeldStore(t *testing.T, count int) (*heldStreamProcessor, []held.Record, *streamReadProbe) {
	t.Helper()
	rig := proctest.NewRig(t)
	kv, err := bus.OpenKeyValue(t.Context(), rig.Conn, rig.JS, bus.IntakeHeldBucket)
	require.NoError(t, err)
	clk := clocktest.New(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	store, err := held.Open(kv, clk)
	require.NoError(t, err)
	for i := range count {
		d := intaketest.Delivery(delivery.GitHub, fmt.Sprintf("stream-record-%d", i), []byte(`{"fixture":"streamed held delivery"}`))
		d.Received = d.Received.UTC()
		created, err := store.Hold(t.Context(), d, held.ReasonPublishDenied)
		require.NoError(t, err)
		require.True(t, created)
	}
	want, err := store.List(t.Context())
	require.NoError(t, err)
	require.Len(t, want, count)
	probe := &streamReadProbe{KeyValue: kv.Legacy(), kv: kv}
	store, err = held.Open(bus.NewKeyValue(probe, kv.WatchHandle(), kv.Streams()), clk)
	require.NoError(t, err)
	return &heldStreamProcessor{store: store}, want, probe
}

func serveHeldStream(t *testing.T, handler http.Handler, wholeResponseTimeout time.Duration) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		handler.ServeHTTP(w, r)
	}))
	server.Config.WriteTimeout = wholeResponseTimeout
	server.Start()
	t.Cleanup(server.Close)
	return server, done
}

func heldStreamRequest(t *testing.T, server *httptest.Server) (*http.Request, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/admin/held", nil)
	require.NoError(t, err)
	return request, cancel
}

func firstHeldRecord(t *testing.T, response *http.Response) (*json.Decoder, held.Record) {
	t.Helper()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "application/json", response.Header.Get("Content-Type"))
	decoder := json.NewDecoder(response.Body)
	token, err := decoder.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('['), token)
	var record held.Record
	require.NoError(t, decoder.Decode(&record))
	return decoder, record
}

func finishHeldStream(t *testing.T, decoder *json.Decoder) []held.Record {
	t.Helper()
	var rest []held.Record
	for decoder.More() {
		var record held.Record
		require.NoError(t, decoder.Decode(&record))
		rest = append(rest, record)
	}
	token, err := decoder.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim(']'), token)
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF)
	return rest
}

func TestTheHeldListStreamsWithinPerRecordDeadlines(t *testing.T) {
	t.Parallel()
	t.Run("first-record barrier", func(t *testing.T) {
		proc, want, reads := streamHeldStore(t, 3)
		last := want[len(want)-1].Delivery
		entered, release := make(chan struct{}), make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		reads.before = func(ctx context.Context, key string) error {
			if key == held.Key(intaketest.Identity(t, last.Route, last.SenderID, last.Digest)) {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
		server, done := serveHeldStream(t, admin.NewServer("127.0.0.1:0", proc).Handler(), 0)
		request, cancel := heldStreamRequest(t, server)
		t.Cleanup(func() { cancel(); letGo() })
		started := time.Now()
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		t.Cleanup(func() { _ = response.Body.Close() })
		decoder, first := firstHeldRecord(t, response)
		require.Less(t, time.Since(started), 5*time.Second, "the first complete record was buffered behind the final read")
		require.Equal(t, want[0], first)
		testwait.Receive(t, "the final store read blocked behind the first decoded record", entered)
		letGo()
		got := append([]held.Record{first}, finishHeldStream(t, decoder)...)
		require.Equal(t, want, got)
		testwait.Receive(t, "the completed held listing", done)
		require.EqualValues(t, len(want), reads.reads.Load())
	})

	t.Run("long listing outlives the whole-response timeout", func(t *testing.T) {
		proc, want, reads := streamHeldStore(t, 5)
		reads.before = func(ctx context.Context, _ string) error {
			return clock.Real().Sleep(ctx, 60*time.Millisecond)
		}
		s := admin.NewServer("127.0.0.1:0", proc)
		admin.SetRecordWriteTimeoutForTest(s, 200*time.Millisecond)
		server, done := serveHeldStream(t, s.Handler(), 150*time.Millisecond)
		request, _ := heldStreamRequest(t, server)
		started := time.Now()
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		decoder, first := firstHeldRecord(t, response)
		got := append([]held.Record{first}, finishHeldStream(t, decoder)...)
		require.Greater(t, time.Since(started), 150*time.Millisecond)
		require.Len(t, got, 5)
		require.Equal(t, want, got)
		testwait.Receive(t, "the listing past the server's whole-response timeout", done)
		require.EqualValues(t, 5, reads.reads.Load())
	})

	t.Run("client cancellation stops before another store read", func(t *testing.T) {
		proc, want, reads := streamHeldStore(t, 3)
		release := make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		handler := admin.NewServer("127.0.0.1:0", proc).Handler()
		server, done := serveHeldStream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(&cancelFlushWriter{ResponseWriter: w, ctx: r.Context(), release: release}, r)
		}), 0)
		request, cancel := heldStreamRequest(t, server)
		t.Cleanup(func() { cancel(); letGo() })
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		_, first := firstHeldRecord(t, response)
		require.Equal(t, want[0], first)
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("the handler did not return within 1 second of client cancellation")
		}
		require.EqualValues(t, 1, reads.reads.Load(), "the canceled walk read another record")
	})

	t.Run("a stalled connection exhausts one record's write deadline", func(t *testing.T) {
		proc, _, reads := streamHeldStore(t, 3)
		s := admin.NewServer("127.0.0.1:0", proc)
		admin.SetRecordWriteTimeoutForTest(s, 100*time.Millisecond)
		serverConn, clientConn := net.Pipe()
		t.Cleanup(func() { _ = clientConn.Close() })
		armed := make(chan time.Time, 8)
		listener := &streamSingleConnListener{
			conn: &streamDeadlineConn{Conn: serverConn, armed: armed}, closed: make(chan struct{}),
		}
		done := make(chan struct{})
		handler := s.Handler()
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(done)
			handler.ServeHTTP(w, r)
		})}
		served := make(chan error, 1)
		go func() { served <- server.Serve(listener) }()
		t.Cleanup(func() {
			require.NoError(t, server.Close())
			require.ErrorIs(t, testwait.Receive(t, "the single-connection server stopped", served), http.ErrServerClosed)
		})
		require.NoError(t, clientConn.SetWriteDeadline(time.Now().Add(5*time.Second)))
		_, err := io.WriteString(clientConn, "GET /admin/held HTTP/1.1\r\nHost: localhost\r\n\r\n")
		require.NoError(t, err)
		// Do not read: net.Pipe has no kernel buffer to absorb the first flush.
		deadline := testwait.Receive(t, "the first record's 100ms write deadline", armed)
		select {
		case <-done:
			require.False(t, time.Now().Before(deadline), "the handler returned before its write deadline")
		case <-time.After(time.Until(deadline) + time.Second):
			t.Fatal("the handler did not return within 1 second after the stalled record's deadline")
		}
		require.EqualValues(t, 1, reads.reads.Load(), "the failed flush read another record")
	})

	t.Run("production renews an exact 30-second deadline for every record", func(t *testing.T) {
		proc, want, reads := streamHeldStore(t, 3)
		s := admin.NewServer("127.0.0.1:0", proc)
		clk := clocktest.New(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
		admin.SetClockForTest(s, clk) // Keep NewServer's production write timeout.
		writer := &streamDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), clock: clk}
		s.Handler().ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/admin/held", nil))
		require.Equal(t, 30*time.Second, admin.RecordWriteTimeout)
		require.Len(t, writer.deadlines, len(want)+1, "each record and the array terminator need their own deadline")
		for i, deadline := range writer.deadlines {
			require.Equal(t, writer.instants[i].Add(30*time.Second), deadline, "write %d did not get the production 30 seconds", i)
			if i > 0 {
				require.True(t, deadline.After(writer.deadlines[i-1]), "successive records reused a connection-wide deadline")
			}
		}
		require.Equal(t, len(want)+1, writer.flushes)
		var got []held.Record
		require.NoError(t, json.Unmarshal(writer.Body.Bytes(), &got))
		require.Equal(t, want, got)
		require.EqualValues(t, len(want), reads.reads.Load())
	})

	t.Run("an empty listing is a flushed JSON array", func(t *testing.T) {
		proc, _, reads := streamHeldStore(t, 0)
		writer := httptest.NewRecorder()
		admin.NewServer("127.0.0.1:0", proc).Handler().ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/admin/held", nil))
		require.Equal(t, http.StatusOK, writer.Code)
		require.Equal(t, "application/json", writer.Header().Get("Content-Type"))
		require.Equal(t, "[]\n", writer.Body.String())
		require.True(t, writer.Flushed)
		require.Zero(t, reads.reads.Load())
	})

	t.Run("store failures never complete a partial listing", func(t *testing.T) {
		for _, failAt := range []int64{1, 2} {
			t.Run(fmt.Sprintf("read %d", failAt), func(t *testing.T) {
				proc, want, reads := streamHeldStore(t, 3)
				reads.before = func(context.Context, string) error {
					if reads.reads.Load() == failAt {
						return errors.New("held leader read failed")
					}
					return nil
				}
				writer := httptest.NewRecorder()
				admin.NewServer("127.0.0.1:0", proc).Handler().ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/admin/held", nil))
				if failAt == 1 {
					require.Equal(t, http.StatusServiceUnavailable, writer.Code)
					require.Equal(t, "could not read held records\n", writer.Body.String())
				} else {
					require.Equal(t, http.StatusOK, writer.Code)
					first, err := json.Marshal(want[0])
					require.NoError(t, err)
					require.Equal(t, "["+string(first), writer.Body.String(), "a failed listing must remain truncated")
				}
				require.Equal(t, failAt, reads.reads.Load())
			})
		}
	})
}

// Hold the first callback after the bytes have really reached the client. Once
// the client cancels, let Store.Visit observe that cancellation before reading
// the next key; no scheduling race decides the no-further-read assertion.
type cancelFlushWriter struct {
	http.ResponseWriter
	ctx     context.Context
	release <-chan struct{}
}

func (w *cancelFlushWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *cancelFlushWriter) FlushError() error {
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return err
	}
	select {
	case <-w.ctx.Done():
	case <-w.release:
	}
	return nil
}

type streamSingleConnListener struct {
	conn     net.Conn
	accepted atomic.Bool
	closed   chan struct{}
	once     sync.Once
}

func (l *streamSingleConnListener) Accept() (net.Conn, error) {
	if l.accepted.CompareAndSwap(false, true) {
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *streamSingleConnListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *streamSingleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type streamDeadlineConn struct {
	net.Conn
	armed chan<- time.Time
}

func (c *streamDeadlineConn) SetWriteDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		c.armed <- deadline
	}
	return c.Conn.SetWriteDeadline(deadline)
}

type streamDeadlineWriter struct {
	*httptest.ResponseRecorder
	clock     *clocktest.Fake
	instants  []time.Time
	deadlines []time.Time
	flushes   int
}

func (w *streamDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	w.instants = append(w.instants, w.clock.Now())
	w.deadlines = append(w.deadlines, deadline)
	return nil
}

func (w *streamDeadlineWriter) Flush() {
	w.ResponseRecorder.Flush()
	w.flushes++
	w.clock.Advance(time.Second)
}

var _ net.Listener = (*streamSingleConnListener)(nil)
var _ interface{ SetWriteDeadline(time.Time) error } = (*streamDeadlineWriter)(nil)
var _ http.Flusher = (*streamDeadlineWriter)(nil)
