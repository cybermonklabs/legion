package httpanswer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const internalBody = `{"code":"INTERNAL","error":"internal server error"}` + "\n"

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

type pipeListener struct {
	conns chan net.Conn
	ended chan struct{}
}

func (l pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.ended:
		return nil, net.ErrClosed
	}
}

func (l pipeListener) Close() error   { close(l.ended); return nil }
func (l pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func listenPiped() (client net.Conn, listener net.Listener) {
	client, served := net.Pipe()
	piped := pipeListener{conns: make(chan net.Conn, 1), ended: make(chan struct{})}
	piped.conns <- served
	return client, piped
}

func servePiped(t testing.TB, handler http.Handler, options Options, head string) (client net.Conn, closed <-chan struct{}) {
	t.Helper()
	client, listener := listenPiped()
	ended := make(chan struct{})
	answers := Wrap(handler, options)
	var handling sync.WaitGroup
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handling.Add(1)
		defer handling.Done()
		answers.ServeHTTP(w, r)
	}), ConnState: func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed || state == http.StateHijacked {
			close(ended)
		}
	}}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
		<-ended
		handling.Wait()
	})
	if err := client.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(client, head); err != nil {
		t.Fatal(err)
	}
	return client, ended
}

func readPiped(t testing.TB, client net.Conn) *http.Response {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("read the answer's header: %v", err)
	}
	return response
}

func dialTransport(t *testing.T, listener *transportListener) (*net.TCPConn, *transportConn) {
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
	return client, <-listener.accepted
}

func openTransport(t *testing.T, listener *transportListener, path string) (*net.TCPConn, *bufio.Reader, *http.Response, *transportConn) {
	t.Helper()
	client, served := dialTransport(t, listener)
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
	const bound = time.Second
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

// TestDownloadsAndEventStreamsOutliveWholeAnswers serves each long-lived kind for more than three
// bounds of a whole answer and of its own writes, and then to a client that stops reading. The
// bubble's clock stands while the server works, so only the handler's pauses spend a bound.
func TestDownloadsAndEventStreamsOutliveWholeAnswers(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{Download, EventStream} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				const (
					whole    = time.Second
					perWrite = 4 * time.Second
					pause    = perWrite - time.Second
					frames   = 5
					frame    = "data: healthy\n\n"
				)
				client, closed := servePiped(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					Declare(w, kind)
					if kind == EventStream {
						w.Header().Set("Content-Type", "text/event-stream")
					}
					write := func(body string) error {
						if kind == EventStream {
							BeginFrame(w)
						}
						_, err := io.WriteString(w, body)
						return errors.Join(err, http.NewResponseController(w).Flush())
					}
					for range frames {
						if err := write(frame); err != nil {
							t.Errorf("write a frame that the client reads: %v", err)
							return
						}
						time.Sleep(pause)
					}
					if err := write(strings.Repeat("x", 8<<20)); err == nil {
						t.Error("the write that the client does not read ended without an error")
					}
				}), Options{Bounds: Bounds{Whole: whole, Download: perWrite, EventFrame: perWrite}}, "GET /answer HTTP/1.1\r\nHost: localhost\r\n\r\n")
				began := time.Now()
				response := readPiped(t, client)
				want := strings.Repeat(frame, frames)
				healthy := make([]byte, len(want))
				if _, err := io.ReadFull(response.Body, healthy); err != nil {
					t.Fatalf("a healthy answer was cut %s after its request: %v", time.Since(began), err)
				}
				if string(healthy) != want {
					t.Fatalf("the client read %q, want the frames the handler wrote, %q", healthy, want)
				}
				_, _ = testwait.Within(closed, time.Minute)
				if open, want := time.Since(began), frames*pause+perWrite; open != want {
					t.Fatalf("an answer whose client stopped reading stayed open for %s, want %s, its pauses and one per-write budget", open, want)
				}
			})
		})
	}
}

// TestWholeAnswerStartsAtTransportCommitment answers after the handler has worked for three bounds,
// before and behind its WriteHeader. The bubble's clock stands while the server works, so only the
// handler's own pause could spend the bound.
func TestWholeAnswerStartsAtTransportCommitment(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, http.StatusCreated} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				const bound = time.Second
				const answer = "late but within the writing bound"
				client, _ := servePiped(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if status != 0 {
						w.WriteHeader(status)
					}
					time.Sleep(3 * bound)
					_, _ = io.WriteString(w, answer)
				}), Options{Bounds: Bounds{Whole: bound}}, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
				response, err := http.ReadResponse(bufio.NewReader(client), nil)
				var body []byte
				if err == nil {
					body, err = io.ReadAll(response.Body)
				}
				if err != nil || string(body) != answer {
					t.Fatalf("handler computation after WriteHeader(%d) spent the answer's writing budget: read %q: %v", status, body, err)
				}
			})
		})
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines     []time.Time
	readDeadlines []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(at time.Time) error {
	r.deadlines = append(r.deadlines, at)
	return nil
}

func (r *deadlineRecorder) SetReadDeadline(at time.Time) error {
	r.readDeadlines = append(r.readDeadlines, at)
	return nil
}

func TestTheBoundarySetsAReadDeadlineOnABodyNotReadToItsEnd(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	deadline := []time.Time{start.Add(time.Minute)}
	inner := start.Add(2 * time.Minute)
	earlier := start.Add(30 * time.Second)
	for _, row := range []struct {
		name  string
		body  io.Reader
		inner []time.Time
		read  int
		toEnd bool
		want  []time.Time
	}{
		{"no body", nil, nil, 0, false, nil},
		{"body nothing read", strings.NewReader("abcde"), nil, 0, false, deadline},
		{"body partly read by an inner layer", strings.NewReader("abcde"), nil, 2, false, deadline},
		{"every byte read and its end not yet seen", strings.NewReader("abcde"), nil, 5, false, deadline},
		{"body read to its end", strings.NewReader("abcde"), nil, 0, true, nil},
		{"body whose end comes with its last bytes", iotest.DataErrReader(strings.NewReader("abcde")), nil, 5, false, nil},
		{"body partly read under an inner layer's own later read deadline", strings.NewReader("abcde"), []time.Time{inner}, 2, false, []time.Time{inner, start.Add(time.Minute)}},
		{"body partly read under an inner layer's own earlier read deadline", strings.NewReader("abcde"), []time.Time{earlier}, 2, false, []time.Time{earlier, earlier}},
		{"body partly read after an inner layer lifted its read deadline", strings.NewReader("abcde"), []time.Time{inner, {}}, 2, false, []time.Time{inner, {}, start.Add(time.Minute)}},
	} {
		recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		handler := Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, at := range row.inner {
				if err := http.NewResponseController(w).SetReadDeadline(at); err != nil {
					t.Errorf("%s: set the inner layer's read deadline: %v", row.name, err)
				}
			}
			switch {
			case row.toEnd:
				_, _ = io.Copy(io.Discard, r.Body)
			case row.read > 0:
				_, _ = io.ReadFull(r.Body, make([]byte, row.read))
			}
			w.WriteHeader(http.StatusNoContent)
		}), Options{Clock: clocktest.New(start), Bounds: Bounds{Whole: time.Minute}})
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/answer", row.body))
		if !slices.EqualFunc(recorder.readDeadlines, row.want, time.Time.Equal) {
			t.Errorf("%s: read deadlines = %v, want %v", row.name, recorder.readDeadlines, row.want)
		}
	}
}

func TestAFramesWritesAndItsFlushShareOneBudget(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	const bound = 10 * time.Second
	fake := clocktest.New(start)
	recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	frame := func(w http.ResponseWriter) {
		BeginFrame(w)
		for range 2 {
			fake.Advance(time.Second)
			_, _ = io.WriteString(w, "data: a frame in two writes\n\n")
		}
		fake.Advance(time.Second)
		_ = http.NewResponseController(w).Flush()
	}
	Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		Declare(w, EventStream)
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		frame(w)
		frame(w)
		fake.Advance(time.Minute)
	}), Options{Clock: fake, Bounds: Bounds{EventFrame: bound}}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/events", nil))
	want := []time.Time{start.Add(bound), start.Add(bound), start.Add(3*time.Second + bound), start.Add(66*time.Second + bound)}
	if !slices.EqualFunc(recorder.deadlines, want, time.Time.Equal) {
		t.Fatalf("write deadlines = %v, want %v: one at the header, one where each frame begins and one at the boundary's last flush", recorder.deadlines, want)
	}
}

type pacedConnection struct {
	*httptest.ResponseRecorder
	clock     *clocktest.Fake
	perSecond int
	deadline  time.Time
}

func (c *pacedConnection) SetWriteDeadline(at time.Time) error {
	c.deadline = at
	return nil
}

func (c *pacedConnection) Write(p []byte) (int, error) {
	c.clock.Advance(time.Duration(len(p)) * time.Second / time.Duration(c.perSecond))
	if c.clock.Now().After(c.deadline) {
		return 0, os.ErrDeadlineExceeded
	}
	return c.ResponseRecorder.Write(p)
}

func TestASteadyClientGetsADownloadThatOutlastsItsBound(t *testing.T) {
	t.Parallel()
	const bound = 20 * time.Second
	body := strings.Repeat("x", 1<<20)
	fake := clocktest.New(time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC))
	began := fake.Now()
	connection := &pacedConnection{ResponseRecorder: httptest.NewRecorder(), clock: fake, perSecond: 10 << 10}
	Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		Declare(w, Download)
		w.WriteHeader(http.StatusOK)
		if n, err := io.WriteString(w, body); err != nil {
			t.Errorf("the download's one write was cut after %d of %d bytes: %v", n, len(body), err)
		}
	}), Options{Clock: fake, Bounds: Bounds{Download: bound}}).ServeHTTP(connection, httptest.NewRequest(http.MethodGet, "/file", nil))
	if took := fake.Now().Sub(began); took < 2*bound || connection.Body.Len() != len(body) {
		t.Fatalf("the client got %d of %d bytes in %v, want all of them, over more than two bounds of %v", connection.Body.Len(), len(body), took, bound)
	}
}

func TestTheLoggedPanicHoldsItsWholeValue(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	joined := "joined read: " + strings.Repeat("x", 8<<10) + " stack of the read that panicked"
	handler := Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(joined) }), Options{Logger: slog.New(slog.NewTextHandler(logged, nil))})
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/joined", nil))
	if !strings.Contains(logged.String(), joined) {
		t.Fatalf("the panic's line does not hold its whole value: %.600s", logged.String())
	}
}

type timingOutBody struct{ timedOut bool }

func (b *timingOutBody) Read(p []byte) (int, error) {
	if !b.timedOut {
		b.timedOut = true
		return 0, os.ErrDeadlineExceeded
	}
	return copy(p, "abcde"), nil
}

func TestABodyWhoseReadTimedOutIsBoundedOnceTheInnerLayerLiftsItsDeadline(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	inner := start.Add(2 * time.Minute)
	for _, row := range []struct {
		name   string
		end    func(http.ResponseWriter)
		aborts bool
		want   []time.Time
	}{
		{"at commitment", func(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }, false, []time.Time{inner, {}, start.Add(time.Minute)}},
		{"at an abort", func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, true, []time.Time{inner, {}, start}},
	} {
		recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		handler := Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			controller := http.NewResponseController(w)
			if err := controller.SetReadDeadline(inner); err != nil {
				t.Errorf("%s: set the inner layer's read deadline: %v", row.name, err)
			}
			if _, err := r.Body.Read(make([]byte, 5)); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("%s: the inner layer's read = %v, want its timeout", row.name, err)
			}
			if err := controller.SetReadDeadline(time.Time{}); err != nil {
				t.Errorf("%s: lift the inner layer's read deadline: %v", row.name, err)
			}
			row.end(w)
		}), Options{Clock: clocktest.New(start), Bounds: Bounds{Whole: time.Minute}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		func() {
			defer func() {
				if recovered := recover(); (recovered == http.ErrAbortHandler) != row.aborts || (recovered != nil && recovered != http.ErrAbortHandler) {
					t.Errorf("%s: the panic reaching net/http = %v", row.name, recovered)
				}
			}()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/answer", &timingOutBody{}))
		}()
		if !slices.EqualFunc(recorder.readDeadlines, row.want, time.Time.Equal) {
			t.Errorf("%s: read deadlines = %v, want %v: a timeout is not the body's end", row.name, recorder.readDeadlines, row.want)
		}
	}
}

func TestA101BoundsTheReadOfABodyUntilAHijackTakesTheConnection(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	bound := start.Add(time.Minute)
	for _, row := range []struct {
		name   string
		writer func(*deadlineRecorder) http.ResponseWriter
		handle func(http.ResponseWriter)
		want   []time.Time
	}{
		{"a 101 that no hijack follows", nil, func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusSwitchingProtocols)
		}, []time.Time{bound}},
		{"a declared upgrade's 101 that no hijack follows", nil, func(w http.ResponseWriter) {
			Declare(w, Upgrade)
			w.WriteHeader(http.StatusSwitchingProtocols)
		}, []time.Time{bound}},
		{"a 101 that a hijack follows", func(r *deadlineRecorder) http.ResponseWriter { return hijackingRecorder{r} }, func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusSwitchingProtocols)
			if _, _, err := http.NewResponseController(w).Hijack(); err != nil {
				t.Errorf("hijack: %v", err)
			}
		}, []time.Time{bound}},
	} {
		recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		var w http.ResponseWriter = recorder
		if row.writer != nil {
			w = row.writer(recorder)
		}
		handler := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { row.handle(w) }), Options{Clock: clocktest.New(start), Bounds: Bounds{Whole: time.Minute}})
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/upgrade", strings.NewReader("abcde")))
		if !slices.EqualFunc(recorder.readDeadlines, row.want, time.Time.Equal) {
			t.Errorf("%s: read deadlines = %v, want %v", row.name, recorder.readDeadlines, row.want)
		}
	}
}

type failingWrites struct{ *deadlineRecorder }

func (failingWrites) Write([]byte) (int, error) { return 0, errors.New("the client went away") }

type hijackingRecorder struct{ *deadlineRecorder }

func (r hijackingRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	server, client := net.Pipe()
	_ = client.Close()
	conn := deadlineConn{Conn: server, recorder: r.deadlineRecorder}
	return conn, bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn)), nil
}

type deadlineConn struct {
	net.Conn
	recorder *deadlineRecorder
}

func (c deadlineConn) SetReadDeadline(at time.Time) error { return c.recorder.SetReadDeadline(at) }

func TestAnAbortSetsAReadDeadlineOfNowOnABodyNotReadToItsEnd(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	committed := start.Add(time.Minute)
	for _, row := range []struct {
		name   string
		body   io.Reader
		writer func(*deadlineRecorder) http.ResponseWriter
		handle func(http.ResponseWriter, *http.Request)
		want   []time.Time
	}{
		{"an abort before the header, the body partly read", strings.NewReader("abcde"), nil, func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadFull(r.Body, make([]byte, 2))
			panic(http.ErrAbortHandler)
		}, []time.Time{start}},
		{"an abort under an inner layer's own read deadline", strings.NewReader("abcde"), nil, func(w http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(w).SetReadDeadline(committed.Add(time.Minute))
			_, _ = io.ReadFull(r.Body, make([]byte, 2))
			panic(http.ErrAbortHandler)
		}, []time.Time{committed.Add(time.Minute), start}},
		{"an unexpected panic after the header", strings.NewReader("abcde"), nil, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_ = http.NewResponseController(w).Flush()
			panic("after the header")
		}, []time.Time{committed, start}},
		{"a failed write", strings.NewReader("abcde"), func(r *deadlineRecorder) http.ResponseWriter { return failingWrites{r} }, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 2*accesslog.BufferBeforeChunkingSize))
		}, []time.Time{committed, start}},
		{"an abort with no body", nil, nil, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, nil},
		{"an abort after the body ended", strings.NewReader("abcde"), nil, func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			panic(http.ErrAbortHandler)
		}, nil},
		{"an abort after a hijack", strings.NewReader("abcde"), func(r *deadlineRecorder) http.ResponseWriter { return hijackingRecorder{r} }, func(w http.ResponseWriter, _ *http.Request) {
			if _, _, err := http.NewResponseController(w).Hijack(); err != nil {
				t.Errorf("hijack: %v", err)
			}
			panic(http.ErrAbortHandler)
		}, nil},
	} {
		recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		var w http.ResponseWriter = recorder
		if row.writer != nil {
			w = row.writer(recorder)
		}
		handler := Wrap(http.HandlerFunc(row.handle), Options{Clock: clocktest.New(start), Bounds: Bounds{Whole: time.Minute}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		func() {
			defer func() {
				if recovered := recover(); recovered != http.ErrAbortHandler {
					t.Errorf("%s: the panic reaching net/http = %v, want http.ErrAbortHandler", row.name, recovered)
				}
			}()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/answer", row.body))
		}()
		if !slices.EqualFunc(recorder.readDeadlines, row.want, time.Time.Equal) {
			t.Errorf("%s: read deadlines = %v, want %v", row.name, recorder.readDeadlines, row.want)
		}
	}
}

func TestProductionAnswerBounds(t *testing.T) {
	t.Parallel()
	bounds := (Bounds{}).defaults()
	if bounds.Whole != 25*time.Second || bounds.Download != 20*time.Second || bounds.EventFrame != 10*time.Second || bounds.Read != 20*time.Second {
		t.Fatalf("production bounds = %+v, want whole 25s, download write 20s, event frame 10s, read 20s", bounds)
	}
}

func TestInvalidAnswerKindReturnsFixedInternalError(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000")
		Declare(w, Kind(255))
	}), Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}))
	defer server.Close()
	for method, policy := range map[string]string{http.MethodGet: "no-store", http.MethodPost: "private, no-cache"} {
		request, err := http.NewRequestWithContext(t.Context(), method, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != 500 || string(body) != "{\"code\":\"INTERNAL\",\"error\":\"internal server error\"}\n" {
			t.Errorf("%s of an invalid kind = %d %q %v", method, response.StatusCode, body, err)
		}
		if got := response.Header.Get("Cache-Control"); got != policy {
			t.Errorf("the fixed 500 of a %s carries Cache-Control %q, want %q", method, got, policy)
		}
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
	for _, row := range []struct {
		name  string
		flush bool
		want  string
	}{
		{"header flushed before the work", true, "write_ms=75"},
		{"header held until the handler returns", false, "write_ms=0"},
	} {
		fake := clocktest.New(time.Now())
		logged := &logtest.Buffer{}
		handler := accesslog.HandlerOn("/whole", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(201)
			if row.flush {
				_ = http.NewResponseController(w).Flush()
			}
			fake.Advance(75 * time.Millisecond)
			_, _ = io.WriteString(w, "ok")
		}), fake, slog.New(slog.NewTextHandler(logged, nil)), nil)
		Wrap(handler, Options{Clock: fake}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/whole", nil))
		if !strings.Contains(logged.String(), row.want) || !strings.Contains(logged.String(), "status=201") {
			t.Errorf("%s: whole answer timing = %s, want %s", row.name, logged.String(), row.want)
		}
	}
}

func awaitClosed(t *testing.T, served *transportConn, within time.Duration, what string) {
	t.Helper()
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case <-served.closed:
	case <-timer.C:
		t.Fatalf("%s: the connection is still open after %s", what, within)
	}
}

func TestTheFixedRefusalsTakeTheFormOfTheirPath(t *testing.T) {
	t.Parallel()
	const (
		internal        = `"code":"INTERNAL","error":"internal server error"}` + "\n"
		timeout         = `"code":"REQUEST_TIMEOUT","error":"the read ran past its 20s bound; send it again"}` + "\n"
		internalProblem = `{"type":"` + dispatchwire.ProblemTypeBase + `#internal","title":"Internal Server Error","status":500,"detail":"internal server error",` + internal
		timeoutProblem  = `{"type":"` + dispatchwire.ProblemTypeBase + `#request_timeout","title":"Service Unavailable","status":503,"detail":"the read ran past its 20s bound; send it again",` + timeout
	)
	for path, problem := range map[string]bool{
		"/api/v2/answer":       true,
		"/api/v2":              true,
		"/api/internal/answer": true,
		"/api/v2/_test/answer": true,
		"/api/v1/answer":       false,
		"/api/v20/answer":      false,
		"/healthz":             false,
	} {
		contentType, wantInternal, wantTimeout := "application/json", "{"+internal, "{"+timeout
		if problem {
			contentType, wantInternal, wantTimeout = "application/problem+json", internalProblem, timeoutProblem
		}
		fake := clocktest.New(time.Now())
		for code, row := range map[string]struct {
			want  string
			fault func(*http.Request)
		}{
			"INTERNAL": {wantInternal, func(*http.Request) { panic("the handler broke") }},
			"REQUEST_TIMEOUT": {wantTimeout, func(r *http.Request) {
				fake.Advance(readBound)
				<-r.Context().Done()
			}},
		} {
			want := row.want
			recorder, logged := httptest.NewRecorder(), &logtest.Buffer{}
			handler := accesslog.HandlerOn(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				accesslog.NoteRefusal(w, "EARLIER_REFUSAL")
				row.fault(r)
			}), fake, slog.New(slog.NewTextHandler(logged, nil)), nil)
			Wrap(handler, Options{Clock: fake, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			if got := recorder.Header().Get("Content-Type"); got != contentType || recorder.Body.String() != want {
				t.Errorf("GET %s answered %q as %q, want %q as %q", path, recorder.Body, got, want, contentType)
			}
			if line := logged.String(); !strings.Contains(line, " code="+code) || strings.Contains(line, "EARLIER_REFUSAL") {
				t.Errorf("GET %s logged %q, want code=%s alone", path, line, code)
			}
			if got := recorder.Header().Get("Content-Length"); got != strconv.Itoa(len(want)) {
				t.Errorf("GET %s answered Content-Length %q, want %d", path, got, len(want))
			}
		}
	}
}

func TestAPanicBehindAHeldHeaderAnswersTheFixed500(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	handler := accesslog.HandlerOn("/held", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "partial")
		panic("after a held header")
	}), nil, logger, nil)
	_, listener := startTransport(t, handler, Options{Logger: logger})
	_, _, response, _ := openTransport(t, listener, "/held")
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusInternalServerError || string(body) != internalBody {
		t.Fatalf("a panic behind a held 201 answered %d %q %v; want the fixed 500", response.StatusCode, body, err)
	}
	row := testwait.Until(t, "the recovered request's access-log row", func() (string, bool) {
		row := logged.Lines(`msg="` + accesslog.Message + `"`)
		return row, row != ""
	})
	if want := " status=500 "; !strings.Contains(row, want) {
		t.Errorf("the recovered row lacks %q: %s", want, row)
	}
	if want := fmt.Sprintf(" bytes=%d ", len(internalBody)); !strings.Contains(row, want) {
		t.Errorf("the recovered row counts what the handler wrote, not the fixed body it was sent (%q): %s", want, row)
	}
}

func TestARecoveredPanicAfterAClientCloseMarkIsLoggedAs500Aborted(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	closed, closeClient := context.WithCancel(context.Background())
	closeClient()
	handler := accesslog.HandlerOn("/closed", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !accesslog.MarkClosedByClient(w) {
			t.Error("MarkClosedByClient = false for a request its client closed")
		}
		panic("after the client's close")
	}), nil, logger, nil)
	recorder := httptest.NewRecorder()
	Wrap(handler, Options{Logger: logger}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/closed", nil).WithContext(closed))
	if recorder.Code != http.StatusInternalServerError || recorder.Body.String() != internalBody {
		t.Fatalf("the panic answered %d %q, want the fixed 500", recorder.Code, recorder.Body.String())
	}
	row := logged.Lines(`msg="` + accesslog.Message + `"`)
	for _, want := range []string{" status=500 ", " aborted=true"} {
		if !strings.Contains(row, want) {
			t.Errorf("the row of a recovered panic after a client-close mark lacks %q: %s", want, row)
		}
	}
}

type refusingDeadlines struct{ *httptest.ResponseRecorder }

func (refusingDeadlines) SetWriteDeadline(time.Time) error {
	return errors.New("the connection refuses its deadline")
}

func TestAPanicAfterA101WhoseDeadlineFailedIsAbortedWithoutTheFixed500(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	recorder := refusingDeadlines{httptest.NewRecorder()}
	handler := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusSwitchingProtocols)
		panic("after a 101 that never went out")
	}), Options{Metrics: registry, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Errorf("the panic reaching net/http = %v, want http.ErrAbortHandler", recovered)
			}
		}()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/upgrade", nil))
	}()
	if recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") != "" {
		t.Errorf("a panic after a 101 left %q with header %v, want no fixed 500", recorder.Body.String(), recorder.Header())
	}
	if counted := string(registry.Text(HandlerPanicsMetric)); !strings.Contains(counted, `answer="aborted"} 1`) {
		t.Errorf("a panic after a 101 counted %s, want answer=\"aborted\"", counted)
	}
}

type pacedSource struct {
	ctx    context.Context
	chunks int
	pause  time.Duration
	end    error
}

func (s *pacedSource) Read(p []byte) (int, error) {
	if s.chunks == 0 {
		return 0, s.end
	}
	s.chunks--
	timer := time.NewTimer(s.pause)
	<-timer.C
	if s.ctx != nil && s.ctx.Err() != nil {
		return 0, s.ctx.Err()
	}
	n := min(len(p), 1<<10)
	return copy(p, strings.Repeat("x", n)), nil
}

// TestADownloadsWriteBudgetStartsAfterItsSourceRead serves a download whose source takes two
// download bounds for each chunk and stops once the request's context ends. A download commits at
// a write, after the source read that the write carries, so its read deadline starts there too: a
// request body that the handler left unread, sent in full after the request's head, is discarded
// under that deadline as the header goes out, and the client reads the whole download.
func TestADownloadsWriteBudgetStartsAfterItsSourceRead(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	const chunks = 16
	for _, row := range []struct {
		name string
		body string
	}{
		{"no request body", ""},
		{"an unread request body sent in full after the head", "abcde"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				head := "GET /download HTTP/1.1\r\nHost: localhost\r\n\r\n"
				if row.body != "" {
					head = fmt.Sprintf("POST /download HTTP/1.1\r\nHost: localhost\r\nContent-Length: %d\r\n\r\n", len(row.body))
				}
				entered := make(chan struct{})
				client, _ := servePiped(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(entered)
					Declare(w, Download)
					w.Header().Set("Content-Length", fmt.Sprint(chunks<<10))
					_, _ = io.Copy(w, &pacedSource{ctx: r.Context(), chunks: chunks, pause: 2 * bound, end: io.EOF})
				}), Options{Bounds: Bounds{Download: bound}}, head)
				<-entered
				if row.body != "" {
					if _, err := io.WriteString(client, row.body); err != nil {
						t.Fatal(err)
					}
				}
				body, err := io.ReadAll(readPiped(t, client).Body)
				if err != nil || len(body) != chunks<<10 {
					t.Fatalf("a download whose source takes %s per chunk, behind a %s write bound, gave %d of %d bytes: %v", 2*bound, bound, len(body), chunks<<10, err)
				}
			})
		})
	}
}

func TestADownloadSourcesDeadlineErrorIsNoWriteCut(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	handler := accesslog.HandlerOn("/download", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		Declare(w, Download)
		w.Header().Set("Content-Length", fmt.Sprint(4<<10))
		_, _ = io.Copy(w, &pacedSource{chunks: 1, end: fmt.Errorf("object store read: %w", os.ErrDeadlineExceeded)})
	}), nil, slog.New(slog.NewTextHandler(logged, nil)), nil)
	_, listener := startTransport(t, handler, Options{Bounds: Bounds{Download: time.Second}})
	_, _, _, served := openTransport(t, listener, "/download")
	awaitClosed(t, served, 2*time.Second, "a download cut short by its source")
	if row := logged.String(); !strings.Contains(row, "status=200") || strings.Contains(row, "cut=write_deadline") {
		t.Fatalf("the source's deadline error was logged as a write cut: %s", row)
	}
}

func TestAnUnreadRequestBodyHoldsTheDrainNoLongerThanTheAnswer(t *testing.T) {
	t.Parallel()
	const bound = 300 * time.Millisecond
	for _, row := range []struct {
		name    string
		request string
		close   bool
	}{
		{"two of five body bytes", "POST /answer HTTP/1.1\r\nHost: localhost\r\nContent-Length: 5\r\n\r\nab", false},
		{"two of five body bytes, answered with Connection: close", "POST /answer HTTP/1.1\r\nHost: localhost\r\nContent-Length: 5\r\n\r\nab", true},
		{"body held back for 100-continue", "POST /answer HTTP/1.1\r\nHost: localhost\r\nExpect: 100-continue\r\nContent-Length: 5\r\n\r\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			returned := make(chan struct{})
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				defer close(returned)
				if row.close {
					w.Header().Set("Connection", "close")
				}
				w.WriteHeader(http.StatusNoContent)
			})
			server, listener := startTransport(t, handler, Options{Bounds: Bounds{Whole: bound}})
			client, served := dialTransport(t, listener)
			sent := time.Now()
			if _, err := fmt.Fprint(client, row.request); err != nil {
				t.Fatal(err)
			}
			<-returned
			drain, cancel := context.WithDeadline(t.Context(), sent.Add(bound+2*time.Second))
			defer cancel()
			drained := make(chan error, 1)
			go func() { drained <- server.Shutdown(drain) }()
			awaitClosed(t, served, time.Until(sent.Add(bound+time.Second)), "an answer to an unread body")
			if err := <-drained; err != nil {
				t.Fatalf("shutdown did not drain %s after the request: %v", time.Since(sent), err)
			}
		})
	}
}

func TestAGetStreamWithNoBodyOutlivesTheReadBound(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const bound = 3 * time.Second
		const frames = 12
		ended := make(chan error, 1)
		client, _ := servePiped(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Declare(w, EventStream)
			w.Header().Set("Content-Type", "text/event-stream")
			for frame := range frames {
				BeginFrame(w)
				_, _ = fmt.Fprintf(w, "data: %d\n\n", frame)
				_ = http.NewResponseController(w).Flush()
				_, _ = testwait.Within(r.Context().Done(), bound/3)
			}
			ended <- r.Context().Err()
			BeginFrame(w)
			_, _ = io.WriteString(w, "data: end\n\n")
		}), Options{Bounds: Bounds{Whole: bound, EventFrame: bound}}, "GET /events HTTP/1.1\r\nHost: localhost\r\n\r\n")
		response := readPiped(t, client)
		stream, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK || !strings.HasSuffix(string(stream), "data: end\n\n") {
			t.Fatalf("the stream answered %d and ended before its last frame, after %q: %v", response.StatusCode, stream, err)
		}
		if err := <-ended; err != nil {
			t.Fatalf("the request's context ended during a %s GET stream with no body: %v", frames*bound/3, err)
		}
	})
}
