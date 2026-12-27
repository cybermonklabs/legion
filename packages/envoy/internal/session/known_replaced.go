package session

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/store"
)

// ErrNoKnownRecord is RecordReplacedWithin's error for a session that the bucket holds no record of.
var ErrNoKnownRecord = errors.New("session: the known-session bucket holds no record of the session")

// RecordReplacedWithin adds replaced to the sessions that sessionID's record says it replaced
// (KnownSession.Replaced), and answers the whole list as the bucket holds it. It answers an error
// wherever the bucket does not hold replaced on that record after it: the bucket is not open, it
// holds no record of sessionID or one that cannot be decoded, or the write did not land.
func (s *KnownSessions) RecordReplacedWithin(ctx context.Context, sessionID, replaced string, sent kvchunk.Sent) ([]string, error) {
	watcher := s.watch()
	if watcher == nil {
		return nil, ErrKnownSessionsUnavailable
	}
	fail := func(err error) ([]string, error) {
		return nil, fmt.Errorf("session: record on the known-session record of %s that it replaced %s: %w", sessionID, replaced, err)
	}
	for attempt := 1; ; attempt++ {
		kv, epoch := watcher.Handle()
		stored, err := kv.ReadFromLeader(ctx, sessionID)
		switch {
		case err != nil && knownBucketGone(ctx, kv):
			return fail(ErrKnownSessionsUnavailable)
		case err != nil:
			return fail(err)
		case stored.Kind != bus.LeaderPut:
			return fail(ErrNoKnownRecord)
		}
		value, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, stored.Value, stored.Revision)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			return fail(ErrNoKnownRecord)
		case err != nil:
			return fail(fmt.Errorf("read it whole: %w", err))
		}
		var record KnownSession
		unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
		if err != nil {
			return fail(fmt.Errorf("decode it: %w", err))
		}
		if slices.Contains(record.Replaced, replaced) {
			return record.Replaced, nil
		}
		record.Replaced = append(record.Replaced, replaced)
		buf, err := store.EncodeKeeping(record, unknown)
		if err != nil {
			return fail(err)
		}
		written, err := s.writeRecord(ctx, watcher, kv, epoch, sessionID, record, buf, unknown, layout, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
			return kv.UpdateWithin(ctx, sessionID, value, revision)
		}, sent)
		switch {
		case err == nil && written.Stored:
			return record.Replaced, nil
		case err == nil && attempt == knownKeepAttempts:
			return fail(fmt.Errorf("another write landed before each of %d writes", knownKeepAttempts))
		case err != nil && (attempt == knownKeepAttempts || ctx.Err() != nil || errors.Is(err, bus.ErrRefused) || errors.Is(err, ErrKnownSessionsUnavailable)):
			return fail(err)
		}
	}
}

// ReplacedBy is the sessions whose records say that they replaced sessionID, sorted, as this
// listener's copy of the bucket holds them. It does not judge whose sessions they are.
func (s *KnownSessions) ReplacedBy(sessionID string) []string {
	if !s.Opened() {
		return nil
	}
	cutoff := s.cutoff()
	var replacing []string
	s.mu.RLock()
	for key, row := range s.records.All() {
		if row.extra != nil && row.LastSeen >= cutoff && slices.Contains(row.extra.replaced, sessionID) {
			replacing = append(replacing, key)
		}
	}
	s.mu.RUnlock()
	slices.Sort(replacing)
	return replacing
}
