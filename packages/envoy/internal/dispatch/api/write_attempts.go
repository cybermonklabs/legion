package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	maxWriteAttempts       = 3
	maxWriteAttemptWait    = 10 * time.Millisecond
	writeAttemptAnswerHeld = 1 << 20
)

var writeMethods = [...]string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete}

func writeMethod(method string) bool { return slices.Contains(writeMethods[:], method) }

// registerWriteAttemptCounters registers the two write-attempt counters: each attempt run again
// after its own conflict, and each request answered WRITE_CONFLICT. writeAttempts declares one
// series of each for every write route, whose route label names the method and the route pattern.
func registerWriteAttemptCounters(registry *metrics.Registry) (retried, conflicts *metrics.Counter) {
	if registry == nil {
		return nil, nil
	}
	return registry.NewCounter("envoy_dispatch_write_attempts_retried_total", "Write attempts run again after a database conflict."),
		registry.NewCounter("envoy_dispatch_write_conflicts_total", "Write requests answered with WRITE_CONFLICT.")
}

// wrapWriteMount also serves prefixes, for which the router does not name a method in its mount.
func (s *server) wrapWriteMount(method, pattern string, handler http.HandlerFunc) http.HandlerFunc {
	if method != "" {
		return s.writeAttempts(method, pattern, jsonBodyLimit, nil, handler, true)
	}
	writes := make(map[string]http.HandlerFunc, len(writeMethods))
	for _, method := range writeMethods {
		writes[method] = s.wrapWriteMount(method, pattern, handler)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if write := writes[r.Method]; write != nil {
			write(w, r)
			return
		}
		handler(w, r)
	}
}

// WriteMountFailure hands err, a store failure that a write mounted outside the API table
// (Background.WrapWriteMount) answers itself, to the request's write attempt, as writeHandlerError
// does for the table's routes. It answers the writer the mount writes that answer through, which
// records the status the mount answers, and whether err is a conflict PostgreSQL returned to the
// attempt itself (store.Attempt.RefusedWith): a 5xx answered through the writer to such a conflict
// runs the mount again, while nothing the attempt did is durable, and ends in 503 WRITE_CONFLICT
// after maxWriteAttempts. The runner logs such a conflict, so a mount that logs its own failures
// need log one only where the answer is false. Outside a write attempt, as on a mount's read, it
// answers w and false.
func WriteMountFailure(w http.ResponseWriter, r *http.Request, err error) (http.ResponseWriter, bool) {
	answer, _ := r.Context().Value(answeredWriteErrorKey{}).(*answeredWriteError)
	if answer == nil {
		return w, false
	}
	ownConflict := store.AttemptFrom(r.Context()).RefusedWith(err)
	return errorStatusWriter{ResponseWriter: w, answer: answer, err: err, ownConflict: ownConflict}, ownConflict
}

type keyedAttemptsKey struct{}

// keyedAttempts borrows the spool and run deadline from the holder of the key. The attempts of one
// keyed request run under the one claim and lease of its key, and the keyed layer settles the key
// once, with the final answer (settleRequestKey).
// Client cancellation stops retries but does not interrupt a running handler.
// When an attempt ends in its own conflict with nothing durable made and none of its answer sent,
// and the client has left by then (before the conflict or during the wait after it), no new
// attempt starts: clientClosed tells the keyed layer to log 499 while it still settles the key and
// delivers WRITE_CONFLICT. An attempt that ends in such a conflict after it made something durable,
// or started sending its answer, keeps the handler's own answer whatever the client did, and leaves
// clientClosed false.
type keyedAttempts struct {
	body         *keyedBody
	client       context.Context
	refuse       func(http.ResponseWriter, *http.Request, error)
	clientClosed bool
}

type answeredWriteErrorKey struct{}

type answeredWriteError struct {
	err         error
	status      int
	ownConflict bool
	number      int
}

func (e answeredWriteError) conflict(status int) bool {
	return status == e.status && e.ownConflict
}

// errorStatusWriter records the status the error writer actually produced, including a rich
// refusal rendered into a temporary answer before its handler copies it to the final writer.
type errorStatusWriter struct {
	http.ResponseWriter
	answer      *answeredWriteError
	err         error
	ownConflict bool
}

func (w errorStatusWriter) WriteHeader(status int) {
	ownConflict := w.ownConflict && status >= 500 && status < 600
	w.answer.err, w.answer.status, w.answer.ownConflict = w.err, status, ownConflict
	if ownConflict {
		slog.Warn("dispatch: write attempt conflicted", "attempt", w.answer.number, "error", docs.LoggedFault(w.err))
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w errorStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// resolveCallerBeforeWriteAttempts keeps the caller lookup outside the handler runs. The
// handler decides what to do with the result, including a failed lookup.
func (s *server) resolveCallerBeforeWriteAttempts(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, s.resolveCallerOnce(r))
	}
}

// writeAttemptBody records only bytes read from the connection. A later attempt replays the
// saved prefix before reading from it again; replayed bytes never pass through Read.
type writeAttemptBody struct {
	source io.Reader
	spool  keyedBody
	err    error
}

func (b *writeAttemptBody) reader() io.ReadCloser {
	if b.spool.size == 0 {
		return io.NopCloser(b)
	}
	return io.NopCloser(io.MultiReader(b.spool.reader(), b))
}

func (b *writeAttemptBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.source.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
		return n, err
	}
	if n == 0 {
		return n, err
	}
	data := p[:n]
	spool := &b.spool
	if i := min(len(data), keyedBodyInMemory-len(spool.head)); i > 0 {
		spool.head = append(spool.head, data[:i]...)
		data = data[i:]
	}
	if len(data) > 0 {
		if spool.spill == nil {
			if b.err = spool.openSpill(); b.err != nil {
				return n, b.err
			}
		}
		if _, b.err = (spillWriter{file: spool.spill}).Write(data); b.err != nil {
			return n, b.err
		}
	}
	spool.size += int64(n)
	return n, err
}

func (b *writeAttemptBody) refusal(limit routeBodyLimit) error {
	var spill *keyedSpillError
	if errors.As(b.err, &spill) {
		return b.err
	}
	return unreadableBody(b.err, limit)
}

// writeAttempts runs a write route's handler as write attempts: one run of the handler of a POST,
// PATCH, PUT or DELETE (writeMethods), keyed or not, is one attempt, and each carries a
// store.Attempt that records what it made durable, the work it handed off, the PostgreSQL
// conflicts it was refused with and the waits it needs. When an attempt answers a 5xx caused by a
// serialization failure (40001) or a deadlock (40P01) that PostgreSQL returned to that attempt
// itself (store.Attempt.RefusedWith), the handler runs again. A conflict that reaches the answer
// through another request, such as a document room that another request's commit failed, is not
// the attempt's own, and its answer stands. Before the next attempt, writeAttempts waits until the
// handler has returned, outside every transaction and within the request's time limit
// (keyedRunLimit), for the attempt's waits, among them the recovery of the failed document rooms,
// and then a random wait of up to maxWriteAttemptWait. It never runs the handler again once the
// attempt made something durable or handed off work that can outlive it
// (store.Attempt.MadeDurable), or started sending its answer.
//
// A conflict that may run again and cannot - its rooms' recovery failed, the time limit ended,
// maxWriteAttempts have run, or the client left - is answered 503 WRITE_CONFLICT, with
// Retry-After: 1 and Cache-Control: no-store, which both API versions declare for every write
// route. A keyed request's answer goes through the keyed layer (keyedAttempts.refuse), which
// echoes its Idempotency-Key, stores no 5xx (storedStatus) and releases the key without deleting
// a recovery point or a commit mark (releaseRequestKey). A request whose client left is still
// answered, and is logged as 499 (accesslog.MarkClosedByClient), so a client that half-closed its
// side and still reads gets the 503. envoy_dispatch_write_attempts_retried_total counts each
// attempt run again, and envoy_dispatch_write_conflicts_total each such answer; their route label
// names the method and the route pattern.
//
// Each attempt reads the body from its start, with fresh parsed forms, a fresh decode of the
// /api/v2 input (runWriteAttempt) and fresh values for its answer (successorValues). A keyed
// request's body is the keyed layer's spool. An unkeyed request's body is saved only as the
// handler reads it, up to the route's limit (writeAttemptBody): the first 1 MiB
// (keyedBodyInMemory) in memory and the rest in a temporary file removed when the request ends. A
// JSON body that the /api/v2 decoder already read is reused as it is. An attempt whose read of
// the body failed or passed the route's limit is not run again. It answers the body's refusal,
// unless the route is a mount outside the API table (mount) whose own answer refuses with
// something other than the attempt's own conflict: that answer stands with its headers, such as a
// link completion's deletion of its flow cookie.
func (s *server) writeAttempts(method, pattern string, limit routeBodyLimit, decoder *v2Decoder, handler http.HandlerFunc, mount bool) http.HandlerFunc {
	label := [2]string{"route", method + " " + pattern}
	s.writeAttemptsRetried.Declare(label)
	s.writeConflicts.Declare(label)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		keyed, _ := ctx.Value(keyedAttemptsKey{}).(*keyedAttempts)
		var started time.Time
		client := ctx
		var body *keyedBody
		var live *writeAttemptBody
		if keyed != nil {
			body = keyed.body
			client = keyed.client
		} else {
			started = s.clock().Now()
			if decoded, ok := decodedV2(r); ok && decoded.bodyRead {
				// The v2 decoder already holds these bytes within the route's limit.
				body = &keyedBody{head: decoded.raw}
			} else if r.Body != nil && r.Body != http.NoBody {
				live = &writeAttemptBody{source: http.MaxBytesReader(maxBytesDiscarder{}, r.Body, limit.Bytes)}
				defer live.spool.close()
			}
		}
		var requestID string
		if s.conflictHook != nil {
			requestID = uuid.NewString()
		}
		for number := 1; ; number++ {
			attemptCtx, attempt := store.WithAttempt(ctx)
			answered := &answeredWriteError{number: number}
			attemptCtx = context.WithValue(attemptCtx, answeredWriteErrorKey{}, answered)
			answer := &keyedAnswer{w: w, request: r, followsClient: keyed == nil}
			if outer, ok := ctx.Value(successorValuesKey{}).(*successorValues); ok {
				inner := new(successorValues)
				attemptCtx = context.WithValue(attemptCtx, successorValuesKey{}, inner)
				answer.beforeHeader = func() { *outer = *inner }
			}
			run := r.Clone(attemptCtx)
			run.Form, run.PostForm, run.MultipartForm = nil, nil, nil
			switch {
			case body != nil:
				run.Body = io.NopCloser(body.reader())
			case live != nil:
				run.Body = live.reader()
			}
			var trace writeAttemptTrace
			if s.conflictHook != nil {
				trace = s.conflictHook.start(r, requestID, number, s.clock().Now(), attempt)
			}
			if number > 1 {
				s.writeAttemptsRetried.Inc(label)
			}
			s.runWriteAttempt(answer, run, decoder, handler, number)
			status := answer.finalStatus()
			var updateRooms func()
			if s.conflictHook != nil {
				trace.EndedAt = s.clock().Now()
				updateRooms = s.conflictHook.record(r, trace, status, attempt)
			}
			if live != nil && live.err != nil && status != http.StatusUnauthorized && !answer.passed && !attempt.MadeDurable() {
				// There is no complete prefix to replay. Keep the existing exception for a
				// 401, do not replace an answer that already reached the client, and keep the
				// answer of an attempt that made something durable, which a handler can do
				// after its read failed (a multipart parse that ended on the failing read).
				if mount && status >= http.StatusBadRequest && !answered.conflict(status) {
					answer.deliver()
					return
				}
				s.writeHandlerError(w, r, live.refusal(limit))
				return
			}
			conflict := answered.conflict(status)
			if !conflict || answer.passed || attempt.MadeDurable() {
				if conflict {
					s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", answered.err, "status", status, "attempt", number)
				}
				answer.deliver()
				return
			}
			retry := number < maxWriteAttempts && s.waitToRetryWrite(ctx, client, started, attempt)
			if updateRooms != nil {
				updateRooms()
			}
			clientClosed := client.Err() != nil
			if !retry || clientClosed {
				s.writeConflicts.Inc(label)
				w.Header().Set("Cache-Control", "no-store")
				err := errorf(apicode.WriteConflict, "the write conflicted with another transaction; try again")
				err.retryAfter = 1
				if !clientClosed {
					code, status := refusalPair(r, apicode.WriteConflict)
					slog.Error("dispatch: write attempts ended in conflict", "code", code, "status", status, "attempt", number, "error", docs.LoggedFault(answered.err))
				}
				if keyed != nil {
					keyed.clientClosed = clientClosed
					keyed.refuse(w, r, err)
				} else {
					if clientClosed {
						accesslog.MarkClosedByClient(w)
					}
					s.writeHandlerError(w, r, err)
				}
				return
			}
		}
	}
}

func (s *server) waitToRetryWrite(ctx, client context.Context, started time.Time, attempt *store.Attempt) bool {
	if ctx.Err() != nil || client.Err() != nil {
		return false
	}
	clk := s.clock()
	if !started.IsZero() {
		left := s.keyedRunLimit() - clk.Now().Sub(started)
		if left <= 0 {
			return false
		}
		var cancel context.CancelFunc
		ctx, cancel = clk.WithTimeout(ctx, left)
		defer cancel()
	} else if client.Done() != nil {
		// Keep the keyed handler detached, but do not wait or start again after its client leaves.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := context.AfterFunc(client, cancel)
		defer stop()
		defer cancel()
	}
	for _, wait := range attempt.Waits() {
		if err := wait(ctx); err != nil {
			return false
		}
	}
	delay := s.writeAttemptWait()
	return (delay == 0 || clk.Sleep(ctx, delay) == nil) && ctx.Err() == nil
}

func (s *server) runWriteAttempt(w http.ResponseWriter, r *http.Request, decoder *v2Decoder, handler http.HandlerFunc, number int) {
	// A form parsed on a clone is not cleaned up by net/http on the original request.
	defer func() {
		if r.MultipartForm != nil {
			if err := r.MultipartForm.RemoveAll(); err != nil {
				slog.Warn("dispatch: remove a write attempt's multipart files", "error", err)
			}
		}
	}()
	// The route decoded the first attempt's input before authorizing it. A later attempt
	// needs its own values because the previous handler may have changed them.
	if decoder != nil && number > 1 {
		// Keep parsing and validation in the decoder. The already-bounded JSON bytes do not need
		// to be read back out of the spool; the handler's reader still starts at byte zero.
		previous, _ := decodedV2(r)
		decoded, err := decoder.readQuery(r)
		if err == nil && previous != nil && previous.bodyRead {
			fresh, _ := decodedV2(decoded)
			err = decoder.decodeJSONBytes(decoded, fresh, previous.raw)
			fresh.bodyRead = err == nil
		}
		if err != nil {
			s.writeV2DecodeError(w, r, err)
			return
		}
		// Keep the same Request so form cleanup sees the fields the handler populated.
		*r = *decoded
	}
	if s.deps.TestHooksEnabled && s.deps.BeforeWriteAttemptForTest != nil {
		if err := s.deps.BeforeWriteAttemptForTest(r, number); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	handler(w, r)
}

func (s *server) writeAttemptWait() time.Duration {
	if s.writeAttemptDelay != nil {
		return min(max(s.writeAttemptDelay(), 0), maxWriteAttemptWait)
	}
	return rand.N(maxWriteAttemptWait + 1)
}
