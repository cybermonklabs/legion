package api

// session_moves.go is the proof that lets a moved session keep its own id. A box session that
// moves into a pod reserves the move of its id onto the one Sandbox the move staged
// (POST /api/v2/session-moves), with its own box sign-in token; the session watch consumes the
// reservation once by that Sandbox's uid (POST /api/v2/session-moves/consume) and records the id
// on the Sandbox, so the pod's agent starts under the same id. Nothing of the session moves:
// its asks, claims, subscriptions and messages stay keyed by the id it keeps.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sessionMoveLife is how long a reservation can be consumed: the watch consumes it at its first
// sight of the staged Sandbox, within its sweep, long before this.
const sessionMoveLife = 15 * time.Minute

var sessionMoveWatchRoutes = []string{
	http.MethodPost + " /api/v2/session-moves/consume",
	http.MethodPost + " /api/v2/session-moves/assign",
}

// currentSessionSandbox is the latest assignment the session watch recorded for this id.
// An empty uid means the session has never been assigned to a Sandbox.
func (s *server) currentSessionSandbox(ctx context.Context, session string) (string, error) {
	var sandbox string
	err := s.deps.Store.Pool.QueryRow(ctx, `
        select sandbox_uid::text from session_moves
        where session_id = $1 and consumed_at is not null
        order by consumed_at desc, sandbox_uid desc limit 1`, session).Scan(&sandbox)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return sandbox, err
}

type sessionMoveInput struct {
	SandboxUID string `json:"sandbox_uid" required:"true" description:"The uid of the Sandbox the move staged for this session."`
}

type sessionMoveReserveInput struct {
	sessionMoveInput
	RegistrationProof string `json:"registration_proof" required:"true" description:"The proof returned to this session by its current Envoy registration. Send it in the request body only."`
}

type sessionMoveAssignInput struct {
	sessionMoveInput
	SessionID string `json:"session_id" required:"true" description:"The session id the watch assigns to the Sandbox."`
	Person    string `json:"person" required:"true" description:"The person who owns the session and the Sandbox."`
}

type sessionMoveAnswer struct {
	SessionID  string    `json:"session_id" description:"The session whose id the Sandbox is to run under: the caller's own."`
	SandboxUID string    `json:"sandbox_uid" description:"The Sandbox uid the reservation names."`
	ExpiresAt  time.Time `json:"expires_at" description:"When the reservation can no longer be consumed."`
}

type sessionMoveConsumed struct {
	SessionID string `json:"session_id" description:"The session id assigned to the Sandbox."`
	Person    string `json:"person" description:"The person who owns the assigned session."`
}

var (
	sessionMoveConsumerRefusal = apicode.Refusal{Condition: apicode.CallerConsumesNoSessionMoves, Code: apicode.SessionMoveConsumerRequired}
	sessionMoveUnheldRefusal   = apicode.Refusal{Condition: apicode.SessionMoveUnheld, Code: apicode.SessionMoveNotFound}
	sessionMoveAssignedRefusal = apicode.Refusal{Condition: apicode.SessionMoveSandboxHeld, Code: apicode.AlreadyActioned}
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
// its own id onto the Sandbox uid it names. A session holds one reservation not yet consumed, which
// a new one replaces only once it expired, and a Sandbox uid serves one reservation for good: once
// reserved it is no other's, and once consumed it is never reserved again (session_moves).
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
	if len(s.deps.SessionMoveConsumers) == 0 {
		writeError(w, r, apicode.NotAuthor, "session move reservations are disabled until a consumer is configured")
		return
	}
	var input sessionMoveReserveInput
	// This body carries a secret. Do not log even unknown member names, or return a
	// decode error that could include a value from the request.
	if _, err := readJSONBodyAllowingNUL(r, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		var refusal *apiError
		if errors.As(err, &refusal) && (refusal.code == apicode.JSONContentType || refusal.code == apicode.RequestTooLarge) {
			s.writeHandlerError(w, r, refusal)
		} else {
			writeError(w, r, apicode.InvalidJSON, "invalid session move reservation body")
		}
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
	// The live process itself, not only its name: the key this request's token is bound to must be
	// the key the session's current Envoy registration was made with. A second box of the same
	// person, another key on the same box, and the box's old token once a pod registered under the
	// id each present another key.
	if presented := ciphertoken.PresentedThumbprint(r); presented == "" || session.KeyThumbprint != presented {
		writeError(w, r, apicode.NotAuthor, "this request's credential is not bound to the key the session's current Envoy "+
			"registration was made with, so it is not the live session")
		return
	}
	hash := sha256.Sum256([]byte(input.RegistrationProof))
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], hash[:])
	if input.RegistrationProof == "" || subtle.ConstantTimeCompare(encoded[:], []byte(session.ProofHash)) != 1 {
		writeError(w, r, apicode.NotAuthor, "this request does not prove the session's current Envoy registration")
		return
	}
	var answer sessionMoveAnswer
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("reserve the session move: %w", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
        delete from session_moves
        where session_id = $1 and consumed_at is null and expires_at <= clock_timestamp()`, actor.ID); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("clear the session's expired reservation: %w", err))
		return
	}
	err = tx.QueryRow(ctx, `
        insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
        values ($1, $2, $3, $4::uuid, clock_timestamp() + $5::interval)
        returning session_id, sandbox_uid::text, expires_at`,
		actor.ID, person, actor.Credential.BoxMachine, sandbox.String(), sessionMoveLife.String()).
		Scan(&answer.SessionID, &answer.SandboxUID, &answer.ExpiresAt)
	state := store.ReadSQLState(err)
	switch {
	case state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == "session_moves_one_pending":
		writeError(w, r, apicode.NotAuthor, "this session already holds a live reservation of its move")
		return
	case state.Is(pgerrcode.UniqueViolation):
		writeError(w, r, apicode.NotAuthor, "this Sandbox uid is reserved already, or a move spent it")
		return
	case err != nil:
		s.writeHandlerError(w, r, fmt.Errorf("reserve the session move: %w", err))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("reserve the session move: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusCreated, answer)
}

// consumesSessionMoves admits only a verified service-account token whose subject and issuer
// an entry of consumers names. A session's broker token is not a consumer.
func consumesSessionMoves(caller model.Actor, consumers []ServiceSubject) bool {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return false
	}
	return slices.Contains(consumers, ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service})
}

// consumeSessionMove answers POST /api/v2/session-moves/consume for the session watch: the
// first consume of a live reservation records the assignment. A retry reads that assignment
// without changing its timestamp; an absent or expired, unconsumed reservation is still 404.
func (s *server) consumeSessionMove(w http.ResponseWriter, r *http.Request) {
	if !s.requireSessionMoveWatch(w, r) {
		return
	}
	ctx := r.Context()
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
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.deps.Store.Pool.QueryRow(ctx, `
            select session_id, person from session_moves
            where sandbox_uid = $1::uuid and consumed_at is not null`, sandbox.String()).
			Scan(&consumed.SessionID, &consumed.Person)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.SessionMoveNotFound, "no live reservation or assignment names this Sandbox")
		return
	case err != nil:
		s.writeHandlerError(w, r, fmt.Errorf("consume the session move: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, consumed)
}

func (s *server) requireSessionMoveWatch(w http.ResponseWriter, r *http.Request) bool {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if !consumesSessionMoves(caller, s.deps.SessionMoveConsumers) {
		writeError(w, r, apicode.SessionMoveConsumerRequired, "only a verified service-account token listed in "+
			"DISPATCH_SESSION_MOVE_CONSUMERS can record or read a session move assignment")
		return false
	}
	return true
}

func (s *server) assignSessionMove(w http.ResponseWriter, r *http.Request) {
	if !s.requireSessionMoveWatch(w, r) {
		return
	}
	var input sessionMoveAssignInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sandbox, err := uuid.Parse(input.SandboxUID)
	if err != nil || sandbox == uuid.Nil || sandbox.String() != input.SandboxUID {
		writeError(w, r, apicode.InvalidAsk, "a session move assignment names the Sandbox by its uid, a lowercase UUID")
		return
	}
	input.SessionID = strings.TrimSpace(input.SessionID)
	input.Person = model.CanonicalLogin(input.Person)
	if input.SessionID == "" || input.Person == "" {
		writeError(w, r, apicode.InvalidAsk, "a session move assignment requires session_id and person")
		return
	}
	ctx := r.Context()
	var assignment sessionMoveConsumed
	err = s.deps.Store.Pool.QueryRow(ctx, `
        insert into session_moves (sandbox_uid, session_id, person, source_machine, expires_at, consumed_at)
        values ($1::uuid, $2, $3, 'watch', statement_timestamp(), statement_timestamp())
        on conflict (sandbox_uid) do nothing
        returning session_id, person`, sandbox, input.SessionID, input.Person).Scan(&assignment.SessionID, &assignment.Person)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.deps.Store.Pool.QueryRow(ctx, `
            select session_id, person from session_moves
            where sandbox_uid = $1::uuid and session_id = $2 and consumed_at is not null`, sandbox, input.SessionID).
			Scan(&assignment.SessionID, &assignment.Person)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.AlreadyActioned, "this Sandbox already has a reservation or assignment; it cannot be assigned here")
		return
	case err != nil:
		s.writeHandlerError(w, r, fmt.Errorf("assign the session to a Sandbox: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, assignment)
}
