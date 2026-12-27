// Package httpanswer bounds HTTP response writes and recovers handler-goroutine panics.
package httpanswer

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Kind selects the lifetime of an answer's write budget.
type Kind uint8

const (
	// Whole shares one budget from transport header commitment to completion.
	Whole Kind = iota
	// Download gives each write a fresh budget without bounding the whole answer.
	Download
	// EventStream shares a budget across each frame's writes and flush.
	EventStream
	// Upgrade leaves write deadlines to the upgraded protocol.
	Upgrade
	// FixedEnd ends every write at one absolute time the handler names with DeclareUntil, such as
	// a streamed listing's bound counted from its start. Declare refuses it, since it carries no end.
	FixedEnd
)

// Bounds holds write budgets. Zero selects production defaults; negative disables a bound.
type Bounds struct {
	Whole      time.Duration
	Download   time.Duration
	EventFrame time.Duration
}

// Options supplies the server's clock, bounds, metrics registry and logger.
type Options struct {
	Clock   clock.Clock
	Bounds  Bounds
	Metrics *metrics.Registry
	Logger  *slog.Logger
}

// HandlerPanicsMetric counts unexpected handler panics by the answer sent.
const HandlerPanicsMetric = "envoy_dispatch_handler_panics_total"

const internalBody = "{\"code\":\"INTERNAL\",\"error\":\"internal server error\"}\n"
const copyChunk = 64 << 10

// chunkingBuffer is net/http's buffer before it chunks an answer (bufferBeforeChunkingSize): an
// answer whose handler returns within it, unflushed, gets a Content-Length from net/http. The
// writer holds such an answer's header and body until it outgrows the buffer, its handler flushes
// or its handler returns, so the final flush that observes the answer's last write sends the same
// header net/http would have sent.
const chunkingBuffer = 2048

var heldBodies = sync.Pool{New: func() any { return new([chunkingBuffer]byte) }}

var copyBuffers = sync.Pool{New: func() any { return new([copyChunk]byte) }}

func (b Bounds) defaults() Bounds {
	if b.Whole == 0 {
		b.Whole = 25 * time.Second
	}
	if b.Download == 0 {
		b.Download = 20 * time.Second
	}
	if b.EventFrame == 0 {
		b.EventFrame = 10 * time.Second
	}
	return b
}

// Declare names an answer before its first transport header is committed.
func Declare(w http.ResponseWriter, kind Kind) {
	for w != nil {
		if answer, ok := w.(interface{ Declare(Kind) }); ok {
			answer.Declare(kind)
			return
		}
		layer, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = layer.Unwrap()
	}
}

// BeginFrame starts one event frame's shared write-and-flush budget.
func BeginFrame(w http.ResponseWriter) {
	for w != nil {
		if answer, ok := w.(interface{ BeginFrame() }); ok {
			answer.BeginFrame()
			return
		}
		layer, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = layer.Unwrap()
	}
}

// DeclareUntil names an answer whose every write and flush ends at end, before its first
// transport header is committed.
func DeclareUntil(w http.ResponseWriter, end time.Time) {
	for w != nil {
		if answer, ok := w.(interface{ DeclareUntil(time.Time) }); ok {
			answer.DeclareUntil(end)
			return
		}
		layer, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = layer.Unwrap()
	}
}

// Wrap applies one write-deadline and recovery boundary to every mount beneath next.
func Wrap(next http.Handler, options Options) http.Handler {
	options.Clock = cmp.Or[clock.Clock](options.Clock, clock.Real())
	options.Bounds = options.Bounds.defaults()
	var panics *metrics.Counter
	if options.Metrics != nil {
		panics = options.Metrics.NewCounter(HandlerPanicsMetric, "Unexpected HTTP handler panics, by whether a fixed 500 was sent or the answer was aborted.")
		panics.Declare([2]string{"answer", "500"})
		panics.Declare([2]string{"answer", "aborted"})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := &writer{ResponseWriter: w, options: &options, observation: accesslog.AnswerObservation{Whole: true}}
		defer func() {
			recovered := recover()
			returned := options.Clock.Now()
			abort := false
			if recovered != nil {
				answer.observation.Aborted = true
				abort = true
				if recovered != http.ErrAbortHandler {
					label := "aborted"
					if answer.observation.Status == 0 && answer.hijacked == nil {
						label = "500"
						abort = false
						clear(answer.Header())
						answer.kind = Whole
						answer.observation.Whole = true
						answer.Header().Set("Content-Type", "application/json")
						answer.Header().Set("X-Content-Type-Options", "nosniff")
						answer.Header().Set("Content-Length", fmt.Sprint(len(internalBody)))
						answer.WriteHeader(http.StatusInternalServerError)
						_, _ = io.WriteString(answer, internalBody)
					}
					panics.Inc([2]string{"answer", label})
					route := cmp.Or(answer.observation.Route, r.Pattern, "unmatched")
					cmp.Or(options.Logger, slog.Default()).Error("dispatch: a handler panicked", "method", accesslog.Clip(r.Method), "route", accesslog.Clip(route), "panic", accesslog.Clip(fmt.Sprint(recovered)), "stack", string(debug.Stack()))
				}
			}
			if answer.hijacked == nil && !abort && answer.err == nil {
				if answer.observation.Status == 0 {
					answer.WriteHeader(http.StatusOK)
				}
				if r.Method == http.MethodHead {
					_ = answer.commit()
				} else {
					answer.setLength()
					if err := answer.FlushError(); err != nil && !errors.Is(err, http.ErrNotSupported) {
						answer.failed(err)
					}
				}
				if answer.kind == EventStream {
					answer.BeginFrame()
				}
				_ = answer.prepare()
			}
			if answer.err != nil {
				abort = true
			}
			answer.releaseHeld()
			answer.observation.ReturnedAt = returned
			answer.observation.Complete()
			if answer.hijacked != nil && abort {
				_ = answer.hijacked.Close()
			}
			if abort {
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(answer, r)
	})
}

type writer struct {
	http.ResponseWriter
	options     *Options
	observation accesslog.AnswerObservation
	kind        Kind
	due         time.Time
	frame       time.Time
	end         time.Time
	err         error
	hijacked    net.Conn
	sent        bool
	held        *[chunkingBuffer]byte
	heldLen     int
}

func (w *writer) AnswerObservation() *accesslog.AnswerObservation { return &w.observation }

func (w *writer) Declare(kind Kind) {
	if kind > Upgrade {
		panic("httpanswer: invalid answer kind")
	}
	if w.observation.Status != 0 && kind != w.kind {
		panic("httpanswer: answer kind declared after commitment")
	}
	w.kind = kind
	w.observation.Whole = kind == Whole
}

func (w *writer) DeclareUntil(end time.Time) {
	if w.observation.Status != 0 && (w.kind != FixedEnd || !end.Equal(w.end)) {
		panic("httpanswer: answer kind declared after commitment")
	}
	w.kind = FixedEnd
	w.end = end
	w.observation.Whole = false
}

func (w *writer) BeginFrame() {
	if w.kind != EventStream {
		panic("httpanswer: frame on a non-event answer")
	}
	w.frame = time.Time{}
	if w.options.Bounds.EventFrame > 0 {
		w.frame = w.options.Clock.Now().Add(w.options.Bounds.EventFrame)
	}
}

func (w *writer) setDeadline(at time.Time) error {
	if at.Equal(w.due) {
		return nil
	}
	w.due = at
	err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(at)
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func (w *writer) prepare() error {
	if w.err != nil {
		return w.err
	}
	var due time.Time
	switch w.kind {
	case Whole:
		if w.options.Bounds.Whole > 0 && !w.observation.CommittedAt.IsZero() {
			due = w.observation.CommittedAt.Add(w.options.Bounds.Whole)
		}
	case Download:
		if w.options.Bounds.Download > 0 {
			due = w.options.Clock.Now().Add(w.options.Bounds.Download)
		}
	case EventStream:
		if w.frame.IsZero() {
			w.BeginFrame()
		}
		due = w.frame
	case FixedEnd:
		due = w.end
	}
	if err := w.setDeadline(due); err != nil {
		w.failed(err)
		return err
	}
	return nil
}

func (w *writer) failed(err error) {
	if err == nil || errors.Is(err, http.ErrBodyNotAllowed) || errors.Is(err, http.ErrContentLength) {
		return
	}
	if w.err == nil {
		w.err = err
	}
	w.observation.Aborted = true
	var network net.Error
	if !w.due.IsZero() && (errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &network) && network.Timeout() && !w.options.Clock.Now().Before(w.due))) {
		w.observation.WriteDeadline = true
	}
}

func (w *writer) WriteHeader(status int) {
	if w.observation.Status != 0 {
		return
	}
	if status >= http.StatusOK || status == http.StatusSwitchingProtocols {
		w.observation.Status = status
		w.observation.CommittedAt = w.options.Clock.Now()
	}
	if w.prepare() == nil && status < http.StatusOK {
		w.sent = status == http.StatusSwitchingProtocols
		w.ResponseWriter.WriteHeader(status)
	}
}

// commit passes a held header and body to net/http.
func (w *writer) commit() error {
	if w.sent || w.observation.Status < http.StatusOK {
		return nil
	}
	w.sent = true
	w.ResponseWriter.WriteHeader(w.observation.Status)
	if w.heldLen == 0 {
		return nil
	}
	_, err := w.write(w.held[:w.heldLen])
	w.releaseHeld()
	return err
}

func (w *writer) releaseHeld() {
	if w.held != nil {
		heldBodies.Put(w.held)
		w.held, w.heldLen = nil, 0
	}
}

// setLength gives a held answer the Content-Length net/http gives an unflushed answer whose
// handler returned within its buffer, under the same conditions, before the final flush commits it.
func (w *writer) setLength() {
	if w.sent || !bodyAllowed(w.observation.Status) {
		return
	}
	header := w.Header()
	if header.Get("Content-Length") != "" || header.Get("Transfer-Encoding") != "" || header.Get("Trailer") != "" {
		return
	}
	for key := range header {
		if strings.HasPrefix(key, http.TrailerPrefix) {
			return
		}
	}
	header.Set("Content-Length", strconv.Itoa(w.heldLen))
}

// bodyAllowed is net/http's bodyAllowedForStatus.
func bodyAllowed(status int) bool {
	return status >= http.StatusOK && status != http.StatusNoContent && status != http.StatusNotModified
}

func (w *writer) Write(body []byte) (int, error) {
	if w.observation.Status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	if !w.sent && bodyAllowed(w.observation.Status) && w.heldLen+len(body) <= chunkingBuffer {
		if w.held == nil {
			w.held = heldBodies.Get().(*[chunkingBuffer]byte)
		}
		w.heldLen += copy(w.held[w.heldLen:], body)
		return len(body), nil
	}
	if err := w.commit(); err != nil {
		return 0, err
	}
	return w.write(body)
}

func (w *writer) write(body []byte) (int, error) {
	written := 0
	for {
		if err := w.prepare(); err != nil {
			return written, err
		}
		part := body
		if w.kind == Download && len(part) > copyChunk {
			part = part[:copyChunk]
		}
		n, err := w.ResponseWriter.Write(part)
		written += n
		w.failed(err)
		if err != nil || len(part) == len(body) {
			return written, err
		}
		body = body[n:]
	}
}

func (w *writer) FlushError() error {
	if w.observation.Status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if err := w.prepare(); err != nil {
		return err
	}
	if err := w.commit(); err != nil {
		return err
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) {
		w.failed(err)
	}
	if err == nil && w.kind == EventStream {
		w.frame = time.Time{}
		// HTTP/2 does not extend a write deadline that has passed, so the frame's deadline is
		// cleared before a pause between frames can outlast it.
		if err := w.setDeadline(time.Time{}); err != nil {
			w.failed(err)
			return err
		}
	}
	return err
}

func (w *writer) Flush() { _ = w.FlushError() }

func (w *writer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if err := w.commit(); err != nil {
		return nil, nil, err
	}
	if err := w.setDeadline(time.Time{}); err != nil {
		return nil, nil, err
	}
	conn, buffered, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.kind = Upgrade
		w.observation.Whole = false
		w.observation.Status = http.StatusSwitchingProtocols
		w.hijacked = conn
	}
	return conn, buffered, err
}

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type writerOnly struct{ io.Writer }

func (w *writer) ReadFrom(source io.Reader) (int64, error) {
	from, optimized := w.ResponseWriter.(io.ReaderFrom)
	if !optimized {
		buffer := copyBuffers.Get().(*[copyChunk]byte)
		defer copyBuffers.Put(buffer)
		return io.CopyBuffer(writerOnly{w}, source, buffer[:])
	}
	if w.observation.Status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if err := w.commit(); err != nil {
		return 0, err
	}
	if w.kind != Download {
		if err := w.prepare(); err != nil {
			return 0, err
		}
		n, err := from.ReadFrom(source)
		w.failed(err)
		return n, err
	}
	var written int64
	limited := io.LimitedReader{R: source}
	for {
		if err := w.prepare(); err != nil {
			return written, err
		}
		limited.N = copyChunk
		n, err := from.ReadFrom(&limited)
		written += n
		w.failed(err)
		if err != nil || n < copyChunk {
			return written, err
		}
	}
}
