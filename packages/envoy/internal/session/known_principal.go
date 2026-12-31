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
	clears        bool
	head          bus.LeaderEntry
	prior         *knownPrior
}

func (a Admission) Revision() uint64 { return a.revision }

// KnewSession says whether the bucket held a record of the session before this registration. It is also
// true where the bucket is not open, so that nobody can tell.
func (a Admission) KnewSession() bool { return a.notOpen || len(a.head.Value) > 0 }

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

// Recorded says that the store holds a record of the session, one that does not decode included.
func (a Admission) Recorded() bool { return a.head.Kind == bus.LeaderPut }

func (a Admission) Holds(projects TokenProjects, brokerToken bool, keyThumbprint string) bool {
	return a.holds && a.scoped && a.scope.Same(projects) && a.credential.mayBe(brokerToken) && a.keyThumbprint == keyThumbprint
}

const (
	RekeyByMove       = "move"
	RekeyByProof      = "proof"
	RekeyBySamePerson = "same_person"
)

func (a Admission) RegistrationKey(presented, proof string, samePerson bool) (key, retainedHash string, issueProof bool, rekey string) {
	switch {
	case a.notOpen:
		return presented, "", false, ""
	case presented == "":
		return a.keyThumbprint, a.proofHash, false, ""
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
	state, err := watcher.KV().ReadLeadersState(ctx)
	if err != nil || !state.Created.Equal(a.streamCreated) {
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

// StandingEntry reads the entry a session has now, the zero value where it has none or the read fails.
type StandingEntry func(ctx context.Context) EntryCredential

// AdmitRegistration admits a registration of sessionID by principal. Where the record names another,
// it clears it, and the cleared record names the session's entry of that moment by its admission
// token, which it reads with what beforeClear answers. UnnamedRecord tells that entry by it from
// the entry of a later registration.
//
// It reads the entry before the clear and once more after it. A registration that finds nothing to
// change writes the entry and leaves the record, so the clear's revision does not show it, but it
// reads the record after it wrote the entry: one that wrote before the clear is in the second read,
// and one that wrote after the clear finds the record cleared and registers in full. An entry that
// the second read finds stored after the clear is of such a later registration, and is not named.
//
// A move can clear only the exact prior principal and key, then only its attested destination
// can finish the pending write. A completed move uses ordinary same-principal admission.
func (s *KnownSessions) AdmitRegistration(ctx context.Context, sessionID, principal string, sent kvchunk.Sent, beforeClear func(Admission) (StandingEntry, error), moves ...RegistrationMove) (Admission, error) {
	var standing StandingEntry
	judged, err := s.judgeRegistration(ctx, sessionID, principal, func(held Admission) (err error) {
		if beforeClear != nil {
			standing, err = beforeClear(held)
		}
		return err
	}, moves...)
	if err != nil || !judged.admission.clears {
		return judged.admission, err
	}
	cleared, err := s.clearNamingEntry(ctx, judged, sessionID, standing, sent)
	if err != nil {
		if errors.Is(err, ErrKnownSessionsUnavailable) || knownBucketGone(ctx, judged.kv) {
			return Admission{notOpen: true, clearTried: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: clear the principal of the known-session record of %s, which names another: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	judged.admission.revision, judged.admission.prior, judged.admission.clearTried = cleared.revision, cleared, true
	return judged.admission, nil
}

func (s *KnownSessions) clearNamingEntry(ctx context.Context, judged judgedRegistration, sessionID string, standing StandingEntry, sent kvchunk.Sent) (*knownPrior, error) {
	if standing == nil {
		return s.clearPrincipal(ctx, judged.watcher, sessionID, judged.admission.head, "", sent, judged.pending)
	}
	head, named := judged.admission.head, standing(ctx).AdmissionToken()
	var clearedAt time.Time
	for {
		cleared, err := s.clearPrincipal(ctx, judged.watcher, sessionID, head, named, sent, judged.pending)
		if err != nil {
			return nil, err
		}
		stands := standing(ctx)
		if stands.AdmissionToken() == named || stands.AdmissionToken() == "" {
			return cleared, nil
		}
		if head, err = judged.kv.ReadFromLeader(ctx, sessionID); err != nil {
			return nil, fmt.Errorf("read the record it cleared, to name the entry stored since: %w", err)
		}
		if head.Revision != cleared.revision {
			return cleared, nil
		}
		if clearedAt.IsZero() {
			clearedAt = head.Created
		}
		if stands.StoredAt.After(clearedAt) {
			return cleared, nil
		}
		named = stands.AdmissionToken()
	}
}

// JudgeRegistration answers no error where AdmitRegistration would admit a registration of sessionID
// by principal, by the same read of the leader's record and the same question to beforeClear, and
// beforeClear's error where it refuses. It writes nothing: a registration that is refused for
// another reason is judged by it before anything of the session changes. Its admission is for
// reading what the record holds (Admission.HeldKey, Admission.Recorded), not for a write.
//
// Where the record names no principal, it answers what that record says of the registration that
// cleared it. That registration clears the record before it writes the session's entry and names
// itself after, and the cleared record keeps the key of the one before. So this judgement still
// passes a registration with that key while a newer one is under way.
func (s *KnownSessions) JudgeRegistration(ctx context.Context, sessionID, principal string, beforeClear func(Admission) error, moves ...RegistrationMove) (Admission, UnnamedRecord, error) {
	judged, err := s.judgeRegistration(ctx, sessionID, principal, beforeClear, moves...)
	if err != nil || judged.named {
		return judged.admission, UnnamedRecord{}, err
	}
	return judged.admission, UnnamedRecord{Since: judged.admission.head.Created, replaces: judged.replaces}, nil
}

// UnnamedRecord is a known-session record that names no principal: when the server stored it, and
// the admission token of the entry the session had as a registration cleared the record. That token
// is empty where the session had no entry and where its entry could not be read. A listener of an
// earlier build that clears a record leaves the token that stood there: none, or that of the entry
// under which a role claim or a clean stop last recorded its scope. The zero value is that of a
// record that names one.
type UnnamedRecord struct {
	Since    time.Time
	replaces string
}

// Precedes reports whether entry is of a registration stored after the record was cleared. A role
// claim's refresh and a repository gap mark store the entry again too, and keep the token of the
// registration that wrote it, so where the record names a token, the token alone decides. The time
// would not do there: the record is written again too, by an interest change, and is then stored later
// than the later registration's entry. A record that names no token is judged by the time alone: every
// entry stored since is then taken for a later registration's, which a refused registration leaves as
// it is.
func (u UnnamedRecord) Precedes(entry EntryCredential) bool {
	switch {
	case u.Since.IsZero() || !entry.found:
		return false
	case u.replaces != "":
		return entry.AdmissionToken() != u.replaces
	}
	return entry.StoredAt.After(u.Since)
}

type judgedRegistration struct {
	watcher   *kvwatch.Watcher
	kv        bus.KeyValue
	admission Admission
	named     bool
	pending   *pendingRegistrationMove
	replaces  string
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
		judged.pending, err = registrationMoveCandidate(&held, stored.Kind == bus.LeaderPut, sessionID, principal, moves)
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
		if held.Scope != nil {
			judged.replaces = held.Scope.registration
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
	judged.admission.clears = judged.pending != nil || othersRecord
	if beforeClear != nil {
		if err := beforeClear(judged.admission); err != nil {
			return judgedRegistration{}, err
		}
	}
	if !judged.admission.clears {
		judged.admission.clearTried = true
	}
	return judged, nil
}

func registrationMoveCandidate(held *KnownSession, recorded bool, sessionID, principal string, moves []RegistrationMove) (*pendingRegistrationMove, error) {
	if len(moves) == 0 {
		return nil, nil
	}
	move := moves[0]
	if move.PriorPrincipal == "" || move.PriorKey == "" || move.SandboxUID == "" || principal == "" {
		return nil, ErrRegistrationMoveMismatch
	}
	if !recorded {
		return nil, nil
	}
	if held.SessionID != sessionID {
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

func (s *KnownSessions) clearPrincipal(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, stored bus.LeaderEntry, replaces string, sent kvchunk.Sent, pending *pendingRegistrationMove) (*knownPrior, error) {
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
	if record.Scope != nil || replaces != "" {
		var cleared KnownScope
		if record.Scope != nil {
			cleared = *record.Scope
		}
		cleared.registration = replaces
		record.Scope = &cleared
	}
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
