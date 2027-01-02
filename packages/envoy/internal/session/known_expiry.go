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
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ExpiryWalkKey holds the stream walk's place. A session id has no dot, so it names no session.
const ExpiryWalkKey = "expiry.walk"

type ExpiryKey struct {
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
}

// ExpirySettled is a consumer's floor with the stream's first sequence at the floor's read. The
// messages below FirstSequence were gone already, so the floor says nothing of them. Before a
// consumer's delete, the listener saves its floor; the saved floor covers no mail before the first
// message that the position proves (ExpiryProof.From), or before the consumer's start where the
// position proves nothing, so a consumer that was made again settles no mail from before it (the
// listener's sessionRelays.judgeStop).
type ExpirySettled struct {
	StreamID      string `json:"stream_id"`
	FirstSequence uint64 `json:"first_sequence"`
	Sequence      uint64 `json:"sequence"`
}

type ExpiryFollow struct {
	Topic         string `json:"topic"`
	AfterSequence uint64 `json:"after_sequence"`
}

// ExpiryAccessRule is one check the edge's frame rule makes of a message: a project or
// repository the session must hold, projects of which it must hold one (Login), or a reason no
// session may read it. A rule with Login has a Reason and no Project, so a reader that does not
// know Login takes it for one that no session may pass.
type ExpiryAccessRule struct {
	Project        string            `json:"project,omitempty"`
	Repository     string            `json:"repository,omitempty"`
	ReadRepository bool              `json:"read_repository,omitempty"`
	Login          native.LoginEntry `json:"login,omitempty"`
	Reason         string            `json:"reason,omitempty"`
}

// ExpiryAccessFacts is what the frame rules read of a message itself. It holds no decision, since a
// session's access can change between the walk and its return, and no content of the message. Asks is
// nil where the build that wrote the facts recorded none, so a reader of them cannot know what the
// message asks. With PrivateRecord the first of Projects is the project of the message's private name, so
// the list must keep its order. With PrivateRecord and no Projects nobody gets the message, for the reason
// in Unread. Login is what the message asks of the session's login, and facts without it ask nothing.
type ExpiryAccessFacts struct {
	Projects         []string           `json:"projects,omitempty"`
	Unread           string             `json:"unread,omitempty"`
	Login            native.LoginEntry  `json:"login,omitempty"`
	EdgeRules        []ExpiryAccessRule `json:"edge_rules,omitempty"`
	Referenced       []string           `json:"referenced,omitempty"`
	ReferencesUnread string             `json:"references_unread,omitempty"`
	OriginFamily     string             `json:"origin_family,omitempty"`
	PrivateRecord    bool               `json:"private_record,omitempty"`
	Asks             *ExpiryAsks        `json:"asks,omitempty"`
}

// ExpiryAsks is what a Dispatch event asks of its reader beside the projects it is of and refers to. Unplaced says that
// it names another session, or an item whose project it does not tell, and Quote that such an item is a quote. Results are the projects that its results were
// recorded in, and Undelivered those of the event that reached no session, or that the role's name gives in an event of what became of
// a delivery to a role. Neither names the event's own project, and
// "" stands for one that the event does not tell. ResultsUnread is why the event cannot be shown without one of its
// results, so that only a reader from whom one is hidden does not get it.
type ExpiryAsks struct {
	Unplaced      bool     `json:"unplaced,omitempty"`
	Quote         bool     `json:"quote,omitempty"`
	Results       []string `json:"results,omitempty"`
	ResultsUnread string   `json:"results_unread,omitempty"`
	Undelivered   []string `json:"undelivered,omitempty"`
}

func (f ExpiryAccessFacts) Equal(other ExpiryAccessFacts) bool {
	return slices.Equal(f.Projects, other.Projects) && f.Unread == other.Unread && f.PrivateRecord == other.PrivateRecord &&
		f.Login == other.Login && slices.Equal(f.EdgeRules, other.EdgeRules) &&
		slices.Equal(f.Referenced, other.Referenced) && f.ReferencesUnread == other.ReferencesUnread &&
		f.OriginFamily == other.OriginFamily &&
		f.Asks.equal(other.Asks)
}

func (a *ExpiryAsks) equal(other *ExpiryAsks) bool {
	if a == nil || other == nil {
		return a == other
	}
	return a.Unplaced == other.Unplaced && a.Quote == other.Quote && slices.Equal(a.Results, other.Results) && a.ResultsUnread == other.ResultsUnread &&
		slices.Equal(a.Undelivered, other.Undelivered)
}

// ExpiryCandidate is a message whose loss the session is told of. Shown is the delivery at which a relay was about to
// show the session a message that can have been handed out before. Such a message stands for itself alone. Behind are
// later messages of the same access facts that are owed too, in the stream's order. Noted says that the record names
// each such message that the expiry walk has passed since. Where it is not set, more can wait behind the last. Through is
// for a loss, and only within the write that finds it: the last message that it stands for, and 0 where it can stand for
// one that the record does not name.
type ExpiryCandidate struct {
	StreamID    string            `json:"stream_id"`
	Sequence    uint64            `json:"sequence"`
	StoredAt    int64             `json:"stored_at,omitempty"`
	DueAt       int64             `json:"due_at,omitempty"`
	AccessFacts ExpiryAccessFacts `json:"access_facts"`
	Shown       *ExpiryDelivery   `json:"shown,omitempty"`
	Noted       bool              `json:"noted,omitempty"`
	Behind      []ExpiryBehind    `json:"behind,omitempty"`
	Through     uint64            `json:"-"`
}

// ExpiryBehind is a message that is owed behind another one of its access facts.
type ExpiryBehind struct {
	Sequence uint64 `json:"sequence"`
	StoredAt int64  `json:"stored_at,omitempty"`
}

func (c ExpiryCandidate) Key() ExpiryKey {
	return ExpiryKey{StreamID: c.StreamID, Sequence: c.Sequence}
}

// ShownAfter reports whether a relay has marked the message as shown again after delivery.
func (c ExpiryCandidate) ShownAfter(delivery ExpiryDelivery) bool {
	return c.Shown != nil && c.Shown.after(delivery)
}

// ExpiryDelivery is one delivery of a message by a session's consumer. Created is when the consumer was made, since one
// that is made again counts its deliveries from 1 again.
type ExpiryDelivery struct {
	Created time.Time `json:"created"`
	Number  uint64    `json:"number"`
}

func (d ExpiryDelivery) after(other ExpiryDelivery) bool {
	if !d.Created.Equal(other.Created) {
		return d.Created.After(other.Created)
	}
	return d.Number > other.Number
}

// DamagedRecordStream is the key stream of the one notice owed when a write replaces a record it
// could not read, so it never collides with a notification stream's sequence or position.
const DamagedRecordStream = "damaged"

const (
	frontKeyPrefix = "front:"
	afterKeyPrefix = "after:"
)

// FrontKeyStream is the key stream of a gap that the front of the stream at streamID tells. A host shows nothing for a
// key it has confirmed, and the last message before the front can itself be a loss, so the two never share a key.
func FrontKeyStream(streamID string) string { return frontKeyPrefix + streamID }

// StartKey is the key of the gap that a start after a loss tells where the session confirmed the stream's front, or a
// later one, before: a client shows nothing for a key that it confirmed. made is when the start's consumer was made, and
// the key's sequence is that time in microseconds, which a client reads exactly as a JavaScript number. The key names no
// front, so its confirmation moves no position. A made that is not known has no key.
func StartKey(streamID string, made time.Time) *ExpiryKey {
	at := made.UnixMicro()
	if at <= 0 {
		return nil
	}
	return &ExpiryKey{StreamID: startKeyStream(streamID), Sequence: uint64(at)}
}

func startKeyStream(streamID string) string { return frontKeyPrefix + "start:" + streamID }

// AfterKeyStream is the key stream of a possible loss, which no message names: what followed an open set's place can
// have left the stream before it was handed out. Under the stream's own identity it could share a key with a message
// of a set that the session may not read.
func AfterKeyStream(streamID string) string { return afterKeyPrefix + streamID }

// ExpiryOpenSet is a set of access facts of which old mail can still wait that the record does not name. Sequence is
// its place: the session has answered each message of the set through it, or the record names that message, or a loss
// is recorded that stands for it. No message after the place was stored before StoredAt.
type ExpiryOpenSet struct {
	StreamID    string            `json:"stream_id"`
	Sequence    uint64            `json:"sequence"`
	StoredAt    int64             `json:"stored_at,omitempty"`
	AccessFacts ExpiryAccessFacts `json:"access_facts"`
}

// ExpiryReport is a notice the session has not confirmed, and exactly what its confirmation clears.
type ExpiryReport struct {
	Key     ExpiryKey   `json:"key"`
	Losses  []ExpiryKey `json:"losses,omitempty"`
	Notices []ExpiryKey `json:"notices,omitempty"`
}

// FirstMessage is the lowest number of a lost message that the report names, and 0 where it knows of a loss only from
// the front that moved.
func (r ExpiryReport) FirstMessage() (first uint64) {
	for _, lost := range r.Losses {
		if !strings.HasPrefix(lost.StreamID, afterKeyPrefix) && (first == 0 || lost.Sequence < first) {
			first = lost.Sequence
		}
	}
	return first
}

// ExpiryReportKey is the key of a report that is written over the record at revision. One write lands there, so no
// other report of the session has it.
func ExpiryReportKey(revision uint64) ExpiryKey {
	return ExpiryKey{StreamID: "report", Sequence: revision}
}

// KnownExpiry is what a session's record holds of its mail near its end. Owed and Lost hold one message for each set of
// access facts, and Open the sets of which more can wait. Owed also holds each message that has a mark (Shown), of any
// age. Settled are saved positions, which settle the messages they span. Confirmed is, for each key stream, the last
// confirmed notice that no message stood behind. One of the stream's front counts as the session's position against the
// stream's first sequence, and settles nothing. Notices are those still to be confirmed. ToldUnder is the consumer that
// the session had when it was last told of a new notice, by the time at which that consumer was made. A notice that
// leaves out mail which the session may not read does not set it. Told says that the session was told of a loss and has
// answered no message since, and Stopped that it has stopped since its last notice and its last answer. Judged is the
// last sequence that had left the stream when a loss was last recorded: each loss through it is on the record, so a
// message of it that a server hands out all the same is not lost again. Confirming and Returning are only for a
// registration's request: the notice that it confirms, and that the session is back after a stop.
type KnownExpiry struct {
	StreamID        string            `json:"stream_id"`
	RegisteredAfter uint64            `json:"registered_after,omitempty"`
	Follows         []ExpiryFollow    `json:"follows,omitempty"`
	Owed            []ExpiryCandidate `json:"owed,omitempty"`
	Lost            []ExpiryCandidate `json:"lost,omitempty"`
	Open            []ExpiryOpenSet   `json:"open,omitempty"`
	Settled         []ExpirySettled   `json:"settled,omitempty"`
	Confirmed       []ExpiryKey       `json:"confirmed,omitempty"`
	Notices         []ExpiryKey       `json:"notices,omitempty"`
	Reports         []ExpiryReport    `json:"reports,omitempty"`
	Told            bool              `json:"told,omitempty"`
	ToldUnder       time.Time         `json:"told_under,omitzero"`
	Stopped         bool              `json:"stopped,omitempty"`
	Judged          ExpiryKey         `json:"judged,omitzero"`
	Confirming      *ExpiryKey        `json:"-"`
	Returning       bool              `json:"-"`
}

// KnownReturn is what the listener has done for a session in the stay with the number Stay, which the session has come
// back to from the new path. Ready says that the session's project was told that its deliveries reach it again. Letter
// names the one letter to the session about what may be missing, with LostSince and WentToSince, the two times by which
// a later letter is another one, and Told says that it was sent or that there is nothing to tell. A letter's identity
// and its two times stand here before it is first sent, so that each listener which sends it sends the same one. It is
// no part of KnownExpiry, since an earlier build drops what it does not know there and keeps what it does not know
// beside it.
type KnownReturn struct {
	Stay        uint64              `json:"stay"`
	Ready       bool                `json:"ready,omitempty"`
	Told        bool                `json:"told,omitempty"`
	LostSince   time.Time           `json:"lost_since,omitzero"`
	WentToSince time.Time           `json:"went_to_since,omitzero"`
	Letter      *bus.NoticeIdentity `json:"letter,omitempty"`
}

// ExpiryWalk is how far the expiry walk has read a stream: it has accounted for each sequence from KnownFrom through
// Through. A session whose position is before KnownFrom can have lost mail that no record names. PassedAt is when the
// last message that the walk passed was stored. EarlyDrop says that a setting of the stream could remove messages
// before their age when the walk last read it. NotedFrom is the first sequence from which each walker has noted what it
// passed behind an owed message (ExpiryCandidate.Noted). A listener that does not know the field writes none.
type ExpiryWalk struct {
	StreamID         string `json:"stream_id"`
	KnownFrom        uint64 `json:"known_from"`
	KnownFromMovedAt int64  `json:"known_from_moved_at,omitempty"`
	Through          uint64 `json:"through"`
	PassedAt         int64  `json:"passed_at,omitempty"`
	StoredAt         int64  `json:"stored_at"`
	EarlyDrop        bool   `json:"early_drop,omitempty"`
	NotedFrom        uint64 `json:"noted_from,omitempty"`
}

func (e *KnownExpiry) replacedUnread(revision uint64) *KnownExpiry {
	var next KnownExpiry
	if e != nil {
		next = *e
		next.Notices = slices.Clone(next.Notices)
	}
	next.RegisteredAfter = 0
	next.Notice(ExpiryKey{StreamID: DamagedRecordStream, Sequence: revision})
	return &next
}

func (k *KnownSession) takeStartsBack(before KnownSession, topics []string) {
	if k.Expiry == nil || before.Expiry == nil || k.Expiry.StreamID != before.Expiry.StreamID || k.Returned.stay() != before.Returned.stay() {
		return
	}
	next := *k.Expiry
	next.Follows = slices.Clone(next.Follows)
	for _, follow := range before.Expiry.Follows {
		if slices.Contains(topics, follow.Topic) && !slices.ContainsFunc(next.Follows, func(held ExpiryFollow) bool { return held.Topic == follow.Topic }) {
			next.Follows = append(next.Follows, follow)
		}
	}
	k.Expiry = &next
}

func (r *KnownReturn) stay() uint64 {
	if r == nil {
		return 0
	}
	return r.Stay
}

func (k *KnownSession) keepExpiry(held KnownSession, registration bool, damagedRevision uint64, unreadTopics bool) {
	requested := k.Expiry
	k.Expiry, k.Returned = held.Expiry, held.Returned
	if registration && requested != nil {
		next := KnownExpiry{StreamID: requested.StreamID, RegisteredAfter: requested.RegisteredAfter}
		known := held.SessionID != ""
		if known {
			next.RegisteredAfter = 0
		}
		if held.Expiry != nil {
			next = *held.Expiry
			next.Follows = slices.Clone(next.Follows)
			if next.StreamID != requested.StreamID {
				next.StreamID, next.RegisteredAfter, next.Follows = requested.StreamID, 0, nil
			}
		}
		if !unreadTopics {
			for _, topic := range k.Topics {
				if known && !slices.Contains(held.Topics, topic) {
					next.Follows = slices.DeleteFunc(next.Follows, func(f ExpiryFollow) bool { return f.Topic == topic })
					next.Follows = append(next.Follows, ExpiryFollow{Topic: topic, AfterSequence: requested.RegisteredAfter})
				}
			}
		}
		if requested.Confirming != nil || requested.Returning || len(requested.Notices) > 0 {
			next.Lost = slices.Clone(next.Lost)
			next.Notices = slices.Clone(next.Notices)
			next.Reports = slices.Clone(next.Reports)
			next.Confirmed = slices.Clone(next.Confirmed)
			if requested.Confirming != nil {
				next.Confirm(*requested.Confirming)
			}
			for _, notice := range requested.Notices {
				next.Notice(notice)
			}
			if requested.Returning {
				next.Stop()
			}
		}
		k.Expiry = &next
	}
	if damagedRevision > 0 {
		k.Expiry = k.Expiry.replacedUnread(damagedRevision)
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
	Over     uint64 `json:"over,omitempty"`
	Previous uint64 `json:"previous"`
}

func sameKnownSource(before, after []byte) bool {
	var read, written map[string]json.RawMessage
	if json.Unmarshal(before, &read) != nil || json.Unmarshal(after, &written) != nil {
		return false
	}
	delete(read, "expiry")
	delete(read, "returned")
	delete(read, knownExpiryWriteKey)
	delete(written, "expiry")
	delete(written, "returned")
	delete(written, knownExpiryWriteKey)
	return maps.EqualFunc(read, written, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
}

func knownSourceOrigin(stored bus.LeaderEntry, unknown map[string]json.RawMessage, revision uint64) (origin, over uint64) {
	if revision != stored.Revision {
		return 0, 0
	}
	previous, err := strconv.ParseUint(stored.Header.Get(nats.ExpectedLastSubjSeqHdr), 10, 64)
	if err != nil {
		return revision, 0
	}
	var written knownExpiryWrite
	if json.Unmarshal(unknown[knownExpiryWriteKey], &written) == nil &&
		written.Origin != 0 && written.Origin <= written.Previous && written.Previous < revision && previous == written.Previous {
		return written.Origin, written.Over
	}
	return revision, previous
}

func (s *KnownSessions) priorOf(ctx context.Context, kv bus.KeyValue, sessionID string, stored bus.LeaderEntry) (knownHeld, error) {
	held, err := readStored(ctx, knownHeld{kv: kv}, sessionID, stored)
	if errors.Is(err, errKnownUndecodable) {
		return knownHeld{}, fmt.Errorf("%w: the known-session record of %s: %w", kvchunk.ErrDamaged, sessionID, err)
	}
	held.record.SessionID = sessionID
	return held, err
}

// ReadWhole is the record that the bucket's leader holds, read from all of its chunks. Where the leader holds none, it is
// one with the session's id alone. The listener's own copy can be behind what another listener has just written: the
// expiry walk's facts, and a consumer that starts after a message which the copy does not name yet never sends it. The
// error is ErrKnownSessionsUnavailable where the store is not open or the bucket is gone, and wraps kvchunk.ErrDamaged
// where the record cannot be read whole. Any other error leaves it unknown what the record holds.
func (s *KnownSessions) ReadWhole(ctx context.Context, sessionID string) (KnownSession, error) {
	watcher := s.watch()
	if watcher == nil {
		return KnownSession{}, ErrKnownSessionsUnavailable
	}
	kv, _ := watcher.Handle()
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		if knownBucketGone(ctx, kv) {
			return KnownSession{}, ErrKnownSessionsUnavailable
		}
		return KnownSession{}, fmt.Errorf("session: read the known-session record of %s: %w", sessionID, err)
	}
	prior, err := s.priorOf(ctx, kv, sessionID, stored)
	if err != nil {
		return KnownSession{}, fmt.Errorf("session: read the known-session record of %s: %w", sessionID, err)
	}
	return prior.record, nil
}

// UpdateExpiry runs change on the record the bucket's leader holds and writes what it changed over
// the revision that change is given. It runs change again on the newer record where another write
// landed first. A session with no record is left without one. The listener's copy then holds the
// record as it was read or written, also where nothing changed.
func (s *KnownSessions) UpdateExpiry(ctx context.Context, sessionID string, change func(record *KnownSession, revision uint64) error) error {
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
		if err := change(&next, prior.revision); err != nil {
			return err
		}
		value, err := store.EncodeKeeping(next, prior.unknown)
		if err != nil {
			return err
		}
		if bytes.Equal(value, before) {
			s.mu.Lock()
			if s.records.Put(watcher, epoch, sessionID, newKnownRow(prior.record, prior.layout), prior.revision) == kvwatch.Applied {
				s.keepUnknown(sessionID, prior.unknown)
			}
			s.mu.Unlock()
			return nil
		}
		if sameKnownSource(before, value) {
			marker, err := json.Marshal(knownExpiryWrite{Origin: prior.origin, Over: prior.over, Previous: prior.revision})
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

// UnsettledSessions lists the sessions whose record a later look at the stream or at their consumer can change.
func (s *KnownSessions) UnsettledSessions() []string {
	cutoff := s.cutoff()
	s.mu.RLock()
	defer s.mu.RUnlock()
	var unsettled []string
	for sessionID, row := range s.records.All() {
		if row.LastSeen >= cutoff && row.extra != nil && row.extra.expiry.Unsettled() {
			unsettled = append(unsettled, sessionID)
		}
	}
	return unsettled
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
// the place first. ReadExpiryWalk finds no place, at revision 0, also where the bucket's leader holds
// one that it cannot read: a write at 0 is then an error, and that place stays.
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
	if revision == 0 {
		written, err = createIfAbsent(ctx, s.subjectGuard(kv), kv, ExpiryWalkKey, knownExpiryWalkWriter, value)
	} else {
		written, err = kv.UpdateWithin(ctx, ExpiryWalkKey, value, revision)
	}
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

func (s *KnownSessions) Observe(ctx context.Context, bound time.Duration) (kvwatch.Observation, error) {
	return s.watch().Observe(ctx, bound)
}
