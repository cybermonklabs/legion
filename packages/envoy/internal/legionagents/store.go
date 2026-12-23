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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// ReadTimeout bounds each call the store makes on the bucket: the legacy handle's JetStream
// MaxWait for a get (openHandle), a context's bound for a write (claim, putIndexKeys), and the idle
// bound of a listing's scan on the real clock (list). A test sets an option in place of each
// (WithReadWait, a get's and a write's bound; WithScanClock, the scan's clock); production opens the
// store with neither, so all are ReadTimeout on the real clock there. The listener bounds a
// route's whole read with it too (legionAgentReadContext in cmd/listener), as
// roleHolderReadTimeout bounds the session bucket's, and a listing's scan takes that context, so a
// route answers inside the listener's 10 s HTTP write timeout while NATS does not.
const ReadTimeout = 2 * time.Second

const openTimeout = 10 * time.Second

// Store reads and writes the registry. It keeps no cache: every read is a key read or a filtered
// listing of the bucket itself, so an absence it answers is the bucket's.
type Store struct {
	kvMu      sync.RWMutex
	kv        bus.KeyValue
	now       func() time.Time
	log       *slog.Logger
	scanClock clock.Clock
	readWait  time.Duration
}

// Option configures a Store.
type Option func(*options)

type options struct {
	replicas  int
	now       func() time.Time
	log       *slog.Logger
	scanClock clock.Clock
	readWait  time.Duration
	openWait  time.Duration
}

// WithReplicas sets the bucket's replica count when Open creates it, the listener's NATS replicas.
// Use 1 for a single-node test NATS.
func WithReplicas(n int) Option {
	return func(o *options) { o.replicas = n }
}

// WithClock sets the clock recorded_at reads. Tests set it to tell a first write from a rewrite.
func WithClock(now func() time.Time) Option {
	return func(o *options) { o.now = now }
}

// WithLogger sets the logger the one line a listing's failed watch stop writes goes to, the
// listener's own handler (store.WithLogger says why not slog.SetDefault). The default is
// slog.Default().
func WithLogger(log *slog.Logger) Option {
	return func(o *options) { o.log = log }
}

// WithScanClock sets the clock the idle bound of a listing's scan runs on (ReadTimeout, list): a
// listing whose watch delivers no key for ReadTimeout on c gives up as timed out. nil, or no
// WithScanClock, is the real clock (kvwatch.ScanExistingKeysOn reads a nil clock as clock.Real()),
// the clock production's listings run on. A test sets a clocktest.Fake it never moves, so each
// listing ends with its last key or its caller's context however slowly the machine runs, never on
// the wall clock.
func WithScanClock(c clock.Clock) Option {
	return func(o *options) { o.scanClock = c }
}

// WithReadWait sets the bound of each get and write the store makes on the bucket: the legacy
// handle's JetStream MaxWait for a get (openHandle), and a context's timeout for a write. Reopen
// keeps the same bound. Zero or less, or no WithReadWait, is ReadTimeout. A test whose rows need
// each call answered sets the time left to its shared give-up (testwait.GiveUpAt).
func WithReadWait(d time.Duration) Option {
	return func(o *options) { o.readWait = d }
}

// WithOpenWait sets the JetStream MaxWait of the bucket's open (Open's create or raise of the
// bucket, bus.EnsureKeyValue), openTimeout (10 s) unless a test sets it: a test whose rows need
// each call answered sets the time left to its shared give-up, so an open the server answers late
// is not ended at 10 s. A d of zero or less keeps openTimeout. No deployment sets it.
func WithOpenWait(d time.Duration) Option {
	return func(o *options) { o.openWait = d }
}

// Open opens the registry's bucket on conn, creating it when it does not exist: file storage, no
// TTL, one value per key, the replicas WithReplicas names. ctx bounds the open's waits on the
// cluster (bus.EnsureKeyValue).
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

// Reopen moves the store to conn. The listener's reconnect hook calls it, so after the bus replaces
// a closed connection the registry reads and writes on the new one; its requests are made under
// ctx, the hook's run. A failure leaves the store on the connection it had.
func (s *Store) Reopen(ctx context.Context, conn *nats.Conn) error {
	if _, err := conn.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, s.readWait); err != nil {
		return err
	}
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

// Get answers the session's entry with its replacement within its role token: the session key,
// then the role token's listing. A session the bucket holds no key for is ErrNotFound, and a
// record either read finds that does not decode is ErrMalformedRecord (read, list).
//
// The session key is claimed before the index keys are written, so a write that ended between them
// leaves the role token listing the session's older entry, or not listing it yet. The listing's
// entry for the session is therefore replaced with the session key's, or the session key's added,
// before the replacements are derived, and the write's retry brings the role key up to date.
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

// ByRoleToken answers every session of the role token, newest first, each with its replacement:
// the first is the role's current holder. A token no session holds answers none, and a key of the
// token's that does not decode fails the read with ErrMalformedRecord (list).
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

// ByIssue answers every session of the issue, by role in the order of the default steps
// (legionclaim.Roles), each other role after them by name, then newest first, each with its
// replacement within its role token. An issue no session worked answers none, and a key of the
// issue's that does not decode fails the read with ErrMalformedRecord (list).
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
	found, err := s.bucket().Get(sessionKey(sessionID))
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

// Put records one entry and answers it as stored (prepare, then write). A session whose stored
// entry does not decode is ErrMalformedRecord, with nothing written: prepare reads it first.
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

// PutAll records entries in order and answers them as stored. Every entry is validated, then every
// session's stored entry read and checked, before the first write, so a bad entry (a *BatchError
// naming its index, wrapping ErrInvalid or a *ConflictError) refuses the whole batch with nothing
// written. Any failure after that, a read or a write the bucket did not answer, a stored entry
// that does not decode (ErrMalformedRecord), or a session another write claimed in the meantime,
// is a *PartialWriteError naming how many entries were written whole, 0 when it came before the
// first write, and wrapping the failed entry's *BatchError. Every write is idempotent, so the
// caller sends the batch again; a batch that met a stored entry that does not decode meets it
// again.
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
	for _, key := range []string{rolePrefix(entry.RoleToken) + entry.SessionID, issuePrefix(entry.Issue) + entry.SessionID} {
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
