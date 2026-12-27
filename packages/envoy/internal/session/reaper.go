package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	envoyclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/streamfloor"
)

const (
	reapStoredMessageCap = 500
	reapStoredReadBudget = 5 * time.Second
)

const (
	reaperAgeWarning     = "session reaper could not settle the session bucket's maximum age"
	reaperDeleteWarning  = "session reaper kept a record it could not delete"
	reaperDeletedWarning = "session reaper deleted the record of a session that reached the gone horizon with no clean stop"
)

type SessionReaper struct {
	Client              *bus.Client
	Reaped              *metrics.Counter
	StoredAfterLastSeen *metrics.Counter
	Known               *KnownSessions
	KnownWrites         bus.Sent
	DeleteConsumer      func(ctx context.Context, sessionID string)
	FloorBounds         streamfloor.Bounds
	clock               envoyclock.Clock
}

type goneCandidate struct {
	sessionID string
	lastSeen  int64
	revision  uint64
}

func (r *SessionRegistry) StartSessionReaper(ctx context.Context, interval time.Duration, reaper SessionReaper) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if ctx.Err() != nil {
				return
			}
			started := time.Now()
			reaped := r.ReapSessions(ctx, reaper)
			r.logger().Info("session reaper cycle",
				slog.Int("reaped", reaped),
				slog.Int64("elapsed_ms", time.Since(started).Milliseconds()),
			)
		}
	}()
	return done
}

func (r *SessionRegistry) ReapSessions(ctx context.Context, reaper SessionReaper) int {
	reaper.clock = cmp.Or[envoyclock.Clock](reaper.clock, envoyclock.Real())
	ageCtx, cancelAge := context.WithTimeout(ctx, bus.RequestTimeout)
	err := r.applyMaxAge(ageCtx)
	cancelAge()
	if err != nil {
		r.logger().Warn(reaperAgeWarning, slog.String("error", err.Error()))
	}
	now := r.now()
	candidates := r.goneCandidates(now)
	if len(candidates) == 0 {
		return 0
	}
	stream := reaper.streamState(ctx)
	readsEnd := reaper.clock.Now().Add(reapStoredReadBudget)
	reaped := 0
	for _, candidate := range candidates {
		deleted, err := r.deleteGone(ctx, candidate, func(judged goneCandidate) error {
			return reaper.Known.recordLastHeartbeat(ctx, judged.sessionID, judged.lastSeen, reaper.KnownWrites)
		})
		if err != nil {
			r.logger().Warn(reaperDeleteWarning,
				slog.String("session_id", candidate.sessionID),
				slog.String("error", err.Error()),
			)
			continue
		}
		if !deleted {
			continue
		}
		reaped++
		reaper.deleteConsumer(ctx, candidate.sessionID)
		stored, bounded := reaper.storedAfterLastSeen(ctx, candidate.sessionID, candidate.lastSeen, stream, readsEnd)
		reaper.Reaped.Inc()
		reaper.StoredAfterLastSeen.Add(int64(stored))
		r.logger().Warn(reaperDeletedWarning,
			slog.String("session_id", candidate.sessionID),
			slog.Int64("last_seen", candidate.lastSeen),
			slog.String("age", now.Sub(time.UnixMilli(candidate.lastSeen)).String()),
			slog.Int("messages_stored_after_last_seen", stored),
			slog.Bool("messages_stored_after_last_seen_bounded", bounded),
		)
	}
	return reaped
}

func (r *SessionRegistry) goneCandidates(now time.Time) []goneCandidate {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, epoch := r.watcher.Handle()
	var candidates []goneCandidate
	for sessionID, cs := range r.cache.All() {
		if r.stateOf(cs.entry, now) != Gone {
			continue
		}
		candidates = append(candidates, goneCandidate{
			sessionID: sessionID,
			lastSeen:  cs.entry.UpdatedAt,
			revision:  r.cache.FenceFor(epoch, sessionID),
		})
	}
	return candidates
}

func (r *SessionRegistry) deleteGone(ctx context.Context, candidate goneCandidate, beforeDelete func(judged goneCandidate) error) (bool, error) {
	r.mu.RLock()
	kv, epoch := r.watcher.Handle()
	r.mu.RUnlock()
	judged := candidate
	if judged.revision == 0 {
		revision, lastSeen, err := r.judgeGone(ctx, kv, candidate.sessionID)
		if err != nil || revision == 0 {
			return false, err
		}
		judged.revision, judged.lastSeen = revision, lastSeen
	}
	if beforeDelete != nil {
		if err := beforeDelete(judged); err != nil {
			return false, err
		}
	}
	revision := judged.revision
	r.mu.Lock()
	r.beginOwnDeleteLocked(candidate.sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(candidate.sessionID)
	_, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, candidate.sessionID, jetstream.LastRevision(revision))
	})
	if !answered {
		return false, fmt.Errorf("delete session %s's record at revision %d: %w", candidate.sessionID, revision, err)
	}
	if bus.IsCASConflict(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	r.cache.Evict(r.watcher, epoch, candidate.sessionID, revision+1)
	r.unlockAndNotify()
	return true, nil
}

func (r *SessionRegistry) judgeGone(ctx context.Context, kv bus.KeyValue, sessionID string) (revision uint64, lastSeen int64, err error) {
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(sessionID) })
	if !answered {
		return 0, 0, fmt.Errorf("read session %s's record before deleting it: %w", sessionID, err)
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	stored, err := DecodeEntry(sessionID, got.Value())
	if err != nil {
		return 0, 0, fmt.Errorf("judge session %s's record before deleting it: %w", sessionID, err)
	}
	if r.stateOf(stored, r.now()) != Gone {
		return 0, 0, nil
	}
	return got.Revision(), stored.UpdatedAt, nil
}

func (reaper SessionReaper) deleteConsumer(ctx context.Context, sessionID string) {
	if reaper.DeleteConsumer == nil {
		return
	}
	reaper.DeleteConsumer(ctx, sessionID)
}

func (reaper SessionReaper) streamState(ctx context.Context) nats.StreamState {
	if reaper.Client == nil {
		return nats.StreamState{}
	}
	js := reaper.Client.JS()
	if js == nil {
		return nats.StreamState{}
	}
	info, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return nats.StreamState{}
	}
	return info.State
}

func (reaper SessionReaper) storedAfterLastSeen(ctx context.Context, sessionID string, lastSeen int64, stream nats.StreamState, readsEnd time.Time) (count int, bounded bool) {
	if reaper.Client == nil || stream.LastSeq == 0 || lastSeen <= 0 {
		return 0, false
	}
	reaper.clock = cmp.Or[envoyclock.Clock](reaper.clock, envoyclock.Real())
	if !reaper.clock.Now().Before(readsEnd) || ctx.Err() != nil {
		return 0, true
	}
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, sessionID)
	readCtx, cancel := reaper.clock.WithDeadline(ctx, readsEnd)
	defer cancel()
	shown, release := envoyclock.WithShownDeadline(readCtx)
	defer release()
	from, _, err := reaper.Client.SequenceAt(shown, time.UnixMilli(lastSeen).Add(time.Nanosecond))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, false
	}
	if err != nil {
		return 0, true
	}
	floor, err := reaper.Client.CachedReadFloor(shown, reaper.FloorBounds)
	if err != nil {
		return 0, true
	}
	if !floor.Admits(from) {
		from, bounded = floor.Seq, true
	}
	for _, subject := range contracts.TopicForms(contracts.LegacyAgentSubject(sessionID)) {
		walk := &storedWalk{reaper: reaper, subject: subject, floor: floor, last: stream.LastSeq, readsEnd: readsEnd}
		stored, partial := walk.count(shown, from)
		count += stored
		if partial {
			return count, true
		}
	}
	return count, bounded
}

type storedWalk struct {
	reaper   SessionReaper
	subject  string
	floor    streamfloor.Floor
	last     uint64
	readsEnd time.Time
	reads    int
}

type storedOutcome uint8

const (
	storedFound storedOutcome = iota
	storedNone
	storedStopped
)

func (w *storedWalk) count(ctx context.Context, from uint64) (count int, partial bool) {
	for seq := from; seq <= w.last; {
		stored, outcome := w.next(ctx, seq)
		if outcome != storedFound {
			return count, outcome == storedStopped
		}
		count++
		seq = stored.Sequence + 1
	}
	return count, false
}

func (w *storedWalk) next(ctx context.Context, seq uint64) (bus.StoredMessage, storedOutcome) {
	if w.reads >= reapStoredMessageCap || w.reaper.clock.Now().After(w.readsEnd) || ctx.Err() != nil {
		return bus.StoredMessage{}, storedStopped
	}
	w.reads++
	readCtx, cancel := w.reaper.clock.WithDeadline(ctx, w.readsEnd)
	defer cancel()
	shown, release := envoyclock.WithShownDeadline(readCtx)
	defer release()
	stored, err := w.reaper.Client.NextStoredMessageAbove(shown, w.floor, w.subject, seq)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return bus.StoredMessage{}, storedNone
	case err != nil:
		return bus.StoredMessage{}, storedStopped
	case stored.Sequence > w.last:
		return bus.StoredMessage{}, storedNone
	}
	return stored, storedFound
}
