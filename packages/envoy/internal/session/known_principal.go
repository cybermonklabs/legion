package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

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
			return fmt.Errorf("%w: %w (session %s, revision %d), and the record written since names this registration's principal", ErrRecordStands, ErrRecordWrittenSince, record.SessionID, admission.revision)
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
	revision   uint64
	holds      bool
	scope      []string
	scoped     bool
	notOpen    bool
	clearTried bool
}

func (a Admission) Holds(projects []string) bool { return a.holds && a.holdsScope(projects) }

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

func (a Admission) holdsScope(projects []string) bool {
	return a.scoped && slices.Equal(a.scope, projects)
}

func (s *KnownSessions) AdmitRegistration(ctx context.Context, sessionID, principal string, sent kvchunk.Sent, beforeClear func()) (Admission, error) {
	if s == nil || sessionID == "" {
		return Admission{}, nil
	}
	watcher := s.watch()
	if watcher == nil {
		return Admission{notOpen: true}, ErrKnownSessionsUnavailable
	}
	kv, _ := watcher.Handle()
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		if knownBucketGone(ctx, kv) {
			return Admission{notOpen: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: read the known-session record of %s: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	held := leaderRegistration(stored)
	if !held.PrincipalRecorded || held.Principal == principal {
		return Admission{revision: stored.Revision, holds: held.PrincipalRecorded, scope: held.scopeProjects(), scoped: held.ScopeRecorded()}, nil
	}
	if beforeClear != nil {
		beforeClear()
	}
	revision, err := s.clearPrincipal(ctx, watcher, sessionID, stored, sent)
	if err != nil {
		if errors.Is(err, ErrKnownSessionsUnavailable) || knownBucketGone(ctx, kv) {
			return Admission{notOpen: true, clearTried: true}, ErrKnownSessionsUnavailable
		}
		return Admission{}, fmt.Errorf("%w: clear the principal of the known-session record of %s, which names another: %w", ErrPrincipalUnrecorded, sessionID, err)
	}
	return Admission{revision: revision, clearTried: true}, nil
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
	case stored.Principal == record.Principal && stored.ScopeRecorded() && slices.Equal(stored.scopeProjects(), record.scopeProjects()):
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
	return KnownSession{Principal: record.Principal, PrincipalRecorded: record.PrincipalRecorded, Scope: record.Scope}
}
