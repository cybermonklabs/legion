package session

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// OpenKnownSessions opens the envoy_known_sessions bucket if it exists, and starts the watcher
// that keeps its records in memory and the sweep (sweepUntilStopped) that gives back the memory of
// records that aged out and touches the records WithKnownSessionTouches names. It creates no
// bucket: the operator's `envoy-infra buckets` creates it, with a 30-day
// TTL (KnownSessionRetention) on file storage (bus.CopiedBucketConfig), and so does a test fixture
// on a server of its own (internal/bus/bustest). A bucket the server says it does not hold leaves
// the store answering no record and writing none until an attempt opens it (BucketMissing).
//
// A bucket that does not open - a listener whose NATS user may not open it, on a hub whose grant
// does not carry the bucket - is no error and stops no start: the store is returned, logs the one
// WARN below, answers no record and writes nothing, and goes on attempting the bucket in the
// background until one succeeds (repairUntilStopped). A refused request waits out the grant
// backoff even across a reconnect. If building the JetStream context fails, the caller receives
// the error and a nil *KnownSessions, which answers and writes nothing. ctx bounds the first
// attempt, the one the start waits on (openKnownBucket).
func OpenKnownSessions(ctx context.Context, conn *nats.Conn, options ...KnownSessionsOption) (*KnownSessions, error) {
	opts := knownSessionsOpts{
		replicas:   1,
		now:        time.Now,
		retryFirst: knownBucketRetryFirst,
		retryMax:   knownBucketRetryMax,
		openWait:   knownBucketOpenWait,
		serveWait:  knownBucketServeWait,
	}
	for _, o := range options {
		o(&opts)
	}
	// A connection that gives no JetStream context can open nothing, now or later. It is this
	// function's one error, read here so the caller is answered it rather than meeting it on
	// every attempt; each attempt builds a context of its own, on the connection it runs against.
	if _, err := knownJetStream(conn, opts.openWait); err != nil {
		return nil, err
	}
	s := newKnownSessions(conn, opts)
	kv, err := s.openBucket(ctx, conn)
	if err != nil {
		s.logger().Warn("the known-session bucket is not open; this listener answers no session's 30-day record and writes none until an attempt of its own opens the bucket",
			slog.String("bucket", bus.KnownSessionBucket), slog.String("error", err.Error()))
		wait := s.retryFirst
		if errors.Is(err, bus.ErrCopiedBucketGrantBackoff) || errors.Is(err, nats.ErrPermissionViolation) {
			wait = knownGrantWait(conn, err)
		}
		s.armRepair(wait)
	} else {
		s.startWatch(kv)
	}
	go s.sweepUntilStopped()
	return s, nil
}

// knownGrantWait reads the shared wait. A permission error not recorded there, for example a
// refused watcher create, or one whose recorded wait already ran out, still waits the client's
// backoff (bus.CopiedBucketNoGrantBackoffOf).
func knownGrantWait(conn *nats.Conn, err error) time.Duration {
	wait := bus.CopiedBucketGrantWait(conn, bus.KnownSessionBucket)
	if wait <= 0 && errors.Is(err, nats.ErrPermissionViolation) {
		return bus.CopiedBucketNoGrantBackoffOf(conn)
	}
	return wait
}

// openBucket makes one attempt to open the bucket on conn within ctx (openKnownBucket) and records
// whether it found the bucket missing (bucketMissing), which a write then reads: the start's
// attempt and the background repair's alike. A test's WithKnownSessionBucketWrap wraps the handle
// it opens.
func (s *KnownSessions) openBucket(ctx context.Context, conn *nats.Conn) (bus.KeyValue, error) {
	kv, err := openKnownBucket(ctx, conn, s.replicas, s.openWait, s.serveWait)
	if !errors.Is(err, bus.ErrCopiedBucketGrantBackoff) {
		s.bucketMissing.Store(errors.Is(err, bus.ErrBucketMissing))
	}
	if err == nil && s.bucketWrap != nil {
		kv = s.bucketWrap(kv)
	}
	return kv, err
}

// openKnownBucket makes one attempt to open the bucket on conn. The bucket is one a listener
// copies, which bus.EnsureKeyValue creates, with the retention and the copies the deployment asks
// for, only through a test fixture's connection (bus.CreateCopiedBucketsOn), and otherwise answers
// bus.ErrBucketMissing; the first attempt and the background repair's alike.
//
// The first read waits at most openWait (knownBucketOpenWait unless a test or a test build set
// another, WithKnownSessionOpenWait) and learns of a grant refusal immediately on a bus client's
// connection. Only a bucket the server says it does not hold goes through bus.EnsureKeyValue,
// which reports a missing bucket (or creates it for a test fixture, where each send of the create
// step waits the bus's resentWriteWait, the shorter of openWait through bus.WithResentWriteWait
// and bus.RequestTimeout: 2 s in every deployed build, and 10 s in a test build whose openWait is
// longer than RequestTimeout).
//
// The handle it returns waits serveWait (knownBucketServeWait, the wait the listener's other
// stores give their bucket calls, unless a test set another, WithKnownSessionServeWait), so writes
// and watches do not give up on a cluster that is merely slow. The caller's context and loss of the
// connection the write went out on also bound a write (RecordWithin, bus.BoundedOn). The open's
// shorter wait is for the attempt a start waits on, not the work that follows.
func openKnownBucket(ctx context.Context, conn *nats.Conn, replicas int, openWait, serveWait time.Duration) (bus.KeyValue, error) {
	opening, err := knownJetStream(conn, openWait)
	if err != nil {
		return bus.KeyValue{}, err
	}
	_, err = bus.ProbeCopiedBucket(ctx, opening, bus.KnownSessionBucket, func() (nats.KeyValue, error) {
		return opening.KeyValue(bus.KnownSessionBucket)
	})
	if errors.Is(err, nats.ErrBucketNotFound) {
		if _, err := bus.EnsureKeyValue(bus.WithResentWriteWait(ctx, openWait), conn, opening, &nats.KeyValueConfig{
			Bucket:   bus.KnownSessionBucket,
			TTL:      KnownSessionRetention,
			Replicas: replicas,
			Storage:  nats.FileStorage,
		}); err != nil {
			return bus.KeyValue{}, err
		}
	} else if err != nil {
		return bus.KeyValue{}, err
	}
	serving, err := conn.JetStream(nats.MaxWait(serveWait))
	if err != nil {
		return bus.KeyValue{}, err
	}
	return bus.OpenKeyValue(ctx, conn, serving, bus.KnownSessionBucket)
}
