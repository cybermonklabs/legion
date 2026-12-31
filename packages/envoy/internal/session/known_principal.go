package session

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

var ErrKnownSessionsUnavailable = errors.New("session: the known-session store does not answer: its bucket is not open")

// ErrMalformedKnownSession marks a known-session record that the bus holds but this build cannot
// decode. The error that Read returns for it keeps its own words.
var ErrMalformedKnownSession = errors.New("session: a known-session record does not decode")

type malformedKnownSession struct{ err error }

func (e malformedKnownSession) Error() string { return e.err.Error() }

func (e malformedKnownSession) Unwrap() error { return e.err }

func (e malformedKnownSession) Is(target error) bool { return target == ErrMalformedKnownSession }

func (s *KnownSessions) Read(ctx context.Context, sessionID string) (KnownSession, bool, error) {
	return s.read(ctx, sessionID, false)
}

// ReadMoveRegistration cannot use a registration copied under another session's key as evidence.
func (s *KnownSessions) ReadMoveRegistration(ctx context.Context, sessionID string) (KnownSession, bool, error) {
	return s.read(ctx, sessionID, true)
}

func (s *KnownSessions) read(ctx context.Context, sessionID string, requireExactID bool) (KnownSession, bool, error) {
	watcher := s.watch()
	if watcher == nil {
		return KnownSession{}, false, ErrKnownSessionsUnavailable
	}
	kv, _ := watcher.Handle()
	entry, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		if knownBucketGone(ctx, kv) {
			return KnownSession{}, false, ErrKnownSessionsUnavailable
		}
		return KnownSession{}, false, fmt.Errorf("session: read the known-session record of %s: %w", sessionID, err)
	}
	if entry.Kind != bus.LeaderPut {
		return KnownSession{}, false, nil
	}
	var record KnownSession
	if err := json.Unmarshal(entry.Value, &record); err != nil {
		return KnownSession{}, false, malformedKnownSession{err: fmt.Errorf("session: decode the known-session record of %s: %w", sessionID, err)}
	}
	if record.LastSeen < s.cutoff() {
		return KnownSession{}, false, nil
	}
	if requireExactID && record.SessionID != sessionID {
		return KnownSession{}, false, errors.New("session: the leader record does not name the requested session")
	}
	record.SessionID = sessionID
	return record, true, nil
}

func (s *KnownSessions) RecordRegistrationWithin(ctx context.Context, admission Admission, record KnownSession, sent kvchunk.Sent) error {
	if admission.notOpen {
		return ErrKnownSessionsUnavailable
	}
	record.markRegistration()
	err := s.writeWithin(ctx, record, true, &admission, sent)
	if err == nil || errors.Is(err, ErrPrincipalUnrecorded) || errors.Is(err, ErrKnownSessionsUnavailable) {
		return err
	}
	return s.readAfterFailedWrite(ctx, record, err)
}

func (s *KnownSessions) RecordRegistrationAgainWithin(writeCtx, readCtx context.Context, admission Admission, record KnownSession, sent kvchunk.Sent) error {
	if admission.notOpen {
		return ErrKnownSessionsUnavailable
	}
	record.markRegistration()
	err := s.writeWithin(writeCtx, record, true, &admission, sent)
	switch {
	case err == nil || errors.Is(err, ErrKnownSessionsUnavailable):
		return err
	case errors.Is(err, ErrRecordWrittenSince):
		if held, readErr := s.leaderRecordOf(readCtx, record); readErr == nil && held == leaderNamesRegistration {
			return fmt.Errorf("%w: %w (session %s, revision %d): the record written since matches the registration", ErrRecordStands, ErrRecordWrittenSince, record.SessionID, admission.revision)
		}
		return err
	case errors.Is(err, ErrPrincipalUnrecorded):
		return err
	}
	return s.readAfterFailedWrite(readCtx, record, err)
}

func (s *KnownSessions) readAfterFailedWrite(ctx context.Context, record KnownSession, err error) error {
	held, readErr := s.leaderRecordOf(ctx, record)
	switch {
	case readErr != nil:
		return fmt.Errorf("%w: the leader read after the failed write: %w (the write: %v)", ErrPrincipalUnrecorded, readErr, err)
	case held == leaderNamesRegistration:
		return fmt.Errorf("%w: %w", ErrRecordStands, err)
	case held == leaderNamesAnother:
		return fmt.Errorf("%w: %w", ErrPrincipalUnrecorded, err)
	}
	return err
}

// RegistrationMove is independently attested by the broker for the destination Sandbox.
type RegistrationMove struct {
	PriorPrincipal string
	PriorKey       string
	SandboxUID     string
}

type pendingRegistrationMove struct {
	PriorPrincipal string `json:"prior_principal"`
	Principal      string `json:"principal"`
	SandboxUID     string `json:"sandbox_uid"`
}

var ErrRegistrationMoveMismatch = errors.New("the move does not match the session's registration")

func (k *KnownSession) markRegistration() {
	scope := NewKnownScope(k.Principal, k.tokenProjects())
	if k.Scope != nil {
		scope.credential = k.Scope.credential
	}
	k.PrincipalRecorded, k.Scope = true, scope
	k.PendingMove = nil
}

type Admission struct {
	revision      uint64
	streamCreated time.Time
	holds         bool
	scope         TokenProjects
	scoped        bool
	credential    scopeCredential
	keyPrincipal  string
	keyThumbprint string
	proofHash     string
	notOpen       bool
	clearTried    bool
	moving        bool
	head          bus.LeaderEntry
	prior         *knownPrior
}

func (a Admission) Revision() uint64 { return a.revision }

func (a *Admission) standsOn(prior knownPrior) bool {
	if a.prior == nil || prior.revision <= a.revision || prior.origin != a.prior.origin {
		return false
	}
	admitted, admittedErr := store.EncodeKeeping(a.prior.record, a.prior.unknown)
	stored, storedErr := store.EncodeKeeping(prior.record, prior.unknown)
	return admittedErr == nil && storedErr == nil && sameKnownSource(admitted, stored)
}

func (a *Admission) writtenSince(sessionID string) error {
	return fmt.Errorf("%w: %w (session %s, revision %d), and nothing is written over it, so register again", ErrPrincipalUnrecorded, ErrRecordWrittenSince, sessionID, a.revision)
}

func (a Admission) KeyPrincipal() string { return a.keyPrincipal }

func (a Admission) HeldKey() string { return a.keyThumbprint }

func (a Admission) Holds(projects TokenProjects, brokerToken bool, keyThumbprint string) bool {
	return a.holds && a.scoped && a.scope.Same(projects) && a.credential.mayBe(brokerToken) && a.keyThumbprint == keyThumbprint
}

const (
	RekeyByMove       = "move"
	RekeyByProof      = "proof"
	RekeyBySamePerson = "same_person"
)

func (a Admission) RegistrationKey(presented, proof string, samePerson bool) (key, retainedHash string, issueProof bool, rekey string) {
	if a.notOpen || presented == "" {
		return a.keyThumbprint, a.proofHash, false, ""
	}
	switch {
	case a.keyThumbprint == "" || a.keyThumbprint == presented:
		return presented, "", true, ""
	case a.moving:
		rekey = RekeyByMove
	case a.provenBy(proof):
		rekey = RekeyByProof
	case samePerson:
		rekey = RekeyBySamePerson
	default:
		return a.keyThumbprint, a.proofHash, false, ""
	}
	return presented, "", true, rekey
}

func (a Admission) provenBy(proof string) bool {
	if proof == "" || a.proofHash == "" {
		return false
	}
	hash := sha256.Sum256([]byte(proof))
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], hash[:])
	return subtle.ConstantTimeCompare(encoded[:], []byte(a.proofHash)) == 1
}

// Moving distinguishes a fenced handoff from an ordinary registration that may proceed without
// a known-session record when the bucket is unavailable.
func (a Admission) Moving() bool { return a.moving }

func (s *KnownSessions) RegistrationBucket(ctx context.Context, a Admission) string {
	watcher := s.watch()
	if watcher == nil || a.streamCreated.IsZero() {
		return ""
	}
	state, err := watcher.KV().ReadStreamState(ctx)
	eventline.APIError("KnownSessions.RegistrationBucket", "STREAM.INFO", err)
	if err != nil || !state.FromLeader || !state.Created.Equal(a.streamCreated) {
		return ""
	}
	return state.Created.UTC().Format(time.RFC3339Nano)
}

func (a Admission) ClearTried() bool { return a.clearTried }

func (s *KnownSessions) LeaderHoldsAdmission(ctx context.Context, sessionID string, admission Admission) bool {
	if s == nil {
		return false
	}
	watcher := s.watch()
	if watcher == nil {
		return false
	}
	return s.leaderAt(ctx, watcher, sessionID, admission.revision)
}

func (s *KnownSessions) LeaderHoldsProof(ctx context.Context, sessionID, proofHash string) bool {
	if s == nil || proofHash == "" {
		return false
	}
	record, found, err := s.Read(ctx, sessionID)
	return err == nil && found && record.ProofHash == proofHash
}

// A move can clear only the exact prior principal and key, then only its attested destination
// can finish the pending write. A completed move uses ordinary same-principal admission.
func (s *KnownSessions) AdmitRegistration(ctx context.Context, sessionID, principal string, sent kvchunk.Sent, beforeClear func(Admission) error, moves ...RegistrationMove) (Admission, error) {
	judged, err := s.judgeRegistration(ctx, sessionID, principal, beforeClear, moves...)
	if err != nil || !judged.clears {
		return judged.admission, err
	}
	cleared, err := s.clearPrincipal(ctx, judged.watcher, sessionID, judged.admission.head, sent, judged.pending)
	if err != nil {
		if errors.Is(err, ErrKnownSessionsUnavailable) || knownBucketGone(ctx, judged.kv) {
			return Admission{notOpen: true, clearTried: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: clear the principal of the known-session record of %s, which names another: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	judged.admission.revision, judged.admission.prior, judged.admission.clearTried = cleared.revision, cleared, true
	return judged.admission, nil
}

// JudgeRegistration answers no error where AdmitRegistration would admit a registration of sessionID
// by principal, by the same read of the leader's record and the same question to beforeClear, and
// beforeClear's error where it refuses. It writes nothing: a registration that is refused for
// another reason is judged by it before anything of the session changes.
//
// Where the record names no principal, it answers the time the server stored that record at. A
// registration of another principal clears it before it writes the session's entry and names its own
// after, and the cleared record keeps the key of the one before. So this judgement still passes a
// registration with that key, while an entry stored after that time is of a newer registration or
// role claim.
func (s *KnownSessions) JudgeRegistration(ctx context.Context, sessionID, principal string, beforeClear func(Admission) error, moves ...RegistrationMove) (unnamedSince time.Time, err error) {
	judged, err := s.judgeRegistration(ctx, sessionID, principal, beforeClear, moves...)
	if err != nil || judged.named {
		return time.Time{}, err
	}
	return judged.admission.head.Created, nil
}

// judgedRegistration.clears says that AdmitRegistration must clear the record: it names another
// principal, or a move starts. pending is the move that the clear fences to its destination.
type judgedRegistration struct {
	watcher   *kvwatch.Watcher
	kv        bus.KeyValue
	admission Admission
	named     bool
	clears    bool
	pending   *pendingRegistrationMove
}

func (s *KnownSessions) judgeRegistration(ctx context.Context, sessionID, principal string, beforeClear func(Admission) error, moves ...RegistrationMove) (judgedRegistration, error) {
	if s == nil || sessionID == "" {
		if len(moves) != 0 {
			return judgedRegistration{}, ErrKnownSessionsUnavailable
		}
		return judgedRegistration{}, nil
	}
	watcher := s.watch()
	if watcher == nil {
		return judgedRegistration{admission: Admission{notOpen: true}}, ErrKnownSessionsUnavailable
	}
	kv, streamCreated := watcher.StreamHandle()
	judged := judgedRegistration{watcher: watcher, kv: kv}
	var othersRecord bool
	for attempt := 1; ; attempt++ {
		stored, err := kv.ReadFromLeader(ctx, sessionID)
		if err != nil {
			if knownBucketGone(ctx, kv) {
				return judgedRegistration{admission: Admission{notOpen: true}}, ErrKnownSessionsUnavailable
			}
			return judgedRegistration{}, fmt.Errorf("%w: read the known-session record of %s: %w", ErrPrincipalUnrecorded, sessionID, err)
		}
		held := leaderRegistration(stored)
		holder := held.keyHolder()
		judged.admission = Admission{
			revision: stored.Revision, streamCreated: streamCreated, head: stored,
			keyPrincipal: holder, keyThumbprint: held.KeyThumbprint, proofHash: held.ProofHash,
		}
		judged.pending, err = registrationMoveCandidate(&held, sessionID, principal, moves)
		if err != nil {
			return judgedRegistration{}, err
		}
		if held.PendingMove != nil {
			if judged.pending == nil || *held.PendingMove != *judged.pending {
				return judgedRegistration{}, ErrRegistrationMoveMismatch
			}
			judged.admission.moving = true
		}
		judged.named = held.PrincipalRecorded
		othersRecord = judged.named && held.Principal != principal
		if othersRecord && !judged.admission.moving {
			break
		}
		prior, err := s.priorOf(ctx, kv, sessionID, stored)
		switch {
		case err != nil && !errors.Is(err, kvchunk.ErrDamaged):
			return judgedRegistration{}, fmt.Errorf("%w: read the known-session record of %s whole: %w", ErrPrincipalUnrecorded, sessionID, err)
		case err == nil && prior.revision != stored.Revision:
			if attempt < knownKeepAttempts {
				continue
			}
			return judgedRegistration{}, judged.admission.writtenSince(sessionID)
		case err == nil:
			judged.admission.prior = &prior
		}
		if judged.admission.moving {
			return judged, nil
		}
		judged.admission.holds = held.PrincipalRecorded && judged.admission.prior != nil
		judged.admission.scope, judged.admission.scoped = held.tokenProjects(), held.ScopeRecorded()
		judged.admission.credential.brokerToken, judged.admission.credential.recorded = held.ScopeCredential()
		keyedUnrecorded := !held.PrincipalRecorded && held.KeyThumbprint != ""
		othersKey := held.PrincipalRecorded && held.KeyThumbprint != "" && holder != held.Principal
		if keyedUnrecorded || othersKey {
			break
		}
		return judged, nil
	}
	judged.admission.moving = judged.pending != nil
	if beforeClear != nil {
		if err := beforeClear(judged.admission); err != nil {
			return judgedRegistration{}, err
		}
	}
	judged.clears = judged.pending != nil || othersRecord
	if !judged.clears {
		judged.admission.clearTried = true
	}
	return judged, nil
}

func registrationMoveCandidate(held *KnownSession, sessionID, principal string, moves []RegistrationMove) (*pendingRegistrationMove, error) {
	if len(moves) == 0 {
		return nil, nil
	}
	move := moves[0]
	if move.PriorPrincipal == "" || move.PriorKey == "" || move.SandboxUID == "" || principal == "" || held.SessionID != sessionID {
		return nil, ErrRegistrationMoveMismatch
	}
	if held.PrincipalRecorded && held.Principal == principal {
		return nil, nil
	}
	if held.KeyThumbprint != move.PriorKey ||
		(held.PendingMove == nil && (!held.PrincipalRecorded || held.Principal != move.PriorPrincipal)) {
		return nil, ErrRegistrationMoveMismatch
	}
	return &pendingRegistrationMove{PriorPrincipal: move.PriorPrincipal, Principal: principal, SandboxUID: move.SandboxUID}, nil
}

func (s *KnownSessions) clearPrincipal(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, stored bus.LeaderEntry, sent kvchunk.Sent, pending *pendingRegistrationMove) (*knownPrior, error) {
	kv, epoch := watcher.Handle()
	value, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, stored.Value, stored.Revision)
	damaged := errors.Is(err, kvchunk.ErrDamaged)
	if damaged && pending != nil {
		return nil, fmt.Errorf("read the move's record whole: %w", err)
	}
	switch {
	case damaged:
		value, layout, revision = stored.Value, kvchunk.Layout{}, stored.Revision
	case err != nil:
		return nil, fmt.Errorf("read the record whole: %w", err)
	}
	if revision != stored.Revision {
		return nil, fmt.Errorf("the record was written again after its read at revision %d", stored.Revision)
	}
	var record KnownSession
	var unknown map[string]json.RawMessage
	var damagedRevision uint64
	if damaged {
		err = json.Unmarshal(value, &record)
		if err == nil {
			if held, ok := s.cached(sessionID); ok {
				record.Expiry = held.session().Expiry
			}
			record.Expiry = record.Expiry.replacedUnread(stored.Revision)
			damagedRevision = stored.Revision
		}
	} else {
		unknown, err = store.DecodeKeeping(value, &record, knownSessionKeys)
	}
	if err != nil {
		return nil, fmt.Errorf("decode the record: %w", err)
	}
	record.SessionID = sessionID
	record.keepUnknownHolder(stored.Value)
	if record.KeyThumbprint != "" {
		record.KeyPrincipal, record.KeyPrincipalThumbprint = record.keyHolder(), record.KeyThumbprint
	}
	record.Principal, record.PrincipalRecorded = "", false
	record.PendingMove = pending
	buf, err := store.EncodeKeeping(record, unknown)
	if err != nil {
		return nil, err
	}
	written, err := s.writeRecord(ctx, watcher, kv, epoch, sessionID, record, buf, unknown, layout, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		return kv.UpdateWithin(ctx, sessionID, value, stored.Revision)
	}, sent)
	if err != nil {
		return nil, err
	}
	if !written.Stored {
		return nil, fmt.Errorf("the record was written again after its read at revision %d", stored.Revision)
	}
	return &knownPrior{record: record, unknown: unknown, layout: written.Layout, revision: written.Revision, origin: written.Revision, damagedRevision: damagedRevision}, nil
}

var ErrPrincipalUnrecorded = errors.New("session: the registration's principal is not recorded, and the known-session record may name another")

var ErrRecordWrittenSince = errors.New("the known-session record was written since this registration was admitted")

var ErrRecordStands = errors.New("session: the known-session record was not written, and the record the bucket holds names this registration's principal and projects")

type leaderRecord int

const (
	leaderNamesNone leaderRecord = iota
	leaderNamesRegistration
	leaderNamesAnother
)

func (s *KnownSessions) leaderRecordOf(ctx context.Context, record KnownSession) (leaderRecord, error) {
	stored, found, err := s.Read(ctx, record.SessionID)
	brokerToken, _ := record.ScopeCredential()
	switch {
	case err != nil:
		return leaderNamesNone, err
	case !found || !stored.PrincipalRecorded:
		return leaderNamesNone, nil
	case stored.Principal == record.Principal && stored.KeyThumbprint == record.KeyThumbprint &&
		stored.ScopeRecorded() && stored.Scope.credential.mayBe(brokerToken) && stored.tokenProjects().Same(record.tokenProjects()):
		return leaderNamesRegistration, nil
	}
	return leaderNamesAnother, nil
}

func (s *KnownSessions) leaderAt(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, revision uint64) bool {
	kv, _ := watcher.Handle()
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	return err == nil && stored.Revision == revision
}

func leaderRegistration(stored bus.LeaderEntry) KnownSession {
	var record KnownSession
	if stored.Kind != bus.LeaderPut || json.Unmarshal(stored.Value, &record) != nil {
		return KnownSession{}
	}
	registration := KnownSession{SessionID: record.SessionID}
	registration.keepRegistration(record)
	registration.keepUnknownHolder(stored.Value)
	return registration
}
