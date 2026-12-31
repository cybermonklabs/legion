package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

const (
	sharedRenewalDeniedHold = time.Minute
	sharedRenewalAttempts   = 3
)

var (
	sharedRenewalRetryFirst = time.Second
	sharedRenewalRetryMost  = 30 * time.Second
	sharedRenewalRefresh    = topology.ListenerStateMaxAge / 2
)

// WithSharedRenewalFailures makes the registry share its record of the failed renewals of role
// claims (RenewalFailedWithin) with every listener pod of the machine whose delivery durable is
// durable (bus.ListenerDurable). Each failure it records is also written to
// bus.ListenerStateBucket, under the machine's key of that role and session
// (bus.ListenerRenewalFailurePrefix and RenewalFailureDigest), by a writer that runs beside the
// requests, so no request waits on that bucket. The writer writes a record again after a write that
// failed, while this registry still holds it, and every 10 minutes, half the bucket's age
// (topology.ListenerStateMaxAge), so a record stands for as long as a pod holds the failure. Each of
// those rewrites first drops from the registry's own record every failure liveWindow or more old, as
// the role claim reaper does on the lease holder, so a pod that runs no reaper rewrites no failure
// past the window. A write
// never replaces a newer failure another pod wrote: it reads the key and writes at the revision it
// read. RenewalFailedFor reads that key where this registry
// holds no failure of its own. cmd/listener passes it on each listener that opened the delivery
// lease's bucket. An edge listener passes none: it runs one pod per machine, its grant holds no key of
// that bucket, and it keeps the record in its own memory alone.
func WithSharedRenewalFailures(durable string, liveWindow time.Duration) OpenOption {
	return func(o *openOpts) { o.sharedFailures, o.sharedWindow = durable, liveWindow }
}

// RenewalFailureDigest is the key token of the shared record of the failed renewals of role's claim
// for sessionID (bus.ListenerRenewalFailurePrefix): the first 32 hex digits of the SHA-256 of the
// role's length, the role and the session id, so any role and any session id make one token that
// nats.go takes as a key, and no two pairs share a spelling.
func RenewalFailureDigest(role, sessionID string) string {
	sum := sha256.Sum256([]byte(strconv.Itoa(len(role)) + ":" + role + sessionID))
	return hex.EncodeToString(sum[:16])
}

// RenewalFailedFor is the grant guard's read of the failed renewals of role's claim for sessionID
// (cmd/listener's roleOwnSessionVerdict). It answers this registry's own record first
// (RenewalFailedWithin), and where that holds no failure inside window, the record any listener pod
// of the machine shared (WithSharedRenewalFailures), read by key within ctx and the registry's
// request wait. So once the pod that recorded a failure has written it, a second process of a session
// gets the same answer from each pod of the machine, whichever pod's renewals failed. A shared failure recorded window or more ago on this registry's
// clock is no answer, as one of its own is not, and the bucket removes the record 20 minutes after
// its last write (topology.ListenerStateMaxAge).
//
// A renewal that lands clears the registry's own record of that role and session and not the shared
// one. The guard reads either only for a claim that nobody renewed inside the window, and a failure
// recorded before the registration that the landed renewal stamped is older than the window by then,
// so the shared record that stands answers as the cleared one would, but for a failure recorded while
// that one registration's renewal was in flight.
//
// A key that holds no record, and a registry opened without WithSharedRenewalFailures, answer false.
// A read the server refuses for want of the grant (bus.ErrPublishDenied) answers false too, and is
// logged at WARN once: the grant that refuses the read refuses each pod's write as well, so no pod
// of the machine shares a failure, and each pod answers from its own record, as one pod alone does.
// A refused read is known only once the request wait ends, so for a minute after one the registry
// answers false without a read. Any other failed read, and a record this build cannot decode, is the
// error: the caller cannot tell whether another pod recorded a failure, and refuses the claim rather
// than grant it.
func (r *Registry) RenewalFailedFor(ctx context.Context, role, sessionID string, window time.Duration) (RenewalFailure, bool, error) {
	if failure, failed := r.RenewalFailedWithin(role, sessionID, window); failed || r.sharedFailures == nil {
		return failure, failed, nil
	}
	return r.sharedFailures.read(ctx, r.now(), role, sessionID, window)
}

type sharedRenewalRecord struct {
	Role      string `json:"role"`
	SessionID string `json:"session_id"`
	At        int64  `json:"at"`
	Error     string `json:"error"`
}

type sharedRenewalFailure string

func (failure sharedRenewalFailure) Error() string { return string(failure) }

type sharedRenewalFailures struct {
	prefix   string
	conn     func() *nats.Conn
	recorded func(renewalFailureKey) (RenewalFailure, bool)
	held     func() []renewalFailureKey
	prune    func()
	wait     time.Duration
	log      *slog.Logger
	stop     context.CancelFunc
	done     chan struct{}
	wake     chan struct{}

	bucketMu sync.Mutex
	bucketOn *nats.Conn
	bucket   bus.KeyValue

	mu       sync.Mutex
	pending  map[renewalFailureKey]struct{}
	unshared bool
	deniedAt time.Time
}

func newSharedRenewalFailures(r *Registry, opened *nats.Conn, durable string, liveWindow time.Duration) *sharedRenewalFailures {
	ctx, stop := context.WithCancel(context.Background())
	s := &sharedRenewalFailures{
		prefix: bus.ListenerRenewalFailurePrefix(durable),
		conn: func() *nats.Conn {
			if conn := r.roles().Conn(); conn != nil {
				return conn
			}
			return opened
		},
		recorded: r.renewalFailures.get,
		held:     r.renewalFailures.keys,
		prune:    func() { r.renewalFailures.prune(r.now(), liveWindow) },
		wait:     r.requestWait,
		log:      r.log,
		stop:     stop,
		done:     make(chan struct{}),
		wake:     make(chan struct{}, 1),
		pending:  map[renewalFailureKey]struct{}{},
	}
	go s.run(ctx)
	return s
}

func (s *sharedRenewalFailures) key(key renewalFailureKey) string {
	return s.prefix + RenewalFailureDigest(key.role, key.sessionID)
}

func (s *sharedRenewalFailures) share(key renewalFailureKey) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.pending[key] = struct{}{}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *sharedRenewalFailures) close() {
	if s == nil {
		return
	}
	s.stop()
	<-s.done
}

func (s *sharedRenewalFailures) run(ctx context.Context) {
	defer close(s.done)
	var retry time.Duration
	var again <-chan time.Time
	refresh := time.NewTicker(sharedRenewalRefresh)
	defer refresh.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-again:
		case <-refresh.C:
			s.prune()
			s.mu.Lock()
			for _, key := range s.held() {
				s.pending[key] = struct{}{}
			}
			s.mu.Unlock()
		}
		if s.flush(ctx) {
			retry, again = 0, nil
			continue
		}
		retry = min(max(2*retry, sharedRenewalRetryFirst), sharedRenewalRetryMost)
		again = time.After(retry)
	}
}

func (s *sharedRenewalFailures) flush(ctx context.Context) bool {
	s.mu.Lock()
	keys := slices.Collect(maps.Keys(s.pending))
	clear(s.pending)
	s.mu.Unlock()
	keys = slices.DeleteFunc(keys, func(key renewalFailureKey) bool {
		_, held := s.recorded(key)
		return !held
	})
	wrote := false
	for i, key := range keys {
		failure, held := s.recorded(key)
		if !held {
			continue
		}
		if err := s.put(ctx, key, failure); err != nil {
			s.mu.Lock()
			for _, left := range keys[i:] {
				s.pending[left] = struct{}{}
			}
			first := !s.unshared
			s.unshared = true
			s.mu.Unlock()
			if first && ctx.Err() == nil {
				s.log.Warn("listener renewal failure record not shared with the machine's other pods; writing it again",
					slog.String("bucket", bus.ListenerStateBucket), slog.String("role", DiagnosticName(key.role)),
					slog.String("session_id", key.sessionID), slog.String("error", err.Error()))
			}
			return false
		}
		wrote = true
	}
	if !wrote {
		return true
	}
	s.mu.Lock()
	recovered := s.unshared
	s.unshared = false
	s.mu.Unlock()
	if recovered {
		s.log.Info("listener renewal failure records shared with the machine's other pods again", slog.String("bucket", bus.ListenerStateBucket))
	}
	return true
}

func (s *sharedRenewalFailures) handle(ctx context.Context) (bus.KeyValue, error) {
	conn := s.conn()
	s.bucketMu.Lock()
	on, bucket := s.bucketOn, s.bucket
	s.bucketMu.Unlock()
	if on == conn {
		return bucket, nil
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(s.wait))
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open KV bucket %s: %w", bus.ListenerStateBucket, err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, bus.ListenerStateBucket)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open KV bucket %s: %w", bus.ListenerStateBucket, err)
	}
	s.bucketMu.Lock()
	s.bucketOn, s.bucket = conn, kv
	s.bucketMu.Unlock()
	return kv, nil
}

func (s *sharedRenewalFailures) put(ctx context.Context, key renewalFailureKey, failure RenewalFailure) error {
	value, err := json.Marshal(sharedRenewalRecord{Role: key.role, SessionID: key.sessionID, At: failure.At.UnixMilli(), Error: failure.Err.Error()})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.wait)
	defer cancel()
	kv, err := s.handle(ctx)
	if err != nil {
		return err
	}
	name := s.key(key)
	for attempt := 1; ; attempt++ {
		entry, err := kv.GetWithin(ctx, name)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			_, err = kv.CreateWithin(ctx, name, value)
		case err != nil:
			return err
		default:
			var stored sharedRenewalRecord
			if json.Unmarshal(entry.Value(), &stored) == nil && stored.Role == key.role && stored.SessionID == key.sessionID &&
				stored.At > failure.At.UnixMilli() {
				return nil
			}
			_, err = kv.UpdateWithin(ctx, name, value, entry.Revision())
		}
		if err == nil || !bus.IsCASConflict(err) || attempt == sharedRenewalAttempts {
			return err
		}
	}
}

func (s *sharedRenewalFailures) read(ctx context.Context, now time.Time, role, sessionID string, window time.Duration) (RenewalFailure, bool, error) {
	if s.deniedWithin(now) {
		return RenewalFailure{}, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.wait)
	defer cancel()
	kv, err := s.handle(ctx)
	var entry nats.KeyValueEntry
	if err == nil {
		entry, err = kv.GetWithin(ctx, s.key(renewalFailureKey{role: role, sessionID: sessionID}))
	}
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		s.noteGranted()
		return RenewalFailure{}, false, nil
	case errors.Is(err, bus.ErrPublishDenied):
		s.noteDenied(now, err)
		return RenewalFailure{}, false, nil
	case err != nil:
		return RenewalFailure{}, false, fmt.Errorf("read the machine's shared record of role %s's renewal for %s: %w", DiagnosticName(role), sessionID, err)
	}
	s.noteGranted()
	var record sharedRenewalRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		return RenewalFailure{}, false, fmt.Errorf("decode the machine's shared record of role %s's renewal for %s: %w", DiagnosticName(role), sessionID, err)
	}
	at := time.UnixMilli(record.At)
	if record.Role != role || record.SessionID != sessionID || now.Sub(at) >= window {
		return RenewalFailure{}, false, nil
	}
	return RenewalFailure{At: at, Err: sharedRenewalFailure(record.Error)}, true, nil
}

func (s *sharedRenewalFailures) deniedWithin(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.deniedAt.IsZero() && now.Sub(s.deniedAt) < sharedRenewalDeniedHold
}

func (s *sharedRenewalFailures) noteDenied(now time.Time, err error) {
	s.mu.Lock()
	first := s.deniedAt.IsZero()
	s.deniedAt = now
	s.mu.Unlock()
	if first {
		s.log.Warn("listener renewal failure records are not granted: each pod answers the grant guard from its own record alone",
			slog.String("bucket", bus.ListenerStateBucket), slog.String("keys", s.prefix+"*"), slog.String("error", err.Error()))
	}
}

func (s *sharedRenewalFailures) noteGranted() {
	s.mu.Lock()
	s.deniedAt = time.Time{}
	s.mu.Unlock()
}
