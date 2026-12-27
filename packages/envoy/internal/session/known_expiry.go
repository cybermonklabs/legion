package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

// ExpiryWalkKey holds the stream walk's place. A session id has no dot, so it names no session.
const ExpiryWalkKey = "expiry.walk"

type ExpiryKey struct {
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
}

// ExpirySettled is a consumer's floor with the stream's first sequence at the floor's read. The
// messages below FirstSequence were gone already, so the floor says nothing of them.
type ExpirySettled struct {
	StreamID      string `json:"stream_id"`
	FirstSequence uint64 `json:"first_sequence"`
	Sequence      uint64 `json:"sequence"`
}

type ExpiryFollow struct {
	Topic         string `json:"topic"`
	AfterSequence uint64 `json:"after_sequence"`
}

// ExpiryAccessRule is one check the edge's frame rule makes of a message, in the order it makes
// them: a project or repository the session must hold, or a reason no session may read it.
type ExpiryAccessRule struct {
	Project        string `json:"project,omitempty"`
	Repository     string `json:"repository,omitempty"`
	ReadRepository bool   `json:"read_repository,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// ExpiryAccessFacts is what the frame rules read of a message itself. It holds no decision, since a
// session's access can change between the walk and its return, and no content of the message.
type ExpiryAccessFacts struct {
	Projects         []string           `json:"projects,omitempty"`
	Unread           string             `json:"unread,omitempty"`
	EdgeRules        []ExpiryAccessRule `json:"edge_rules,omitempty"`
	Referenced       []string           `json:"referenced,omitempty"`
	ReferencesUnread string             `json:"references_unread,omitempty"`
}

func (f ExpiryAccessFacts) Equal(other ExpiryAccessFacts) bool {
	return slices.Equal(f.Projects, other.Projects) && f.Unread == other.Unread &&
		slices.Equal(f.EdgeRules, other.EdgeRules) &&
		slices.Equal(f.Referenced, other.Referenced) && f.ReferencesUnread == other.ReferencesUnread
}

type ExpiryCandidate struct {
	StreamID    string            `json:"stream_id"`
	Sequence    uint64            `json:"sequence"`
	Subject     string            `json:"subject"`
	StoredAt    int64             `json:"stored_at"`
	AccessFacts ExpiryAccessFacts `json:"access_facts"`
}

func (c ExpiryCandidate) Key() ExpiryKey {
	return ExpiryKey{StreamID: c.StreamID, Sequence: c.Sequence}
}

// DamagedRecordStream is the key stream of the one notice owed when a write replaces a record it
// could not read, so it never collides with a notification stream's sequence or position.
const DamagedRecordStream = "damaged"

// FrontKeyStream is the key stream of a gap that the front of the stream at streamID tells. A host shows nothing for a
// key it has confirmed, and the last message before the front can itself be a loss, so the two never share a key.
func FrontKeyStream(streamID string) string { return "front:" + streamID }

// ExpiryRefill records where a refill search stopped before its end, at its cap or at a message the server cannot
// load, so the next reconciliation continues from there, or tells if the stream's front passes that sequence first.
type ExpiryRefill struct {
	StreamID string            `json:"stream_id"`
	Filter   string            `json:"filter"`
	From     uint64            `json:"from"`
	Sets     []ExpiryCandidate `json:"sets"`
}

// ExpiryReport is a notice the session has not confirmed, and exactly what its confirmation clears.
type ExpiryReport struct {
	Key     ExpiryKey   `json:"key"`
	Losses  []ExpiryKey `json:"losses,omitempty"`
	Notices []ExpiryKey `json:"notices,omitempty"`
}

// KnownExpiry is what a session's record holds of its mail near its end. Owed and Lost hold one message for each set of
// access facts. Settled are saved positions, which settle the messages they span. Confirmed is, for each stream, the
// last confirmed notice that no message stood behind: it counts as the session's position against the stream's first
// sequence, and settles nothing. Notices are those still to be confirmed.
type KnownExpiry struct {
	StreamID        string            `json:"stream_id"`
	RegisteredAfter uint64            `json:"registered_after,omitempty"`
	Follows         []ExpiryFollow    `json:"follows,omitempty"`
	Owed            []ExpiryCandidate `json:"owed,omitempty"`
	Lost            []ExpiryCandidate `json:"lost,omitempty"`
	Settled         []ExpirySettled   `json:"settled,omitempty"`
	Confirmed       []ExpiryKey       `json:"confirmed,omitempty"`
	Notices         []ExpiryKey       `json:"notices,omitempty"`
	Refill          []ExpiryRefill    `json:"refill,omitempty"`
	Report          *ExpiryReport     `json:"report,omitempty"`
	ConfirmsGap     bool              `json:"confirms_gap,omitempty"`
}

// ExpiryWalk is how far the expiry walk has read a stream: it has accounted for each sequence from KnownFrom through
// Through. A session whose position is before KnownFrom can have lost mail that no record names. EarlyDrop says that
// a setting of the stream could remove messages before their age when the walk last read it.
type ExpiryWalk struct {
	StreamID         string `json:"stream_id"`
	KnownFrom        uint64 `json:"known_from"`
	KnownFromMovedAt int64  `json:"known_from_moved_at,omitempty"`
	Through          uint64 `json:"through"`
	StoredAt         int64  `json:"stored_at"`
	EarlyDrop        bool   `json:"early_drop,omitempty"`
}

func (e *KnownExpiry) Settles(streamID string, first, through uint64) bool {
	return e != nil && slices.ContainsFunc(e.Settled, func(s ExpirySettled) bool {
		return s.StreamID == streamID && s.FirstSequence <= first && s.Sequence >= through
	})
}

func (e *KnownExpiry) OwesSettled() bool {
	return slices.ContainsFunc(e.Owed, func(held ExpiryCandidate) bool {
		return e.Settles(held.StreamID, held.Sequence, held.Sequence)
	})
}

// Covers reports whether the expiry walk has nothing to record of next: next is settled, or an
// unsettled message of the same access facts, stored no later, is owed. Whatever ends that message
// then records the set's next one still stored, so it finds next (cmd/listener's refillExpiry).
func (e *KnownExpiry) Covers(next ExpiryCandidate) bool {
	return e.Settles(next.StreamID, next.Sequence, next.Sequence) ||
		e != nil && slices.ContainsFunc(e.Owed, func(held ExpiryCandidate) bool {
			return held.StreamID == next.StreamID && held.Sequence <= next.Sequence && held.AccessFacts.Equal(next.AccessFacts) &&
				!e.Settles(held.StreamID, held.Sequence, held.Sequence)
		})
}

// Followed reports whether topic was followed when the message at sequence was stored. A record
// with no boundary for the stream comes from a build that kept none, so its mail counts as owed.
func (e *KnownExpiry) Followed(streamID, topic string, sequence uint64) bool {
	if e == nil || e.StreamID != streamID {
		return true
	}
	for _, follow := range e.Follows {
		if follow.Topic == topic {
			return sequence > follow.AfterSequence
		}
	}
	return sequence > e.RegisteredAfter
}

// ConfirmedPosition is the last sequence before the stream's front in the newest front gap the session has confirmed.
func (e *KnownExpiry) ConfirmedPosition(streamID string) uint64 {
	if e == nil || streamID == "" {
		return 0
	}
	return e.confirmedUnder(FrontKeyStream(streamID))
}

func (e *KnownExpiry) confirmedUnder(keyStream string) uint64 {
	for _, held := range e.Confirmed {
		if held.StreamID == keyStream {
			return held.Sequence
		}
	}
	return 0
}

// EffectivePosition is position, or the last sequence before the front in a front gap that the session has confirmed,
// where that is later. confirming is the notice that the registration at hand confirms: the record still holds its
// report, and without it the answer would tell the session the very gap that it confirms.
func (e *KnownExpiry) EffectivePosition(streamID string, position uint64, confirming *ExpiryKey) uint64 {
	position = max(position, e.ConfirmedPosition(streamID))
	if e == nil || e.Report == nil || confirming == nil || e.Report.Key != *confirming {
		return position
	}
	for _, notice := range e.Report.Notices {
		if notice.StreamID == FrontKeyStream(streamID) {
			position = max(position, notice.Sequence)
		}
	}
	return position
}

func (e *KnownExpiry) keepConfirmed(key ExpiryKey) {
	if key.StreamID == "" || key.StreamID == DamagedRecordStream || key.Sequence == 0 {
		return
	}
	for i, held := range e.Confirmed {
		if held.StreamID == key.StreamID {
			e.Confirmed[i].Sequence = max(held.Sequence, key.Sequence)
			return
		}
	}
	e.Confirmed = append(e.Confirmed, key)
}

// Notice owes the session one notice that no message stands behind. Of one stream only the newest waits, since its
// confirmation covers each earlier one.
func (e *KnownExpiry) Notice(key ExpiryKey) {
	if key.StreamID != DamagedRecordStream && e.confirmedUnder(key.StreamID) >= key.Sequence ||
		e.Report != nil && slices.Contains(e.Report.Notices, key) {
		return
	}
	for i, held := range e.Notices {
		if held.StreamID == key.StreamID && (e.Report == nil || !slices.Contains(e.Report.Notices, held)) {
			e.Notices[i].Sequence = max(held.Sequence, key.Sequence)
			return
		}
	}
	e.Notices = append(e.Notices, key)
}

func (e *KnownExpiry) Holds(key ExpiryKey) bool {
	named := func(c ExpiryCandidate) bool { return c.Key() == key }
	return e != nil && (slices.ContainsFunc(e.Owed, named) || slices.ContainsFunc(e.Lost, named))
}

// Owe keeps the oldest owed message of each set of access facts.
func (e *KnownExpiry) Owe(next ExpiryCandidate) {
	for i, held := range e.Owed {
		if held.StreamID == next.StreamID && held.AccessFacts.Equal(next.AccessFacts) {
			if next.Sequence < held.Sequence {
				e.Owed[i] = next
			}
			return
		}
	}
	e.Owed = append(e.Owed, next)
}

// Lose keeps the oldest loss of each set that no outstanding report covers: a report's
// confirmation clears only its own, so a later loss of the same set stands beside it.
func (e *KnownExpiry) Lose(next ExpiryCandidate) {
	for i, held := range e.Lost {
		if e.Report != nil && slices.Contains(e.Report.Losses, held.Key()) {
			continue
		}
		if held.StreamID == next.StreamID && held.AccessFacts.Equal(next.AccessFacts) {
			if next.Sequence < held.Sequence {
				e.Lost[i] = next
			}
			return
		}
	}
	e.Lost = append(e.Lost, next)
}

func (e *KnownExpiry) Confirm(key ExpiryKey) {
	if e.Report == nil || e.Report.Key != key {
		return
	}
	e.Lost = slices.DeleteFunc(e.Lost, func(c ExpiryCandidate) bool { return slices.Contains(e.Report.Losses, c.Key()) })
	e.Notices = slices.DeleteFunc(e.Notices, func(n ExpiryKey) bool { return slices.Contains(e.Report.Notices, n) })
	for _, n := range e.Report.Notices {
		e.keepConfirmed(n)
	}
	e.Report = nil
}

func (e *KnownExpiry) KeepSettled(next ExpirySettled) {
	if next.Sequence < next.FirstSequence {
		return
	}
	kept := make([]ExpirySettled, 0, len(e.Settled)+1)
	for _, held := range e.Settled {
		if held.StreamID == next.StreamID && next.FirstSequence <= held.Sequence+1 && held.FirstSequence <= next.Sequence+1 {
			next.FirstSequence = min(next.FirstSequence, held.FirstSequence)
			next.Sequence = max(next.Sequence, held.Sequence)
			continue
		}
		kept = append(kept, held)
	}
	e.Settled = append(kept, next)
}

func (k *KnownSession) keepExpiry(held KnownSession, registration, damaged bool, damagedRevision uint64) {
	requested := k.Expiry
	k.Expiry = held.Expiry
	if registration && requested != nil {
		next := KnownExpiry{StreamID: requested.StreamID, RegisteredAfter: requested.RegisteredAfter}
		known := held.SessionID != ""
		if known || damaged {
			next.RegisteredAfter = 0
		}
		if held.Expiry != nil {
			next = *held.Expiry
			next.Follows = slices.Clone(next.Follows)
			next.Notices = slices.Clone(next.Notices)
			if next.StreamID != requested.StreamID {
				next.StreamID, next.RegisteredAfter, next.Follows = requested.StreamID, 0, nil
			}
			if damaged {
				next.RegisteredAfter = 0
			}
		}
		next.ConfirmsGap = requested.ConfirmsGap
		if !damaged {
			for _, topic := range k.Topics {
				if known && !slices.Contains(held.Topics, topic) {
					next.Follows = slices.DeleteFunc(next.Follows, func(f ExpiryFollow) bool { return f.Topic == topic })
					next.Follows = append(next.Follows, ExpiryFollow{Topic: topic, AfterSequence: requested.RegisteredAfter})
				}
			}
		}
		if damaged && damagedRevision > 0 {
			next.Notice(ExpiryKey{StreamID: DamagedRecordStream, Sequence: damagedRevision})
		}
		k.Expiry = &next
	} else if damaged && damagedRevision > 0 {
		var next KnownExpiry
		if held.Expiry != nil {
			next = *held.Expiry
			next.Follows = slices.Clone(next.Follows)
			next.Notices = slices.Clone(next.Notices)
		}
		next.RegisteredAfter = 0
		next.Notice(ExpiryKey{StreamID: DamagedRecordStream, Sequence: damagedRevision})
		k.Expiry = &next
	}
	if k.Expiry == nil || !slices.ContainsFunc(k.Expiry.Follows, func(f ExpiryFollow) bool { return !slices.Contains(k.Topics, f.Topic) }) {
		return
	}
	next := *k.Expiry
	next.Follows = slices.DeleteFunc(slices.Clone(next.Follows), func(f ExpiryFollow) bool { return !slices.Contains(k.Topics, f.Topic) })
	k.Expiry = &next
}

const knownExpiryWriteKey = "expiry_write"

type knownExpiryWrite struct {
	Origin   uint64 `json:"origin"`
	Previous uint64 `json:"previous"`
}

type knownPrior struct {
	record          KnownSession
	unknown         map[string]json.RawMessage
	layout          kvchunk.Layout
	revision        uint64
	origin          uint64
	damaged         bool
	damagedRevision uint64
}

func headRecord(sessionID string, stored bus.LeaderEntry) KnownSession {
	var record KnownSession
	if stored.Kind != bus.LeaderPut || json.Unmarshal(stored.Value, &record) != nil {
		return KnownSession{}
	}
	record.SessionID = sessionID
	return record
}

func sameKnownSource(before, after []byte) bool {
	var read, written map[string]json.RawMessage
	if json.Unmarshal(before, &read) != nil || json.Unmarshal(after, &written) != nil {
		return false
	}
	delete(read, "expiry")
	delete(read, knownExpiryWriteKey)
	delete(written, "expiry")
	delete(written, knownExpiryWriteKey)
	return maps.EqualFunc(read, written, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
}

func (s *KnownSessions) priorOf(ctx context.Context, kv bus.KeyValue, sessionID string, stored bus.LeaderEntry) (knownPrior, error) {
	if stored.Kind != bus.LeaderPut {
		return knownPrior{revision: stored.Revision, origin: stored.Revision}, nil
	}
	value, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, stored.Value, stored.Revision)
	if err != nil {
		return knownPrior{}, err
	}
	prior := knownPrior{layout: layout, revision: revision, origin: revision}
	if prior.unknown, err = store.DecodeKeeping(value, &prior.record, knownSessionKeys); err != nil {
		return knownPrior{}, fmt.Errorf("%w: decode the known-session record of %s: %w", kvchunk.ErrDamaged, sessionID, err)
	}
	prior.record.SessionID = sessionID
	var written knownExpiryWrite
	if revision == stored.Revision && json.Unmarshal(prior.unknown[knownExpiryWriteKey], &written) == nil &&
		written.Origin != 0 && written.Origin <= written.Previous && written.Previous < revision {
		if previous, err := strconv.ParseUint(stored.Header.Get(nats.ExpectedLastSubjSeqHdr), 10, 64); err == nil && previous == written.Previous {
			prior.origin = written.Origin
		}
	}
	return prior, nil
}

// UpdateExpiry runs change on the record the bucket's leader holds and writes what it changed, and
// runs it again on the newer record where another write landed first. A session with no record is
// left without one.
func (s *KnownSessions) UpdateExpiry(ctx context.Context, sessionID string, change func(record *KnownSession) error) error {
	if s == nil || !s.Opened() {
		return ErrKnownSessionsUnavailable
	}
	for range knownKeepAttempts {
		watcher := s.watch()
		if watcher == nil {
			return ErrKnownSessionsUnavailable
		}
		kv, epoch := watcher.Handle()
		stored, err := kv.ReadFromLeader(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("session: read the known-session record of %s: %w", sessionID, err)
		}
		if stored.Kind != bus.LeaderPut {
			return nil
		}
		prior, err := s.priorOf(ctx, kv, sessionID, stored)
		if err != nil {
			return fmt.Errorf("session: read the known-session record of %s: %w", sessionID, err)
		}
		if prior.revision != stored.Revision {
			continue
		}
		if prior.record.LastSeen < s.cutoff() {
			return nil
		}
		before, err := store.EncodeKeeping(prior.record, prior.unknown)
		if err != nil {
			return err
		}
		next := prior.record
		if err := change(&next); err != nil {
			return err
		}
		value, err := store.EncodeKeeping(next, prior.unknown)
		if err != nil {
			return err
		}
		if bytes.Equal(value, before) {
			return nil
		}
		if sameKnownSource(before, value) {
			marker, err := json.Marshal(knownExpiryWrite{Origin: prior.origin, Previous: prior.revision})
			if err != nil {
				return err
			}
			if prior.unknown == nil {
				prior.unknown = make(map[string]json.RawMessage)
			}
			prior.unknown[knownExpiryWriteKey] = marker
		} else {
			delete(prior.unknown, knownExpiryWriteKey)
		}
		value, err = store.EncodeKeeping(next, prior.unknown)
		if err != nil {
			return err
		}
		written, err := s.writeRecord(ctx, watcher, kv, epoch, sessionID, next, value, prior.unknown, prior.layout,
			func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
				return kv.UpdateWithin(ctx, sessionID, value, prior.revision)
			}, nil)
		if err != nil {
			return err
		}
		if written.Stored {
			return nil
		}
	}
	return fmt.Errorf("session: record the expired mail of %s: %w", sessionID, ErrRecordWrittenSince)
}

func (s *KnownSessions) OwedSessions() []string {
	cutoff := s.cutoff()
	s.mu.RLock()
	defer s.mu.RUnlock()
	var owed []string
	for sessionID, row := range s.records.All() {
		if row.LastSeen >= cutoff && row.extra != nil && row.extra.expiry != nil && (len(row.extra.expiry.Owed) > 0 || len(row.extra.expiry.Refill) > 0) {
			owed = append(owed, sessionID)
		}
	}
	return owed
}

func (s *KnownSessions) CachedExpiryWalk() (ExpiryWalk, bool) {
	if s == nil || !s.Opened() {
		return ExpiryWalk{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.expiryWalk.Get(ExpiryWalkKey)
}

func (s *KnownSessions) ReadExpiryWalk(ctx context.Context) (walk ExpiryWalk, revision uint64, found bool, err error) {
	if s == nil || !s.Opened() {
		return ExpiryWalk{}, 0, false, ErrKnownSessionsUnavailable
	}
	kv, _ := s.watch().Handle()
	stored, err := kv.ReadFromLeader(ctx, ExpiryWalkKey)
	if err != nil {
		return ExpiryWalk{}, 0, false, fmt.Errorf("session: read the expiry walk's place: %w", err)
	}
	if stored.Kind != bus.LeaderPut {
		return ExpiryWalk{}, stored.Revision, false, nil
	}
	if err := json.Unmarshal(stored.Value, &walk); err != nil {
		return ExpiryWalk{}, 0, false, fmt.Errorf("session: decode the expiry walk's place: %w", err)
	}
	if walk.StreamID == "" {
		return ExpiryWalk{}, 0, false, errors.New("session: the expiry walk's place names no stream")
	}
	return walk, stored.Revision, true, nil
}

// WriteExpiryWalk stores walk over revision. It reports stored false where another listener moved
// the place first.
func (s *KnownSessions) WriteExpiryWalk(ctx context.Context, walk ExpiryWalk, revision uint64) (written uint64, stored bool, err error) {
	if s == nil || !s.Opened() {
		return 0, false, ErrKnownSessionsUnavailable
	}
	value, err := json.Marshal(walk)
	if err != nil {
		return 0, false, err
	}
	watcher := s.watch()
	kv, epoch := watcher.Handle()
	written, err = kv.UpdateWithin(ctx, ExpiryWalkKey, value, revision)
	if bus.IsCASConflict(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("session: write the expiry walk's place: %w", err)
	}
	s.mu.Lock()
	s.expiryWalk.Put(watcher, epoch, ExpiryWalkKey, walk, written)
	s.mu.Unlock()
	return written, true, nil
}

func decodeExpiryWalk(entry kvwatch.Entry) (ExpiryWalk, bool, error) {
	var walk ExpiryWalk
	if err := json.Unmarshal(entry.Value, &walk); err != nil {
		return ExpiryWalk{}, false, err
	}
	return walk, true, nil
}
