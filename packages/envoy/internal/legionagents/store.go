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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// ReadTimeout bounds each call the store makes on the bucket, a get or a put, on the store's clock
// (WithClock, bound), unless a test sets another bound (WithReadWait), and is the idle bound of a
// listing's scan on the scan clock (WithScanClock; list). Production sets neither (the listener's
// WithReadWait is zero in every deployed build), so there each call is bounded by ReadTimeout on
// the listener's clock and each scan's idle bound is ReadTimeout on the real clock. The listener
// bounds a route's whole read with it too, on its own clock (legionAgentReadContext in
// cmd/listener), as roleHolderReadTimeout bounds the session bucket's, and a listing's scan takes
// that context, so a route answers inside the listener's 10 s HTTP write timeout while NATS does
// not. A write is bounded call by call and never as a whole: a batch (PutAll) reads each entry's
// session key, then claims each entry's key up to claimAttempts times, reading it again before
// each claim after the first, and writes its two index keys, each call under a bound of its own.
const ReadTimeout = 2 * time.Second

// openTimeout bounds the bucket's open, which creates it on a first start, as store.Open's, unless
// a test sets another (WithOpenWait).
const openTimeout = 10 * time.Second

// Store reads and writes the registry. It keeps no cache: every read is a key read or a filtered
// listing of the bucket itself, so an absence it answers is the bucket's.
type Store struct {
	// kvMu guards kv, which Reopen moves to a replacement connection.
	kvMu sync.RWMutex
	kv   bus.KeyValue
	// clk is the clock each call's bound runs on (bound) and recorded_at reads.
	clk clock.Clock
	log *slog.Logger
	// scanClock is the clock a listing's scan idle bound runs on (WithScanClock); nil is the real
	// clock (kvwatch.ScanExistingKeysOn).
	scanClock clock.Clock
	// readWait is the bound of each call the store makes on the bucket (WithReadWait, bound), and
	// the JetStream MaxWait of the legacy context Open and Reopen look the bucket up under
	// (openHandle).
	readWait time.Duration
}

// Option configures a Store.
type Option func(*options)

type options struct {
	replicas  int
	clk       clock.Clock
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

// WithClock sets the clock the store reads and waits on: the bound of each call it makes on the
// bucket (ReadTimeout, or WithReadWait's; bound) and the recorded_at of a session's first write.
// The default, and the clock a nil c names, is clock.Real. The listener hands the store its own
// clock (listenerDeps.clk), the one its routes' bounds run on; a test hands it a clocktest.Fake,
// which moves only where the test moves it, so no call of the store ends because the machine is
// slow and a recorded_at tells a first write from a rewrite. A listing's scan idle bound does not
// run on it, but on the scan clock (WithScanClock).
func WithClock(c clock.Clock) Option {
	return func(o *options) { o.clk = c }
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
// the clock production's listings run on, whatever clock WithClock set for the store's calls. A
// test sets a clocktest.Fake it never moves, so each listing ends with its last key or its
// caller's context however slowly the machine runs, never on the wall clock.
func WithScanClock(c clock.Clock) Option {
	return func(o *options) { o.scanClock = c }
}

// WithReadWait sets the bound of each get and put the store makes on the bucket, on the store's
// clock (WithClock, bound), in place of ReadTimeout, and the JetStream MaxWait of the legacy
// context Open and Reopen look the bucket up under (openHandle). Zero or less, or no
// WithReadWait, is ReadTimeout, the bound production's calls take. A listing's scan idle bound
// stays ReadTimeout (WithScanClock). A test whose rows need each call answered sets the time left
// to its shared give-up (testwait.GiveUpAt).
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
	o := options{replicas: 1, log: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}
	if o.clk == nil {
		o.clk = clock.Real()
	}
	if o.readWait <= 0 {
		o.readWait = ReadTimeout
	}
	if o.openWait <= 0 {
		o.openWait = openTimeout
	}
	js, err := conn.JetStream(nats.MaxWait(o.openWait))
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
	return &Store{kv: kv, clk: o.clk, log: o.log, scanClock: o.scanClock, readWait: o.readWait}, nil
}

// openHandle opens the bucket on conn. No call of the store goes through the bucket's legacy
// handle: every get and put is made through its jetstream handle under the store's own bound on
// its clock (bound), and a listing watches through that handle too. So wait, the JetStream MaxWait
// of the legacy context, bounds only the legacy lookup of the bucket, a STREAM.INFO that takes no
// context, which bus.OpenKeyValue waits for until ctx ends and no longer; ctx bounds the jetstream
// handle's open. Open and Reopen both pass the store's read wait, ReadTimeout unless WithReadWait
// set another.
func openHandle(ctx context.Context, conn *nats.Conn, wait time.Duration) (bus.KeyValue, error) {
	js, err := conn.JetStream(nats.MaxWait(wait))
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

// bound is ctx under the store's read wait (ReadTimeout unless WithReadWait set another) on the
// store's clock, the bound of one call the store makes on the bucket, shown to nats.go as a
// deadline it can read (clock.WithShownTimeout): the jetstream package bounds a call whose context
// reports none by a wait of its own on the wall clock, and a clocktest.Fake's context keeps its
// deadline to itself.
func (s *Store) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	return clock.WithShownTimeout(s.clk, ctx, s.readWait)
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
	// A session key holding another session's entry is no entry of this session (list).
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

// read reads the session key and the revision it is at, ErrNotFound when the bucket holds none and
// ErrMalformedRecord, naming the session, when what it holds does not decode.
func (s *Store) read(ctx context.Context, sessionID string) (Entry, uint64, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, 0, err
	}
	callCtx, cancel := s.bound(ctx)
	found, err := s.bucket().GetWithin(callCtx, sessionKey(sessionID))
	cancel()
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

// list reads every key under prefix, an issue's or a role token's, from one watch filtered to it
// (kvwatch.ScanExistingKeysOn, which fails a watch that did not deliver every key the filter
// held). The scan takes ctx, so the whole of it -- the watch's consumer create and every wait for
// the next key -- ends with the caller's read, and its idle bound is ReadTimeout on the store's
// scan clock (WithScanClock, the real one in production), so a scan under a context that cannot
// end gives up no later than one of the store's other calls would.
//
// It answers only the entries of their keys: one stored under prefix and the session id it names,
// which names what prefix names (of: the issue or the role token). The write stores each entry
// under exactly those keys (putIndexKeys), but any writer of the bucket can store any entry under
// any key, so an entry naming another issue, role token or session than its key is passed over and
// logged, as no entry of the listing. A key holding what does not decode as an entry at all fails
// the listing with ErrMalformedRecord naming the key.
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
	}, jetstream.IgnoreDeletes())
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// claimAttempts bounds how often one write claims its session key: a claim another write's moved
// the key under is read again and claimed at the revision read, and a key that keeps moving fails
// the write, which the caller retries.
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

// prepared is an entry as the registry will store it, with the revision of the session key it was
// prepared against, 0 for a session the bucket holds no key for.
type prepared struct {
	entry    Entry
	revision uint64
}

// prepare is entry as the registry will store it: refused with a *ConflictError when the session
// is recorded for another Legion project, issue or role, and carrying the recorded_at of its first
// write, or now when this is its first. earlier holds the entries a batch prepared before this one,
// which its writes will have stored by the time this one's are made; the revision such an entry
// carries is stale by then, so this one's claim reads the key again (write).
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
		entry.RecordedAt = s.clk.Now().UTC().Format(time.RFC3339)
		return prepared{entry: entry}, nil
	}
	if !sameSession(current.entry, entry) {
		return prepared{}, &ConflictError{SessionID: entry.SessionID, Issue: current.entry.Issue, Role: current.entry.Role}
	}
	entry.RecordedAt = current.entry.RecordedAt
	return prepared{entry: entry, revision: current.revision}, nil
}

// write claims the session key, then puts the entry under its role key and its issue key, and
// answers the entry as stored. The claim is a compare-and-swap at the revision prepare read: a
// create for a session the bucket holds no key for, an update at that revision for a recorded one.
// So of two writes moving one session to different issues only one claims it, and the index keys,
// which every listing reads, are written only by the write that holds the session key. A claim
// another write moved the key under is read again: a session now recorded for another issue or role
// is a *ConflictError, and one recorded for the same one is claimed again at the new revision. A
// write that ends after its claim leaves the session key alone, which refuses a move as any recorded
// session does, and which the same write sent again completes: every write of a recorded session
// writes its index keys again. Validate's bounds keep every key well inside what NATS takes, so no
// index key is refused after a claim.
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

// claim writes value under the session key at the revision next was prepared against, under one
// call's bound (bound).
func (s *Store) claim(ctx context.Context, kv bus.KeyValue, next prepared, value []byte) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write legion agent %s: %w", next.entry.SessionID, err)
	}
	key := sessionKey(next.entry.SessionID)
	callCtx, cancel := s.bound(ctx)
	defer cancel()
	var err error
	if next.revision == 0 {
		_, err = kv.CreateWithin(callCtx, key, value)
	} else {
		_, err = kv.UpdateWithin(callCtx, key, value, next.revision)
	}
	if err != nil {
		return fmt.Errorf("claim legion agent key %s: %w", key, err)
	}
	return nil
}

// putIndexKeys writes value under entry's role key, then its issue key, each under a call's bound
// of its own (bound).
func (s *Store) putIndexKeys(ctx context.Context, kv bus.KeyValue, entry Entry, value []byte) error {
	for _, key := range []string{rolePrefix(entry.RoleToken) + entry.SessionID, issuePrefix(entry.Issue) + entry.SessionID} {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("write legion agent %s: %w", entry.SessionID, err)
		}
		callCtx, cancel := s.bound(ctx)
		_, err := kv.PutWithin(callCtx, key, value)
		cancel()
		if err != nil {
			return fmt.Errorf("write legion agent key %s: %w", key, err)
		}
	}
	return nil
}
