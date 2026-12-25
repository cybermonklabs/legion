package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

type knownWriteKind uint8

const (
	knownRegistration knownWriteKind = iota
	knownUnadmitted
	knownInterest
	knownScope
	knownSeen
)

type knownWrite struct {
	kind         knownWriteKind
	registration SessionEntry
	read         bool
	record       KnownSession
	scope        *KnownScope
	moveSeen     bool
	removed      bool
	seen         func(held, now int64) (int64, bool)
}

func (w knownWrite) next(held knownHeld, expired bool, now int64) (KnownSession, bool) {
	switch {
	case w.kind == knownRegistration:
		next := w.record
		next.LastSeen = now
		return next, true
	case w.kind == knownUnadmitted:
		next := held.record
		next.Principal, next.PrincipalRecorded = "", false
		return next, true
	case w.kind == knownInterest && (!held.found || held.damaged):
		return w.entryRegistration(held, now), true
	case !held.found:
		return KnownSession{}, false
	case w.kind == knownInterest:
		return w.followed(held, expired, now)
	case expired:
		return KnownSession{}, false
	case w.kind == knownScope:
		return w.rescoped(held.record, now)
	case !held.record.covers(w.registration):
		return KnownSession{}, false
	}
	lastSeen, due := w.seen(held.record.LastSeen, now)
	if !due {
		return KnownSession{}, false
	}
	next := held.record
	next.LastSeen = lastSeen
	return next, true
}

func (w knownWrite) entryRegistration(held knownHeld, now int64) KnownSession {
	record := KnownSession{
		Title: w.registration.Title, Capabilities: slices.Clone(w.registration.Capabilities), Topics: slices.Clone(w.record.Topics), LastSeen: now,
		Principal: held.record.Principal, PrincipalRecorded: held.record.PrincipalRecorded,
		KeyThumbprint: held.record.KeyThumbprint, ProofHash: held.record.ProofHash,
	}
	if !held.damaged {
		record.Scope = entryScope(w.registration)
	}
	return record
}

func entryScope(entry SessionEntry) *KnownScope {
	if !entry.ScopeRecorded() {
		return nil
	}
	return &KnownScope{projects: slices.Clone(entry.Projects), registration: entry.AdmissionToken}
}

func (w knownWrite) followed(held knownHeld, expired bool, now int64) (KnownSession, bool) {
	next := held.record
	next.Topics = w.followedTopics(held.record.Topics)
	if expired || !next.ScopeRecorded() || !next.covers(w.registration) {
		return next, true
	}
	if w.sameRegistration(true, w.registration.Projects, next) {
		if !w.removed && w.currentCopyStoresEntryAndRow(held, now) {
			return KnownSession{}, false
		}
		next.Capabilities = slices.Clone(w.registration.Capabilities)
	}
	next.LastSeen = now
	return next, true
}

func (w knownWrite) followedTopics(held []string) []string {
	if slices.ContainsFunc(w.record.Topics, func(topic string) bool { return !slices.Contains(held, topic) }) {
		return slices.DeleteFunc(slices.Clone(held), func(topic string) bool { return !slices.Contains(w.record.Topics, topic) })
	}
	return slices.Clone(w.record.Topics)
}

func (w knownWrite) currentCopyStoresEntryAndRow(held knownHeld, now int64) bool {
	if !held.current {
		return false
	}
	written := held.copied
	written.Title, written.Capabilities, written.Topics = w.registration.Title, w.registration.Capabilities, w.record.Topics
	return storedWithinRefresh(held.copied, written, held.copiedUnknown, now)
}

func storedWithinRefresh(stored, written KnownSession, unknown map[string]json.RawMessage, now int64) bool {
	if now-stored.LastSeen >= KnownSessionRefreshAge.Milliseconds() {
		return false
	}
	stored.LastSeen, written.LastSeen = now, now
	storedBytes, err := store.EncodeKeeping(stored, unknown)
	if err != nil {
		return false
	}
	writtenBytes, err := store.EncodeKeeping(written, unknown)
	return err == nil && bytes.Equal(writtenBytes, storedBytes)
}

func (w knownWrite) rescoped(held KnownSession, now int64) (KnownSession, bool) {
	scope := &KnownScope{projects: w.scope.projects, principal: held.Principal, registration: w.scope.registration}
	if held.Scope != nil && held.Scope.principal == scope.principal && held.Scope.registration == scope.registration && slices.Equal(held.Scope.projects, scope.projects) {
		return KnownSession{}, false
	}
	next := held
	next.Scope = scope
	switch {
	case !w.sameRegistration(next.ScopeRecorded(), scope.projects, held):
		next.Title, next.Capabilities, next.Topics = "", nil, nil
		if w.read {
			next.Title, next.Capabilities = w.registration.Title, slices.Clone(w.registration.Capabilities)
		}
		next.LastSeen = now
	case w.moveSeen:
		next.LastSeen = now
	}
	return next, true
}

func (w knownWrite) sameRegistration(scoped bool, projects []string, held KnownSession) bool {
	if scoped != held.ScopeRecorded() || scoped && !slices.Equal(projects, held.Scope.projects) {
		return false
	}
	return !w.read || held.Title == w.registration.Title && slices.Equal(held.Capabilities, w.registration.Capabilities)
}

type knownHeld struct {
	kv            bus.KeyValue
	epoch         uint64
	record        KnownSession
	found         bool
	damaged       bool
	current       bool
	copied        KnownSession
	copiedUnknown map[string]json.RawMessage
	unknown       map[string]json.RawMessage
	layout        kvchunk.Layout
	revision      uint64
}

var errKnownUndecodable = errors.New("decode it")

func (s *KnownSessions) readHeld(ctx context.Context, watcher *kvwatch.Watcher, sessionID string) (knownHeld, error) {
	kv, epoch := watcher.Handle()
	held := knownHeld{kv: kv, epoch: epoch}
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		return held, err
	}
	held.revision = stored.Revision
	if stored.Kind != bus.LeaderPut {
		return held, nil
	}
	read, err := readStored(ctx, held, sessionID, stored)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return held, nil
	}
	return read, err
}

func readStored(ctx context.Context, held knownHeld, sessionID string, stored bus.LeaderEntry) (knownHeld, error) {
	value, layout, revision, err := kvchunk.Read(ctx, held.kv, sessionID, stored.Value, stored.Revision)
	switch {
	case errors.Is(err, kvchunk.ErrDamaged):
		var view KnownSession
		if json.Unmarshal(stored.Value, &view) != nil {
			return held, fmt.Errorf("%w: %w", errKnownUndecodable, err)
		}
		manifest, _ := kvchunk.ReadLayout(stored.Value)
		held.record, held.found, held.damaged, held.layout, held.revision = view, true, true, manifest, stored.Revision
		return held, fmt.Errorf("read it whole: %w", err)
	case err != nil:
		return held, fmt.Errorf("read it whole: %w", err)
	}
	var record KnownSession
	unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
	if err != nil {
		return held, fmt.Errorf("%w: %w", errKnownUndecodable, err)
	}
	held.record, held.found, held.unknown, held.layout, held.revision = record, true, unknown, layout, revision
	return held, nil
}

func (s *KnownSessions) write(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, held knownHeld, w knownWrite, sent kvchunk.Sent) (kvchunk.Written, bool, error) {
	now := s.now().UnixMilli()
	next, ok := w.next(held, held.record.LastSeen < s.cutoff(), now)
	if !ok {
		return kvchunk.Written{}, false, nil
	}
	if next.SessionID == "" {
		next.SessionID = sessionID
	}
	buf, err := store.EncodeKeeping(next, held.unknown)
	if err != nil {
		return kvchunk.Written{}, false, err
	}
	written, err := s.writeRecord(ctx, watcher, held.kv, held.epoch, sessionID, next, buf, held.unknown, held.layout, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		if fault := s.registrationWriteFault.Load(); fault != nil && w.kind == knownRegistration {
			if err := (*fault)(ctx, sessionID); err != nil {
				return 0, err
			}
		}
		return kv.UpdateWithin(ctx, sessionID, value, held.revision)
	}, sent)
	return written, true, err
}

func (s *KnownSessions) writeOverLeader(ctx context.Context, watcher *kvwatch.Watcher, sessionID, what string, w knownWrite, sent kvchunk.Sent) error {
	for attempt := 1; ; attempt++ {
		_, epoch := watcher.Handle()
		cached, unknown, revision, copied := s.cachedAt(sessionID, epoch)
		held, err := s.readHeld(ctx, watcher, sessionID)
		current := copied && held.epoch == epoch && held.revision == revision
		switch {
		case w.kind == knownInterest && errors.Is(err, errKnownUndecodable):
			return nil
		case w.kind == knownInterest && errors.Is(err, kvchunk.ErrDamaged):
			if current && held.layout.Chunked() && cached.stored().Generation == held.layout.Generation {
				held.unknown = unknown
			}
		case err != nil && knownBucketGone(ctx, held.kv):
			return nil
		case err != nil:
			return fmt.Errorf("session: %s the known-session record of %s: %w", what, sessionID, err)
		}
		held.layout, held.current, held.copied, held.copiedUnknown = cached.stored(), current, cached.session(), unknown
		written, attempted, err := s.write(ctx, watcher, sessionID, held, w, sent)
		switch {
		case errors.Is(err, ErrKnownSessionsUnavailable):
			return nil
		case err != nil:
			return err
		case !attempted || written.Stored:
			return nil
		case attempt == knownKeepAttempts:
			return fmt.Errorf("session: the known-session record of %s was written by another write before each of %d writes over the revision the bucket's leader held", sessionID, knownKeepAttempts)
		}
	}
}
