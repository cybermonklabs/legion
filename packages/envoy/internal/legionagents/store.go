package legionagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
)

const ReadTimeout = 2 * time.Second

const openTimeout = 10 * time.Second

type Store struct {
	kvMu          sync.RWMutex
	kv            bus.KeyValue
	now           func() time.Time
	log           *slog.Logger
	scanClock     clock.Clock
	readWait      time.Duration
	unreadable    *metrics.Counter
	guardRequests guardRequests
}

type Option func(*options)

type options struct {
	replicas      int
	now           func() time.Time
	log           *slog.Logger
	scanClock     clock.Clock
	readWait      time.Duration
	openWait      time.Duration
	unreadable    *metrics.Counter
	guardRequests guardRequests
}

func WithReplicas(n int) Option {
	return func(o *options) { o.replicas = n }
}

func WithClock(now func() time.Time) Option {
	return func(o *options) { o.now = now }
}

func WithLogger(log *slog.Logger) Option {
	return func(o *options) { o.log = log }
}

func WithScanClock(c clock.Clock) Option {
	return func(o *options) { o.scanClock = c }
}

func WithReadWait(d time.Duration) Option {
	return func(o *options) { o.readWait = d }
}

func WithOpenWait(d time.Duration) Option {
	return func(o *options) { o.openWait = d }
}

// WithUnreadableSubjects names the process's envoy_unreadable_subject_total counter
// (bus.RegisterUnreadableSubjects), which an agent's first write counts on through its guard
// (bus.CreateIfAbsent), under the writer legion_agent. A process that opens the store names that
// series (UnreadableSeries) when it registers the counter, so it reads 0 from the process's start;
// Open exports it at 0 too. A store opened without it counts nothing.
func WithUnreadableSubjects(counter *metrics.Counter) Option {
	return func(o *options) { o.unreadable = counter }
}

func Open(ctx context.Context, conn *nats.Conn, opts ...Option) (*Store, error) {
	o := options{replicas: 1, now: time.Now, log: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}
	if o.readWait <= 0 {
		o.readWait = ReadTimeout
	}
	if o.openWait <= 0 {
		o.openWait = openTimeout
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(o.openWait))
	if err != nil {
		return nil, fmt.Errorf("open legion agent registry JetStream: %w", err)
	}
	if _, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket:   bus.LegionAgentBucket,
		History:  1,
		Replicas: o.replicas,
		Storage:  nats.FileStorage,
	}); err != nil {
		return nil, fmt.Errorf("open legion agent KV bucket: %w", err)
	}
	kv, err := openHandle(ctx, conn, o.readWait)
	if err != nil {
		return nil, err
	}
	s := &Store{kv: kv, now: o.now, log: o.log, scanClock: o.scanClock, readWait: o.readWait, unreadable: o.unreadable, guardRequests: o.guardRequests}
	s.subjectGuard(kv).RegisterUnreadableSeries(UnreadableSeries()...)
	return s, nil
}

func openHandle(ctx context.Context, conn *nats.Conn, wait time.Duration) (bus.KeyValue, error) {
	js, err := bus.JetStreamOn(conn, nats.MaxWait(wait))
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open legion agent registry JetStream: %w", err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, bus.LegionAgentBucket)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open legion agent KV bucket: %w", err)
	}
	return kv, nil
}

func (s *Store) Reopen(ctx context.Context, conn *nats.Conn) error {
	kv, err := openHandle(ctx, conn, s.readWait)
	if err != nil {
		return err
	}
	s.kvMu.Lock()
	s.kv = kv
	s.kvMu.Unlock()
	return nil
}

func (s *Store) bucket() bus.KeyValue {
	s.kvMu.RLock()
	defer s.kvMu.RUnlock()
	return s.kv
}

func sessionKey(id string) string { return "session." + id }

func issuePrefix(issue string) string { return "issue." + issue + "." }

func rolePrefix(token string) string { return "role." + token + "." }

// Entry reads the entry of one session and no other record.
func (s *Store) Entry(ctx context.Context, sessionID string) (Entry, error) {
	if err := ValidateSessionID(sessionID); err != nil {
		return Entry{}, err
	}
	entry, _, err := s.read(ctx, sessionID)
	if err != nil {
		return Entry{}, err
	}
	if entry.SessionID != sessionID {
		s.log.Warn("legion agent registry passed over an entry that names another key than the one it is stored under",
			slog.String("key", sessionKey(sessionID)), slog.String("session_id", entry.SessionID))
		return Entry{}, fmt.Errorf("%w %s", ErrNotFound, sessionID)
	}
	return entry, nil
}

// WithReplacement lists the agents of entry's role to name the one that took over from it. Beside a
// MalformedEntriesError it answers from the entries that decode, as ByRoleToken and ByIssue do. An entry
// whose issue is not that of its role token is no agent of the role, and none took over from it.
func (s *Store) WithReplacement(ctx context.Context, entry Entry) (Agent, error) {
	if !ofRole(entry.RoleToken)(entry) {
		return Agent{LegionAgentEntry: entry}, nil
	}
	siblings, err := s.list(ctx, rolePrefix(entry.RoleToken), ofRole(entry.RoleToken))
	siblings = slices.DeleteFunc(siblings, func(sibling Entry) bool { return sibling.SessionID == entry.SessionID })
	agents := succession(append(siblings, entry))
	return agents[slices.IndexFunc(agents, func(agent Agent) bool { return agent.SessionID == entry.SessionID })], err
}

func (s *Store) ByRoleToken(ctx context.Context, token string) ([]Agent, error) {
	if err := ValidateRoleToken(token); err != nil {
		return nil, err
	}
	entries, err := s.list(ctx, rolePrefix(token), ofRole(token))
	return succession(entries), err
}

func ofRole(token string) func(Entry) bool {
	_, issue := RoleTokenParts(token)
	return func(entry Entry) bool { return entry.RoleToken == token && entry.Issue == issue }
}

func (s *Store) ByIssue(ctx context.Context, issue string) ([]Agent, error) {
	if err := ValidateIssue(issue); err != nil {
		return nil, err
	}
	entries, err := s.list(ctx, issuePrefix(issue), func(entry Entry) bool { return entry.Issue == issue })
	return issueOrder(entries), err
}

func (s *Store) read(ctx context.Context, sessionID string) (Entry, uint64, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	found, err := s.bucket().GetWithin(callCtx, sessionKey(sessionID))
	eventline.APIError("Store.read", "DIRECT.GET", err)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return Entry{}, 0, fmt.Errorf("%w %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return Entry{}, 0, fmt.Errorf("read legion agent %s: %w", sessionID, err)
	}
	entry, err := DecodeEntry(sessionID, found.Value())
	if err != nil {
		return Entry{}, 0, err
	}
	return entry, found.Revision(), nil
}

// DecodeEntry reads the value under the key of sessionID, for a caller that reads the registry without a Store.
// Whether the entry names sessionID is for the caller to compare.
func DecodeEntry(sessionID string, value []byte) (Entry, error) {
	var entry Entry
	if err := json.Unmarshal(value, &entry); err != nil {
		return Entry{}, fmt.Errorf("%w: legion agent %s: %w", ErrMalformedRecord, sessionID, err)
	}
	return entry, nil
}

func (s *Store) list(ctx context.Context, prefix string, of func(Entry) bool) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var entries []Entry
	var malformed MalformedEntriesError
	_, err := kvwatch.ScanExistingKeysOn(ctx, s.bucket(), prefix+"*", "list legion agents under "+prefix, ReadTimeout, s.scanClock, s.log, func(found kvwatch.Entry) error {
		var entry Entry
		if err := json.Unmarshal(found.Value, &entry); err != nil {
			malformed = append(malformed, MalformedEntry{
				SessionID: strings.TrimPrefix(found.Key, prefix),
				Err:       fmt.Errorf("%w: key %s: %w", ErrMalformedRecord, found.Key, err),
			})
			return nil
		}
		if found.Key != prefix+entry.SessionID || !of(entry) {
			s.log.Warn("legion agent registry passed over an entry that names another session, role or issue than the key it is stored under",
				slog.String("key", found.Key), slog.String("session_id", entry.SessionID),
				slog.String("role_token", entry.RoleToken), slog.String("issue", entry.Issue))
			return nil
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(malformed) > 0 {
		return entries, malformed
	}
	return entries, nil
}

const claimAttempts = 3

func (s *Store) Put(ctx context.Context, entry Entry) (Entry, error) {
	if err := Validate(entry); err != nil {
		return Entry{}, err
	}
	next, err := s.prepare(ctx, entry, nil)
	if err != nil {
		return Entry{}, err
	}
	return s.write(ctx, next)
}

func (s *Store) PutAll(ctx context.Context, entries []Entry) ([]Entry, error) {
	if len(entries) > MaxBatch {
		return nil, fmt.Errorf("%w: this batch holds %d", ErrTooMany, len(entries))
	}
	for i, entry := range entries {
		if err := Validate(entry); err != nil {
			return nil, &BatchError{Index: i, Err: err}
		}
	}
	batch := make([]prepared, len(entries))
	earlier := map[string]prepared{}
	for i, entry := range entries {
		next, err := s.prepare(ctx, entry, earlier)
		var conflict *ConflictError
		switch {
		case errors.As(err, &conflict):
			return nil, &BatchError{Index: i, Err: err}
		case err != nil:
			return nil, &PartialWriteError{Written: 0, Total: len(entries), Err: &BatchError{Index: i, Err: err}}
		}
		batch[i], earlier[entry.SessionID] = next, next
	}
	stored := make([]Entry, len(entries))
	for i, next := range batch {
		entry, err := s.write(ctx, next)
		if err != nil {
			return nil, &PartialWriteError{Written: i, Total: len(entries), Err: &BatchError{Index: i, Err: err}}
		}
		stored[i] = entry
	}
	return stored, nil
}

type prepared struct {
	entry    Entry
	revision uint64
}

func (s *Store) prepare(ctx context.Context, entry Entry, earlier map[string]prepared) (prepared, error) {
	current, found := earlier[entry.SessionID]
	if !found {
		recorded, revision, err := s.read(ctx, entry.SessionID)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return prepared{}, err
		default:
			current, found = prepared{entry: recorded, revision: revision}, true
		}
	}
	if !found {
		entry.RecordedAt = s.now().UTC().Format(time.RFC3339)
		return prepared{entry: entry}, nil
	}
	if !sameSession(current.entry, entry) {
		return prepared{}, &ConflictError{SessionID: entry.SessionID, Issue: current.entry.Issue, Role: current.entry.Role}
	}
	entry.RecordedAt = current.entry.RecordedAt
	return prepared{entry: entry, revision: current.revision}, nil
}

func (s *Store) write(ctx context.Context, next prepared) (Entry, error) {
	kv := s.bucket()
	for attempt := 1; ; attempt++ {
		value, err := json.Marshal(next.entry)
		if err != nil {
			return Entry{}, fmt.Errorf("encode legion agent %s: %w", next.entry.SessionID, err)
		}
		err = s.claim(ctx, kv, next, value)
		if err == nil {
			if err := s.putIndexKeys(ctx, kv, next.entry, value); err != nil {
				return Entry{}, err
			}
			return next.entry, nil
		}
		if !bus.IsCASConflict(err) && !errors.Is(err, bus.ErrWriteUnknown) {
			return Entry{}, err
		}
		if attempt == claimAttempts {
			if errors.Is(err, bus.ErrWriteUnknown) {
				return Entry{}, fmt.Errorf("claim legion agent %s: no claim landed in %d attempts: %w", next.entry.SessionID, claimAttempts, err)
			}
			return Entry{}, fmt.Errorf("claim legion agent %s: its key moved under %d claims in a row: %w", next.entry.SessionID, claimAttempts, err)
		}
		if next, err = s.prepare(ctx, next.entry, nil); err != nil {
			return Entry{}, err
		}
	}
}

func (s *Store) claim(ctx context.Context, kv bus.KeyValue, next prepared, value []byte) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write legion agent %s: %w", next.entry.SessionID, err)
	}
	key := sessionKey(next.entry.SessionID)
	ctx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	var err error
	if next.revision == 0 {
		_, err = bus.CreateIfAbsent(ctx, s.subjectGuard(kv), "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key, agentWriter, func(ctx context.Context, expected uint64) (uint64, error) {
			return kv.UpdateWithin(ctx, key, value, expected)
		})
		if errors.Is(err, bus.ErrSubjectExists) {
			err = fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
		}
	} else {
		_, err = kv.UpdateWithin(ctx, key, value, next.revision)
	}
	if err != nil {
		return fmt.Errorf("claim legion agent key %s: %w", key, err)
	}
	return nil
}

const (
	agentStream = "KV_" + bus.LegionAgentBucket
	agentWriter = "legion_agent"
)

// UnreadableSeries names the envoy_unreadable_subject_total series of an agent's first write
// (WithUnreadableSubjects), which Open also exports at 0.
func UnreadableSeries() []bus.UnreadableSeries {
	return []bus.UnreadableSeries{{Stream: agentStream, Writer: agentWriter}}
}

type guardRequests interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

func (s *Store) subjectGuard(kv bus.KeyValue) bus.JetStreamAPI {
	if s.guardRequests != nil {
		return bus.JetStreamAPI{Requests: s.guardRequests, Unreadable: s.unreadable}
	}
	return bus.JetStreamAPI{Requests: bus.ConnRequester{Conn: kv.Conn()}, Unreadable: s.unreadable}
}

func (s *Store) putIndexKeys(ctx context.Context, kv bus.KeyValue, entry Entry, value []byte) error {
	keys := []string{rolePrefix(entry.RoleToken) + entry.SessionID}
	if entry.Issue != "" {
		keys = append(keys, issuePrefix(entry.Issue)+entry.SessionID)
	}
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("write legion agent %s: %w", entry.SessionID, err)
		}
		callCtx, cancel := context.WithTimeout(ctx, s.readWait)
		_, err := kv.PutWithin(callCtx, key, value)
		cancel()
		if err != nil {
			return fmt.Errorf("write legion agent key %s: %w", key, err)
		}
	}
	return nil
}
