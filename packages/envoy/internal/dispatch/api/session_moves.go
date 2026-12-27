package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const sessionMoveLife = 15 * time.Minute

var sessionMoveWatchRoutes = []string{
	http.MethodPost + " /api/v2/session-moves/consume",
	http.MethodPost + " /api/v2/session-moves/assign",
}

type sessionMoveCurrent struct {
	sandbox    string
	person     string
	generation time.Time
}

func (current sessionMoveCurrent) matchesAssignment(sandbox string, generation time.Time) bool {
	return current.sandbox == sandbox && current.generation.Equal(generation)
}

func currentSessionMove(ctx context.Context, q queryer, session string) (sessionMoveCurrent, error) {
	var current sessionMoveCurrent
	var submicro int16
	err := q.QueryRow(ctx, `
        select sandbox_uid::text, person, generation, generation_submicro from session_moves
        where session_id = $1 and consumed_at is not null
        order by generation desc, generation_submicro desc, consumed_at desc, sandbox_uid desc limit 1`,
		session).Scan(&current.sandbox, &current.person, &current.generation, &submicro)
	if errors.Is(err, pgx.ErrNoRows) {
		return sessionMoveCurrent{}, nil
	}
	current.generation = current.generation.Add(time.Duration(submicro))
	return current, err
}

type sessionMoveInput struct {
	SandboxUID string `json:"sandbox_uid" required:"true" description:"The uid of the Sandbox the move staged for this session."`
}

type sessionMoveReserveInput struct {
	sessionMoveInput
	RegistrationProof string `json:"registration_proof" required:"true" description:"The proof returned to this session by its current Envoy registration. Send it in the request body only."`
}

type sessionMoveConsumeInput struct {
	sessionMoveInput
	SessionID string `json:"session_id" required:"true" description:"The session id the watch expects this reservation to name."`
	Person    string `json:"person" required:"true" description:"The expected owner label or full login."`
}

type sessionMoveAssignInput struct {
	sessionMoveInput
	SessionID              string  `json:"session_id" required:"true" description:"The session id the watch assigns to the Sandbox."`
	Person                 string  `json:"person" required:"true" description:"The recorded owner. Legacy moves require the canonical full login."`
	Generation             string  `json:"generation" required:"true" format:"date-time" description:"The RFC 3339 UTC timestamp, with up to nine fractional digits, of the watch record that moved the session onto this Sandbox."`
	LegacySourceSandboxUID *string `json:"legacy_source_sandbox_uid,omitempty" format:"uuid" description:"The stopped source Sandbox UID for a legacy move. Only the configured central watch can set it."`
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
	sessionMoveOwnerRefusal    = apicode.Refusal{Condition: apicode.SessionMoveOwnerConflict, Code: apicode.NotAuthor}
	sessionMoveStaleRefusal    = apicode.Refusal{Condition: apicode.SessionMoveStale, Code: apicode.AlreadyActioned}
)

func boxSessionPerson(actor model.Actor) string {
	if actor.Kind != "session" || !actor.Proven || actor.Owner == nil || actor.Credential == nil ||
		actor.ID == "" || actor.Credential.Session != actor.ID || actor.Credential.Delegated ||
		actor.Credential.PersonPod || actor.Credential.BoxMachine == "" ||
		!actor.Credential.Holds(model.ScopePerson) {
		return ""
	}
	return model.CanonicalLogin(*actor.Owner)
}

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
	session, err := s.deps.Envoy.LiveMoveRegistration(ctx, actor.ID)
	if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
		writeError(w, r, apicode.EnvoyUnavailable, "Dispatch cannot verify that the session is live")
		return
	}
	if err != nil {
		writeError(w, r, apicode.NotAuthor, "the session must be live to reserve the move of its id")
		return
	}
	if _, err := liveMoveOwner(session.RegistrationPrincipal); err != nil {
		switch {
		case errors.Is(err, errSessionMoveNonPerson):
			writeError(w, r, apicode.SessionMoveNonPerson, err.Error())
		case errors.Is(err, errSessionMoveUnsupportedPrincipal):
			writeError(w, r, apicode.NotAuthor, err.Error())
		default:
			writeError(w, r, apicode.EnvoyUnavailable, err.Error())
		}
		return
	}
	if presented := actor.Credential.KeyThumbprint; presented == "" || session.KeyThumbprint != presented {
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
	if err := lockSessionMoves(ctx, tx, actor.ID); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("lock the session's move: %w", err))
		return
	}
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

func lockSessionMoves(ctx context.Context, tx pgx.Tx, session string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`, session)
}

func (s *server) consumeSessionMove(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSessionMoveWatch(w, r); !ok {
		return
	}
	ctx := r.Context()
	var input sessionMoveConsumeInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sandbox, err := uuid.Parse(input.SandboxUID)
	if err != nil || sandbox == uuid.Nil || sandbox.String() != input.SandboxUID {
		writeError(w, r, apicode.InvalidAsk, "a session move is consumed by the staged Sandbox's uid, a lowercase UUID")
		return
	}
	input.SessionID = strings.TrimSpace(input.SessionID)
	input.Person = model.CanonicalLogin(input.Person)
	if input.SessionID == "" || input.Person == "" {
		writeError(w, r, apicode.InvalidAsk, "consuming a session move requires session_id and person")
		return
	}
	var consumed sessionMoveConsumed
	err = pgx.BeginFunc(ctx, s.deps.Store.Pool, func(tx pgx.Tx) error {
		var session string
		if err := tx.QueryRow(ctx, `select session_id from session_moves where sandbox_uid = $1::uuid`,
			sandbox).Scan(&session); err != nil {
			return err
		}
		if err := lockSessionMoves(ctx, tx, session); err != nil {
			return err
		}
		var wasConsumed, superseded bool
		if err := tx.QueryRow(ctx, `
            select move.person, move.consumed_at is not null,
                case when move.consumed_at is null then exists (
                    select 1 from session_moves newer
                    where newer.session_id = move.session_id and newer.consumed_at >= move.created_at
                ) else false end
            from session_moves move
            where move.sandbox_uid = $1::uuid and move.session_id = $2
                and (move.consumed_at is not null or move.expires_at > clock_timestamp())`,
			sandbox, session).Scan(&consumed.Person, &wasConsumed, &superseded); err != nil {
			return err
		}
		if input.SessionID != session {
			return errSessionMoveSessionMismatch
		}
		if !sessionMoveOwnerMatches(input.Person, model.CanonicalLogin(consumed.Person)) {
			return errSessionMoveOwnerConflict
		}
		if superseded {
			return errStaleSessionMoveGeneration
		}
		consumed.SessionID = session
		current, err := currentSessionMove(ctx, tx, session)
		if err != nil {
			return err
		}
		if current.sandbox != "" && current.person != consumed.Person {
			return errSessionMoveOwnerConflict
		}
		if wasConsumed {
			if current.sandbox != input.SandboxUID {
				return errStaleSessionMoveGeneration
			}
			return nil
		}
		return tx.QueryRow(ctx, `
            update session_moves set consumed_at = statement_timestamp(), generation = statement_timestamp()
            where sandbox_uid = $1::uuid and session_id = $2 and person = $3
                and consumed_at is null and expires_at > clock_timestamp()
            returning session_id, person`, sandbox, session, consumed.Person).Scan(&consumed.SessionID, &consumed.Person)
	})
	switch {
	case errors.Is(err, errSessionMoveOwnerConflict), errors.Is(err, errSessionMoveSessionMismatch):
		writeError(w, r, apicode.NotAuthor, err.Error())
		return
	case errors.Is(err, errStaleSessionMoveGeneration):
		writeError(w, r, apicode.AlreadyActioned, err.Error())
		return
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

func (s *server) requireSessionMoveWatch(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	if !listsServiceAccount(caller, s.deps.SessionMoveConsumers) {
		writeError(w, r, apicode.SessionMoveConsumerRequired, "only a verified service-account token listed in "+
			"DISPATCH_SESSION_MOVE_CONSUMERS can record or read a session move assignment")
		return model.Actor{}, false
	}
	return caller, true
}

var (
	sessionMoveGenerationPattern       = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|\+00:00)$`)
	errStaleSessionMoveGeneration      = errors.New("the current assignment supersedes this move")
	errSessionMoveOwnerConflict        = errors.New("the move must match the session's recorded owner")
	errSessionMoveSessionMismatch      = errors.New("the expected session id does not match the reservation")
	errSessionMoveNonPerson            = errors.New("the authenticated registration names a service principal")
	errSessionMoveUnsupportedPrincipal = errors.New("the authenticated registration uses an unsupported principal type")
	errSessionMoveRegistry             = errors.New("Dispatch cannot confirm the session's Envoy registration owner")
)

func sessionMoveOwnerMatches(label, owner string) bool {
	local, _, _ := strings.Cut(owner, "@")
	return owner != "" && (label == owner || label == local)
}

func (s *server) sessionMoveRegistryOwner(ctx context.Context, sessionID string) (string, error) {
	if s.deps.Envoy == nil {
		return "", errSessionMoveRegistry
	}
	registration, err := s.deps.Envoy.LiveMoveRegistration(ctx, sessionID)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		owner, err := s.deps.Envoy.StoppedMoveOwner(ctx, sessionID)
		if err != nil {
			return "", errSessionMoveRegistry
		}
		if owner.NonPerson {
			return "", errSessionMoveNonPerson
		}
		if owner.Unsupported {
			return "", errSessionMoveUnsupportedPrincipal
		}
		if person := model.CanonicalLogin(owner.Person); person != "" {
			return person, nil
		}
		return "", errSessionMoveRegistry
	}
	if err != nil {
		return "", errSessionMoveRegistry
	}
	return liveMoveOwner(registration.RegistrationPrincipal)
}

func liveMoveOwner(principal string) (string, error) {
	kind, name, tagged := strings.Cut(principal, ":")
	if !tagged || kind == "" || strings.IndexFunc(kind, unicode.IsSpace) >= 0 || strings.TrimSpace(name) == "" {
		return "", errSessionMoveRegistry
	}
	switch kind {
	case "person":
		return name, nil
	case "service":
		return "", errSessionMoveNonPerson
	default:
		return "", errSessionMoveUnsupportedPrincipal
	}
}

func (s *server) assignSessionMove(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.requireSessionMoveWatch(w, r)
	if !ok {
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
	var source uuid.UUID
	if input.LegacySourceSandboxUID != nil {
		if !s.deps.SessionMoveLegacy.admits(caller) {
			writeError(w, r, apicode.SessionMoveConsumerRequired, "only the configured central watch can assign a legacy move")
			return
		}
		source, err = uuid.Parse(*input.LegacySourceSandboxUID)
		if err != nil || source == uuid.Nil || source == sandbox || source.String() != *input.LegacySourceSandboxUID {
			writeError(w, r, apicode.InvalidAsk, "legacy_source_sandbox_uid must be a lowercase UUID different from sandbox_uid")
			return
		}
		local, domain, _ := strings.Cut(input.Person, "@")
		if local == "" || domain == "" || strings.Contains(domain, "@") || strings.IndexFunc(input.Person, unicode.IsSpace) >= 0 ||
			input.Person != model.CanonicalLogin(input.Person) || input.SessionID == "" || input.SessionID != strings.TrimSpace(input.SessionID) {
			writeError(w, r, apicode.InvalidAsk, "a legacy move requires the exact session id and canonical full login")
			return
		}
	} else {
		input.SessionID = strings.TrimSpace(input.SessionID)
		input.Person = model.CanonicalLogin(input.Person)
		if input.SessionID == "" || input.Person == "" {
			writeError(w, r, apicode.InvalidAsk, "a session move assignment requires session_id and person")
			return
		}
	}
	generation, err := time.Parse(time.RFC3339Nano, input.Generation)
	if err != nil || !sessionMoveGenerationPattern.MatchString(input.Generation) {
		writeError(w, r, apicode.InvalidAsk, "a session move assignment requires generation as an RFC 3339 UTC timestamp with at most nine fractional digits")
		return
	}
	var assignment sessionMoveAssigned
	if input.LegacySourceSandboxUID != nil {
		assignment, err = s.recordLegacySessionMove(r.Context(), input, sandbox, source, generation)
	} else {
		assignment.sessionMoveConsumed, err = s.recordSessionMove(r.Context(), input, sandbox, generation)
	}
	switch {
	case errors.Is(err, errSessionMoveRegistry), errors.Is(err, errSessionMoveLegacyRegistry):
		writeError(w, r, apicode.EnvoyUnavailable, err.Error())
		return
	case errors.Is(err, errSessionMoveNonPerson):
		writeError(w, r, apicode.SessionMoveNonPerson, err.Error())
		return
	case errors.Is(err, errSessionMoveOwnerConflict), errors.Is(err, errSessionMoveUnsupportedPrincipal),
		errors.Is(err, errSessionMoveLegacyRegistration):
		writeError(w, r, apicode.NotAuthor, err.Error())
		return
	case errors.Is(err, errStaleSessionMoveGeneration), errors.Is(err, errSessionMoveLegacyPending):
		writeError(w, r, apicode.AlreadyActioned, err.Error())
		return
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

func (s *server) recordSessionMove(ctx context.Context, input sessionMoveAssignInput, sandbox uuid.UUID, generation time.Time) (sessionMoveConsumed, error) {
	var hasMove bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select exists (select 1 from session_moves where session_id = $1 and consumed_at is not null)
		    or exists (select 1 from session_moves where session_id = $1 and consumed_at is null)`,
		input.SessionID).Scan(&hasMove); err != nil {
		return sessionMoveConsumed{}, fmt.Errorf("read session moves before assignment: %w", err)
	}
	var registryOwner string
	var registryErr error
	if !hasMove {
		registryOwner, registryErr = s.sessionMoveRegistryOwner(ctx, input.SessionID)
	}
	micros := generation.Truncate(time.Microsecond)
	submicro := int16(generation.Nanosecond() % 1000)
	assignment := sessionMoveConsumed{SessionID: input.SessionID}
	err := pgx.BeginFunc(ctx, s.deps.Store.Pool, func(tx pgx.Tx) error {
		if err := lockSessionMoves(ctx, tx, input.SessionID); err != nil {
			return err
		}
		current, err := currentSessionMove(ctx, tx, input.SessionID)
		if err != nil {
			return err
		}
		owner := current.person
		if current.sandbox == "" {
			err := tx.QueryRow(ctx, `select person from session_moves where session_id = $1 and consumed_at is null`,
				input.SessionID).Scan(&owner)
			switch {
			case err == nil:
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			case hasMove:
				return errSessionMoveRegistry
			default:
				if registryErr != nil {
					return registryErr
				}
				owner = registryOwner
			}
		}
		owner = model.CanonicalLogin(owner)
		if !sessionMoveOwnerMatches(input.Person, owner) {
			return errSessionMoveOwnerConflict
		}
		assignment.Person = owner
		if current.matchesAssignment(input.SandboxUID, generation) {
			var legacy bool
			if err := tx.QueryRow(ctx, `select legacy_source_sandbox_uid is not null from session_moves where sandbox_uid = $1`, sandbox).Scan(&legacy); err != nil {
				return err
			}
			if legacy {
				return errStaleSessionMoveGeneration
			}
			return nil
		}
		if current.sandbox != "" && !generation.After(current.generation) {
			return errStaleSessionMoveGeneration
		}
		return tx.QueryRow(ctx, `
            insert into session_moves (sandbox_uid, session_id, person, source_machine, expires_at, consumed_at, generation, generation_submicro)
            values ($1::uuid, $2, $3, 'watch', statement_timestamp(), statement_timestamp(), $4, $5)
            on conflict (sandbox_uid) do nothing
            returning session_id, person`, sandbox, input.SessionID, assignment.Person, micros, submicro).
			Scan(&assignment.SessionID, &assignment.Person)
	})
	return assignment, err
}
