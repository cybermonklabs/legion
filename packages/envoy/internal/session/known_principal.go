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

// ErrBucketReplacedSince marks a record that says nothing about an admission, because the known-session bucket was made
// again since.
var ErrBucketReplacedSince = errors.New("session: the known-session bucket was made again since this registration was admitted")

// ReadFullWithin reads topic evidence, its revision and its validated ordinary-source origin in the admission's bucket.
// A damaged head supplies topics only through a full copy of its revision, bucket epoch and generation. A record of
// another bucket than the admission's is ErrBucketReplacedSince.
func (s *KnownSessions) ReadFullWithin(ctx context.Context, sessionID string, admission Admission) (KnownSession, uint64, uint64, bool, error) {
	watcher := s.watch()
	if watcher == nil {
		return KnownSession{}, 0, 0, false, ErrKnownSessionsUnavailable
	}
	held, err := s.readHeld(ctx, watcher, sessionID)
	if err != nil && !(errors.Is(err, kvchunk.ErrDamaged) && held.full) {
		return KnownSession{}, 0, 0, false, err
	}
	if !held.found || !held.full || held.record.LastSeen < s.cutoff() {
		return KnownSession{}, held.revision, held.origin, false, nil
	}
	if held.epoch != admission.admitted.epoch {
		return KnownSession{}, 0, 0, false, fmt.Errorf("%w: its epoch changed", ErrBucketReplacedSince)
	}
	state, err := held.kv.ReadLeadersState(ctx)
	if err != nil {
		return KnownSession{}, 0, 0, false, err
	}
	if !state.Created.Equal(admission.streamCreated) {
		return KnownSession{}, 0, 0, false, fmt.Errorf("%w: its creation time does not establish the admission", ErrBucketReplacedSince)
	}
	held.record.SessionID = sessionID
	return held.record, held.revision, held.origin, true, nil
}

// RecordRegistrationWithin writes record over the record that the registration was admitted with. A write since then
// that changed only what the listener keeps of the session's mail and of its return (UpdateExpiry) does not refuse it,
// and a return alone makes four of those, one after the other. Any other write does (ErrRecordWrittenSince).
func (s *KnownSessions) RecordRegistrationWithin(ctx context.Context, admission Admission, record KnownSession, sent kvchunk.Sent) error {
	if admission.notOpen {
		return ErrKnownSessionsUnavailable
	}
	record.markRegistration()
	err := s.recordRegistration(ctx, admission, record, sent)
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
	err := s.recordRegistration(writeCtx, admission, record, sent)
	switch {
	case err == nil || errors.Is(err, ErrKnownSessionsUnavailable):
		return err
	case errors.Is(err, ErrRecordWrittenSince):
		if judged, readErr := s.leaderRecordOf(readCtx, record); readErr == nil && errors.Is(judged, ErrRecordStands) {
			return fmt.Errorf("%w: %w (session %s, revision %d): the record written since matches the registration", judged, ErrRecordWrittenSince, record.SessionID, admission.revision)
		}
		return err
	case errors.Is(err, ErrPrincipalUnrecorded):
		return err
	}
	return s.readAfterFailedWrite(readCtx, record, err)
}

func (s *KnownSessions) readAfterFailedWrite(ctx context.Context, record KnownSession, err error) error {
	judged, readErr := s.leaderRecordOf(ctx, record)
	switch {
	case readErr != nil:
		return fmt.Errorf("%w: the leader read after the failed write: %w (the write: %v)", ErrPrincipalUnrecorded, readErr, err)
	case judged != nil:
		return fmt.Errorf("%w: %w", judged, err)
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

func (k *KnownSession) unrecordPrincipal(replaces string, pending *pendingRegistrationMove) {
	if k.KeyThumbprint != "" {
		k.KeyPrincipal, k.KeyPrincipalThumbprint = k.keyHolder(), k.KeyThumbprint
	}
	k.Principal, k.PrincipalRecorded, k.PendingMove = "", false, pending
	if k.Scope == nil && replaces == "" {
		return
	}
	var cleared KnownScope
	if k.Scope != nil {
		cleared = *k.Scope
	}
	cleared.registration = replaces
	k.Scope = &cleared
}

func (k KnownSession) keyHolder() string {
	switch {
	case k.KeyThumbprint == "":
		return ""
	case k.KeyPrincipalThumbprint == k.KeyThumbprint:
		return k.KeyPrincipal
	case k.PrincipalRecorded:
		return k.Principal
	}
	return ""
}

type Admission struct {
	revision      uint64
	streamCreated time.Time
	admitted      knownHeld
	wroteRow      bool
	holds         bool
	notOpen       bool
	clearTried    bool
	pending       *pendingRegistrationMove
	clears        bool
	unread        bool
}

func (a Admission) Revision() uint64 { return a.revision }

// KnewSession says whether the bucket held a record of the session before this registration. It is also
// true where the bucket is not open, so that nobody can tell.
func (a Admission) KnewSession() bool { return a.notOpen || a.Recorded() }

// WroteRow prevents an equality skip after this operation changed or may have changed its row.
func (a Admission) WroteRow() Admission {
	a.wroteRow = true
	return a
}

func (a Admission) standsOn(held knownHeld) bool {
	if !a.admitted.full || a.admitted.damaged || !held.full || held.damaged ||
		held.epoch != a.admitted.epoch || held.revision <= a.revision || held.origin != a.admitted.origin {
		return false
	}
	admitted, admittedErr := store.EncodeKeeping(a.admitted.record, a.admitted.unknown)
	stored, storedErr := store.EncodeKeeping(held.record, held.unknown)
	return admittedErr == nil && storedErr == nil && sameKnownSource(admitted, stored)
}

func (a Admission) writtenSince(sessionID string) error {
	return fmt.Errorf("%w: %w (session %s, revision %d), and nothing is written over it, so register again", ErrPrincipalUnrecorded, ErrRecordWrittenSince, sessionID, a.revision)
}

func (a Admission) KeyPrincipal() string { return a.admitted.record.keyHolder() }

func (a Admission) HeldKey() string { return a.admitted.record.KeyThumbprint }

// Received answers the projects whose records the session received by its record, as the record stood
// before this admission.
func (a Admission) Received() []string { return a.admitted.record.tokenProjects().Received() }

// Record answers the session's record as it stood before this admission: an empty one where the
// store holds none, or one of which nothing decodes.
func (a Admission) Record() KnownSession { return a.admitted.record }

// Recorded says that the store holds a record of the session, one that does not decode included.
func (a Admission) Recorded() bool { return a.admitted.found }

// Unread says that the store holds a record of the session of which nothing decodes, so nobody can
// tell which projects, principal or key it names. A record that decodes in part names them.
func (a Admission) Unread() bool { return a.unread }

// LeavingRecord is the admission of a registration that leaves the session's record as it stands:
// RecordRegistrationWithin answers ErrKnownSessionsUnavailable for it, as where the bucket is not open.
func (a Admission) LeavingRecord() Admission { return Admission{notOpen: true, unread: a.unread} }

// LeavesRecord says that the admission is one of LeavingRecord over a record that does not decode.
func (a Admission) LeavesRecord() bool { return a.notOpen && a.unread }

func (a Admission) Holds(projects TokenProjects, brokerToken bool, keyThumbprint string) bool {
	return a.holds && a.admitted.record.ScopeHolds(projects, brokerToken, keyThumbprint)
}

const (
	RekeyByMove       = "move"
	RekeyByProof      = "proof"
	RekeyBySamePerson = "same_person"
)

func (a Admission) RegistrationKey(presented, proof string, samePerson bool) (key, retainedHash string, issueProof bool, rekey string) {
	held := a.admitted.record
	switch {
	case a.notOpen:
		return presented, "", false, ""
	case presented == "":
		return held.KeyThumbprint, held.ProofHash, false, ""
	case held.KeyThumbprint == "" || held.KeyThumbprint == presented:
		return presented, "", true, ""
	case a.Moving():
		rekey = RekeyByMove
	case a.provenBy(proof):
		rekey = RekeyByProof
	case samePerson:
		rekey = RekeyBySamePerson
	default:
		return held.KeyThumbprint, held.ProofHash, false, ""
	}
	return presented, "", true, rekey
}

func (a Admission) provenBy(proof string) bool {
	held := a.admitted.record
	if proof == "" || held.ProofHash == "" {
		return false
	}
	hash := sha256.Sum256([]byte(proof))
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], hash[:])
	return subtle.ConstantTimeCompare(encoded[:], []byte(held.ProofHash)) == 1
}

// Moving distinguishes a fenced handoff from an ordinary registration that may proceed without
// a known-session record when the bucket is unavailable.
func (a Admission) Moving() bool { return a.pending != nil }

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

// LeaderHoldsAdmission answers nil where the bucket's leader holds sessionID's record at the revision
// that admission read. Its error says whether the record moved or the leader read failed.
func (s *KnownSessions) LeaderHoldsAdmission(ctx context.Context, sessionID string, admission Admission) error {
	if s == nil {
		return ErrKnownSessionsUnavailable
	}
	watcher := s.watch()
	if watcher == nil {
		return ErrKnownSessionsUnavailable
	}
	return s.leaderAt(ctx, watcher, sessionID, admission.revision)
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
		if errors.Is(err, ErrKnownSessionsUnavailable) || knownBucketGone(ctx, judged.admission.admitted.kv) {
			return Admission{notOpen: true, clearTried: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: clear the principal of the known-session record of %s, which names another: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	judged.admission.revision, judged.admission.admitted, judged.admission.clearTried = cleared.revision, cleared, true
	return judged.admission, nil
}

func (s *KnownSessions) clearNamingEntry(ctx context.Context, judged judgedRegistration, sessionID string, standing StandingEntry, sent kvchunk.Sent) (knownHeld, error) {
	admitted, named := judged.admission.admitted, ""
	if standing != nil {
		named = standing(ctx).AdmissionToken()
	}
	var clearedAt time.Time
	for {
		cleared, err := s.clearPrincipal(ctx, judged.watcher, sessionID, admitted, named, sent, judged.admission.pending)
		if err != nil {
			return knownHeld{}, err
		}
		cleared.unreadAt = max(cleared.unreadAt, admitted.unreadAt)
		if standing == nil {
			return cleared, nil
		}
		stands := standing(ctx)
		if stands.AdmissionToken() == named || stands.AdmissionToken() == "" {
			return cleared, nil
		}
		head, err := cleared.kv.ReadFromLeader(ctx, sessionID)
		if err != nil {
			return knownHeld{}, fmt.Errorf("read the record it cleared, to name the entry stored since: %w", err)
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
		admitted, named = cleared, stands.AdmissionToken()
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
	return judged.admission, UnnamedRecord{Since: judged.admission.admitted.storedAt, replaces: judged.replaces}, nil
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
	admission Admission
	named     bool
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
	_, streamCreated := watcher.StreamHandle()
	judged := judgedRegistration{watcher: watcher}
	var held knownHeld
	var err error
	for attempt := 1; ; attempt++ {
		held, err = s.readHeld(ctx, watcher, sessionID)
		if !held.full || held.origin != 0 || err != nil && !errors.Is(err, kvchunk.ErrDamaged) {
			break
		}
		if attempt == knownKeepAttempts {
			return judgedRegistration{}, (Admission{revision: held.revision}).writtenSince(sessionID)
		}
	}
	unread := false
	switch {
	case errors.Is(err, errKnownUndecodable):
		unread = !held.found
		held.found, held.damaged, held.unreadAt = true, true, held.revision
	case errors.Is(err, kvchunk.ErrDamaged):
	case err != nil:
		if _, refused := judgeMove(held, sessionID, principal, moves); refused != nil {
			return judgedRegistration{}, refused
		}
		if knownBucketGone(ctx, held.kv) {
			return judgedRegistration{admission: Admission{notOpen: true}}, ErrKnownSessionsUnavailable
		}
		return judgedRegistration{}, fmt.Errorf("%w: read the known-session record of %s: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	pending, err := judgeMove(held, sessionID, principal, moves)
	if err != nil {
		return judgedRegistration{}, err
	}
	judged.admission = Admission{revision: held.revision, streamCreated: streamCreated, admitted: held, pending: pending, unread: unread}
	judged.named = held.record.PrincipalRecorded
	if held.record.Scope != nil {
		judged.replaces = held.record.Scope.registration
	}
	if held.record.PendingMove != nil {
		return judged, nil
	}
	judged.admission.clears = judged.named && held.record.Principal != principal
	holder := held.record.keyHolder()
	keyedUnrecorded := !held.record.PrincipalRecorded && held.record.KeyThumbprint != ""
	othersKey := held.record.PrincipalRecorded && held.record.KeyThumbprint != "" && holder != held.record.Principal
	if !keyedUnrecorded && !othersKey && !judged.admission.clears {
		judged.admission.holds = held.record.PrincipalRecorded && !held.damaged
		return judged, nil
	}
	if beforeClear != nil {
		if err := beforeClear(judged.admission); err != nil {
			return judgedRegistration{}, err
		}
	}
	if !judged.admission.clears {
		judged.admission.holds, judged.admission.clearTried = held.record.PrincipalRecorded && !held.damaged, true
	}
	return judged, nil
}

func judgeMove(held knownHeld, sessionID, principal string, moves []RegistrationMove) (*pendingRegistrationMove, error) {
	pending, err := registrationMoveCandidate(held, sessionID, principal, moves)
	if open := held.record.PendingMove; err == nil && open != nil && (pending == nil || *open != *pending) {
		return nil, ErrRegistrationMoveMismatch
	}
	return pending, err
}

func registrationMoveCandidate(held knownHeld, sessionID, principal string, moves []RegistrationMove) (*pendingRegistrationMove, error) {
	if len(moves) == 0 {
		return nil, nil
	}
	move := moves[0]
	if move.PriorPrincipal == "" || move.PriorKey == "" || move.SandboxUID == "" || principal == "" {
		return nil, ErrRegistrationMoveMismatch
	}
	if !held.found {
		return nil, nil
	}
	if held.storedID != sessionID {
		return nil, ErrRegistrationMoveMismatch
	}
	record := held.record
	if record.PrincipalRecorded && record.Principal == principal {
		return nil, nil
	}
	if record.KeyThumbprint != move.PriorKey ||
		(record.PendingMove == nil && (!record.PrincipalRecorded || record.Principal != move.PriorPrincipal)) {
		return nil, ErrRegistrationMoveMismatch
	}
	return &pendingRegistrationMove{PriorPrincipal: move.PriorPrincipal, Principal: principal, SandboxUID: move.SandboxUID}, nil
}

func (s *KnownSessions) clearPrincipal(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, admitted knownHeld, replaces string, sent kvchunk.Sent, pending *pendingRegistrationMove) (knownHeld, error) {
	held, err := s.readHeld(ctx, watcher, sessionID)
	switch {
	case err != nil && pending != nil:
		return knownHeld{}, fmt.Errorf("read the move's record whole: %w", err)
	case errors.Is(err, errKnownUndecodable) && !held.found:
		return knownHeld{}, err
	case err != nil && !errors.Is(err, kvchunk.ErrDamaged) && !errors.Is(err, errKnownUndecodable):
		return knownHeld{}, err
	case held.revision != admitted.revision:
		return knownHeld{}, fmt.Errorf("the record was written again after its read at revision %d", admitted.revision)
	}
	w := knownWrite{kind: knownUnadmitted, replaces: replaces, pending: pending}
	cleared, _ := w.next(held, false, 0)
	written, err := s.writeNext(ctx, watcher, sessionID, held, w, cleared, sent)
	if err != nil {
		return knownHeld{}, err
	}
	if !written.Stored {
		return knownHeld{}, fmt.Errorf("the record was written again after its read at revision %d", held.revision)
	}
	held.record, held.revision, held.origin, held.layout = cleared, written.Revision, written.Revision, written.Layout
	held.full, held.damaged = true, false
	return held, nil
}

var ErrPrincipalUnrecorded = errors.New("session: the registration's principal is not recorded, and the known-session record may name another")

var ErrRecordWrittenSince = errors.New("the known-session record was written since this registration was admitted")

var ErrRecordStands = errors.New("session: the known-session record was not written, and the record the bucket holds names this registration's principal and projects")

// ErrRecordHoldsProof is wrapped beside ErrRecordStands when the record the bucket's leader holds also
// carries the registration's proof hash, so an earlier attempt of this same registration wrote it.
var ErrRecordHoldsProof = errors.New("session: the record that stands carries this registration's proof hash")

var errStandsWithProof = fmt.Errorf("%w: %w", ErrRecordStands, ErrRecordHoldsProof)

func (s *KnownSessions) leaderRecordOf(ctx context.Context, record KnownSession) (judged, err error) {
	stored, found, err := s.Read(ctx, record.SessionID)
	brokerToken, _ := record.ScopeCredential()
	switch {
	case err != nil:
		return nil, err
	case !found || !stored.PrincipalRecorded:
		return nil, nil
	case stored.Principal != record.Principal || !stored.ScopeHolds(record.tokenProjects(), brokerToken, record.KeyThumbprint):
		return ErrPrincipalUnrecorded, nil
	case record.ProofHash != "" && stored.ProofHash == record.ProofHash:
		return errStandsWithProof, nil
	}
	return ErrRecordStands, nil
}

func (s *KnownSessions) leaderAt(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, revision uint64) error {
	kv, _ := watcher.Handle()
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	switch {
	case err != nil:
		return fmt.Errorf("the leader read failed: %w", err)
	case stored.Revision != revision:
		return fmt.Errorf("the record moved: admitted at revision %d, the leader holds revision %d", revision, stored.Revision)
	}
	return nil
}
