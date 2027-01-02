package usecases

import (
	"cmp"
	"net/http"
	"runtime/debug"
	"slices"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	apiplatform "github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"log/slog"
	"sync/atomic"
)

func KeyedMethod(route core.ApiRoute) bool {
	if route.NoRequestKey {
		return false
	}
	switch route.Method {
	case http.MethodPost, http.MethodPatch:
		return true
	case http.MethodPut, http.MethodDelete:
		return route.V2Bound()
	}
	return false
}

// KeyedWrites is handler as a write that runs once under its Idempotency-Key. The request's viewer is read
// before the key is claimed, so a repeat reads the caller's access again before it shows the kept answer:
// access that ended since would still pass.
func (s *Server) KeyedWrites(mounted core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	method, pattern := mounted.Method, mounted.Pattern
	wildcards := core.PatternWildcards(pattern)
	keepsAnswer, releasesRefusals := !mounted.AnswerHoldsSecret, mounted.ReleasesRefusals()
	run := apiplatform.Of(s.Server).Slowed(handler)
	base := mounted.Keyed()
	if missing := mounted.HidesRow; missing != nil {
		base.ReadsRow = func(w http.ResponseWriter, r *http.Request) bool {
			ctx, _, err := core.SnapshotViewerOf(r.Context(), s.Deps.Store.Pool)
			if err != nil && !errors.Is(err, core.ErrNoRequestViewer) {
				s.WriteHandlerError(&core.ReplayedRefusal{ResponseWriter: w}, r, err)
				return false
			}
			return s.RequireCallerReads(&core.ReplayedRefusal{ResponseWriter: w}, r.WithContext(ctx), missing(r.PathValue("id")), mounted.ProjectOf)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		prepared := requestkit.PreparedKeyedRequestOf(r)
		var key core.ParsedRequestKey
		present, err := prepared != nil, error(nil)
		if prepared != nil {
			key = prepared.Key
		} else {
			key, present, err = core.RequestKeyHeader(r)
		}
		if present && mounted.AuthorizeRequestKey != nil && !mounted.AuthorizeRequestKey(w, r) {
			return
		}
		route := base
		if mounted.KeyedFor != nil {
			if selected, ok := mounted.KeyedFor(r); ok {
				route = selected
			}
		}
		if prepared == nil {
			invocation, invocationErr := requestkit.ParseInvocation(r)
			if invocationErr != nil {
				s.RefuseKeyed(w, r, route, invocationErr, nil)
				return
			}
			r = requestkit.WithInvocation(r, invocation)
		}
		if route.Unkeyed && !route.NeverKeyed && requestkit.InvocationOf(r) != nil {
			route = base
		}
		if !present {
			if mounted.RequiresRequestKey {
				s.RefuseKeyed(w, r, route, core.Errorf(apicode.KeyInvalid, "%s is required", contracts.IdempotencyKeyHeader), nil)
				return
			}
			slog.Debug("dispatch: a write without an Idempotency-Key runs unkeyed", "method", method, "route", pattern)
			handler(w, r)
			return
		}
		if err != nil {
			s.RefuseKeyed(w, r, route, err, nil)
			return
		}
		if route.Unkeyed {
			if refused, ok := r.Context().Value(requestkit.GoingRunRefusedKey{}).(requestkit.GoingRunRefused); ok {
				if route.ReplayBeforeClaim == nil || !route.ReplayBeforeClaim(w, r, refused.Login, refused.Key, "") {
					apigoing.WriteGoingRequestNotFound(w, r)
				}
				return
			}
			handler(w, r)
			return
		}
		if _, err := s.ReadyPool(); err != nil {
			s.RefuseKeyed(w, r, route, err, nil)
			return
		}
		if prepared == nil {
			var ready bool
			r, prepared, ready = requestkit.Of(s.Server).PrepareKeyedBody(w, r, &mounted, wildcards, route, key, nil)
			defer prepared.Close()
			if !ready {
				return
			}
		}
		login := prepared.Login
		if replayDecision(w, r, route, mounted, prepared, prepared.StorageKey) {
			return
		}
		var spill *requestkit.KeyedSpillError
		switch {
		case prepared.RunRefused:
			s.answerRefusedRun(w, r, mounted, prepared, route)
			return
		case prepared.InFlight:
			s.answerDrainedRepeat(w, r, mounted, prepared, route)
			return
		case errors.As(prepared.Err, &spill):
			prepared.StopCounting()
			key.Echo(w)
			s.RefuseKeyed(w, r, route, prepared.Err, nil)
			return
		case prepared.Err != nil:
			s.RefuseKeyed(w, r, route, core.UnreadableBody(r, prepared.Err), nil)
			return
		case prepared.Size > mounted.BodyLimit.Bytes:
			s.RefuseKeyed(w, r, route, core.BodyLimitRefusal(mounted.BodyLimit), nil)
			return
		}
		if err := prepared.RestoreBody(r); err != nil {
			key.Echo(w)
			s.RefuseKeyed(w, r, route, err, nil)
			return
		}

		prepared.Handler = handler
		key.Echo(w)
		if !s.Detached.Begin(1) {
			s.RefuseKeyed(w, r, route, core.ErrShuttingDown, nil)
			return
		}
		defer s.Detached.Done()
		claim, answered := s.ClaimRequestKey(w, r, login, key.Logical, prepared.Digest, mounted, route)
		if answered {
			return
		}
		if replayDecision(w, r, route, mounted, prepared, claim.Key) {
			requestkit.Of(s.Server).ReleaseRequestKey(r.Context(), claim)
			return
		}
		detached, stop := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
		defer stop()
		stopRenewing := requestkit.Of(s.Server).RenewRequestKeyLease(detached, claim)
		answer := &core.KeyedAnswer{W: w, Request: r}
		var running atomic.Bool
		running.Store(true)
		settled := false
		defer func() {
			stopRenewing()
			running.Store(false)
			if !settled {
				requestkit.Of(s.Server).ReleaseRequestKey(detached, claim)
			}
		}()
		var dropsAnswer, readChecked, outsideMayStand atomic.Bool
		runs := context.WithValue(detached, core.RequestKeyClaimKey{}, claim)
		runs = context.WithValue(runs, core.DropKeyedAnswerKey{}, &dropsAnswer)
		runs = context.WithValue(runs, core.ReadCheckPassedKey{}, &readChecked)
		runs = context.WithValue(runs, RequestClientKey{}, r.Context())
		runs = context.WithValue(runs, core.OutsideWriteMayStandKey{}, &outsideMayStand)
		settlement := func(answer *core.KeyedAnswer) core.KeySettlement {
			return core.KeySettlement{
				KeepsAnswer:             keepsAnswer && !dropsAnswer.Load() && (!releasesRefusals || answer.FinalStatus()/100 != 4),
				AnsweredBeforeReadCheck: route.ReadsRow != nil && !readChecked.Load() || hidesPathTarget(r),
				OutsideMayStand:         outsideMayStand.Load(),
				NeedsPoint:              route.NeedsPoint,
			}
		}
		handed := core.NewHandedAnswer(answer)
		runs = context.WithValue(runs, core.HandedAnswerKey{}, handed)
		runs = store.WithBeforeCommit(runs, requestkit.MarkRequestKeyCommitted(claim, &running, func() string { return accesslog.ActingSession(r.Context()) },
			requestkit.Of(s.Server).HandingOf(r, handed, settlement)))
		prepared.Attempts = &core.KeyedAttempts{
			Begin: func() {
				dropsAnswer.Store(false)
				readChecked.Store(false)
				outsideMayStand.Store(false)
				handed.Forget()
			},
			Refuse: func(w http.ResponseWriter, r *http.Request, err error) {
				recovery, readErr := s.claimRecovery(r.Context(), route, claim)
				if readErr != nil {
					slog.Error("dispatch: read the recovery point of a conflicting write", "error", readErr)
				}
				s.RefuseKeyed(w, r, route, err, recovery)
			},
		}
		if prepared.InspectErr != nil {
			s.WriteHandlerError(answer, r.WithContext(runs), prepared.InspectErr)
		} else {
			s.runHanding(run, answer, r.WithContext(runs), handed)
		}
		stopRenewing()
		running.Store(false)
		if s.answeredByCommit(detached, w, r, claim, answer, handed, settlement) {
			settled = true
			return
		}
		refusal, named := s.invocationRefusal(r, answer)
		keepsSteps := len(refusal) <= core.KeyedAnswerKept
		if named && keepsSteps {
			answer.ReplaceBody(refusal)
		}
		requestkit.Of(s.Server).SettleRequestKey(detached, r, claim, answer, settlement(answer))
		if named && !keepsSteps {
			answer.ReplaceBody(refusal)
		}
		if dropsAnswer.Load() {
			w.Header().Del(contracts.IdempotencyKeyHeader)
			answer.Header().Del(contracts.IdempotencyKeyHeader)
		}
		settled = true
		answer.Deliver()
	}
}

func (s *Server) runHanding(run http.HandlerFunc, answer *core.KeyedAnswer, r *http.Request, handed *core.HandedAnswer) {
	defer func() {
		if stored, _ := handed.Stored(); stored == nil {
			return
		}
		cause := recover()
		switch cause {
		case nil:
		case http.ErrAbortHandler:
			panic(cause)
		default:
			s.Log().Error("dispatch: a write's handler panicked after its commit", "panic", cause, "stack", string(debug.Stack()))
			answer.Reset()
			answer.WriteHeader(http.StatusInternalServerError)
		}
	}()
	run(answer, r)
}

type severalCommits int

const (
	always severalCommits = iota + 1
	withStatusOption
)

var commitsSeveralTimes = map[string]severalCommits{
	http.MethodPost + " /api/v1/issues/{key}/status-change":                              always,
	http.MethodPatch + " /api/v2/issues/{key}":                                           withStatusOption,
	http.MethodPut + " /api/v2/going-runs/{id}/reversal":                                 always,
	http.MethodPost + " /api/v1/projects/{key}/architecture-source/sync":                 always,
	http.MethodPost + " /api/v1/projects/{key}/architecture-sources/sync":                always,
	http.MethodPost + " /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync": always,
	http.MethodPost + " /api/v2/projects/{key}/architecture-syncs":                       always,
}

func mayCommitWithoutAnswer(r *http.Request, handed *core.HandedAnswer) bool {
	switch commitsSeveralTimes[r.Pattern] {
	case always:
		return true
	case withStatusOption:
		return handed.InSteps()
	}
	return false
}

func (s *Server) answeredByCommit(
	ctx context.Context, w http.ResponseWriter, r *http.Request, claim core.RequestKeyClaim, answer *core.KeyedAnswer,
	handed *core.HandedAnswer, settlement func(*core.KeyedAnswer) core.KeySettlement,
) bool {
	settled := settlement(answer)
	stored, later := handed.Stored()
	failed := stored != nil && answer.FinalStatus() >= http.StatusInternalServerError && stored.FinalStatus() < http.StatusInternalServerError
	problem := ""
	switch {
	case stored == nil:
		if settled.KeepsAnswer && handed.Committed() && !mayCommitWithoutAnswer(r, handed) {
			problem = core.CommitWithoutAnswer
		}
	case handed.RefusedWrite():
		problem = "it commits another write once its answer is stored"
	case failed:
	case !settled.KeepsAnswer:
		problem = "it says after its commit that its key keeps no answer"
	case slices.Contains(later, core.LaterAnswer):
		problem = handed.UnlikeEvents()
	default:
		problem = cmp.Or(requestkit.UnlikeStored(answer, stored, later), handed.UnlikeEvents())
	}
	if problem != "" || failed {
		s.Log().Error("dispatch: a keyed write and what its commit left under its key do not agree", "route", r.Pattern,
			"status", answer.FinalStatus(), "problem", cmp.Or(problem, "it failed after its commit"))
	}
	if problem != "" && handed.Broken(problem) {
		http.Error(w, "a keyed write and what its commit left under its key do not agree: "+problem, http.StatusInternalServerError)
		return true
	}
	switch {
	case stored == nil || len(later) != 0 && !failed:
		return false
	case len(later) != 0:
		requestkit.Of(s.Server).SettleRequestKey(ctx, r, claim, stored, settlement(stored))
	case problem == "" && !failed:
		if refusal, named := s.invocationRefusal(r, answer); named {
			answer.ReplaceBody(refusal)
		}
		answer.Deliver()
		return true
	}
	if !answer.Passed {
		s.DeliverHanded(ctx, handed)
	}
	return true
}

func replayDecision(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, mounted core.ApiRoute, prepared *requestkit.PreparedKeyedRequest, storageKey string) bool {
	return route.ReplayBeforeClaim != nil && storageKey != "" && prepared.InspectErr == nil &&
		prepared.Err == nil && prepared.Digest != "" && prepared.Size <= mounted.BodyLimit.Bytes &&
		route.ReplayBeforeClaim(w, r, prepared.Login, storageKey, prepared.Digest)
}

func takeOwnRefusal(headers http.Header) bool {
	_, marked := headers[apicore.StoredOwnRefusal]
	delete(headers, apicore.StoredOwnRefusal)
	return marked
}

func takeStoredWriter(headers http.Header) string {
	values := headers[apicore.StoredWriter]
	delete(headers, apicore.StoredWriter)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func (s *Server) ClaimRequestKey(
	w http.ResponseWriter, r *http.Request, login, key, digest string, mounted core.ApiRoute, route core.KeyedRoute,
) (claim core.RequestKeyClaim, answered bool) {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
	defer cancel()
	pool := s.Deps.Store.Pool
	invocation := requestkit.InvocationOf(r)
	var lost core.HeldRequestKey
	for range requestkit.KeyedClaimTries {
		claim = core.RequestKeyClaim{Login: login, Key: key, Logical: key}
		var err error
		if invocation != nil {
			var step core.RequestKeyClaim
			var inserted bool
			step, inserted, err = requestkit.Of(s.Server).ClaimInvocationStep(ctx, login, invocation, key, digest, r.Method, r.URL.Path)
			if step.Key != "" {
				claim = step
			}
			if err == nil && inserted {
				return claim, false
			}
			if errors.Is(err, pgx.ErrNoRows) {
				lost = core.HeldRequestKey{}
				continue
			}
			if refused := (*apicode.Refused)(nil); errors.As(err, &refused) {
				lost = core.HeldRequestKey{}
			}
		} else {
			err = store.AsOwnerIn(ctx, pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
				return q.QueryRow(ctx, `
					insert into request_keys (login, idempotency_key, request_digest, method, path)
					values ($1, $2, $3, $4, $5)
					on conflict do nothing
					returning attempt, created_at
				`, login, key, digest, r.Method, r.URL.Path).Scan(&claim.Attempt, &claim.CreatedAt)
			})
			if err == nil {
				return claim, false
			}
			if errors.Is(err, pgx.ErrNoRows) {
				err = nil
			} else {
				err = fmt.Errorf("claim an idempotency key: %w", err)
			}
		}
		if err != nil {
			if route.ReplayBeforeClaim != nil && (apiissues.IsReportRefusalKey(err) || apiissues.IsReportAcceptanceKey(err)) &&
				route.ReplayBeforeClaim(w, r, login, claim.Key, digest) {
				return claim, true
			}
			s.RefuseKeyed(w, r, route, err, nil)
			lost.NoteChargedSession(r.Context())
			return claim, true
		}
		held, found, err := s.ReadHeldRequestKeyReleasingRefusal(ctx, login, claim.Key, r.Method, r.URL.Path, mounted.ReleasesRefusals())
		if err != nil {
			s.RefuseKeyed(w, r, route, err, nil)
			lost.NoteChargedSession(r.Context())
			return claim, true
		}
		if !found {
			lost = core.HeldRequestKey{}
			continue
		}
		state := held.State(digest, route)
		if s.answerHeldKey(w, r, claim.Key, key, held, state, mounted, route) {
			return claim, true
		}
		if state == core.KeyExpired {
			lost = core.HeldRequestKey{}
			if err := store.AsOwnerIn(ctx, pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
				rows, err := q.Query(ctx, `
					delete from request_keys
					where login = $1 and idempotency_key = $2 and created_at = $4 and `+platform.RequestKeyExpired("$3")+`
				`, login, claim.Key, contracts.IdempotencyKeyTTL.Seconds(), held.CreatedAt)
				if err != nil {
					return err
				}
				rows.Close()
				return rows.Err()
			}); err != nil {
				s.RefuseKeyed(w, r, route, fmt.Errorf("expire an idempotency key: %w", err), nil)
				return claim, true
			}
			continue
		}
		lost = held
		var tag pgconn.CommandTag
		err = store.AsOwnerIn(ctx, pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
			var rows pgx.Rows
			var err error
			if route.Resumes {
				rows, err = q.Query(ctx, `
					update request_keys set attempt = attempt + 1, leased_at = now()
					where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
					  and not `+recoveryPointFinished+`
				`, login, claim.Key, held.Attempt, held.CreatedAt)
			} else {
				rows, err = q.Query(ctx, `
					update request_keys set attempt = attempt + 1, leased_at = now()
					where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4
					  and status is null and (`+core.RecoveryPointAbsent+` or recovery ? '`+core.PointOutside+`') and committed_at is null
				`, login, claim.Key, held.Attempt, held.CreatedAt)
			}
			if err != nil {
				return err
			}
			rows.Close()
			tag = rows.CommandTag()
			return rows.Err()
		})
		if err != nil {
			s.RefuseKeyed(w, r, route, fmt.Errorf("take over an idempotency key: %w", err), nil)
			held.NoteChargedSession(r.Context())
			return claim, true
		}
		if tag.RowsAffected() == 1 {
			claim.Attempt = held.Attempt + 1
			claim.CreatedAt = held.CreatedAt
			return claim, false
		}
	}
	requestkit.Of(s.Server).WriteKeyInFlight(w, r, route, key, lost.Recovery)
	lost.NoteChargedSession(r.Context())
	return claim, true
}

func (s *Server) ReadHeldRequestKeyReleasingRefusal(
	ctx context.Context, login, key, method, path string, releasesRefusals bool,
) (held core.HeldRequestKey, found bool, err error) {
	var unsettled *requestkit.UnsettledAnswer
	const releasedRefusal = `$5::boolean and method = $6 and path = $7 and status between 400 and 499
		and recovery is null and committed_at is null`
	err = store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			with released as (
				delete from request_keys where login = $1 and idempotency_key = $2 and `+releasedRefusal+`
			)
			select request_digest, method, path, attempt, created_at, status, headers, response,
			       response is not null, `+core.RecoveryPointRead+`, `+recoveryPointFinished+`,
			       committed_at is not null,
			       leased_at is null or leased_at < now() - make_interval(secs => $3),
			       `+platform.RequestKeyExpired("$4")+`, coalesce(charged_session, ''), answered_before_read_check,
			       case when status is null then recovery->'`+core.PointUnsettled+`' end
			from request_keys where login = $1 and idempotency_key = $2 and not coalesce(`+releasedRefusal+`, false)
		`, login, key, requestkit.Of(s.Server).KeyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds(), releasesRefusals, method, path).Scan(
			&held.Digest, &held.Method, &held.Path, &held.Attempt, &held.CreatedAt, &held.Status, &held.Headers,
			&held.Response, &held.Kept, &held.Recovery, &held.Finished, &held.Committed, &held.Lapsed, &held.Expired,
			&held.ChargedSession, &held.AnsweredBeforeReadCheck, &unsettled,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return held, false, nil
	}
	if err != nil {
		return held, false, fmt.Errorf("read an idempotency key: %w", err)
	}
	if unsettled != nil && held.Lapsed {
		unsettled.Fill(&held)
	}
	held.Problem, err = requestkit.TakeProblemRepresentation(held.Headers)
	if err != nil {
		return held, false, err
	}
	if held.Problem != nil && (!held.Kept || held.Status == nil) {
		return held, false, errors.New("the kept problem representation has no answer")
	}
	if held.Problem != nil {
		if err := held.Problem.Validate(*held.Status, held.Response); err != nil {
			return held, false, fmt.Errorf("read a kept problem: %w", err)
		}
	}
	held.OwnRefusal = takeOwnRefusal(held.Headers)
	held.Recipients = requestkit.TakeStoredWriteRecipients(held.Headers)
	held.Writer = takeStoredWriter(held.Headers)
	held.LinkValues = requestkit.TakeSuccessorValues(held.Headers)
	held.FilePickerUpload = requestkit.TakeFilePickerUpload(held.Headers)
	requestkit.FilterKeyedHeaders(held.Headers)
	delete(held.Headers, core.TokenExpiresHeader)
	return held, true, nil
}

func (s *Server) answerHeldKey(
	w http.ResponseWriter, r *http.Request, storageKey, key string, held core.HeldRequestKey, state core.KeyState, mounted core.ApiRoute, route core.KeyedRoute,
) bool {
	prepared := requestkit.PreparedKeyedRequestOf(r)
	if prepared != nil && prepared.InspectErr != nil {
		success := state == core.KeyRecovered || state == core.KeyAnswered && held.Succeeded()
		if success {
			w.Header().Del(contracts.IdempotencyKeyHeader)
			w.Header().Del(contracts.IdempotencyReplayedHeader)
			s.WriteHandlerError(w, r, prepared.InspectErr)
			return true
		}
	}
	tellsOfRow := state == core.KeyRecovered || state == core.KeyCommitted || state == core.KeyAnswered && !held.AnsweredBeforeReadCheck
	if tellsOfRow && route.ReadsRow != nil && !route.ReadsRow(w, r) {
		held.NoteChargedSession(r.Context())
		return true
	}
	answered := state == core.KeyRecovered || state == core.KeyCommitted || state == core.KeyAnswered
	if answered && !s.seesKept(w, r, mounted, route, held, state) {
		held.NoteChargedSession(r.Context())
		return true
	}
	switch state {
	case core.KeyReused:
		s.RefuseKeyed(w, r, route, core.Errorf(apicode.KeyReused,
			"%s %q was already used for a different request; this request was not run: a changed request needs a new key",
			contracts.IdempotencyKeyHeader, key), nil)
		return true
	case core.KeyRecovered:
		stored := held.StoredSuccess()
		if stored != nil && !route.Resumes {
			var ended bool
			var err error
			if held, ended, err = s.heldAnswerNow(r, held); err != nil {
				s.RefuseKeyed(w, r, route, err, nil)
				break
			}
			stored = held.StoredSuccess()
			if ended {
				stored = nil
			}
		}
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		route.Replay(w, r, held, stored)
	case core.KeyAnswered:
		s.replayAnswer(w, r, route, held)
	case core.KeyInFlight:
		requestkit.Of(s.Server).WriteKeyInFlight(w, r, route, key, held.Recovery)
	case core.KeyCommitted:
		if prepared == nil || !replayDecision(w, r, route, mounted, prepared, storageKey) {
			requestkit.Of(s.Server).WriteKeyCommitted(w, r, route, key, held)
		}
	default:
		return false
	}
	held.NoteChargedSession(r.Context())
	return true
}

func (s *Server) answerDrainedRepeat(w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, prepared *requestkit.PreparedKeyedRequest, route core.KeyedRoute) {
	if requestkit.ExpectsContinue(r) {
		prepared.Key.Echo(w)
		s.writeUnjudgedKeyInFlight(w, r, route, prepared.Login, prepared.StorageKey, prepared.Key.Logical)
		return
	}
	s.answerFromKeyAlone(w, r, mounted, prepared, route, func(w http.ResponseWriter, stopped bool, freed json.RawMessage) {
		if stopped {
			s.writeUnjudgedKeyInFlight(w, r, route, prepared.Login, prepared.StorageKey, prepared.Key.Logical)
			return
		}
		requestkit.Of(s.Server).WriteKeyFreed(w, r, route, prepared.Key.Logical, freed)
	})
}

func (s *Server) answerRefusedRun(w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, prepared *requestkit.PreparedKeyedRequest, route core.KeyedRoute) {
	s.answerFromKeyAlone(w, r, mounted, prepared, route, func(w http.ResponseWriter, _ bool, _ json.RawMessage) {
		apigoing.WriteGoingRequestNotFound(w, r)
	})
}

func (s *Server) answerFromKeyAlone(
	w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, prepared *requestkit.PreparedKeyedRequest, route core.KeyedRoute,
	unanswered func(w http.ResponseWriter, stopped bool, freed json.RawMessage),
) {
	key := prepared.Key
	switch {
	case prepared.Err != nil:
		w.Header().Set("Connection", "close")
		key.Echo(w)
		unanswered(w, true, nil)
		return
	case prepared.Size > mounted.BodyLimit.Bytes:
		s.RefuseKeyed(w, r, route, core.BodyLimitRefusal(mounted.BodyLimit), nil)
		return
	}
	key.Echo(w)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
	defer cancel()
	held, found, err := s.ReadHeldRequestKeyReleasingRefusal(ctx, prepared.Login, prepared.StorageKey, r.Method, r.URL.Path, mounted.ReleasesRefusals())
	if err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return
	}
	if found {
		state := held.State(prepared.Digest, route)
		if s.answerHeldKey(w, r, prepared.StorageKey, key.Logical, held, state, mounted, route) {
			return
		}
		if state == core.KeyAbandoned {
			unanswered(w, false, held.Recovery)
			held.NoteChargedSession(r.Context())
			return
		}
	}
	unanswered(w, false, nil)
}

func (s *Server) writeUnjudgedKeyInFlight(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, login, storageKey, key string) {
	recovery, err := s.keptRecovery(r.Context(), route, login, storageKey)
	if err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return
	}
	requestkit.Of(s.Server).WriteKeyInFlight(w, r, route, key, recovery)
}

func (s *Server) replayAnswer(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, held core.HeldRequestKey) {
	if route.Reread != nil {
		if id := requestkit.KeyedAnswerPost(held.StoredSuccess()); id != "" {
			if route.AuthorizeStoredSuccess != nil {
				judged, allowed := route.AuthorizeStoredSuccess(w, r, held.Response)
				if !allowed {
					return
				}
				held.Response = judged
			}
			w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
			core.RecordStoredSuccessorValues(r, held.LinkValues)
			core.CopyAnswerHeaders(w.Header(), held.Headers)
			route.Reread(s.Server, w, r, id, *held.Status, held.Response)
			return
		}
	}
	held, err := s.WithLastStep(r, route, held)
	var ended bool
	if err == nil {
		held, ended, err = s.heldAnswerNow(r, held)
	}
	if err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return
	}
	if held.Response, err = s.keptAnswerFor(r, held); err != nil {
		s.RefuseKeyed(w, r, route, err, nil)
		return
	}
	if route.Replay != nil && held.Recovery == nil && held.Kept && !held.Succeeded() && !ended {
		route.Replay(w, r, held, nil)
		return
	}
	s.ReplayStoredAnswer(w, r, route, held, ended)
}
