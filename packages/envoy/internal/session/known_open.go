package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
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
		attrs := []any{slog.String("bucket", bus.KnownSessionBucket), slog.String("error", err.Error())}
		if errors.Is(err, bus.ErrBucketMissing) {
			attrs = append(attrs, slog.String("action", opts.repair.String()))
		}
		s.logger().Warn("the known-session bucket is not open; this listener answers no session's 30-day record and writes none until an attempt of its own opens the bucket", attrs...)
		wait := s.retryFirst
		if errors.Is(err, bus.ErrCopiedBucketGrantBackoff) || errors.Is(err, nats.ErrPermissionViolation) {
			wait = knownGrantWait(conn, err)
		}
		s.armRepair(wait)
	} else {
		s.startWatch(kv)
		go s.awaitFirstRead()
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

func (s *KnownSessions) openBucket(ctx context.Context, conn *nats.Conn) (bus.KeyValue, error) {
	var kv bus.KeyValue
	opening, err := knownJetStream(conn, s.openWait)
	if err == nil {
		kv, err = openKnownBucket(ctx, conn, s.replicas, s.hooks.opening(opening), s.serveWait)
	}
	if !errors.Is(err, bus.ErrCopiedBucketGrantBackoff) {
		s.bucketMissing.Store(errors.Is(err, bus.ErrBucketMissing))
	}
	if err == nil {
		kv = s.bucketWrap.Apply(kv)
	}
	return kv, err
}

func openKnownBucket(ctx context.Context, conn *nats.Conn, replicas int, opening nats.JetStreamContext, serveWait time.Duration) (bus.KeyValue, error) {
	_, err := bus.ProbeCopiedBucket(ctx, opening, bus.KnownSessionBucket, func() (nats.KeyValue, error) {
		kv, _, err := bus.Bounded(ctx, nil, func() (nats.KeyValue, error) {
			return opening.KeyValue(bus.KnownSessionBucket)
		})
		eventline.APIError("openKnownBucket", "STREAM.INFO", err)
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
