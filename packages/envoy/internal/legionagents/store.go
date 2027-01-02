package legionagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

const ReadTimeout = 2 * time.Second

const openTimeout = 10 * time.Second

type Store struct {
	kvMu     sync.RWMutex
	kv       bus.KeyValue
	now      func() time.Time
	readWait time.Duration
}

type Option func(*options)

type options struct {
	replicas int
	now      func() time.Time
	readWait time.Duration
	openWait time.Duration
}

func WithReplicas(n int) Option {
	return func(o *options) { o.replicas = n }
}

func WithClock(now func() time.Time) Option {
	return func(o *options) { o.now = now }
}

func WithReadWait(d time.Duration) Option {
	return func(o *options) { o.readWait = d }
}

func WithOpenWait(d time.Duration) Option {
	return func(o *options) { o.openWait = d }
}

func Open(ctx context.Context, conn *nats.Conn, opts ...Option) (*Store, error) {
	o := options{replicas: 1, now: time.Now}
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
	return &Store{kv: kv, now: o.now, readWait: o.readWait}, nil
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

// SessionKey is the key of a session's entry in bus.LegionAgentBucket, for a caller that reads the registry without
// a Store.
func SessionKey(id string) string { return "session." + id }

func issuePrefix(issue string) string { return "issue." + issue + "." }

func rolePrefix(token string) string { return "role." + token + "." }

func (s *Store) read(ctx context.Context, sessionID string) (Entry, uint64, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	found, err := s.bucket().GetWithin(callCtx, SessionKey(sessionID))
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
		if !bus.IsCASConflict(err) {
			return Entry{}, err
		}
		if attempt == claimAttempts {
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
	key := SessionKey(next.entry.SessionID)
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
