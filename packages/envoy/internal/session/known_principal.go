package session

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

var ErrKnownSessionsUnavailable = errors.New("session: the known-session store does not answer: its bucket is not open")

func (s *KnownSessions) Read(ctx context.Context, sessionID string) (KnownSession, bool, error) {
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
		return KnownSession{}, false, fmt.Errorf("session: decode the known-session record of %s: %w", sessionID, err)
	}
	if record.LastSeen < s.cutoff() {
		return KnownSession{}, false, nil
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

func (k *KnownSession) markRegistration() {
	k.PrincipalRecorded = true
	k.Scope = &KnownScope{projects: slices.Clone(k.scopeProjects()), principal: k.Principal}
}

type Admission struct {
	revision      uint64
	streamCreated time.Time
	holds         bool
	scope         []string
	scoped        bool
	keyPrincipal  string
	keyThumbprint string
	proofHash     string
	notOpen       bool
	clearTried    bool
}

func (a Admission) Revision() uint64 { return a.revision }

func (a Admission) KeyPrincipal() string { return a.keyPrincipal }

func (a Admission) HeldKey() string { return a.keyThumbprint }

func (a Admission) Holds(projects []string, keyThumbprint string) bool {
	return a.holds && a.scoped && slices.Equal(a.scope, projects) && a.keyThumbprint == keyThumbprint
}

const (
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

func (s *KnownSessions) RegistrationBucket(ctx context.Context, a Admission) string {
	watcher := s.watch()
	if watcher == nil || a.streamCreated.IsZero() {
		return ""
	}
	state, err := watcher.KV().ReadStreamState(ctx)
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

func (s *KnownSessions) AdmitRegistration(ctx context.Context, sessionID, principal string, sent kvchunk.Sent, beforeClear func(Admission) error) (Admission, error) {
	judged, err := s.judgeRegistration(ctx, sessionID, principal, beforeClear)
	if err != nil || !judged.clears {
		return judged.admission, err
	}
	revision, err := s.clearPrincipal(ctx, judged.watcher, sessionID, judged.stored, sent)
	if err != nil {
		if errors.Is(err, ErrKnownSessionsUnavailable) || knownBucketGone(ctx, judged.kv) {
			return Admission{notOpen: true, clearTried: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: clear the principal of the known-session record of %s, which names another: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	judged.admission.revision, judged.admission.clearTried = revision, true
	return judged.admission, nil
}

// JudgeRegistration answers nil where AdmitRegistration would admit a registration of sessionID by
// principal, by the same read of the leader's record and the same question to beforeClear, and
// beforeClear's error where it refuses. It writes nothing: a registration that is refused for
// another reason is judged by it before anything of the session changes.
func (s *KnownSessions) JudgeRegistration(ctx context.Context, sessionID, principal string, beforeClear func(Admission) error) error {
	_, err := s.judgeRegistration(ctx, sessionID, principal, beforeClear)
	return err
}

// JudgeClaim reports whether a role claim of sessionID by principal may record the projects its
// token names: where JudgeRegistration would admit it, by a record that names a registration. A
// record names none before the session's first registration is recorded, nor from the admission of
// one under another principal until that one is recorded. It reports false where no store is open.
func (s *KnownSessions) JudgeClaim(ctx context.Context, sessionID, principal string, beforeClear func(Admission) error) (bool, error) {
	judged, err := s.judgeRegistration(ctx, sessionID, principal, beforeClear)
	if errors.Is(err, ErrKnownSessionsUnavailable) {
		return false, nil
	}
	return judged.recorded, err
}

type judgedRegistration struct {
	watcher   *kvwatch.Watcher
	kv        bus.KeyValue
	stored    bus.LeaderEntry
	admission Admission
	recorded  bool
	clears    bool
}

func (s *KnownSessions) judgeRegistration(ctx context.Context, sessionID, principal string, beforeClear func(Admission) error) (judgedRegistration, error) {
	if s == nil || sessionID == "" {
		return judgedRegistration{}, nil
	}
	watcher := s.watch()
	if watcher == nil {
		return judgedRegistration{admission: Admission{notOpen: true}}, ErrKnownSessionsUnavailable
	}
	kv, streamCreated := watcher.StreamHandle()
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		if knownBucketGone(ctx, kv) {
			return judgedRegistration{admission: Admission{notOpen: true}}, ErrKnownSessionsUnavailable
		}
		return judgedRegistration{}, fmt.Errorf("%w: read the known-session record of %s: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	held := leaderRegistration(stored)
	holder := held.keyHolder()
	judged := judgedRegistration{watcher: watcher, kv: kv, stored: stored, recorded: held.PrincipalRecorded, admission: Admission{
		revision: stored.Revision, streamCreated: streamCreated,
		keyPrincipal: holder, keyThumbprint: held.KeyThumbprint, proofHash: held.ProofHash,
	}}
	keyedUnrecorded := !held.PrincipalRecorded && held.KeyThumbprint != ""
	othersKey := held.PrincipalRecorded && held.KeyThumbprint != "" && holder != held.Principal
	if !keyedUnrecorded && !othersKey && (!held.PrincipalRecorded || held.Principal == principal) {
		judged.admission.holds = held.PrincipalRecorded
		judged.admission.scope, judged.admission.scoped = held.scopeProjects(), held.ScopeRecorded()
		return judged, nil
	}
	if beforeClear != nil {
		if err := beforeClear(judged.admission); err != nil {
			return judgedRegistration{}, err
		}
	}
	if keyedUnrecorded || held.Principal == principal {
		judged.admission.holds = held.PrincipalRecorded
		judged.admission.scope, judged.admission.scoped, judged.admission.clearTried = held.scopeProjects(), held.ScopeRecorded(), true
		return judged, nil
	}
	judged.clears = true
	return judged, nil
}

func (s *KnownSessions) clearPrincipal(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, stored bus.LeaderEntry, sent kvchunk.Sent) (uint64, error) {
	kv, epoch := watcher.Handle()
	value, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, stored.Value, stored.Revision)
	damaged := errors.Is(err, kvchunk.ErrDamaged)
	switch {
	case damaged:
		value, layout, revision = stored.Value, kvchunk.Layout{}, stored.Revision
	case err != nil:
		return 0, fmt.Errorf("read the record whole: %w", err)
	}
	if revision != stored.Revision {
		return 0, fmt.Errorf("the record was written again after its read at revision %d", stored.Revision)
	}
	var record KnownSession
	var unknown map[string]json.RawMessage
	if damaged {
		err = json.Unmarshal(value, &record)
	} else {
		unknown, err = store.DecodeKeeping(value, &record, knownSessionKeys)
	}
	if err != nil {
		return 0, fmt.Errorf("decode the record: %w", err)
	}
	record.SessionID = sessionID
	record.keepUnknownHolder(stored.Value)
	if record.KeyThumbprint != "" {
		record.KeyPrincipal, record.KeyPrincipalThumbprint = record.keyHolder(), record.KeyThumbprint
	}
	record.Principal, record.PrincipalRecorded = "", false
	buf, err := store.EncodeKeeping(record, unknown)
	if err != nil {
		return 0, err
	}
	written, err := s.writeRecord(ctx, watcher, kv, epoch, sessionID, record, buf, unknown, layout, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		return kv.UpdateWithin(ctx, sessionID, value, stored.Revision)
	}, sent)
	if err != nil {
		return 0, err
	}
	if !written.Stored {
		return 0, fmt.Errorf("the record was written again after its read at revision %d", stored.Revision)
	}
	return written.Revision, nil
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
	switch {
	case err != nil:
		return leaderNamesNone, err
	case !found || !stored.PrincipalRecorded:
		return leaderNamesNone, nil
	case stored.Principal == record.Principal && stored.KeyThumbprint == record.KeyThumbprint &&
		stored.ScopeRecorded() && slices.Equal(stored.scopeProjects(), record.scopeProjects()):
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
	var registration KnownSession
	registration.keepRegistration(record)
	registration.keepUnknownHolder(stored.Value)
	return registration
}
