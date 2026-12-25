package legionagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const ReadTimeout = 2 * time.Second

const openTimeout = 10 * time.Second

type Store struct {
	kvMu      sync.RWMutex
	kv        bus.KeyValue
	now       func() time.Time
	log       *slog.Logger
	scanClock clock.Clock
	readWait  time.Duration
}

type Option func(*options)

type options struct {
	replicas  int
	now       func() time.Time
	log       *slog.Logger
	scanClock clock.Clock
	readWait  time.Duration
	openWait  time.Duration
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
	return &Store{kv: kv, now: o.now, log: o.log, scanClock: o.scanClock, readWait: o.readWait}, nil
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

type affiliationRecord struct {
	Entry
	ScopeGeneration string `json:"dispatch_reach_generation,omitempty"`
}

// Affiliation is the role proved by the canonical per-session record.
type Affiliation struct {
	RoleToken       string
	ScopeGeneration string
}

// ReadAffiliation reads the canonical writer's row without reading an index or a replica's copy.
func (s *Store) ReadAffiliation(ctx context.Context, sessionID string) (Affiliation, error) {
	record, _, err := s.readAffiliationRecord(ctx, sessionID)
	if err != nil {
		return Affiliation{}, err
	}
	return Affiliation{RoleToken: record.RoleToken, ScopeGeneration: record.ScopeGeneration}, nil
}

func (s *Store) readAffiliationRecord(ctx context.Context, sessionID string) (affiliationRecord, uint64, error) {
	if err := ValidateSessionID(sessionID); err != nil {
		return affiliationRecord{}, 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	row, err := s.bucket().ReadFromLeader(callCtx, sessionKey(sessionID))
	switch {
	case err != nil:
		return affiliationRecord{}, 0, err
	case row.Kind == bus.LeaderAbsent || row.Kind == bus.LeaderMarker:
		return affiliationRecord{}, 0, ErrNotFound
	case row.Kind != bus.LeaderPut:
		return affiliationRecord{}, 0, ErrMalformedRecord
	}
	var record affiliationRecord
	if err := json.Unmarshal(row.Value, &record); err != nil {
		return affiliationRecord{}, 0, fmt.Errorf("%w: %w", ErrMalformedRecord, err)
	}
	if record.SessionID != sessionID || Validate(record.Entry) != nil {
		return affiliationRecord{}, 0, ErrMalformedRecord
	}
	return record, row.Revision, nil
}

func (s *Store) Get(ctx context.Context, sessionID string) (Agent, error) {
	if err := ValidateSessionID(sessionID); err != nil {
		return Agent{}, err
	}
	entry, _, err := s.read(ctx, sessionID)
	if err != nil {
		return Agent{}, err
	}
	if entry.SessionID != sessionID {
		s.log.Warn("legion agent registry passed over an entry that names another key than the one it is stored under",
			slog.String("key", sessionKey(sessionID)), slog.String("session_id", entry.SessionID))
		return Agent{}, fmt.Errorf("%w %s", ErrNotFound, sessionID)
	}
	siblings, err := s.list(ctx, rolePrefix(entry.RoleToken), func(sibling Entry) bool { return sibling.RoleToken == entry.RoleToken })
	if err != nil {
		return Agent{}, err
	}
	siblings = slices.DeleteFunc(siblings, func(sibling Entry) bool { return sibling.SessionID == sessionID })
	agents := succession(append(siblings, entry))
	return agents[slices.IndexFunc(agents, func(agent Agent) bool { return agent.SessionID == sessionID })], nil
}

func (s *Store) ByRoleToken(ctx context.Context, token string) ([]Agent, error) {
	if err := ValidateRoleToken(token); err != nil {
		return nil, err
	}
	entries, err := s.list(ctx, rolePrefix(token), func(entry Entry) bool { return entry.RoleToken == token })
	if err != nil {
		return nil, err
	}
	return succession(entries), nil
}

func (s *Store) ByIssue(ctx context.Context, issue string) ([]Agent, error) {
	if err := ValidateIssue(issue); err != nil {
		return nil, err
	}
	entries, err := s.list(ctx, issuePrefix(issue), func(entry Entry) bool { return entry.Issue == issue })
	if err != nil {
		return nil, err
	}
	return issueOrder(entries), nil
}

func (s *Store) read(ctx context.Context, sessionID string) (Entry, uint64, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	found, err := s.bucket().GetWithin(callCtx, sessionKey(sessionID))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return Entry{}, 0, fmt.Errorf("%w %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return Entry{}, 0, fmt.Errorf("read legion agent %s: %w", sessionID, err)
	}
	var entry Entry
	if err := json.Unmarshal(found.Value(), &entry); err != nil {
		return Entry{}, 0, fmt.Errorf("%w: legion agent %s: %w", ErrMalformedRecord, sessionID, err)
	}
	return entry, found.Revision(), nil
}

func (s *Store) list(ctx context.Context, prefix string, of func(Entry) bool) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var entries []Entry
	_, err := kvwatch.ScanExistingKeysOn(ctx, s.bucket(), prefix+"*", "list legion agents under "+prefix, ReadTimeout, s.scanClock, s.log, func(found kvwatch.Entry) error {
		var entry Entry
		if err := json.Unmarshal(found.Value, &entry); err != nil {
			return fmt.Errorf("%w: key %s: %w", ErrMalformedRecord, found.Key, err)
		}
		if found.Key != prefix+entry.SessionID || !of(entry) {
			s.log.Warn("legion agent registry passed over an entry that names another key than the one it is stored under",
				slog.String("key", found.Key), slog.String("session_id", entry.SessionID),
				slog.String("issue", entry.Issue), slog.String("role_token", entry.RoleToken))
			return nil
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

const claimAttempts = 3

// GuardAffiliationWrite holds the recipient scope across the first canonical affiliation write.
// A metadata refresh passes its existing generation through unchanged and may recover its create.
type GuardAffiliationWrite func(ctx context.Context, sessionID, existingGeneration string, creating bool, write func(generation string) error) error

func (s *Store) Put(ctx context.Context, entry Entry, guard ...GuardAffiliationWrite) (Entry, error) {
	if err := Validate(entry); err != nil {
		return Entry{}, err
	}
	next, err := s.prepare(ctx, entry, nil, len(guard) != 0)
	if err != nil {
		return Entry{}, err
	}
	return s.write(ctx, next, guard)
}

func (s *Store) PutAll(ctx context.Context, entries []Entry, guard ...GuardAffiliationWrite) ([]Entry, error) {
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
		next, err := s.prepare(ctx, entry, earlier, len(guard) != 0)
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
		entry, err := s.write(ctx, next, guard)
		if err != nil {
			return nil, &PartialWriteError{Written: i, Total: len(entries), Err: &BatchError{Index: i, Err: err}}
		}
		stored[i] = entry
	}
	return stored, nil
}

type prepared struct {
	entry           Entry
	revision        uint64
	scopeGeneration string
}

func (s *Store) prepare(ctx context.Context, entry Entry, earlier map[string]prepared, fenced bool) (prepared, error) {
	current, found := earlier[entry.SessionID]
	if !found {
		var recorded Entry
		var revision uint64
		var scopeGeneration string
		var err error
		if fenced {
			var canonical affiliationRecord
			canonical, revision, err = s.readAffiliationRecord(ctx, entry.SessionID)
			recorded, scopeGeneration = canonical.Entry, canonical.ScopeGeneration
		} else {
			recorded, revision, err = s.read(ctx, entry.SessionID)
		}
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return prepared{}, err
		default:
			current, found = prepared{entry: recorded, revision: revision, scopeGeneration: scopeGeneration}, true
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
	return prepared{entry: entry, revision: current.revision, scopeGeneration: current.scopeGeneration}, nil
}

func (s *Store) write(ctx context.Context, next prepared, guard []GuardAffiliationWrite) (Entry, error) {
	kv := s.bucket()
	for attempt := 1; ; attempt++ {
		value, err := json.Marshal(next.entry)
		if err != nil {
			return Entry{}, fmt.Errorf("encode legion agent %s: %w", next.entry.SessionID, err)
		}
		write := func(generation string) error {
			if generation == "" {
				return s.claim(ctx, kv, next, value)
			}
			record, err := json.Marshal(affiliationRecord{Entry: next.entry, ScopeGeneration: generation})
			if err != nil {
				return err
			}
			return s.claim(ctx, kv, next, record)
		}
		if len(guard) != 0 {
			err = guard[0](ctx, next.entry.SessionID, next.scopeGeneration, next.revision == 0, write)
		} else {
			err = write(next.scopeGeneration)
		}
		if err == nil {
			if err := s.putIndexKeys(ctx, kv, next.entry, value); err != nil {
				return Entry{}, err
			}
			return next.entry, nil
		}
		if !bus.IsCASConflict(err) {
			return Entry{}, err
		}
		if attempt == claimAttempts {
			return Entry{}, fmt.Errorf("claim legion agent %s: its key moved under %d claims in a row: %w", next.entry.SessionID, claimAttempts, err)
		}
		if next, err = s.prepare(ctx, next.entry, nil, len(guard) != 0); err != nil {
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
		_, err = kv.CreateWithin(ctx, key, value)
	} else {
		_, err = kv.UpdateWithin(ctx, key, value, next.revision)
	}
	if err != nil {
		return fmt.Errorf("claim legion agent key %s: %w", key, err)
	}
	return nil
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
