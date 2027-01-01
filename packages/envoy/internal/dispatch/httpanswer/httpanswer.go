// Package httpanswer bounds HTTP response writes and a read's wait for its answer, and recovers
// handler-goroutine panics.
//
// The boundary only sets its connection's deadlines, every one through one function, and only
// until the connection is hijacked. It clears and lifts none: net/http clears the write deadline
// once it has finished an answer, the read deadline at the request body's end and at the next
// request, and both at a hijack, where the upgraded protocol's own limits take over. Nothing is
// armed before an answer commits. At commitment the boundary arms the answer's write deadline,
// and, where the request body has not reached io.EOF, its read deadline: the answer's due, or an
// inner layer's earlier read deadline that the layer has not lifted. A download arms again before
// each write and each flush. An event stream arms again where a frame begins, and the writes and
// the flush of that frame share the budget. Each flush after the handler returns, the access
// log's and then the boundary's own, arms both kinds again, so that flush and what net/http
// sends after it go out under a deadline that has not passed. An abort sets both deadlines to
// the moment it aborts.
//
// A GET or HEAD also has a read deadline, counted on the boundary's clock from the moment the
// boundary receives it (Bounds.Read). It ends the request's context with a cause of its own
// (accesslog.ErrReadDeadline), from a timer and never from a goroutine that races the handler.
// The timer stops when the handler declares a download, an event stream, a fixed end or an
// upgrade, and when the answer's header goes to net/http, where the bound of the answer's kind
// takes over. A route's own bound (DeclareReadBound) moves it. When the deadline has passed before
// the answer's header went out, the boundary sends its 503 in place of whatever the handler
// answers or declares, but a recovered panic keeps its fixed 500. Once the 503 has taken the
// answer's place, an http.ErrAbortHandler counts as the handler's return: a layer aborts where its
// write is refused, and the 503 still goes out whole.
//
// Package apirefusal writes both fixed answers, in the form of the request's path, so under /api/v2
// each is the problem that the API's document declares. The request's access-log line names the code
// sent, in place of a refusal that the handler wrote before.
// Both drop what the handler set and keep what Dispatch's layers put on every answer
// to the request: the Link to the API document or to the successor route, Deprecation,
// Dispatch-Token-Expires, Dispatch-Caller and Connection: close. A Link to a next page goes, since
// the page before it was not sent. The 500 says no-store to a read alone: a browser can lose the body
// of a refused write that carries it.
package httpanswer

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// Kind selects the lifetime of an answer's write budget.
type Kind uint8

const (
	// Whole shares one budget from transport header commitment to completion.
	Whole Kind = iota
	// Download gives each write and flush a fresh budget without bounding the whole answer.
	Download
	// EventStream gives each frame, from BeginFrame to its flush, one fresh budget. The first
	// frame's budget starts when its header is committed.
	EventStream
	// Upgrade shares a whole answer's budget until its connection is hijacked; the upgraded
	// protocol then owns the connection's deadlines.
	Upgrade
	fixedEnd
)

// WholeBound is a whole answer's production write budget, counted from its header.
const WholeBound = 25 * time.Second

const readBound = 20 * time.Second

// OwnBoundMargin is how long a route's declared read bound (DeclareReadBound) outlasts a bound
// that the route sets in code for the same work, so that the route's own bound ends that work
// first, with the answer it gives today.
const OwnBoundMargin = 5 * time.Second

// Bounds holds write budgets and a read's bound. Zero selects production defaults.
type Bounds struct {
	Whole      time.Duration
	Download   time.Duration
	EventFrame time.Duration
	Read       time.Duration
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
	if b.Read == 0 {
		b.Read = readBound
	}
	return b
}

// Declare names an answer before its first transport header is committed. A download, an event
// stream and an upgrade stop the read deadline; one declared after the deadline passed still gets
// the boundary's 503.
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
	if kind != Whole {
		answer.stopRead()
	}
}

// BeginFrame starts the write budget of the event stream's next frame, which each write and flush
// up to the next BeginFrame shares.
func BeginFrame(w http.ResponseWriter) {
	if answer := find(w); answer != nil {
		answer.beginFrame()
	}
}

// DeclareUntil names an answer whose every write and flush ends at end, before its first
// transport header is committed. It stops the read deadline, as Declare does.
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
	answer.stopRead()
}

// DeclareReadBound gives a GET's or HEAD's read a bound of its own, counted from now, in place of
// the read's default bound or of the bound it declared before: at that bound the boundary ends the
// read with the same 503, whose error names this bound. It does nothing once the read deadline has
// passed, once the handler has declared another kind of answer, or once the answer's header has
// gone to net/http.
func DeclareReadBound(w http.ResponseWriter, bound time.Duration) {
	if answer := find(w); answer != nil {
		answer.declareRead(bound)
	}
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

// Wrap applies one write-deadline, read-deadline and recovery boundary to every mount beneath
// next.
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
		answer := &writer{ResponseWriter: w, request: r, options: &options, observation: accesslog.AnswerObservation{Whole: true}}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			r = answer.startRead(r)
			defer answer.endRead()
		}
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
	request     *http.Request
	options     *Options
	observation accesslog.AnswerObservation
	body        requestBody
	innerRead   time.Time
	kind        Kind
	status      int
	armed       time.Time
	end         time.Time
	err         error
	hijacked    net.Conn
	held        *[accesslog.BufferBeforeChunkingSize]byte
	heldLen     int
	read        context.Context
	cancelRead  context.CancelCauseFunc
	readTimer   clock.Timer
	readBound   time.Duration
	readCut     bool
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

type readDeadlineCause struct{ bound time.Duration }

func (c readDeadlineCause) Error() string {
	return fmt.Sprintf("the read ran past its %s bound", c.bound)
}

func (readDeadlineCause) Unwrap() error { return accesslog.ErrReadDeadline }

func (w *writer) startRead(r *http.Request) *http.Request {
	w.read, w.cancelRead = context.WithCancelCause(r.Context())
	w.armRead(w.options.Bounds.Read)
	return r.WithContext(w.read)
}

func (w *writer) armRead(bound time.Duration) {
	cancel := w.cancelRead
	w.readBound = bound
	w.readTimer = w.options.Clock.AfterFunc(bound, func() { cancel(readDeadlineCause{bound}) })
}

func (w *writer) declareRead(bound time.Duration) {
	if w.readTimer == nil || !w.stopReadTimer() {
		return
	}
	w.armRead(bound)
}

func (w *writer) stopRead() {
	if w.readTimer != nil {
		w.stopReadTimer()
		w.readTimer = nil
	}
}

func (w *writer) stopReadTimer() bool {
	if w.readTimer.Stop() {
		return true
	}
	w.cancelRead(readDeadlineCause{w.readBound})
	return false
}

func (w *writer) endRead() {
	w.stopRead()
	w.cancelRead(nil)
}

func (w *writer) readEnded() (readDeadlineCause, bool) {
	w.stopRead()
	var cause readDeadlineCause
	ended := w.read != nil && errors.As(context.Cause(w.read), &cause)
	return cause, ended
}

func (w *writer) readCutErr() error {
	return context.Cause(w.read)
}

type deadline uint8

const (
	writeDeadline deadline = iota
	readDeadline
)

func (w *writer) setDeadline(which deadline, at time.Time) error {
	if w.hijacked != nil {
		return http.ErrHijacked
	}
	controller := http.NewResponseController(w.ResponseWriter)
	if which == readDeadline {
		return controller.SetReadDeadline(at)
	}
	w.armed = at
	if err := controller.SetWriteDeadline(at); !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func (w *writer) bodyRemains() bool {
	return w.body.ReadCloser != nil && !w.body.ended
}

func (w *writer) finish(r *http.Request, recovered any, panics *metrics.Counter) {
	returned := w.options.Clock.Now()
	answered := recovered == nil || w.answerPanic(r, recovered, panics)
	if answered && w.hijacked == nil && w.err == nil {
		w.flushLast(r.Method == http.MethodHead)
		if w.err != nil && errors.Is(r.Context().Err(), context.Canceled) {
			w.observation.Record(accesslog.ClientClosed)
		}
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
		now := w.options.Clock.Now()
		_ = w.setDeadline(writeDeadline, now)
		if w.bodyRemains() {
			_ = w.setDeadline(readDeadline, now)
		}
	}
	panic(http.ErrAbortHandler)
}

// SetReadDeadline passes an inner layer's read deadline on to the connection and records it,
// zero being lifted. At commitment the boundary keeps a recorded deadline that comes before the
// answer's due.
func (w *writer) SetReadDeadline(at time.Time) error {
	err := w.setDeadline(readDeadline, at)
	if err == nil {
		w.innerRead = at
	}
	return err
}

func (w *writer) answerPanic(r *http.Request, recovered any, panics *metrics.Counter) bool {
	if recovered == http.ErrAbortHandler {
		if w.readCut {
			return true
		}
		w.observation.Record(accesslog.Aborted)
		return false
	}
	answered := w.observation.Status == 0
	label := "aborted"
	if answered {
		label = "500"
		w.observation.Record(accesslog.Panic500)
		w.answerInternal()
	} else {
		w.observation.Record(accesslog.PanicAborted)
	}
	panics.Inc([2]string{"answer", label})
	route := cmp.Or(w.observation.Route, r.Pattern, "unmatched")
	cmp.Or(w.options.Logger, slog.Default()).Error("dispatch: a handler panicked", "method", accesslog.ClipShown(r.Method), "route", accesslog.ClipShown(route), "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
	return answered
}

func (w *writer) answerInternal() {
	policy := "private, no-cache"
	if w.request.Method == http.MethodGet || w.request.Method == http.MethodHead {
		policy = "no-store"
	}
	w.answerFixed(apicode.InternalError, "internal server error", [2]string{"Cache-Control", policy})
}

func (w *writer) answerReadDeadline(cause readDeadlineCause) {
	w.answerFixed(apicode.RequestTimeout, cause.Error()+"; send it again", [2]string{"Retry-After", "1"}, [2]string{"Cache-Control", "no-store"})
	w.readCut = true
	w.observation.Record(accesslog.ReadDeadline)
}

func (w *writer) answerFixed(code apicode.Code, message string, headers ...[2]string) {
	w.status, w.heldLen = 0, 0
	w.setKind(Whole)
	header := w.Header()
	kept := layerHeaders(header)
	clear(header)
	maps.Copy(header, kept)
	header.Set("X-Content-Type-Options", "nosniff")
	for _, pair := range headers {
		header.Set(pair[0], pair[1])
	}
	apirefusal.Write(w, w.request, routing.FormOfPath(w.request), code, message)
	header.Set("Content-Length", strconv.Itoa(w.heldLen))
	w.observation.FixedBody, w.observation.Refusal = int64(w.heldLen), code.Name()
}

func layerHeaders(header http.Header) http.Header {
	kept := http.Header{}
	for _, name := range [...]string{"Deprecation", "Dispatch-Caller", "Dispatch-Token-Expires"} {
		if values := header.Values(name); len(values) > 0 {
			kept[name] = values
		}
	}
	for _, link := range header.Values("Link") {
		if strings.Contains(link, `rel="service-desc"`) || strings.Contains(link, `rel="successor-version"`) {
			kept.Add("Link", link)
		}
	}
	if httpguts.HeaderValuesContainsToken(header.Values("Connection"), "close") {
		kept.Set("Connection", "close")
	}
	return kept
}

func (w *writer) flushLast(head bool) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	w.setLength(head)
	w.BeginLastFlush()
	_ = w.FlushError()
}

// BeginLastFlush gives a flush made after the handler returned a budget of its own on an event
// stream, whose last frame's budget can have passed by then.
func (w *writer) BeginLastFlush() {
	if w.kind == EventStream {
		_ = w.armFresh()
	}
}

func (w *writer) AnswerObservation() *accesslog.AnswerObservation { return &w.observation }

func (w *writer) setKind(kind Kind) {
	w.kind = kind
	w.observation.Whole = kind == Whole
}

func (w *writer) beginFrame() {
	if w.readCut {
		return
	}
	if w.kind != EventStream {
		panic("httpanswer: frame on a non-event answer")
	}
	_ = w.armFresh()
}

func (w *writer) due(now time.Time) time.Time {
	switch w.kind {
	case Download:
		return now.Add(w.options.Bounds.Download)
	case EventStream:
		return now.Add(w.options.Bounds.EventFrame)
	case fixedEnd:
		return w.end
	}
	return w.observation.CommittedAt.Add(w.options.Bounds.Whole)
}

func (w *writer) arm() error {
	if w.kind == Download {
		return w.armFresh()
	}
	return w.err
}

func (w *writer) armFresh() error {
	if w.err != nil || w.observation.Status == 0 {
		return w.err
	}
	return w.armWrite(w.due(w.options.Clock.Now()))
}

func (w *writer) armWrite(at time.Time) error {
	if err := w.setDeadline(writeDeadline, at); err != nil {
		w.failed(err)
		return err
	}
	return nil
}

func (w *writer) armAtCommit() error {
	if w.err != nil {
		return w.err
	}
	due := w.due(w.observation.CommittedAt)
	if err := w.armWrite(due); err != nil {
		return err
	}
	if w.bodyRemains() {
		if !w.innerRead.IsZero() && w.innerRead.Before(due) {
			due = w.innerRead
		}
		_ = w.setDeadline(readDeadline, due)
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
	w.observation.Record(accesslog.Aborted)
	var network net.Error
	if !w.armed.IsZero() && (errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &network) && network.Timeout() && !w.options.Clock.Now().Before(w.armed))) {
		w.observation.Record(accesslog.DeadlineCut)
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
		if _, ended := w.readEnded(); ended {
			return
		}
		w.status = status
		w.observation.Status = status
		w.observation.CommittedAt = w.options.Clock.Now()
		if w.armAtCommit() != nil {
			return
		}
	} else if w.err != nil {
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *writer) commit() error {
	if w.observation.Status != 0 || w.status < http.StatusOK {
		return nil
	}
	if cause, ended := w.readEnded(); ended && w.observation.Outcome != accesslog.Panic500 {
		w.answerReadDeadline(cause)
	}
	w.observation.Status = w.status
	w.observation.CommittedAt = w.options.Clock.Now()
	if err := w.armAtCommit(); err != nil {
		return err
	}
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
	if w.readCut {
		return 0, w.readCutErr()
	}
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
	if w.readCut {
		return 0, w.readCutErr()
	}
	return w.write(body)
}

func (w *writer) write(body []byte) (int, error) {
	written := 0
	for {
		if err := w.arm(); err != nil {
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
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if err := w.arm(); err != nil {
		return err
	}
	if err := w.commit(); err != nil {
		return err
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) {
		w.failed(err)
	}
	return err
}

func (w *writer) Flush() { _ = w.FlushError() }

func (w *writer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if err := w.commit(); err != nil {
		return nil, nil, err
	}
	if _, ended := w.readEnded(); ended {
		return nil, nil, w.readCutErr()
	}
	conn, buffered, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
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
	if w.readCut {
		return 0, w.readCutErr()
	}
	from, optimized := w.ResponseWriter.(io.ReaderFrom)
	if !optimized || w.kind == Download {
		buffer := copyBuffers.Get().(*[copyChunk]byte)
		defer copyBuffers.Put(buffer)
		return io.CopyBuffer(writerOnly{w}, source, buffer[:])
	}
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if err := w.commit(); err != nil {
		return 0, err
	}
	if w.readCut {
		return 0, w.readCutErr()
	}
	if err := w.arm(); err != nil {
		return 0, err
	}
	n, err := from.ReadFrom(source)
	w.failed(err)
	return n, err
}
