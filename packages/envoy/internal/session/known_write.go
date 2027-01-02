package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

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
	// registrationOf, where set, reads the registration that judges a write of the record that
	// changes its topics or moves its last_seen, in place of registration
	// (ReconcileTopicsReadingWithin).
	registrationOf func(context.Context) SessionEntry
	record         KnownSession
	replaces       string
	pending        *pendingRegistrationMove
	admission      *Admission
	scope          *KnownScope
	moveSeen       bool
	seen           func(held, now int64) (int64, bool)
	rows           func(context.Context) ([]string, bool, error)
	rowChanged     bool
	restored       *RestoredTopics
	liveWindow     time.Duration
	gone           bool
}

func (w knownWrite) next(held knownHeld, expired bool, now int64) (next KnownSession, write bool) {
	defer func() {
		if write {
			unreadAt := held.unreadAt
			if held.damaged {
				unreadAt = held.revision
			}
			next.keepExpiry(held.record, w.kind == knownRegistration, unreadAt, held.unreadTopics || unreadAt > 0)
		}
	}()
	switch {
	case w.kind == knownRegistration:
		next = w.record
		next.LastSeen = now
		return next, true
	case w.kind == knownUnadmitted:
		next = held.record
		next.unrecordPrincipal(w.replaces, w.pending)
		return next, true
	case !held.found:
		return KnownSession{}, false
	case w.kind == knownInterest:
		var back []string
		if w.restored != nil && held.full && !held.damaged {
			back = w.restored.Allowed(held.record)
			held.record.takeStartsBack(w.restored.Before, back)
		}
		return w.reconciled(held, back, expired, now)
	case expired:
		return KnownSession{}, false
	case w.kind == knownScope:
		return w.rescoped(held.record, now), true
	case !held.record.covers(w.registration):
		return KnownSession{}, false
	}
	lastSeen, due := w.seen(held.record.LastSeen, now)
	if !due {
		return KnownSession{}, false
	}
	next = held.record
	next.LastSeen = lastSeen
	return next, true
}

func entryScope(entry SessionEntry) *KnownScope {
	if !entry.ScopeRecorded() {
		return nil
	}
	return registrationScope(entry.TokenProjects(), entry.BrokerToken, entry.AdmissionToken)
}

func entryScopeWrite(entry SessionEntry, found bool) (knownWrite, bool) {
	scope := entryScope(entry)
	return knownWrite{kind: knownScope, registration: entry, scope: scope}, found && (scope != nil || entry.BrokerToken)
}

func registrationScope(projects TokenProjects, brokerToken bool, registration string) *KnownScope {
	scope := NewKnownScope("", projects).WithCredential(brokerToken)
	scope.registration = registration
	return scope
}

func (w knownWrite) reconciled(held knownHeld, back []string, expired bool, now int64) (KnownSession, bool) {
	next := held.record
	next.Topics = slices.DeleteFunc(slices.Clone(held.record.Topics), func(topic string) bool { return !slices.Contains(held.rowTopics, topic) })
	changed := w.rowChanged || held.damaged || len(next.Topics) < len(held.record.Topics)
	if len(back) > 0 {
		topics := slices.DeleteFunc(slices.Clone(held.rowTopics), func(topic string) bool {
			return !slices.Contains(next.Topics, topic) && !slices.Contains(back, topic)
		})
		if len(topics) > len(next.Topics) {
			next.Topics, changed = topics, true
		}
	}
	// Only a session that runs is seen now: a topic change of a registration that stopped, such as
	// a check of rights that takes GitHub topics from a session gone unresponsive, leaves last_seen
	// at its last heartbeat's time or older, and LastSeenEntry answers that once the session lapsed.
	live := !w.gone && w.registration.UpdatedAt > 0 && now-w.registration.UpdatedAt <= w.liveWindow.Milliseconds()
	seen := (w.rowChanged || now-held.record.LastSeen >= KnownSessionRefreshAge.Milliseconds()) && live && !expired && next.ScopeRecorded() && next.covers(w.registration)
	if seen {
		next.LastSeen = now
	}
	return next, changed || seen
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

func (w knownWrite) rescoped(held KnownSession, now int64) KnownSession {
	next := held
	next.Scope = nil
	if w.moveSeen {
		next.LastSeen = now
	}
	if w.scope == nil {
		return next
	}
	scope := *w.scope
	scope.principal = held.Principal
	next.Scope = &scope
	if !w.sameRegistration(next.ScopeRecorded(), scope.projects, held) {
		next.Title, next.Capabilities, next.Topics = w.registration.Title, slices.Clone(w.registration.Capabilities), nil
		next.LastSeen = now
	}
	return next
}

func (w knownWrite) sameRegistration(scoped bool, projects []string, held KnownSession) bool {
	if scoped != held.ScopeRecorded() || scoped && !slices.Equal(projects, held.Scope.projects) {
		return false
	}
	return held.Title == w.registration.Title && slices.Equal(held.Capabilities, w.registration.Capabilities)
}

type knownHeld struct {
	kv           bus.KeyValue
	epoch        uint64
	record       KnownSession
	storedID     string
	found        bool
	damaged      bool
	unknown      map[string]json.RawMessage
	layout       kvchunk.Layout
	revision     uint64
	full         bool
	rowTopics    []string
	created      time.Time
	origin       uint64
	over         uint64
	storedAt     time.Time
	unreadAt     uint64
	unreadTopics bool
}

var errKnownUndecodable = errors.New("decode it")

func (s *KnownSessions) cachedHeld(watcher *kvwatch.Watcher, sessionID string) knownHeld {
	kv, epoch := watcher.Handle()
	cached, unknown, revision, found := s.cachedAt(sessionID, epoch)
	return knownHeld{kv: kv, epoch: epoch, record: cached.session(), unknown: unknown, revision: revision, found: found, layout: cached.stored()}
}

func (held *knownHeld) takeFullCopy(copied knownHeld, generation string) {
	held.record.Topics, held.record.Expiry = nil, nil
	if copied.found && copied.epoch == held.epoch && copied.revision == held.revision && copied.layout.Chunked() && copied.layout.Generation == generation {
		held.record.Topics, held.record.Expiry, held.unknown, held.full = copied.record.Topics, copied.record.Expiry, copied.unknown, true
	}
}

func (s *KnownSessions) readHeld(ctx context.Context, watcher *kvwatch.Watcher, sessionID string) (knownHeld, error) {
	held := s.cachedHeld(watcher, sessionID)
	stored, err := held.kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		return knownHeld{kv: held.kv, epoch: held.epoch}, err
	}
	read, err := readStored(ctx, held, sessionID, stored)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return knownHeld{kv: held.kv, epoch: held.epoch, revision: stored.Revision, storedAt: stored.Created}, nil
	}
	return read, err
}

func readStored(ctx context.Context, copied knownHeld, sessionID string, stored bus.LeaderEntry) (knownHeld, error) {
	held := knownHeld{kv: copied.kv, epoch: copied.epoch, revision: stored.Revision, origin: stored.Revision, storedAt: stored.Created}
	if stored.Kind != bus.LeaderPut {
		return held, nil
	}
	value, head, layout, revision, err := kvchunk.ReadHead(ctx, held.kv, sessionID, stored.Value, stored.Revision)
	switch {
	case errors.Is(err, kvchunk.ErrDamaged):
		held.revision = revision
		if held.decodeHead(copied, head) != nil {
			held.record = KnownSession{}
			return held, fmt.Errorf("%w: %w", errKnownUndecodable, err)
		}
		held.storedID, held.record.SessionID = held.record.SessionID, sessionID
		held.found, held.damaged, held.unreadAt = true, true, revision
		held.origin, held.over = knownSourceOrigin(stored, held.unknown, revision)
		return held, fmt.Errorf("read it whole: %w", err)
	case err != nil:
		if held.decodeHead(knownHeld{}, head) == nil {
			held.storedID, held.record.SessionID, held.found = held.record.SessionID, sessionID, true
		} else {
			held.record = KnownSession{}
		}
		return held, fmt.Errorf("read it whole: %w", err)
	}
	held.revision = revision
	record, unknown, err := decodeKnown(value, head)
	if err != nil {
		held.damaged, held.unreadAt = true, revision
		if layout.Chunked() && held.decodeHead(knownHeld{}, head) == nil {
			held.storedID, held.record.SessionID, held.found = held.record.SessionID, sessionID, true
		} else {
			held.record = KnownSession{}
		}
		return held, err
	}
	held.storedID, record.SessionID = record.SessionID, sessionID
	held.record, held.found, held.full, held.unknown, held.layout, held.revision = record, true, true, unknown, layout, revision
	held.origin, held.over = knownSourceOrigin(stored, unknown, revision)
	return held, nil
}

func decodeKnown(value, head []byte) (KnownSession, map[string]json.RawMessage, error) {
	var record KnownSession
	unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
	if err != nil {
		return KnownSession{}, nil, fmt.Errorf("%w: %w", errKnownUndecodable, err)
	}
	record.keepUnknownHolder(head)
	return record, unknown, nil
}

func (held *knownHeld) decodeHead(copied knownHeld, head []byte) error {
	if err := json.Unmarshal(head, &held.record); err != nil {
		return err
	}
	held.record.keepUnknownHolder(head)
	manifest, _ := kvchunk.ReadLayout(head)
	held.takeFullCopy(copied, manifest.Generation)
	return nil
}

func (k *KnownSession) keepUnknownHolder(head []byte) {
	if !kvchunk.IsManifest(head) || k.KeyThumbprint == "" {
		return
	}
	var view struct {
		KeyPrincipal string `json:"key_principal"`
	}
	if json.Unmarshal(head, &view) == nil && view.KeyPrincipal != "" {
		return
	}
	k.KeyPrincipal, k.KeyPrincipalThumbprint = "", k.KeyThumbprint
}

func (s *KnownSessions) write(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, held knownHeld, w knownWrite, sent kvchunk.Sent) (kvchunk.Written, bool, error) {
	expired, now := held.record.LastSeen < s.cutoff(), s.now().UnixMilli()
	next, ok := w.next(held, expired, now)
	if ok && w.registrationOf != nil && (!slices.Equal(next.Topics, held.record.Topics) || next.LastSeen != held.record.LastSeen) {
		w.registration = w.registrationOf(ctx)
		next, ok = w.next(held, expired, now)
	}
	if !ok {
		return kvchunk.Written{}, false, nil
	}
	written, err := s.writeNext(ctx, watcher, sessionID, held, w, next, sent)
	return written, true, err
}

func (s *KnownSessions) writeNext(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, held knownHeld, w knownWrite, next KnownSession, sent kvchunk.Sent) (kvchunk.Written, error) {
	if next.SessionID == "" {
		next.SessionID = sessionID
	}
	buf, err := store.EncodeKeeping(next, held.unknown)
	if err != nil {
		return kvchunk.Written{}, err
	}
	head := s.writeFault.aroundWrite(w.admission, sessionID, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		if w.kind == knownInterest {
			state, err := held.kv.ReadLeadersState(ctx)
			if err != nil {
				return 0, err
			}
			if !state.Created.Equal(held.created) {
				return 0, fmt.Errorf("the known-session bucket was created again after the record's read: %w", nats.ErrKeyRevisionMismatch)
			}
		}
		return kv.UpdateWithin(ctx, sessionID, value, held.revision)
	})
	return s.writeRecord(ctx, watcher, held.kv, held.epoch, sessionID, next, buf, held.unknown, held.layout, head, sent)
}

func (s *KnownSessions) writeOverLeader(ctx context.Context, watcher *kvwatch.Watcher, sessionID, what string, w knownWrite, sent kvchunk.Sent) error {
	for attempt := 1; ; attempt++ {
		_, created := watcher.StreamHandle()
		held, err := s.readHeld(ctx, watcher, sessionID)
		switch {
		case w.kind == knownInterest && errors.Is(err, errKnownUndecodable):
			return nil
		case (w.kind == knownInterest || w.kind == knownSeen) && errors.Is(err, kvchunk.ErrDamaged):
		case err != nil && knownBucketGone(ctx, held.kv):
			return nil
		case err != nil:
			return fmt.Errorf("session: %s the known-session record of %s: %w", what, sessionID, err)
		}
		if w.kind == knownInterest && held.found {
			topics, judged, err := w.rows(ctx)
			if err != nil {
				return fmt.Errorf("session: %s the known-session record of %s: %w", what, sessionID, err)
			}
			if !judged {
				return nil
			}
			held.rowTopics, held.created = topics, created
		}
		written, attempted, err := s.write(ctx, watcher, sessionID, held, w, sent)
		switch {
		case errors.Is(err, ErrKnownSessionsUnavailable):
			return nil
		case err != nil:
			return err
		case !attempted || written.Stored:
			return nil
		case attempt == knownKeepAttempts:
			return fmt.Errorf("session: the known-session record of %s was written by another write before each of %d writes over the revision the bucket's leader held: %w", sessionID, knownKeepAttempts, nats.ErrKeyRevisionMismatch)
		}
	}
}
