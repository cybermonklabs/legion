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
	seen         func(held, now int64) (int64, bool)
	throttled    bool
}

func (w knownWrite) next(held KnownSession, found bool, now int64) (KnownSession, bool) {
	switch {
	case w.kind == knownRegistration:
		next := w.record
		next.LastSeen = now
		return next, true
	case w.kind == knownUnadmitted:
		next := held
		next.Principal, next.PrincipalRecorded = "", false
		return next, true
	case !found:
		return KnownSession{}, false
	case w.kind == knownScope:
		return w.rescoped(held, now)
	case w.kind == knownInterest:
		return w.followed(held, now)
	case !held.covers(w.registration):
		return KnownSession{}, false
	}
	lastSeen, due := w.seen(held.LastSeen, now)
	if !due {
		return KnownSession{}, false
	}
	next := held
	next.LastSeen = lastSeen
	return next, true
}

func (w knownWrite) followed(held KnownSession, now int64) (KnownSession, bool) {
	next := held
	next.Topics = slices.DeleteFunc(slices.Clone(held.Topics), func(topic string) bool { return !slices.Contains(w.record.Topics, topic) })
	if !held.ScopeRecorded() || !held.covers(w.registration) {
		return next, len(next.Topics) < len(held.Topics)
	}
	next.LastSeen = now
	return next, true
}

func (w knownWrite) rescoped(held KnownSession, now int64) (KnownSession, bool) {
	scope := &KnownScope{projects: w.scope.projects, principal: held.Principal, registration: w.scope.registration}
	if held.Scope != nil && held.Scope.principal == scope.principal && held.Scope.registration == scope.registration && slices.Equal(held.Scope.projects, scope.projects) {
		return KnownSession{}, false
	}
	next := held
	next.Scope = scope
	switch {
	case !w.sameRegistration(next, held):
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

func (w knownWrite) sameRegistration(next, held KnownSession) bool {
	if next.ScopeRecorded() != held.ScopeRecorded() || next.ScopeRecorded() && !slices.Equal(next.Scope.projects, held.Scope.projects) {
		return false
	}
	return !w.read || held.Title == w.registration.Title && slices.Equal(held.Capabilities, w.registration.Capabilities)
}

type knownHeld struct {
	kv       bus.KeyValue
	epoch    uint64
	record   KnownSession
	found    bool
	unknown  map[string]json.RawMessage
	layout   kvchunk.Layout
	revision uint64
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
	read, err := s.readStored(ctx, held, sessionID, stored)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return held, nil
	}
	return read, err
}

func (s *KnownSessions) readStored(ctx context.Context, held knownHeld, sessionID string, stored bus.LeaderEntry) (knownHeld, error) {
	value, layout, revision, err := kvchunk.Read(ctx, held.kv, sessionID, stored.Value, stored.Revision)
	switch {
	case errors.Is(err, kvchunk.ErrDamaged):
		var view KnownSession
		if json.Unmarshal(stored.Value, &view) != nil {
			return held, fmt.Errorf("%w: %w", errKnownUndecodable, err)
		}
		held.revision = stored.Revision
		if view.LastSeen >= s.cutoff() {
			held.record, held.found = view, true
		}
		return held, fmt.Errorf("read it whole: %w", err)
	case err != nil:
		return held, fmt.Errorf("read it whole: %w", err)
	}
	var record KnownSession
	unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
	if err != nil {
		return held, fmt.Errorf("%w: %w", errKnownUndecodable, err)
	}
	held.layout, held.revision = layout, revision
	if record.LastSeen >= s.cutoff() {
		held.record, held.found, held.unknown = record, true, unknown
	}
	return held, nil
}

func (s *KnownSessions) write(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, held knownHeld, w knownWrite, sent kvchunk.Sent) (kvchunk.Written, bool, error) {
	now := s.now().UnixMilli()
	next, ok := w.next(held.record, held.found, now)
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
	if w.throttled && held.found && now-held.record.LastSeen < KnownSessionRefreshAge.Milliseconds() {
		unchanged := held.record
		unchanged.LastSeen = next.LastSeen
		stored, err := store.EncodeKeeping(unchanged, held.unknown)
		if err != nil {
			return kvchunk.Written{}, false, err
		}
		if bytes.Equal(buf, stored) {
			return kvchunk.Written{}, false, nil
		}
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
	cached, _ := s.cached(sessionID)
	for attempt := 1; ; attempt++ {
		held, err := s.readHeld(ctx, watcher, sessionID)
		switch {
		case w.kind == knownInterest && (errors.Is(err, errKnownUndecodable) || errors.Is(err, kvchunk.ErrDamaged)):
			return nil
		case err != nil && knownBucketGone(ctx, held.kv):
			return nil
		case err != nil:
			return fmt.Errorf("session: %s the known-session record of %s: %w", what, sessionID, err)
		}
		held.layout = cached.stored()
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
