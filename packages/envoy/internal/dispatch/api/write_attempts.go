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

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	maxWriteAttempts    = 3
	maxWriteAttemptWait = 10 * time.Millisecond
)

func registerWriteAttempts(s *server, deps core.Deps) {
	if deps.Metrics != nil {
		s.WriteAttemptsRetried = deps.Metrics.NewCounter("envoy_dispatch_write_attempts_retried_total",
			"Writes run again because Postgres ended them with a serialization failure or a deadlock before they stored anything.")
		s.WriteConflicts = deps.Metrics.NewCounter("envoy_dispatch_write_conflicts_total",
			"Writes that ended in a conflict with another write because no further attempt could run: 503 WRITE_CONFLICT, or 500 for what follows a call outside the database.")
	}
	s.mountConflictHook(deps)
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

// SendAgain is what a person does after a WRITE_CONFLICT that left the request as good as before.
const SendAgain = "send it again"

func conflictCause(err error) string {
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		return "PostgreSQL ended it as a deadlock"
	}
	return "PostgreSQL ended it as a serialization failure"
}

func (s *server) wrapWriteMount(method, pattern, remedy string, handler http.HandlerFunc) http.HandlerFunc {
	return s.writeAttempts(method, pattern, remedy, nil, handler)
}

func (s *server) writeAttempts(method, pattern, remedy string, decoder *v2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	route := [2]string{"route", method + " " + pattern}
	s.WriteAttemptsRetried.Declare(route)
	s.WriteConflicts.Declare(route)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		client := requestClientOf(ctx)
		until := s.Clock().Now().Add(s.keyedRunLimit())
		var keyed *keyedAttempts
		prepared := preparedKeyedRequestOf(r)
		if prepared != nil {
			keyed = prepared.attempts
		}
		answer, held := w.(*core.KeyedAnswer)
		if !held {
			answer = &core.KeyedAnswer{W: w, Request: r, Unkeyed: true}
		}
		links, _ := ctx.Value(core.SuccessorValuesKey{}).(*core.SuccessorValues)
		putBackCharged, putBackNamed := accesslog.KeepCaller(ctx), core.KeepHeldCaller(ctx)
		body := newAttemptBody(r, prepared)
		defer body.close()
		traces := s.traceWriteAttempts(r)
		for number := 1; ; number++ {
			answer.Reset()
			putBackCharged()
			putBackNamed()
			if links != nil {
				links.Values = nil
			}
			if keyed != nil {
				keyed.begin()
			}
			attemptCtx, attempt := store.WithAttempt(ctx)
			answered := &core.AnsweredConflict{Attempt: attempt}
			run := r.WithContext(context.WithValue(attemptCtx, core.AnsweredConflictKey{}, answered))
			run.Form, run.PostForm, run.MultipartForm = nil, nil, nil
			traces.Start(number, attempt)
			s.runWriteAttempt(answer, run, number, body, decoder, handler)
			status := answer.FinalStatus()
			struck := traces.End(status, attempt)

			conflicted := answered.Err != nil && status >= http.StatusInternalServerError
			if !conflicted || answer.Passed || len(attempt.Durable()) != 0 {
				if conflicted {
					s.LogHandlerError(r, slog.LevelError, "dispatch: API handler failed", answered.Err, "status", status, "attempt", number)
				}
				break
			}
			s.Log().Warn("dispatch: a write met another in the database", "route", route[1], "attempt", number, "error", docs.LoggedFault(answered.Err))
			if s.WriteConflicted != nil && !struck {
				s.WriteConflicted(route[1], answered.Err)
			}
			lost := body.lost()
			if lost != nil {
				s.Log().Error("dispatch: a write cannot run again, because its body was not kept", "route", route[1], "attempt", number, "error", lost)
			}
			again := number < maxWriteAttempts && lost == nil && s.awaitNextWriteAttempt(ctx, client, until, attempt)
			traces.Recovered(attempt)
			if again {
				s.WriteAttemptsRetried.Inc(route)
				continue
			}
			s.WriteConflicts.Inc(route)
			if client.Err() != nil {
				accesslog.MarkClosedByClient(answer.W)
			} else {
				s.LogHandlerError(r, slog.LevelError, "dispatch: a write's attempts ended in a conflict", answered.Err,
					"code", apicode.WriteConflict.Name(), "cause", conflictCause(answered.Err), "attempt", number)
			}
			answer.Reset()
			answer.Header().Set("Cache-Control", "no-store")
			refusal := core.WriteConflictRefusal("another write met this one in the database, and this one stored nothing: " + remedy)
			if keyed != nil {
				keyed.refuse(answer, r, refusal)
			} else {
				s.WriteHandlerError(answer, r, refusal)
			}
			break
		}
		if !held {
			answer.Deliver()
		}
	}
}

func (s *server) runWriteAttempt(w http.ResponseWriter, r *http.Request, number int, body *attemptBody, decoder *v2Decoder, handler http.HandlerFunc) {
	if err := body.restore(r); err != nil {
		s.WriteHandlerError(w, r, err)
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

func (s *server) repeatAfterConflict(ctx context.Context, write func(context.Context) error) error {
	route := [2]string{"route"}
	if mounted, ok := core.MountedRoute(ctx); ok {
		route[1] = mounted.Method + " " + mounted.Pattern
	}
	until := s.Clock().Now().Add(s.keyedRunLimit())
	for number := 1; ; number++ {
		attemptCtx, attempt := store.WithAttempt(ctx)
		err := write(attemptCtx)
		if !attempt.RefusedWith(err) || len(attempt.Durable()) != 0 {
			return err
		}
		s.Log().Warn("dispatch: a write met another in the database", "route", route[1], "attempt", number, "error", docs.LoggedFault(err))
		if s.WriteConflicted != nil {
			s.WriteConflicted(route[1], err)
		}
		if number == maxWriteAttempts || !s.awaitNextWriteAttempt(ctx, ctx, until, attempt) {
			s.WriteConflicts.Inc(route)
			return err
		}
		s.WriteAttemptsRetried.Inc(route)
	}
}

func (s *server) awaitNextWriteAttempt(ctx, client context.Context, until time.Time, attempt *store.Attempt) bool {
	ctx, cancel := s.Clock().WithDeadline(ctx, until)
	defer cancel()
	defer context.AfterFunc(client, cancel)()
	if err := attempt.RoomsRecovered(ctx); err != nil {
		return false
	}
	wait := rand.N(maxWriteAttemptWait + 1)
	if s.WriteAttemptWait != nil {
		wait = s.WriteAttemptWait()
	}
	return s.Clock().Sleep(ctx, wait) == nil && ctx.Err() == nil && client.Err() == nil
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
	if decoded, ok := core.DecodedV2(r); ok && decoded.BodyRead && decoded.Raw != nil {
		return &attemptBody{decoded: decoded.Raw}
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
		kept, err := b.arriving.kept.Reader()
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
		b.arriving.kept.Close()
	}
}

type arrivingBody struct {
	source  io.Reader
	kept    core.KeyedBody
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
	inMemory := min(len(p), keyedBodyInMemory-len(b.kept.Head))
	b.kept.Head = append(b.kept.Head, p[:inMemory]...)
	if p = p[inMemory:]; len(p) == 0 {
		return nil
	}
	if b.kept.Spill == nil {
		spill, err := os.CreateTemp("", "dispatch-keyed-body-*")
		if err != nil {
			return err
		}
		b.kept.Spill = spill
	}
	_, err := b.kept.Spill.Write(p)
	return err
}
