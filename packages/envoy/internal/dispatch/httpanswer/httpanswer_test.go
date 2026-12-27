package httpanswer

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logtest"
)

type transportWrite struct {
	size int
	done <-chan struct{}
}

type transportConn struct {
	*net.TCPConn
	writes chan transportWrite
	closed chan struct{}
}

func (c *transportConn) Write(p []byte) (int, error) {
	done := make(chan struct{})
	select {
	case c.writes <- transportWrite{len(p), done}:
	default:
	}
	n, err := c.TCPConn.Write(p)
	close(done)
	return n, err
}

type transportListener struct {
	*net.TCPListener
	accepted chan *transportConn
}

func (l *transportListener) Accept() (net.Conn, error) {
	conn, err := l.AcceptTCP()
	if err != nil {
		return nil, err
	}
	if err := conn.SetWriteBuffer(4096); err != nil {
		_ = conn.Close()
		return nil, err
	}
	wrapped := &transportConn{TCPConn: conn, writes: make(chan transportWrite, 64), closed: make(chan struct{})}
	l.accepted <- wrapped
	return wrapped, nil
}

func startTransport(t *testing.T, handler http.Handler, options Options) (*http.Server, *transportListener) {
	t.Helper()
	raw, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	listener := &transportListener{TCPListener: raw, accepted: make(chan *transportConn, 16)}
	server := &http.Server{Handler: Wrap(handler, options), ConnState: func(conn net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			close(conn.(*transportConn).closed)
		}
	}}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
	})
	return server, listener
}

func openTransport(t *testing.T, listener *transportListener, path string) (*net.TCPConn, *bufio.Reader, *http.Response, *transportConn) {
	t.Helper()
	client, err := net.DialTCP("tcp", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	served := <-listener.accepted
	if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: localhost\r\n\r\n", path); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(client)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	return client, reader, response, served
}

func TestWholeAnswerCutsBlockedReader(t *testing.T) {
	t.Parallel()
	checkBlockedAnswer(t, "write")
}

func TestCopiedAnswerCutsBlockedReader(t *testing.T) {
	t.Parallel()
	checkBlockedAnswer(t, "copy")
}

func checkBlockedAnswer(t *testing.T, mode string) {
	t.Helper()
	const bound = 150 * time.Millisecond
	logged := &logtest.Buffer{}
	body := bytes.Repeat([]byte("x"), 8<<20)
	file, err := os.CreateTemp(t.TempDir(), "answer")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Write(body); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	handler := accesslog.HandlerOn("/answer", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.WriteHeader(http.StatusAccepted)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		if mode == "copy" {
			_, _ = io.Copy(w, io.LimitReader(file, int64(len(body))))
		} else {
			_, _ = w.Write(body)
		}
	}), nil, slog.New(slog.NewTextHandler(logged, nil)), nil)
	_, listener := startTransport(t, handler, Options{Bounds: Bounds{Whole: bound}})
	_, _, response, served := openTransport(t, listener, "/answer")
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", response.StatusCode)
	}
	observation := time.NewTimer(bound + time.Second)
	defer observation.Stop()
	var blocked transportWrite
	if mode == "write" {
		for blocked.size <= 8192 {
			select {
			case blocked = <-served.writes:
			case <-observation.C:
				t.Fatal("no socket-buffer-filling write reached the real connection")
			}
		}
	}
	select {
	case <-served.closed:
	case <-observation.C:
		t.Fatalf("%s remains open beyond its answer bound with a %d-byte socket write outstanding", mode, blocked.size)
	}
	received, err := io.Copy(io.Discard, response.Body)
	if err == nil || received >= int64(len(body)) {
		t.Fatalf("%s supplied %d of %d bytes without a transport cut: %v", mode, received, len(body), err)
	}
	for _, field := range []string{"status=202", "aborted=true", "cut=write_deadline", "write_ms="} {
		if !strings.Contains(logged.String(), field) {
			t.Errorf("missing %s in %s", field, logged.String())
		}
	}
}

func TestDownloadsAndEventStreamsOutliveWholeAnswers(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{Download, EventStream} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			t.Parallel()
			const whole = 40 * time.Millisecond
			const perWrite = 150 * time.Millisecond
			stopReading := make(chan struct{})
			returned := make(chan struct{})
			body := bytes.Repeat([]byte("x"), 8<<20)
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				defer close(returned)
				Declare(w, kind)
				if kind == EventStream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				for {
					if kind == EventStream {
						BeginFrame(w)
					}
					if _, err := w.Write([]byte("data: healthy\n\n")); err != nil {
						return
					}
					if http.NewResponseController(w).Flush() != nil {
						return
					}
					select {
					case <-stopReading:
						if kind == EventStream {
							BeginFrame(w)
						}
						_, _ = w.Write(body)
						_ = http.NewResponseController(w).Flush()
						return
					default:
					}
				}
			})
			_, listener := startTransport(t, handler, Options{Bounds: Bounds{Whole: whole, Download: perWrite, EventFrame: perWrite}})
			_, _, response, served := openTransport(t, listener, "/answer")
			readUntil := time.Now().Add(3 * whole)
			var line [15]byte
			for time.Now().Before(readUntil) {
				if _, err := io.ReadFull(response.Body, line[:]); err != nil {
					t.Fatalf("healthy answer cut before three whole bounds: %v", err)
				}
			}
			close(stopReading)
			expired := time.NewTimer(perWrite + time.Second)
			defer expired.Stop()
			select {
			case <-served.closed:
			case <-expired.C:
				t.Fatal("stalled long-lived answer was not cut by its per-write budget")
			}
			<-returned
		})
	}
}

func TestEventFrameSharesWritesAndFlushBudget(t *testing.T) {
	t.Parallel()
	const bound = 120 * time.Millisecond
	first := make(chan struct{})
	release := make(chan struct{})
	logged := &logtest.Buffer{}
	handler := accesslog.HandlerOn("/events", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		Declare(w, EventStream)
		BeginFrame(w)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: "))
		close(first)
		<-release
		_, _ = w.Write(bytes.Repeat([]byte("x"), 8<<20))
		_ = http.NewResponseController(w).Flush()
	}), nil, slog.New(slog.NewTextHandler(logged, nil)), nil)
	_, listener := startTransport(t, handler, Options{Bounds: Bounds{EventFrame: bound}})
	connected := make(chan *transportConn, 1)
	client, err := net.DialTCP("tcp", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	connected <- <-listener.accepted
	_, _ = fmt.Fprint(client, "GET /events HTTP/1.1\r\nHost: localhost\r\n\r\n")
	<-first
	elapsed := time.NewTimer(3 * bound / 4)
	defer elapsed.Stop()
	<-elapsed.C
	began := time.Now()
	close(release)
	expired := time.NewTimer(bound/2 + 100*time.Millisecond)
	defer expired.Stop()
	select {
	case <-(<-connected).closed:
	case <-expired.C:
		t.Fatalf("later frame write received a fresh budget after %s", time.Since(began))
	}
	if !strings.Contains(logged.String(), "cut=write_deadline") {
		t.Fatalf("frame cut missing: %s", logged.String())
	}
}

func TestWholeAnswerStartsAtTransportCommitment(t *testing.T) {
	t.Parallel()
	const bound = 60 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, "late but within the writing bound")
	})
	_, listener := startTransport(t, handler, Options{Bounds: Bounds{Whole: bound}})
	response := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: time.Second}
		defer client.CloseIdleConnections()
		answer, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			_, err = io.Copy(io.Discard, answer.Body)
			_ = answer.Body.Close()
		}
		response <- err
	}()
	<-entered
	timer := time.NewTimer(3 * bound)
	defer timer.Stop()
	<-timer.C
	close(release)
	if err := <-response; err != nil {
		t.Fatalf("handler computation spent the answer's writing budget: %v", err)
	}
}

// deadlineRecorder records each write deadline the boundary sets on the connection.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(at time.Time) error {
	r.deadlines = append(r.deadlines, at)
	return nil
}

func TestAFlushedFrameClearsTheWriteDeadline(t *testing.T) {
	t.Parallel()
	recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	var flushed []time.Time
	handler := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		Declare(w, EventStream)
		w.Header().Set("Content-Type", "text/event-stream")
		BeginFrame(w)
		_, _ = io.WriteString(w, "data: first\n\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush the frame: %v", err)
		}
		flushed = slices.Clone(recorder.deadlines)
	}), Options{Bounds: Bounds{EventFrame: time.Minute}})
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/events", nil))
	if len(flushed) < 2 || flushed[len(flushed)-2].IsZero() || !flushed[len(flushed)-1].IsZero() {
		t.Fatalf("the write deadlines through the frame's flush = %v, want the frame's deadline, then none", flushed)
	}
}

func TestProductionAnswerBounds(t *testing.T) {
	t.Parallel()
	bounds := (Bounds{}).defaults()
	if bounds.Whole != 25*time.Second || bounds.Download != 20*time.Second || bounds.EventFrame != 10*time.Second {
		t.Fatalf("production bounds = %+v, want whole 25s, download write 20s, event frame 10s", bounds)
	}
}

func TestInvalidAnswerKindReturnsFixedInternalError(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { Declare(w, Kind(255)) }), Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}))
	defer server.Close()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 500 || string(body) != "{\"code\":\"INTERNAL\",\"error\":\"internal server error\"}\n" {
		t.Fatalf("invalid kind = %d %q %v", response.StatusCode, body, err)
	}
}

func TestPlainDeclareRefusesTheFixedEndKind(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { Declare(w, FixedEnd) }), Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}))
	defer server.Close()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("Declare(FixedEnd) answered %d, want 500: a fixed end needs DeclareUntil's end", response.StatusCode)
	}
}

// TestWholeAnswerHeadersMatchNetHTTP serves each handler with and without the boundary and
// requires the same status, body, Content-Length and chunking, so the final flush that observes an
// answer's last write sends what net/http alone would send.
func TestWholeAnswerHeadersMatchNetHTTP(t *testing.T) {
	t.Parallel()
	small := "a small whole answer"
	for _, row := range []struct {
		name   string
		handle func(http.ResponseWriter)
	}{
		{"small body", func(w http.ResponseWriter) { _, _ = io.WriteString(w, small) }},
		{"no body", func(http.ResponseWriter) {}},
		{"status then small body", func(w http.ResponseWriter) { w.WriteHeader(http.StatusCreated); _, _ = io.WriteString(w, small) }},
		{"body past net/http's buffer", func(w http.ResponseWriter) { _, _ = w.Write(bytes.Repeat([]byte("x"), 4096)) }},
		{"flushed small body", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, small)
			_ = http.NewResponseController(w).Flush()
		}},
		{"declared length", func(w http.ResponseWriter) { w.Header().Set("Content-Length", "5"); _, _ = io.WriteString(w, "hello") }},
		{"not modified", func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotModified) }},
	} {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { row.handle(w) })
		plain := httptest.NewServer(handler)
		wrapped := httptest.NewServer(Wrap(handler, Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}))
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			answer := func(server *httptest.Server) string {
				request, err := http.NewRequestWithContext(t.Context(), method, server.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				response, err := server.Client().Do(request)
				if err != nil {
					t.Fatalf("%s %s: %v", method, row.name, err)
				}
				defer func() { _ = response.Body.Close() }()
				body, err := io.ReadAll(response.Body)
				if err != nil {
					t.Fatalf("%s %s: read the body: %v", method, row.name, err)
				}
				return fmt.Sprintf("status %d, Content-Length %d, transfer %v, %d body bytes", response.StatusCode, response.ContentLength, response.TransferEncoding, len(body))
			}
			if got, want := answer(wrapped), answer(plain); got != want {
				t.Errorf("%s %s: %s through the answer boundary; net/http alone gives %s", method, row.name, got, want)
			}
		}
		plain.Close()
		wrapped.Close()
	}
}

func TestWholeAnswerWriteMillisecondsUseSuppliedClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	logged := &logtest.Buffer{}
	handler := accesslog.HandlerOn("/whole", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(201)
		fake.Advance(75 * time.Millisecond)
		_, _ = io.WriteString(w, "ok")
	}), fake, slog.New(slog.NewTextHandler(logged, nil)), nil)
	Wrap(handler, Options{Clock: fake}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/whole", nil))
	if !strings.Contains(logged.String(), "write_ms=75") || !strings.Contains(logged.String(), "status=201") {
		t.Fatalf("whole answer timing = %s", logged.String())
	}
}
