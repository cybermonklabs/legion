package api

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	maxWriteAttempts    = 3
	maxWriteAttemptWait = 10 * time.Millisecond
)

func registerWriteAttempts(s *server, deps Deps) {
	if deps.Metrics != nil {
		s.writeAttemptsRetried = deps.Metrics.NewCounter("envoy_dispatch_write_attempts_retried_total",
			"Writes run again because Postgres ended them with a serialization failure or a deadlock before they stored anything.")
		s.writeConflicts = deps.Metrics.NewCounter("envoy_dispatch_write_conflicts_total",
			"Writes answered 503 WRITE_CONFLICT because no further attempt could run.")
	}
	if deps.TestHooksEnabled {
		s.conflictHook = &writeConflictHook{}
	}
}

type keyedAttempts struct {
	begin  func()
	refuse func(w http.ResponseWriter, r *http.Request, err error)
}

type requestClientKey struct{}

func requestClientOf(ctx context.Context) context.Context {
	if client, kept := ctx.Value(requestClientKey{}).(context.Context); kept {
		return client
	}
	return ctx
}

type answeredConflictKey struct{}

type answeredConflict struct {
	attempt *store.Attempt
	err     error
}

// AnswersConflict says that the handler of r's attempt answers r with err, and is whether err is a
// conflict that the attempt itself met in Postgres. Such an answer may be no request's: the attempts of a
// write (writeAttempts) log it, and run the handler again or answer 503 WRITE_CONFLICT.
func AnswersConflict(r *http.Request, err error) bool {
	answered := answeredConflictOf(r)
	if answered == nil {
		return false
	}
	answered.err = nil
	if answered.attempt.RefusedWith(err) {
		answered.err = err
	}
	return answered.err != nil
}

func answeredConflictOf(r *http.Request) *answeredConflict {
	if r == nil {
		return nil
	}
	answered, _ := r.Context().Value(answeredConflictKey{}).(*answeredConflict)
	return answered
}

// SendAgain is what a person does after a WRITE_CONFLICT that left the request as good as before.
const SendAgain = "send it again"

func writeConflictRefusal(remedy string) *apiError {
	refusal := errorf(apicode.WriteConflict, "another write met this one in the database, and this one stored nothing: %s", remedy)
	refusal.retryAfter = 1
	return refusal
}

func (s *server) wrapWriteMount(method, pattern, remedy string, handler http.HandlerFunc) http.HandlerFunc {
	return s.writeAttempts(method, pattern, remedy, nil, handler)
}

func (s *server) writeAttempts(method, pattern, remedy string, decoder *v2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	route := [2]string{"route", method + " " + pattern}
	s.writeAttemptsRetried.Declare(route)
	s.writeConflicts.Declare(route)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		client := requestClientOf(ctx)
		until := s.clock().Now().Add(s.keyedRunLimit())
		var keyed *keyedAttempts
		prepared := preparedKeyedRequestOf(r)
		if prepared != nil {
			keyed = prepared.attempts
		}
		answer, held := w.(*keyedAnswer)
		if !held {
			answer = &keyedAnswer{w: w, request: r, unkeyed: true}
		}
		links, _ := ctx.Value(successorValuesKey{}).(*successorValues)
		body := newAttemptBody(r, prepared)
		defer body.close()
		traces := s.conflictHook.request(r, s.clock().Now)
		for number := 1; ; number++ {
			answer.reset()
			if links != nil {
				links.values = nil
			}
			if keyed != nil {
				keyed.begin()
			}
			attemptCtx, attempt := store.WithAttempt(ctx)
			answered := &answeredConflict{attempt: attempt}
			run := r.WithContext(context.WithValue(attemptCtx, answeredConflictKey{}, answered))
			run.Form, run.PostForm, run.MultipartForm = nil, nil, nil
			traces.start(number, attempt)
			s.runWriteAttempt(answer, run, number, body, decoder, handler)
			status := answer.finalStatus()
			traces.end(status, attempt)

			conflicted := answered.err != nil && status >= http.StatusInternalServerError
			if !conflicted || answer.passed || len(attempt.Durable()) != 0 {
				if conflicted {
					s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", answered.err, "status", status, "attempt", number)
				}
				break
			}
			s.log().Warn("dispatch: a write met another in the database", "route", route[1], "attempt", number, "error", docs.LoggedFault(answered.err))
			if s.writeConflicted != nil && !attempt.ConflictFired() {
				s.writeConflicted(route[1], answered.err)
			}
			lost := body.lost()
			if lost != nil {
				s.log().Error("dispatch: a write cannot run again, because its body was not kept", "route", route[1], "attempt", number, "error", lost)
			}
			again := number < maxWriteAttempts && lost == nil && s.awaitNextWriteAttempt(ctx, client, until, attempt)
			traces.recovered(attempt)
			if again {
				s.writeAttemptsRetried.Inc(route)
				continue
			}
			s.writeConflicts.Inc(route)
			if client.Err() != nil {
				accesslog.MarkClosedByClient(answer.w)
			} else {
				s.logHandlerError(r, slog.LevelError, "dispatch: a write's attempts ended in a conflict", answered.err,
					"code", apicode.WriteConflict.Name(), "attempt", number)
			}
			answer.reset()
			answer.Header().Set("Cache-Control", "no-store")
			if keyed != nil {
				keyed.refuse(answer, r, writeConflictRefusal(remedy))
			} else {
				s.writeHandlerError(answer, r, writeConflictRefusal(remedy))
			}
			break
		}
		if !held {
			answer.deliver()
		}
	}
}

func (s *server) runWriteAttempt(w http.ResponseWriter, r *http.Request, number int, body *attemptBody, decoder *v2Decoder, handler http.HandlerFunc) {
	if err := body.restore(r); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if number > 1 && decoder != nil {
		decoded, err := decoder.decodeAgain(r)
		if err != nil {
			s.writeV2DecodeError(w, r, err)
			return
		}
		r = decoded
	}
	handler(w, r)
}

func (s *server) awaitNextWriteAttempt(ctx, client context.Context, until time.Time, attempt *store.Attempt) bool {
	ctx, cancel := s.clock().WithDeadline(ctx, until)
	defer cancel()
	defer context.AfterFunc(client, cancel)()
	if err := attempt.RoomsRecovered(ctx); err != nil {
		return false
	}
	wait := rand.N(maxWriteAttemptWait + 1)
	if s.writeAttemptWait != nil {
		wait = s.writeAttemptWait()
	}
	return s.clock().Sleep(ctx, wait) == nil && ctx.Err() == nil && client.Err() == nil
}

type attemptBody struct {
	prepared *preparedKeyedRequest
	decoded  []byte
	arriving *arrivingBody
}

func newAttemptBody(r *http.Request, prepared *preparedKeyedRequest) *attemptBody {
	if prepared != nil && prepared.body != nil {
		return &attemptBody{prepared: prepared}
	}
	if decoded, ok := decodedV2(r); ok && decoded.bodyRead && decoded.raw != nil {
		return &attemptBody{decoded: decoded.raw}
	}
	if r.Body == nil || r.Body == http.NoBody {
		return &attemptBody{}
	}
	return &attemptBody{arriving: &arrivingBody{source: r.Body}}
}

func (b *attemptBody) restore(r *http.Request) error {
	switch {
	case b.prepared != nil:
		return b.prepared.restoreBody(r)
	case b.decoded != nil:
		r.Body = io.NopCloser(bytes.NewReader(b.decoded))
	case b.arriving != nil:
		kept, err := b.arriving.kept.reader()
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(io.MultiReader(kept, b.arriving))
	}
	return nil
}

func (b *attemptBody) lost() error {
	if b.arriving == nil {
		return nil
	}
	return b.arriving.keepErr
}

func (b *attemptBody) close() {
	if b.arriving != nil {
		b.arriving.kept.close()
	}
}

type arrivingBody struct {
	source  io.Reader
	kept    keyedBody
	keepErr error
	err     error
}

func (b *arrivingBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.source.Read(p)
	b.err = err
	if b.keepErr == nil {
		b.keepErr = b.keep(p[:n])
	}
	return n, err
}

func (b *arrivingBody) keep(p []byte) error {
	inMemory := min(len(p), keyedBodyInMemory-len(b.kept.head))
	b.kept.head = append(b.kept.head, p[:inMemory]...)
	if p = p[inMemory:]; len(p) == 0 {
		return nil
	}
	if b.kept.spill == nil {
		spill, err := os.CreateTemp("", "dispatch-keyed-body-*")
		if err != nil {
			return err
		}
		b.kept.spill = spill
	}
	_, err := b.kept.spill.Write(p)
	return err
}

func (a *keyedAnswer) reset() {
	a.header, a.status, a.recipients = nil, 0, nil
	a.body.Reset()
}

// ClientWriter is the writer of the request whose answer a holds, and whether the handler's failures are
// that request's client leaving: a keyed write runs on past its client, so its handler's are not.
func (a *keyedAnswer) ClientWriter() (http.ResponseWriter, bool) { return a.w, a.unkeyed }
