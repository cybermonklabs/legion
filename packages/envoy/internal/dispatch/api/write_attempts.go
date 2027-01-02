package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func requestClientOf(ctx context.Context) context.Context {
	if client, kept := ctx.Value(usecases.RequestClientKey{}).(context.Context); kept {
		return client
	}
	return ctx
}

const changingBlockLimit = 3 * time.Second

// SendAgain is what a person does after a WRITE_CONFLICT that left the request as good as before.
const SendAgain = "send it again"

func (s *server) wrapWriteMount(method, pattern, remedy string, handler http.HandlerFunc) http.HandlerFunc {
	return s.writeAttempts(method, pattern, remedy, nil, handler)
}

func (s *server) writeAttempts(method, pattern, remedy string, decoder *usecases.V2Decoder, handler http.HandlerFunc) http.HandlerFunc {
	route := [2]string{"route", method + " " + pattern}
	s.WriteAttemptsRetried.Declare(route)
	s.WriteConflicts.Declare(route)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		client := requestClientOf(ctx)
		began := s.Clock().Now()
		until := began.Add((&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
		var keyed *core.KeyedAttempts
		prepared := requestkit.PreparedKeyedRequestOf(r)
		if prepared != nil {
			keyed = prepared.Attempts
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
		runs := ctx
		for number := 1; ; number++ {
			answer.Reset()
			putBackCharged()
			putBackNamed()
			if links != nil {
				links.Values = nil
			}
			if keyed != nil {
				keyed.Begin()
			}
			attemptCtx, attempt := store.WithAttempt(runs)
			answered := &core.AnsweredConflict{Attempt: attempt}
			run := r.WithContext(context.WithValue(attemptCtx, core.AnsweredConflictKey{}, answered))
			run.Form, run.PostForm, run.MultipartForm = nil, nil, nil
			traces.Start(number, attempt)
			s.runWriteAttempt(answer, run, number, body, decoder, handler)
			status := answer.FinalStatus()
			traces.End(status, attempt)

			conflicted := answered.Err != nil && status >= http.StatusInternalServerError
			if !conflicted || answer.Passed || len(attempt.Durable()) != 0 {
				if refused, ok := errors.AsType[*apicode.Refused](answered.Err); conflicted && ok && refused.Code == apicode.WriteConflict {
					s.WriteConflicts.Inc(route)
					s.logEndedInConflict(route, number, answered.Err)
				} else if conflicted {
					s.LogHandlerError(r, slog.LevelError, "dispatch: API handler failed", answered.Err, "status", status, "attempt", number)
				}
				break
			}
			changing := core.ChangingBlock(answered.Err)
			if changing == nil {
				s.Log().Warn("dispatch: a write met another in the database", "route", route[1], "attempt", number, "error", docs.LoggedFault(answered.Err))
				s.Hooks.RunAfterWriteConflict(route[1], attempt, answered.Err)
			}
			lost := body.lost()
			if lost != nil {
				s.Log().Error("dispatch: a write cannot run again, because its body was not kept", "route", route[1], "attempt", number, "error", lost)
			}
			mayRun := number < core.MaxWriteAttempts || changing != nil && s.Clock().Now().Before(began.Add(changingBlockLimit))
			again := mayRun && lost == nil && s.AwaitNextWriteAttempt(ctx, client, until, attempt)
			traces.Recovered(attempt)
			if changing != nil {
				s.Log().Info("dispatch: a write met a change of its block", "route", route[1], "attempt", number, "again", again,
					"document", changing.ArtifactID, "block", changing.Block)
				if runs = docs.WithChangeAwaited(ctx, changing); again {
					continue
				}
				if client.Err() != nil {
					accesslog.MarkClosedByClient(answer.W)
				}
				break
			}
			if again {
				s.WriteAttemptsRetried.Inc(route)
				continue
			}
			s.WriteConflicts.Inc(route)
			if client.Err() != nil {
				accesslog.MarkClosedByClient(answer.W)
			} else {
				s.logEndedInConflict(route, number, answered.Err)
			}
			answer.Reset()
			answer.Header().Set("Cache-Control", "no-store")
			refusal := core.WriteConflictRefusal("another write met this one in the database, and this one stored nothing: " + remedy)
			if keyed != nil {
				keyed.Refuse(answer, r, refusal)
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

func (s *server) logEndedInConflict(route [2]string, number int, err error) {
	s.Log().Error("dispatch: a write's attempts ended in a conflict", "route", route[1], "code", apicode.WriteConflict.Name(),
		"cause", core.ConflictCause(err), "attempt", number, "error", docs.LoggedFault(err))
}

func (s *server) runWriteAttempt(w http.ResponseWriter, r *http.Request, number int, body *attemptBody, decoder *usecases.V2Decoder, handler http.HandlerFunc) {
	if err := body.restore(r); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if number > 1 && decoder != nil {
		decoded, err := decoder.DecodeAgain(r)
		if err != nil {
			requestkit.Of(s.Server).WriteV2DecodeError(w, r, err)
			return
		}
		r = decoded
	}
	handler(w, r)
}

type attemptBody struct {
	prepared *requestkit.PreparedKeyedRequest
	decoded  []byte
	arriving *arrivingBody
}

func newAttemptBody(r *http.Request, prepared *requestkit.PreparedKeyedRequest) *attemptBody {
	if prepared != nil && prepared.Body != nil {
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
		return b.prepared.RestoreBody(r)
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
	inMemory := min(len(p), requestkit.KeyedBodyInMemory-len(b.kept.Head))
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
