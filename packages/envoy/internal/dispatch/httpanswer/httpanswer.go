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

	"golang.org/x/net/http/httpguts"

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
	fixedEnd
)

// WholeBound is a whole answer's production write budget, counted from its header.
const WholeBound = 25 * time.Second

// Bounds holds write budgets. Zero selects production defaults.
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

var heldBodies = sync.Pool{New: func() any { return new([accesslog.BufferBeforeChunkingSize]byte) }}

var copyBuffers = sync.Pool{New: func() any { return new([copyChunk]byte) }}

func (b Bounds) defaults() Bounds {
	if b.Whole == 0 {
		b.Whole = WholeBound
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
	answer := find(w)
	if answer == nil {
		return
	}
	if kind > Upgrade {
		panic("httpanswer: invalid answer kind")
	}
	if answer.status != 0 && kind != answer.kind {
		panic("httpanswer: answer kind declared after commitment")
	}
	answer.setKind(kind)
}

// BeginFrame starts one event frame's shared write-and-flush budget.
func BeginFrame(w http.ResponseWriter) {
	if answer := find(w); answer != nil {
		answer.beginFrame()
	}
}

// DeclareUntil names an answer whose every write and flush ends at end, before its first
// transport header is committed.
func DeclareUntil(w http.ResponseWriter, end time.Time) {
	answer := find(w)
	if answer == nil {
		return
	}
	if answer.status != 0 && (answer.kind != fixedEnd || !end.Equal(answer.end)) {
		panic("httpanswer: answer kind declared after commitment")
	}
	answer.setKind(fixedEnd)
	answer.end = end
}

func find(w http.ResponseWriter) *writer {
	for w != nil {
		if answer, ok := w.(*writer); ok {
			return answer
		}
		layer, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = layer.Unwrap()
	}
	return nil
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
		if r.Body != nil && r.Body != http.NoBody {
			answer.body.ReadCloser = r.Body
			inner := *r
			inner.Body = &answer.body
			r = &inner
		}
		defer func() { answer.finish(r, recover(), panics) }()
		next.ServeHTTP(answer, r)
	})
}

type writer struct {
	http.ResponseWriter
	options     *Options
	observation accesslog.AnswerObservation
	body        requestBody
	readBounded bool
	bodyBounded bool
	kind        Kind
	status      int
	due         time.Time
	frame       time.Time
	end         time.Time
	err         error
	hijacked    net.Conn
	held        *[accesslog.BufferBeforeChunkingSize]byte
	heldLen     int
}

type requestBody struct {
	io.ReadCloser
	ended bool
}

func (b *requestBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.ended = true
	}
	return n, err
}

func (w *writer) finish(r *http.Request, recovered any, panics *metrics.Counter) {
	returned := w.options.Clock.Now()
	answered := recovered == nil || w.answerPanic(r, recovered, panics)
	if answered && w.hijacked == nil && w.err == nil {
		w.flushLast(r.Method == http.MethodHead)
	}
	w.releaseHeld()
	w.observation.ReturnedAt = returned
	w.observation.Complete()
	if answered && w.err == nil {
		return
	}
	if w.hijacked != nil {
		_ = w.hijacked.Close()
	} else {
		w.boundBodyRead(w.options.Clock.Now())
	}
	panic(http.ErrAbortHandler)
}

func (w *writer) boundBodyRead(at time.Time) {
	if w.body.ReadCloser != nil && !w.body.ended && http.NewResponseController(w.ResponseWriter).SetReadDeadline(at) == nil {
		w.bodyBounded = true
	}
}

func (w *writer) boundUnendedBody() {
	if w.readBounded {
		return
	}
	due := w.due
	if due.IsZero() {
		due = w.observation.CommittedAt.Add(w.options.Bounds.Whole)
	}
	w.boundBodyRead(due)
}

// SetReadDeadline passes an inner layer's read deadline on to the connection. Until that layer
// lifts it, the boundary leaves the body's read to it at commitment.
func (w *writer) SetReadDeadline(at time.Time) error {
	err := http.NewResponseController(w.ResponseWriter).SetReadDeadline(at)
	if err == nil {
		w.readBounded = !at.IsZero()
	}
	return err
}

func (w *writer) answerPanic(r *http.Request, recovered any, panics *metrics.Counter) bool {
	w.observation.Aborted = true
	if recovered == http.ErrAbortHandler {
		return false
	}
	w.observation.Panicked = true
	answered := w.observation.Status == 0
	label := "aborted"
	if answered {
		label = "500"
		w.answerInternal()
	}
	panics.Inc([2]string{"answer", label})
	route := cmp.Or(w.observation.Route, r.Pattern, "unmatched")
	cmp.Or(w.options.Logger, slog.Default()).Error("dispatch: a handler panicked", "method", accesslog.Clip(r.Method), "route", accesslog.Clip(route), "panic", accesslog.Clip(fmt.Sprint(recovered)), "stack", string(debug.Stack()))
	return answered
}

func (w *writer) answerInternal() {
	w.status, w.heldLen = 0, 0
	w.setKind(Whole)
	header := w.Header()
	closing := httpguts.HeaderValuesContainsToken(header.Values("Connection"), "close")
	clear(header)
	if closing {
		header.Set("Connection", "close")
	}
	header.Set("Content-Type", "application/json")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Length", strconv.Itoa(len(internalBody)))
	w.WriteHeader(http.StatusInternalServerError)
	written, _ := io.WriteString(w, internalBody)
	w.observation.FixedBody = int64(written)
}

func (w *writer) flushLast(head bool) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	w.setLength(head)
	_ = w.FlushError()
	if w.kind == EventStream {
		w.beginFrame()
	}
	_ = w.prepare()
}

func (w *writer) AnswerObservation() *accesslog.AnswerObservation { return &w.observation }

func (w *writer) setKind(kind Kind) {
	w.kind = kind
	w.observation.Whole = kind == Whole
}

func (w *writer) beginFrame() {
	if w.kind != EventStream {
		panic("httpanswer: frame on a non-event answer")
	}
	w.frame = w.options.Clock.Now().Add(w.options.Bounds.EventFrame)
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
		if !w.observation.CommittedAt.IsZero() {
			due = w.observation.CommittedAt.Add(w.options.Bounds.Whole)
		}
	case Download:
		due = w.options.Clock.Now().Add(w.options.Bounds.Download)
	case EventStream:
		if w.frame.IsZero() {
			w.beginFrame()
		}
		due = w.frame
	case fixedEnd:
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
	if w.status != 0 {
		return
	}
	if status >= http.StatusOK {
		w.status = status
		return
	}
	if status == http.StatusSwitchingProtocols {
		w.status = status
		w.observation.Status = status
		w.observation.CommittedAt = w.options.Clock.Now()
	}
	if w.prepare() == nil {
		if status == http.StatusSwitchingProtocols {
			w.boundUnendedBody()
		}
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *writer) commit() error {
	if w.observation.Status != 0 || w.status < http.StatusOK {
		return nil
	}
	w.observation.Status = w.status
	w.observation.CommittedAt = w.options.Clock.Now()
	if err := w.prepare(); err != nil {
		return err
	}
	w.boundUnendedBody()
	w.ResponseWriter.WriteHeader(w.status)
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

func (w *writer) setLength(head bool) {
	if w.observation.Status != 0 || !bodyAllowed(w.status) || (head && w.heldLen == 0) {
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

func bodyAllowed(status int) bool {
	return status >= http.StatusOK && status != http.StatusNoContent && status != http.StatusNotModified
}

func (w *writer) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	if w.observation.Status == 0 && bodyAllowed(w.status) && w.heldLen+len(body) <= accesslog.BufferBeforeChunkingSize {
		if w.held == nil {
			w.held = heldBodies.Get().(*[accesslog.BufferBeforeChunkingSize]byte)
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

func (w *writer) clearDeadline() error {
	if err := w.setDeadline(time.Time{}); err != nil {
		w.failed(err)
		return err
	}
	return nil
}

func (w *writer) FlushError() error {
	if w.status == 0 {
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
	if err != nil {
		return err
	}
	switch w.kind {
	case EventStream:
		w.frame = time.Time{}
		return w.clearDeadline()
	case Download:
		return w.clearDeadline()
	}
	return nil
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
		if w.bodyBounded {
			_ = conn.SetReadDeadline(time.Time{})
		}
		w.setKind(Upgrade)
		w.status = http.StatusSwitchingProtocols
		w.observation.Status = http.StatusSwitchingProtocols
		w.hijacked = conn
	}
	return conn, buffered, err
}

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type writerOnly struct{ io.Writer }

func (w *writer) ReadFrom(source io.Reader) (int64, error) {
	from, optimized := w.ResponseWriter.(io.ReaderFrom)
	if optimized {
		if w.status == 0 {
			w.WriteHeader(http.StatusOK)
		}
		if err := w.commit(); err != nil {
			return 0, err
		}
	}
	if !optimized || w.kind == Download {
		buffer := copyBuffers.Get().(*[copyChunk]byte)
		defer copyBuffers.Put(buffer)
		return io.CopyBuffer(writerOnly{w}, source, buffer[:])
	}
	if err := w.prepare(); err != nil {
		return 0, err
	}
	n, err := from.ReadFrom(source)
	w.failed(err)
	return n, err
}
