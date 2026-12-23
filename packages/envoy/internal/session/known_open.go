package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func OpenKnownSessions(ctx context.Context, conn *nats.Conn, options ...KnownSessionsOption) (*KnownSessions, error) {
	opts := knownSessionsDefaults()
	for _, o := range options {
		o(&opts)
	}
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

func knownSessionsDefaults() knownSessionsOpts {
	return knownSessionsOpts{
		replicas:   1,
		now:        time.Now,
		retryFirst: knownBucketRetryFirst,
		retryMax:   knownBucketRetryMax,
		openWait:   knownBucketOpenWait,
		serveWait:  knownBucketServeWait,
	}
}

func knownGrantWait(conn *nats.Conn, err error) time.Duration {
	wait := bus.CopiedBucketGrantWait(conn, bus.KnownSessionBucket)
	if wait <= 0 && errors.Is(err, nats.ErrPermissionViolation) {
		return bus.CopiedBucketNoGrantBackoffOf(conn)
	}
	return wait
}

// openBucket makes one attempt to open the bucket on conn within ctx (openKnownBucket) and records
// whether it found the bucket missing (bucketMissing), which a write then reads: the start's
// attempt and the background repair's alike. It builds the attempt's JetStream context, whose
// requests wait the store's openWait (knownJetStream), and hands it to a test's
// withKnownSessionOpenings before the attempt sends anything through it. A test's
// WithKnownSessionBucketWrap wraps the handle it opens.
func (s *KnownSessions) openBucket(ctx context.Context, conn *nats.Conn) (bus.KeyValue, error) {
	var kv bus.KeyValue
	opening, err := knownJetStream(conn, s.openWait)
	if err == nil {
		if s.openings != nil {
			s.openings(opening)
		}
		kv, err = openKnownBucket(ctx, conn, s.replicas, opening, s.serveWait)
	}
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
// The first read goes through opening, so it waits at most the wait opening was built with
// (knownJetStream: the store's openWait, knownBucketOpenWait unless a test or a test build set
// another, WithKnownSessionOpenWait) or until ctx ends (bus.Bounded): nats.go's request takes no
// context, and the background repair holds repairMu until this read ends. It learns of a grant
// refusal immediately on a bus client's connection. Only a bucket the server says it does not hold
// goes through bus.EnsureKeyValue, which reports a missing bucket (or creates it for a test
// fixture).
//
// The handle it returns waits serveWait (knownBucketServeWait, the wait the listener's other
// stores give their bucket calls, unless a test set another, WithKnownSessionServeWait) for each
// call whose context names no deadline, so a write does not give up on a cluster that is merely
// slow: its legacy handle through the JetStream context's MaxWait, and its jetstream handle, which
// a write under its caller's context goes through, through that handle's default timeout
// (bus.OpenKeyValueWaiting), where such a call would otherwise wait the client's request wait. The
// watcher's Rewatch opens the bucket again with the same waits (startWatch). The caller's context
// and loss of the connection the write went out on also bound a write (RecordWithin,
// bus.BoundedOn). The open's shorter wait is for the attempt a start waits on, not the work that
// follows. Two of the open's errors name the request that failed: a lookup that failed for any
// reason but a missing bucket ("look up the known-session bucket"), and the open of the serving
// handle ("open the known-session bucket's serving handle"), which the store's "bucket is not
// open" WARN carries; the errors they wrap stay matchable (errors.Is), a refused grant's among
// them. What bus.EnsureKeyValue answers for a missing bucket carries no prefix of its own: the
// server's "bucket not found", and any error of the create or the re-read it makes on a fixture's
// connection. Nor does a serving JetStream context this function cannot build.
func openKnownBucket(ctx context.Context, conn *nats.Conn, replicas int, opening nats.JetStreamContext, serveWait time.Duration) (bus.KeyValue, error) {
	_, err := bus.ProbeCopiedBucket(ctx, opening, bus.KnownSessionBucket, func() (nats.KeyValue, error) {
		kv, _, err := bus.Bounded(ctx, nil, func() (nats.KeyValue, error) {
			return opening.KeyValue(bus.KnownSessionBucket)
		})
		return kv, err
	})
	if errors.Is(err, nats.ErrBucketNotFound) {
		if _, err := bus.EnsureKeyValue(ctx, conn, opening, &nats.KeyValueConfig{
			Bucket:   bus.KnownSessionBucket,
			TTL:      KnownSessionRetention,
			Replicas: replicas,
			Storage:  nats.FileStorage,
		}); err != nil {
			return bus.KeyValue{}, err
		}
	} else if err != nil {
		return bus.KeyValue{}, fmt.Errorf("look up the known-session bucket: %w", err)
	}
	serving, err := bus.JetStreamOn(conn, nats.MaxWait(serveWait))
	if err != nil {
		return bus.KeyValue{}, err
	}
	kv, err := bus.OpenKeyValueWaiting(ctx, conn, serving, bus.KnownSessionBucket, serveWait)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open the known-session bucket's serving handle: %w", err)
	}
	return kv, nil
}
