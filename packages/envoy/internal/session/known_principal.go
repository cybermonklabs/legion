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

	"github.com/sjawhar/envoy/eventline"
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

// ReadFullWithin reads topic evidence, its revision and its validated ordinary-source origin in the admission's bucket.
// A damaged head supplies topics only through a full copy of its revision, bucket epoch and generation.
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
		return KnownSession{}, 0, 0, false, errors.New("the known-session bucket's epoch changed after admission")
	}
	state, err := held.kv.ReadStreamState(ctx)
	if err != nil {
		return KnownSession{}, 0, 0, false, err
	}
	if !state.FromLeader || !state.Created.Equal(admission.streamCreated) {
		return KnownSession{}, 0, 0, false, errors.New("the known-session bucket's creation time does not establish the admission")
	}
	held.record.SessionID = sessionID
	return held.record, held.revision, held.origin, true, nil
}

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

func (k *KnownSession) markRegistration() {
	k.PrincipalRecorded = true
	k.Scope = &KnownScope{projects: slices.Clone(k.scopeProjects()), principal: k.Principal}
}

func (k *KnownSession) unrecordPrincipal() {
	if k.KeyThumbprint != "" {
		k.KeyPrincipal, k.KeyPrincipalThumbprint = k.keyHolder(), k.KeyThumbprint
	}
	k.Principal, k.PrincipalRecorded = "", false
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
}

func (a Admission) Revision() uint64 { return a.revision }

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

func (a Admission) Holds(projects []string, keyThumbprint string) bool {
	return a.holds && a.admitted.record.ScopeRecorded() && slices.Equal(a.admitted.record.scopeProjects(), projects) && a.admitted.record.KeyThumbprint == keyThumbprint
}

const (
	RekeyByProof      = "proof"
	RekeyBySamePerson = "same_person"
)

func (a Admission) RegistrationKey(presented, proof string, samePerson bool) (key, retainedHash string, issueProof bool, rekey string) {
	held := a.admitted.record
	if a.notOpen || presented == "" {
		return held.KeyThumbprint, held.ProofHash, false, ""
	}
	switch {
	case held.KeyThumbprint == "" || held.KeyThumbprint == presented:
		return presented, "", true, ""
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

func (s *KnownSessions) AdmitRegistration(ctx context.Context, sessionID, principal string, sent kvchunk.Sent, beforeClear func(Admission) error) (Admission, error) {
	if s == nil || sessionID == "" {
		return Admission{}, nil
	}
	watcher := s.watch()
	if watcher == nil {
		return Admission{notOpen: true}, ErrKnownSessionsUnavailable
	}
	_, streamCreated := watcher.StreamHandle()
	var held knownHeld
	var err error
	for attempt := 1; ; attempt++ {
		held, err = s.readHeld(ctx, watcher, sessionID)
		if !held.full || held.origin != 0 || err != nil && !errors.Is(err, kvchunk.ErrDamaged) {
			break
		}
		if attempt == knownKeepAttempts {
			return Admission{}, (Admission{revision: held.revision}).writtenSince(sessionID)
		}
	}
	switch {
	case errors.Is(err, errKnownUndecodable):
		held.found, held.damaged, held.unreadAt = true, true, held.revision
	case errors.Is(err, kvchunk.ErrDamaged):
	case err != nil:
		if knownBucketGone(ctx, held.kv) {
			return Admission{notOpen: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: read the known-session record of %s: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	admission := Admission{revision: held.revision, streamCreated: streamCreated, admitted: held}
	holder := held.record.keyHolder()
	keyedUnrecorded := !held.record.PrincipalRecorded && held.record.KeyThumbprint != ""
	othersKey := held.record.PrincipalRecorded && held.record.KeyThumbprint != "" && holder != held.record.Principal
	if !keyedUnrecorded && !othersKey && (!held.record.PrincipalRecorded || held.record.Principal == principal) {
		admission.holds = held.record.PrincipalRecorded && !held.damaged
		return admission, nil
	}
	if beforeClear != nil {
		if err := beforeClear(admission); err != nil {
			return Admission{}, err
		}
	}
	if keyedUnrecorded || held.record.Principal == principal {
		admission.holds, admission.clearTried = held.record.PrincipalRecorded && !held.damaged, true
		return admission, nil
	}
	cleared, err := s.clearPrincipal(ctx, watcher, sessionID, held, sent)
	if err != nil {
		if errors.Is(err, ErrKnownSessionsUnavailable) || knownBucketGone(ctx, held.kv) {
			return Admission{notOpen: true, clearTried: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: clear the principal of the known-session record of %s, which names another: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	admission.revision, admission.admitted, admission.clearTried = cleared.revision, cleared, true
	return admission, nil
}

func (s *KnownSessions) clearPrincipal(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, admitted knownHeld, sent kvchunk.Sent) (knownHeld, error) {
	held, err := s.readHeld(ctx, watcher, sessionID)
	switch {
	case errors.Is(err, errKnownUndecodable) && !held.found:
		return knownHeld{}, err
	case err != nil && !errors.Is(err, kvchunk.ErrDamaged) && !errors.Is(err, errKnownUndecodable):
		return knownHeld{}, err
	case held.revision != admitted.revision:
		return knownHeld{}, fmt.Errorf("the record was written again after its read at revision %d", admitted.revision)
	}
	held.record.SessionID = sessionID
	written, _, err := s.write(ctx, watcher, sessionID, held, knownWrite{kind: knownUnadmitted}, sent)
	if err != nil {
		return knownHeld{}, err
	}
	if !written.Stored {
		return knownHeld{}, fmt.Errorf("the record was written again after its read at revision %d", held.revision)
	}
	held.record.unrecordPrincipal()
	if held.damaged {
		held.record.Expiry = held.record.Expiry.replacedUnread(held.revision)
	}
	held.revision, held.origin, held.layout, held.damaged = written.Revision, written.Revision, written.Layout, false
	held.full = true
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
	switch {
	case err != nil:
		return nil, err
	case !found || !stored.PrincipalRecorded:
		return nil, nil
	case stored.Principal != record.Principal || stored.KeyThumbprint != record.KeyThumbprint ||
		!stored.ScopeRecorded() || !slices.Equal(stored.scopeProjects(), record.scopeProjects()):
		return ErrPrincipalUnrecorded, nil
	case record.ProofHash != "" && stored.ProofHash == record.ProofHash:
		return errStandsWithProof, nil
	}
	return ErrRecordStands, nil
}

func (s *KnownSessions) leaderAt(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, revision uint64) bool {
	kv, _ := watcher.Handle()
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	return err == nil && stored.Revision == revision
}
