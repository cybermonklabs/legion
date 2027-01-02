package httpanswer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	momentBound  = 150 * time.Millisecond
	momentLong   = time.Minute
	momentMargin = time.Second

	terminatorBound = time.Second
)

var momentPayload = strings.Repeat("x", 3000)

var netHTTPsPendingReadAbort = time.Unix(1, 0)

type momentCall struct {
	at    time.Time
	read  bool
	value time.Time
}

type momentConn struct {
	net.Conn
	stallsTerminator bool
	mu               sync.Mutex
	calls            []momentCall
	background       int
	hijack           int
	abort            int
	stallErr         error
	readAt           time.Time
	writeAt          time.Time
	closed           chan struct{}
	closing          sync.Once
	closedAt         time.Time
}

func (c *momentConn) record(read, write, hijack bool, value time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if read {
		c.calls = append(c.calls, momentCall{at: now, read: true, value: value})
		c.readAt = value
	}
	if write {
		c.calls = append(c.calls, momentCall{at: now, value: value})
		c.writeAt = value
	}
	if hijack && c.hijack < 0 {
		c.hijack = len(c.calls)
	}
}

func (c *momentConn) SetReadDeadline(at time.Time) error {
	c.record(true, false, false, at)
	return c.Conn.SetReadDeadline(at)
}

func (c *momentConn) SetWriteDeadline(at time.Time) error {
	c.record(false, true, false, at)
	return c.Conn.SetWriteDeadline(at)
}

func (c *momentConn) SetDeadline(at time.Time) error {
	c.record(true, true, true, at)
	return c.Conn.SetDeadline(at)
}

func (c *momentConn) Read(p []byte) (int, error) {
	if len(p) == 1 {
		c.mu.Lock()
		if c.background < 0 {
			c.background = len(c.calls)
		}
		c.mu.Unlock()
	}
	return c.Conn.Read(p)
}

func (c *momentConn) Close() error {
	c.markClosed()
	return c.Conn.Close()
}

func (c *momentConn) CloseWrite() error {
	c.markClosed()
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Conn.Close()
}

func (c *momentConn) markClosed() {
	c.closing.Do(func() {
		c.mu.Lock()
		c.closedAt = time.Now()
		c.mu.Unlock()
		close(c.closed)
	})
}

func (c *momentConn) deadlines() (read, write time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readAt, c.writeAt
}

func (c *momentConn) markAborted() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.abort = len(c.calls)
}

func (c *momentConn) stallError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stallErr
}

func (c *momentConn) snapshot() (calls []momentCall, background, hijack, abort int, closedAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]momentCall(nil), c.calls...), c.background, c.hijack, c.abort, c.closedAt
}

type momentListener struct {
	net.Listener
	accepted         chan *momentConn
	stallsTerminator bool
}

func (l *momentListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if socket, ok := conn.(*net.TCPConn); ok {
		if err := socket.SetWriteBuffer(4096); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	wrapped := &momentConn{Conn: conn, stallsTerminator: l.stallsTerminator, background: -1, hijack: -1, abort: -1, closed: make(chan struct{})}
	l.accepted <- wrapped
	return wrapped, nil
}

type momentConnKey struct{}

func startMoments(t testing.TB, raw net.Listener, handler http.Handler, options Options, stallsTerminator bool) *momentListener {
	t.Helper()
	listener := &momentListener{Listener: raw, accepted: make(chan *momentConn, 4), stallsTerminator: stallsTerminator}
	boundary := Wrap(handler, options)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				recovered := recover()
				if recovered == http.ErrAbortHandler {
					r.Context().Value(momentConnKey{}).(*momentConn).markAborted()
				}
				if recovered != nil {
					panic(recovered)
				}
			}()
			boundary.ServeHTTP(w, r)
		}),
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, momentConnKey{}, conn)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
	})
	return listener
}

func (c *momentConn) Write(p []byte) (int, error) {
	if c.stallsTerminator && string(p) == "0\r\n\r\n" {
		if err := c.fill(); err != nil {
			c.mu.Lock()
			c.stallErr = err
			c.mu.Unlock()
			return 0, err
		}
	}
	return c.Conn.Write(p)
}

func (c *momentConn) fill() error {
	socket := c.Conn.(*net.TCPConn)
	raw, err := socket.SyscallConn()
	if err != nil {
		return err
	}
	chunk := make([]byte, 64<<10)
	for {
		if err := socket.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			return err
		}
		called, written := false, 0
		var refused error
		err := raw.Write(func(fd uintptr) bool {
			called = true
			for {
				n, err := syscall.Write(int(fd), chunk)
				written += max(n, 0)
				switch {
				case errors.Is(err, syscall.EAGAIN):
					return false
				case err != nil && !errors.Is(err, syscall.EINTR):
					refused = err
					return true
				}
			}
		})
		if refused != nil {
			return fmt.Errorf("fill the connection's send queue: %w", refused)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return fmt.Errorf("fill the connection's send queue: %w", err)
		}
		if called && written == 0 {
			break
		}
	}
	_, write := c.deadlines()
	return socket.SetWriteDeadline(write)
}

type momentClient uint8

const (
	stalledReader momentClient = iota
	heldBody
	steadyReader
	resettingClient
	slowSender
	terminatorReader
)

func (c momentClient) String() string {
	return [...]string{"a client that stops reading", "a client that holds back the body's last byte", "a steady client", "a client that resets", "a client that sends its body slowly", "a client that stops reading before the chunk terminator"}[c]
}

func (c momentClient) piped() bool { return c == heldBody || c == steadyReader }

type momentEnding uint8

const (
	endNormal momentEnding = iota
	endAbortBeforeCommit
	endAbortAfterWrite
	endPanicBeforeHeader
	endPanicAfterHeader
	endPanicAfterReadDeadline
	endFailedWrite
)

func (e momentEnding) String() string {
	return [...]string{"normal", "an abort before commitment", "an abort after a write", "a panic before the header", "a panic after the header", "a panic before the header after an inner read deadline", "a failed write"}[e]
}

type momentWant uint8

const (
	wantAnswered momentWant = iota
	wantCut
	wantCutUnlessSent
	wantPlainAbort
	wantPanic500
	wantPanicAbort
	wantClientClose
)

type momentReport func(format string, args ...any)

type momentCell struct {
	name     string
	method   string
	body     string
	size     int
	client   momentClient
	bounds   Bounds
	handler  func(report momentReport) http.HandlerFunc
	closes   time.Duration
	least    time.Duration
	want     momentWant
	status   int
	panicked bool
	hijacked bool
	answer   string
	unlogged bool
}

type momentKind struct {
	name     string
	method   string
	status   int
	whole    bool
	discards bool
	fresh    bool
	hijacks  bool
	declare  func(w http.ResponseWriter, bound time.Duration)
	answer   func(report momentReport, w http.ResponseWriter) (done func())
	steady   string
}

func writePayload(_ momentReport, w http.ResponseWriter) func() {
	_, _ = io.WriteString(w, momentPayload)
	return nil
}

func refusedBody(status int) func(momentReport, http.ResponseWriter) func() {
	return func(_ momentReport, w http.ResponseWriter) func() {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "x")
		return nil
	}
}

func momentKinds() []momentKind {
	frame := "data: " + momentPayload + "\n\n"
	return []momentKind{
		{name: "whole", method: http.MethodGet, status: http.StatusOK, whole: true, discards: true, answer: writePayload, steady: momentPayload},
		{name: "download", method: http.MethodGet, status: http.StatusOK, discards: true, fresh: true,
			declare: func(w http.ResponseWriter, _ time.Duration) { Declare(w, Download) }, answer: writePayload, steady: momentPayload},
		{name: "event stream", method: http.MethodGet, status: http.StatusOK, discards: true, fresh: true,
			declare: func(w http.ResponseWriter, _ time.Duration) {
				Declare(w, EventStream)
				w.Header().Set("Content-Type", "text/event-stream")
			},
			answer: func(_ momentReport, w http.ResponseWriter) func() {
				BeginFrame(w)
				_, _ = io.WriteString(w, frame)
				return nil
			}, steady: frame},
		{name: "streamed listing", method: http.MethodGet, status: http.StatusOK, discards: true,
			declare: func(w http.ResponseWriter, bound time.Duration) { DeclareUntil(w, time.Now().Add(bound)) }, answer: writePayload, steady: momentPayload},
		{name: "HEAD", method: http.MethodHead, status: http.StatusOK, whole: true, discards: true, answer: writePayload},
		{name: "204", method: http.MethodGet, status: http.StatusNoContent, whole: true, answer: refusedBody(http.StatusNoContent)},
		{name: "304", method: http.MethodGet, status: http.StatusNotModified, whole: true, answer: refusedBody(http.StatusNotModified)},
		{name: "101 then a hijack", method: http.MethodGet, status: http.StatusSwitchingProtocols, whole: true, discards: true, hijacks: true,
			answer: func(report momentReport, w http.ResponseWriter) func() {
				w.WriteHeader(http.StatusSwitchingProtocols)
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					report("hijack: %v", err)
					return nil
				}
				if read, write := conn.(*momentConn).deadlines(); !read.IsZero() || !write.IsZero() {
					report("the hijacked socket holds the read deadline %v and the write deadline %v, want none of the answer's", read, write)
				}
				return func() { _ = conn.Close() }
			}},
		{name: "101 without a hijack", method: http.MethodGet, status: http.StatusSwitchingProtocols, whole: true, answer: refusedBody(http.StatusSwitchingProtocols)},
	}
}

func (k momentKind) bounds(kind, whole time.Duration) Bounds {
	bounds := Bounds{Whole: whole, Download: momentLong, EventFrame: momentLong}
	switch {
	case k.whole:
		bounds.Whole = min(kind, whole)
	case k.name == "download":
		bounds.Download = kind
	case k.name == "event stream":
		bounds.EventFrame = kind
	}
	return bounds
}

func (k momentKind) handle(ending momentEnding, kind, inner time.Duration) func(momentReport) http.HandlerFunc {
	return func(report momentReport) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if k.declare != nil {
				k.declare(w, kind)
			}
			switch ending {
			case endAbortBeforeCommit:
				panic(http.ErrAbortHandler)
			case endPanicBeforeHeader:
				panic("a panic before the header")
			case endPanicAfterReadDeadline:
				if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(inner)); err != nil {
					report("set the inner layer's read deadline: %v", err)
				}
				panic("a panic before the header, after an inner read deadline")
			case endFailedWrite:
				<-r.Context().Done()
			}
			done := k.answer(report, w)
			switch ending {
			case endAbortAfterWrite:
				panic(http.ErrAbortHandler)
			case endPanicAfterHeader:
				panic("a panic after the header")
			}
			if done != nil {
				done()
			}
		}
	}
}

func (k momentKind) cell(ending momentEnding, client momentClient) momentCell {
	kind, whole, inner := momentLong, momentLong, momentLong
	cell := momentCell{
		name:   fmt.Sprintf("%s/%s/%s", k.name, ending, client),
		method: k.method,
		client: client,
		status: k.status,
	}
	if client == heldBody {
		cell.size, cell.body = 5, "abcd"
	}
	held := client == heldBody
	switch ending {
	case endNormal:
		kind, cell.closes = momentBound, momentBound
		switch {
		case held:
			cell.least = momentBound
			if !k.fresh && !k.hijacks {
				cell.want = wantCutUnlessSent
			}
		case !k.hijacks:
			cell.want = wantCut
		}
	case endAbortBeforeCommit:
		cell.want, cell.status = wantPlainAbort, http.StatusInternalServerError
	case endAbortAfterWrite, endPanicAfterHeader:
		cell.want = wantPlainAbort
		if ending == endPanicAfterHeader {
			cell.want, cell.panicked = wantPanicAbort, true
		}
		if (client == stalledReader && k.hijacks) || (held && k.discards) {
			kind, cell.closes = momentBound, momentBound
			if held {
				cell.least = momentBound
			}
		}
	case endPanicBeforeHeader:
		whole, cell.closes, cell.want, cell.panicked = momentBound, momentBound, wantPanic500, true
		if held {
			cell.least = momentBound
		}
	case endPanicAfterReadDeadline:
		cell.closes, cell.want, cell.panicked = momentBound, wantPanic500, true
		if held {
			inner, cell.least = momentBound, momentBound
		} else {
			whole, cell.size, cell.body = momentBound, 5, "abcde"
		}
	case endFailedWrite:
		cell.want = wantClientClose
	}
	cell.hijacked = k.hijacks && ending != endAbortBeforeCommit && ending != endPanicBeforeHeader && ending != endPanicAfterReadDeadline
	cell.bounds = k.bounds(kind, whole)
	cell.handler = k.handle(ending, kind, inner)
	return cell
}

func (k momentKind) steadyCell() momentCell {
	return momentCell{
		name:    fmt.Sprintf("%s/%s/%s", k.name, endNormal, steadyReader),
		method:  k.method,
		client:  steadyReader,
		status:  k.status,
		bounds:  k.bounds(momentBound, momentBound),
		handler: k.handle(endNormal, momentBound, momentLong),
		closes:  -1,
		answer:  k.steady,
	}
}

func (k momentKind) terminatorCell() momentCell {
	return momentCell{
		name:    fmt.Sprintf("%s/net/http's chunk terminator after the boundary's last flush/%s", k.name, terminatorReader),
		method:  k.method,
		client:  terminatorReader,
		status:  k.status,
		bounds:  k.bounds(terminatorBound, terminatorBound),
		handler: k.handle(endNormal, terminatorBound, momentLong),
		closes:  terminatorBound,
	}
}

func lateReturn(kind Kind, unlogged bool) momentCell {
	name, answer := "download", momentPayload+"tail"
	bounds := Bounds{Whole: momentLong, Download: momentBound, EventFrame: momentLong}
	if kind == EventStream {
		name, answer = "event stream", "data: one\n\ndata: two\n\n"
		bounds.Download, bounds.EventFrame = momentLong, momentBound
	}
	moment := "finishRequest's final flush and chunk terminator after a return two bounds past the last write"
	if unlogged {
		moment += ", on a mount with no access-log line"
	}
	return momentCell{
		name:     name + "/" + moment + "/" + steadyReader.String(),
		unlogged: unlogged,
		method:   http.MethodGet,
		client:   steadyReader,
		status:   http.StatusOK,
		bounds:   bounds,
		closes:   -1,
		answer:   answer,
		handler: func(momentReport) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				Declare(w, kind)
				if kind == EventStream {
					w.Header().Set("Content-Type", "text/event-stream")
					BeginFrame(w)
					_, _ = io.WriteString(w, "data: one\n\n")
					_ = http.NewResponseController(w).Flush()
					BeginFrame(w)
					_, _ = io.WriteString(w, "data: two\n\n")
				} else {
					_, _ = io.WriteString(w, momentPayload)
					_, _ = io.WriteString(w, "tail")
				}
				testwait.Pause(2 * momentBound)
			}
		},
	}
}

func slowSenderCell(closing bool) momentCell {
	name := "whole 413 after an inner layer's own read deadline/net/http's discard at the header/" + slowSender.String()
	if closing {
		name = "whole 413 with Connection: close after an inner layer's own read deadline/the body's close in finishRequest/" + slowSender.String()
	}
	return momentCell{
		name:   name,
		method: http.MethodPost,
		size:   200 << 10,
		client: slowSender,
		status: http.StatusRequestEntityTooLarge,
		bounds: Bounds{Whole: momentLong, Download: momentLong, EventFrame: momentLong},
		closes: momentBound,
		handler: func(report momentReport) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(momentBound)); err != nil {
					report("set the inner layer's read deadline: %v", err)
				}
				if _, err := io.Copy(io.Discard, r.Body); !errors.Is(err, os.ErrDeadlineExceeded) {
					report("the inner layer's read of the slow body = %v, want its own deadline", err)
				}
				if closing {
					w.Header().Set("Connection", "close")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				_, _ = io.WriteString(w, `{"code":"REQUEST_TOO_LARGE"}`)
			}
		},
	}
}

func momentCells() []momentCell {
	var cells []momentCell
	for _, kind := range momentKinds() {
		for _, ending := range []momentEnding{endNormal, endAbortBeforeCommit, endAbortAfterWrite, endPanicBeforeHeader, endPanicAfterHeader, endPanicAfterReadDeadline} {
			for _, client := range []momentClient{stalledReader, heldBody} {
				cells = append(cells, kind.cell(ending, client))
			}
		}
		if !kind.hijacks {
			cells = append(cells, kind.cell(endFailedWrite, resettingClient))
		}
		if kind.status != http.StatusSwitchingProtocols {
			cells = append(cells, kind.steadyCell())
		}
		if kind.steady != "" {
			cells = append(cells, kind.terminatorCell())
		}
	}
	cells = append(cells, lateReturn(Download, false), lateReturn(EventStream, false), lateReturn(Download, true), lateReturn(EventStream, true), slowSenderCell(false), slowSenderCell(true))
	resetBounds := Bounds{Whole: momentLong, Download: momentLong, EventFrame: momentLong}
	cutBounds := Bounds{Whole: momentBound, Download: momentLong, EventFrame: momentLong}
	for _, size := range []int{20, accesslog.BufferBeforeChunkingSize, accesslog.BufferBeforeChunkingSize + 1, 10 * accesslog.BufferBeforeChunkingSize} {
		cells = append(cells, momentCell{
			name:   fmt.Sprintf("row/a client that left before an answer of %d bytes/%s", size, resettingClient),
			method: http.MethodGet, client: resettingClient, status: http.StatusOK, bounds: resetBounds, want: wantClientClose,
			handler: func(momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					<-r.Context().Done()
					_, _ = io.WriteString(w, strings.Repeat("x", size))
				}
			},
		})
	}
	cells = append(cells,
		momentCell{
			name:   "event stream/net/http's discard of a small body at the header, then a pause/" + steadyReader.String(),
			method: http.MethodPost, size: 5, body: "abcde", client: steadyReader, status: http.StatusOK,
			bounds: Bounds{Whole: momentLong, Download: momentLong, EventFrame: momentBound}, closes: -1,
			answer: "data: one\n\ndata: two\n\n",
			handler: func(momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					Declare(w, EventStream)
					w.Header().Set("Content-Type", "text/event-stream")
					BeginFrame(w)
					_, _ = io.WriteString(w, "data: one\n\n")
					_ = http.NewResponseController(w).Flush()
					if _, closed := testwait.Within(r.Context().Done(), 3*momentBound); closed {
						accesslog.MarkClosedByClient(w)
						return
					}
					BeginFrame(w)
					_, _ = io.WriteString(w, "data: two\n\n")
				}
			},
		},
		momentCell{
			name:   "204/an inner layer's read times out and it lifts its deadline/" + heldBody.String(),
			method: http.MethodPost, size: 5, body: "abcd", client: heldBody, status: http.StatusNoContent,
			bounds: cutBounds, closes: momentBound + momentBound/2, least: momentBound + momentBound/2, want: wantCutUnlessSent,
			handler: func(report momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					controller := http.NewResponseController(w)
					if err := controller.SetReadDeadline(time.Now().Add(momentBound / 2)); err != nil {
						report("set the inner layer's read deadline: %v", err)
					}
					if _, err := io.ReadFull(r.Body, make([]byte, 5)); !errors.Is(err, os.ErrDeadlineExceeded) {
						report("the inner layer's read = %v, want its own deadline", err)
					}
					if err := controller.SetReadDeadline(time.Time{}); err != nil {
						report("lift the inner layer's read deadline: %v", err)
					}
					w.WriteHeader(http.StatusNoContent)
				}
			},
		},
		momentCell{
			name:   "whole with Connection: close/the body's close in finishRequest/" + heldBody.String(),
			method: http.MethodPost, size: 5, body: "abcd", client: heldBody, status: http.StatusOK,
			bounds: cutBounds, closes: momentBound, least: momentBound,
			handler: func(momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Connection", "close")
					_, _ = io.WriteString(w, "a small answer")
				}
			},
		},
		momentCell{
			name:   "download/a short body held until the last flush/" + stalledReader.String(),
			method: http.MethodGet, client: stalledReader, status: http.StatusOK,
			bounds: Bounds{Whole: momentLong, Download: momentBound, EventFrame: momentLong},
			closes: momentBound, want: wantCut,
			handler: func(momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					Declare(w, Download)
					_, _ = io.WriteString(w, "a short download")
				}
			},
		},
		momentCell{
			name:   "HEAD/net/http's header after the return/" + stalledReader.String(),
			method: http.MethodHead, client: stalledReader, status: http.StatusOK, bounds: cutBounds,
			closes: momentBound, want: wantCut,
			handler: func(momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("X-Answer", "a header alone") }
			},
		},
		momentCell{
			name:   "row/a panic after commitment over a client close/" + resettingClient.String(),
			method: http.MethodGet, client: resettingClient, status: http.StatusOK, bounds: resetBounds,
			want: wantPanicAbort, panicked: true,
			handler: func(report momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					<-r.Context().Done()
					if !accesslog.MarkClosedByClient(w) {
						report("MarkClosedByClient = false for a request its client reset")
					}
					_, _ = io.WriteString(w, momentPayload)
					_ = http.NewResponseController(w).Flush()
					panic("after the client's close")
				}
			},
		},
		momentCell{
			name:   "row/a client close over an abort panic/" + resettingClient.String(),
			method: http.MethodGet, client: resettingClient, status: http.StatusOK, bounds: resetBounds,
			want: wantClientClose,
			handler: func(report momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					<-r.Context().Done()
					if !accesslog.MarkClosedByClient(w) {
						report("MarkClosedByClient = false for a request its client reset")
					}
					panic(http.ErrAbortHandler)
				}
			},
		},
		momentCell{
			name:   "row/a client close over a failed write/" + resettingClient.String(),
			method: http.MethodGet, client: resettingClient, status: http.StatusOK, bounds: resetBounds,
			want: wantClientClose,
			handler: func(report momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					<-r.Context().Done()
					_, _ = io.WriteString(w, momentPayload)
					if err := http.NewResponseController(w).Flush(); err == nil {
						report("a flush to a client that reset succeeded")
					}
					if !accesslog.MarkClosedByClient(w) {
						report("MarkClosedByClient = false after a failed write to a client that reset")
					}
				}
			},
		},
		momentCell{
			name:   "row/a deadline cut over an abort panic/" + stalledReader.String(),
			method: http.MethodGet, client: stalledReader, status: http.StatusOK, bounds: cutBounds,
			closes: momentBound, want: wantCut,
			handler: func(report momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, momentPayload)
					if err := http.NewResponseController(w).Flush(); err == nil {
						report("a flush to a client that stopped reading succeeded")
					}
					panic(http.ErrAbortHandler)
				}
			},
		},
		momentCell{
			name:   "row/a deadline cut over a panic after commitment/" + stalledReader.String(),
			method: http.MethodGet, client: stalledReader, status: http.StatusOK, bounds: cutBounds,
			closes: momentBound, want: wantCut, panicked: true,
			handler: func(report momentReport) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, momentPayload)
					if err := http.NewResponseController(w).Flush(); err == nil {
						report("a flush to a client that stopped reading succeeded")
					}
					panic("after a deadline cut")
				}
			},
		},
	)
	return cells
}

// TestNetHTTPsMomentsEndWithinTheirAnswersBound serves each kind of answer, ending and client
// behaviour on a real http.Server, whose connections record each deadline net/http and the boundary
// set. A cell whose client only reads the answer or holds back the body's last byte runs on an
// in-memory connection in a bubble, whose clock stands while the server works, so a machine that
// stops for a moment spends none of its bound. That bubble ends a margin after its cell, since
// net/http can wait half a second before it closes a connection. The others need a socket: its send
// queue fills, or its client resets it or sends while the server closes, as the client that sends its
// body slowly and then reads its answer does. Each cell's connection closes within
// the bound that its kind, its abort or its inner layer gives it, plus a margin, and no earlier
// than a discard's due. Its access-log row, where its mount writes one, holds its one outcome;
// net/http writes a chunk terminator after that row, so a terminator cut at its deadline leaves the
// row answered. A terminator cell fills the connection's send queue before that write, so the write
// waits for its deadline, and fails where the fill fails. A discard that ends at the due its write
// deadline shares is followed by net/http's header write, which that deadline cuts only where its
// own timer has fired by then: that row is a cut, or answered where the client received the header.
// The client that holds back a byte reads each write whole, since the deadline could cut a write
// between two reads, after the header. A hijacked socket holds no deadline of the answer, the
// boundary sets none after the hijack (net/http's hijack is its connection's only SetDeadline
// call), and the next request on a kept connection starts with none. Once net/http's background
// read began (its one-byte read, which starts at the body's end), every read deadline set is zero
// or an abort's: net/http's own abort of its pending read (time.Unix(1, 0), lifted at once), or the
// boundary's, which sets the write deadline and then the read deadline to the one moment it aborts
// at, as its last deadlines before it panics with http.ErrAbortHandler. Any other, passed or not,
// fires in that read, and net/http then cancels the request.
func TestNetHTTPsMomentsEndWithinTheirAnswersBound(t *testing.T) {
	t.Parallel()
	for _, cell := range momentCells() {
		t.Run(cell.name, func(t *testing.T) {
			t.Parallel()
			if cell.client.piped() {
				testwait.Bubble(t, func(t testing.TB) {
					t.Cleanup(func() { time.Sleep(momentMargin) })
					runMomentCell(t, cell)
				})
				return
			}
			runMomentCell(t, cell)
		})
	}
}

func (c momentClient) connect(t testing.TB) (client net.Conn, listener net.Listener) {
	t.Helper()
	if c.piped() {
		client, listener = listenPiped()
		t.Cleanup(func() { _ = client.Close() })
		return client, listener
	}
	raw, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	socket, err := net.DialTCP("tcp", nil, raw.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	if err := socket.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	return socket, raw
}

func runMomentCell(t testing.TB, cell momentCell) {
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	registry := metrics.New()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releasing sync.Once
	t.Cleanup(func() { releasing.Do(func() { close(release) }) })
	next := make(chan [2]time.Time, 1)
	var reported sync.Mutex
	var problems []string
	handle := cell.handler(func(format string, args ...any) {
		reported.Lock()
		defer reported.Unlock()
		problems = append(problems, fmt.Sprintf(format, args...))
	})
	var route http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		handle(w, r)
	})
	if !cell.unlogged {
		route = accesslog.HandlerOn("/", route, nil, logger, nil)
	}
	client, raw := cell.client.connect(t)
	listener := startMoments(t, raw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			read, write := r.Context().Value(momentConnKey{}).(*momentConn).deadlines()
			next <- [2]time.Time{read, write}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		route.ServeHTTP(w, r)
	}), Options{Bounds: cell.bounds, Logger: logger, Metrics: registry}, cell.client == terminatorReader)
	head := fmt.Sprintf("%s / HTTP/1.1\r\nHost: localhost\r\n", cell.method)
	if cell.size > 0 {
		head += fmt.Sprintf("Content-Length: %d\r\n", cell.size)
	}
	head += "\r\n"
	if cell.client == slowSender {
		go sendSlowly(t.Context(), client, head, cell.size)
	} else if _, err := io.WriteString(client, head+cell.body); err != nil {
		t.Fatal(err)
	}
	served := <-listener.accepted
	if _, ok := testwait.Within(entered, 3*time.Second); !ok {
		t.Fatal("the handler did not start")
	}
	switch cell.client {
	case stalledReader:
		if err := served.fill(); err != nil {
			t.Fatal(err)
		}
	case resettingClient:
		if err := client.(*net.TCPConn).SetLinger(0); err != nil {
			t.Fatal(err)
		}
		_ = client.Close()
	}
	released := time.Now()
	releasing.Do(func() { close(release) })
	received := make(chan []byte, 1)
	switch cell.client {
	case heldBody:
		go func() {
			got, _ := io.ReadAll(bufio.NewReaderSize(client, 8<<10))
			received <- got
		}()
	case steadyReader:
		readSteadily(t, client, cell, next)
	case slowSender:
		if err := client.SetReadDeadline(released.Add(cell.closes + momentMargin)); err != nil {
			t.Fatal(err)
		}
		answer, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil || answer.StatusCode != cell.status {
			t.Fatalf("the answer did not reach a client that sends its body slowly within %s: %v", cell.closes+momentMargin, err)
		}
	}
	if cell.closes >= 0 {
		if _, ok := testwait.Within(served.closed, time.Until(released.Add(cell.closes+momentMargin))); !ok {
			t.Fatalf("the connection is still open %s after the handler was released, want it closed within %s and a margin of %s", time.Since(released), cell.closes, momentMargin)
		}
	}
	if err := served.stallError(); err != nil {
		t.Errorf("the send queue's fill before net/http's chunk terminator failed, so that write never waited on its deadline: %v", err)
	}
	if cell.want == wantCutUnlessSent {
		got, ok := testwait.Within(received, 3*time.Second)
		if !ok {
			t.Fatal("the client did not see its connection end")
		}
		cell.want = wantCut
		if bytes.HasPrefix(got, []byte("HTTP/1.1 ")) {
			cell.want = wantAnswered
		}
	}
	var row string
	if !cell.unlogged {
		row = testwait.Until(t, "the request's access-log row", func() (string, bool) {
			row := logged.Lines(`msg="` + accesslog.Message + `"`)
			return row, row != ""
		})
	}
	reported.Lock()
	for _, problem := range problems {
		t.Error(problem)
	}
	reported.Unlock()
	calls, background, hijack, abort, closedAt := served.snapshot()
	if cell.closes >= 0 && closedAt.Sub(released) < cell.least {
		t.Errorf("the connection closed %s after the handler was released, before its due %s", closedAt.Sub(released), cell.least)
	}
	if !cell.unlogged {
		cell.checkRow(t, row, logged.String(), registry)
	}
	if background >= 0 {
		for i := background; i < len(calls); i++ {
			call := calls[i]
			if !call.read || call.value.IsZero() || call.value.Equal(netHTTPsPendingReadAbort) {
				continue
			}
			if i > 0 && i == abort-1 && !calls[i-1].read && calls[i-1].value.Equal(call.value) && !call.value.After(call.at) {
				continue
			}
			t.Errorf("a read deadline %s was set at %s, after net/http's background read began, and not at an abort", call.value.Format(time.RFC3339Nano), call.at.Format(time.RFC3339Nano))
		}
	}
	if cell.hijacked {
		switch {
		case hijack < 0:
			t.Error("net/http never hijacked the connection")
		case len(calls) > hijack:
			t.Errorf("%d deadline calls after the hijack, want none: %+v", len(calls)-hijack, calls[hijack:])
		}
	}
}

func sendSlowly(ctx context.Context, client net.Conn, head string, size int) {
	if _, err := io.WriteString(client, head); err != nil {
		return
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	chunk := bytes.Repeat([]byte("s"), 1<<10)
	for sent := 0; sent < size; sent += len(chunk) {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if _, err := client.Write(chunk); err != nil {
			return
		}
	}
}

func readSteadily(t testing.TB, client net.Conn, cell momentCell, next <-chan [2]time.Time) {
	t.Helper()
	if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(client)
	answer, err := http.ReadResponse(reader, &http.Request{Method: cell.method})
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	body, err := io.ReadAll(answer.Body)
	if err != nil || string(body) != cell.answer {
		t.Fatalf("a steady client read %d of the answer's %d bytes: %v", len(body), len(cell.answer), err)
	}
	if _, err := io.WriteString(client, "GET /next HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	following, err := http.ReadResponse(reader, nil)
	if err != nil || following.StatusCode != http.StatusNoContent {
		t.Fatalf("the next request on the kept connection: %v", err)
	}
	deadlines, ok := testwait.Within(next, 3*time.Second)
	if !ok {
		t.Fatal("the next request's handler did not report its connection's deadlines")
	}
	if !deadlines[0].IsZero() || !deadlines[1].IsZero() {
		t.Errorf("the next request on the kept connection starts under the read deadline %v and the write deadline %v, want none", deadlines[0], deadlines[1])
	}
}

func (cell momentCell) checkRow(t testing.TB, row, logged string, registry *metrics.Registry) {
	t.Helper()
	status := fmt.Sprintf(" status=%d ", cell.status)
	var has, lacks []string
	switch cell.want {
	case wantAnswered:
		has, lacks = []string{status}, []string{" aborted=", " cut="}
	case wantCut:
		has = []string{status, " cut=write_deadline", " aborted=true"}
	case wantPlainAbort, wantPanicAbort:
		has, lacks = []string{status, " aborted=true"}, []string{" cut="}
	case wantPanic500:
		has, lacks = []string{" status=500 ", " aborted=true"}, []string{" cut="}
	case wantClientClose:
		has, lacks = []string{fmt.Sprintf(" status=%d ", accesslog.StatusClientClosed)}, []string{" aborted=", " cut="}
	}
	for _, field := range has {
		if !strings.Contains(row, field) {
			t.Errorf("the row lacks %q: %s", field, row)
		}
	}
	for _, field := range lacks {
		if strings.Contains(row, field) {
			t.Errorf("the row holds %q: %s", field, row)
		}
	}
	panicked := strings.Contains(logged, `level=ERROR msg="dispatch: a handler panicked"`)
	if panicked != cell.panicked {
		t.Errorf("an ERROR line for a handler panic: %t, want %t:\n%s", panicked, cell.panicked, logged)
	}
	if !cell.panicked {
		return
	}
	label := "aborted"
	if cell.want == wantPanic500 {
		label = "500"
	}
	if counted := string(registry.Text(HandlerPanicsMetric)); !strings.Contains(counted, fmt.Sprintf(`answer=%q} 1`, label)) {
		t.Errorf("the panic counter reads %s, want answer=%q once", counted, label)
	}
}
