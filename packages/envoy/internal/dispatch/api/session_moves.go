package api

// session_moves.go is the proof that lets a moved session keep its own id. A box session that
// moves into a pod reserves the move of its id onto the one Sandbox the move staged
// (POST /api/v2/session-moves), with its own box sign-in token; the session watch consumes the
// reservation once by that Sandbox's uid (POST /api/v2/session-moves/consume) and records the id
// on the Sandbox, so the pod's agent starts under the same id. Nothing of the session moves:
// its asks, claims, subscriptions and messages stay keyed by the id it keeps.

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sessionMoveLife is how long a reservation can be consumed: the watch consumes it at its first
// sight of the staged Sandbox, within its sweep, long before this.
const sessionMoveLife = 15 * time.Minute

// sessionMoveConsumeRoute is the consume route's one mount, by the name routeName gives a request's
// route: the only route a listed consumer's service-account token is accepted on.
const sessionMoveConsumeRoute = http.MethodPost + " /api/v2/session-moves/consume"

var sessionMoveConsumeRoutes = []string{sessionMoveConsumeRoute}

type sessionMoveInput struct {
	SandboxUID string `json:"sandbox_uid" description:"The uid of the Sandbox the move staged for this session."`
}

type sessionMoveAnswer struct {
	SessionID  string    `json:"session_id" description:"The session whose id the Sandbox is to run under: the caller's own."`
	SandboxUID string    `json:"sandbox_uid" description:"The Sandbox uid the reservation names."`
	ExpiresAt  time.Time `json:"expires_at" description:"When the reservation can no longer be consumed."`
}

type sessionMoveConsumed struct {
	SessionID string `json:"session_id" description:"The session id the reservation names, which the watch records on the Sandbox."`
	Person    string `json:"person" description:"The person whose box session made the reservation; the Sandbox's owner must be that person."`
}

var (
	sessionMoveConsumerRefusal = apicode.Refusal{Condition: apicode.CallerConsumesNoSessionMoves, Code: apicode.SessionMoveConsumerRequired}
	sessionMoveUnheldRefusal   = apicode.Refusal{Condition: apicode.SessionMoveUnheld, Code: apicode.SessionMoveNotFound}
)

// boxSessionPerson is the person a request's caller acts for where the caller is a session on its
// own box sign-in token: a proven broker credential of that very session, not delegated, holding
// the person scope, that the secrets broker minted from the box's Google machine identity
// (Credential.BoxMachine). It is "" for every other caller, a person's pod's token among them.
func boxSessionPerson(actor model.Actor) string {
	if actor.Kind != "session" || !actor.Proven || actor.Owner == nil || actor.Credential == nil ||
		actor.ID == "" || actor.Credential.Session != actor.ID || actor.Credential.Delegated ||
		actor.Credential.PersonPod || actor.Credential.BoxMachine == "" ||
		!actor.Credential.Holds(model.ScopePerson) {
		return ""
	}
	return model.CanonicalLogin(*actor.Owner)
}

// createSessionMove answers POST /api/v2/session-moves: the live box session reserves the move of
// its own id onto the Sandbox uid it names. A reservation is replaced only once it expired or was
// consumed, and a Sandbox uid is reserved for one session alone.
func (s *server) createSessionMove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	person := boxSessionPerson(actor)
	if person == "" {
		writeError(w, r, apicode.NotAuthor, "only a session's own box sign-in token may reserve the move of its id")
		return
	}
	var input sessionMoveInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sandbox, err := uuid.Parse(input.SandboxUID)
	if err != nil || sandbox == uuid.Nil || sandbox.String() != input.SandboxUID {
		writeError(w, r, apicode.InvalidAsk, "a session move names the staged Sandbox by its uid, a lowercase UUID")
		return
	}
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "Dispatch cannot verify that the session is live")
		return
	}
	session, err := s.deps.Envoy.Session(ctx, actor.ID)
	if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
		writeError(w, r, apicode.EnvoyUnavailable, "Dispatch cannot verify that the session is live")
		return
	}
	if err != nil || session.SessionID != actor.ID || session.State != dispatchenvoy.StateLive {
		writeError(w, r, apicode.NotAuthor, "the session must be live to reserve the move of its id")
		return
	}
	var answer sessionMoveAnswer
	err = s.deps.Store.Pool.QueryRow(ctx, `
        insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
        values ($1, $2, $3, $4::uuid, clock_timestamp() + $5::interval)
        on conflict (session_id) do update
            set person = excluded.person, source_machine = excluded.source_machine,
                sandbox_uid = excluded.sandbox_uid, expires_at = excluded.expires_at,
                consumed_at = null, created_at = clock_timestamp()
            where session_moves.consumed_at is not null or session_moves.expires_at <= clock_timestamp()
        returning session_id, sandbox_uid::text, expires_at`,
		actor.ID, person, actor.Credential.BoxMachine, sandbox.String(), sessionMoveLife.String()).
		Scan(&answer.SessionID, &answer.SandboxUID, &answer.ExpiresAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.NotAuthor, "this session already holds a live reservation of its move")
		return
	case isUniqueViolation(err):
		writeError(w, r, apicode.NotAuthor, "another session's move already reserves this Sandbox")
		return
	case err != nil:
		s.writeHandlerError(w, r, fmt.Errorf("reserve the session move: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusCreated, answer)
}

// consumesSessionMoves is the consume route's caller rule: a verified service-account token, as
// serviceTokenActor resolves it, whose subject and issuer an entry of consumers names. Every other
// caller is refused, a session's broker token of any kind among them.
func consumesSessionMoves(caller model.Actor, consumers []ServiceSubject) bool {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	return slices.Contains(consumers, ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service})
}

// consumeSessionMove answers POST /api/v2/session-moves/consume for the session watch: the
// reservation naming the Sandbox uid, if it is live and unconsumed, is consumed in the same
// statement that reads it, so a second consume of the uid, and any Sandbox of another uid, gets
// 404 SESSION_MOVE_NOT_FOUND.
func (s *server) consumeSessionMove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !consumesSessionMoves(caller, s.deps.SessionMoveConsumers) {
		writeError(w, r, apicode.SessionMoveConsumerRequired, "only a verified service-account token whose subject and issuer "+
			"an entry of DISPATCH_SESSION_MOVE_CONSUMERS names consumes a session move")
		return
	}
	var input sessionMoveInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sandbox, err := uuid.Parse(input.SandboxUID)
	if err != nil || sandbox == uuid.Nil || sandbox.String() != input.SandboxUID {
		writeError(w, r, apicode.InvalidAsk, "a session move is consumed by the staged Sandbox's uid, a lowercase UUID")
		return
	}
	var consumed sessionMoveConsumed
	err = s.deps.Store.Pool.QueryRow(ctx, `
        update session_moves set consumed_at = clock_timestamp()
        where sandbox_uid = $1::uuid and consumed_at is null and expires_at > clock_timestamp()
        returning session_id, person`, sandbox.String()).Scan(&consumed.SessionID, &consumed.Person)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.SessionMoveNotFound, "no live, unconsumed session move names this Sandbox")
		return
	case err != nil:
		s.writeHandlerError(w, r, fmt.Errorf("consume the session move: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, consumed)
}
