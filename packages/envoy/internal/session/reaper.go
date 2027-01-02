package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	envoyclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	reapStoredMessageCap = 500
	reapStoredReadBudget = 5 * time.Second
)

const (
	reaperAgeWarning     = "session reaper could not settle the session bucket's maximum age"
	reaperStreamWarning  = "session reaper could not read the notification stream's state"
	reaperDeleteWarning  = "session reaper kept a record it could not delete"
	reaperDeletedWarning = "session reaper deleted the record of a session that reached the gone horizon with no clean stop"
	reaperEndedNotice    = "session reaper deleted the record of a session whose path has ended"
)

type SessionReaper struct {
	Client              *bus.Client
	Reaped              *metrics.Counter
	StoredAfterLastSeen *metrics.Counter
	Known               *KnownSessions
	KnownWrites         bus.Sent
	DeleteConsumer      func(ctx context.Context, sessionID string)
	clock               envoyclock.Clock
}

type goneCandidate struct {
	sessionID string
	entry     SessionEntry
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
	stream, err := reaper.streamState(ctx)
	if err != nil {
		r.logger().Warn(reaperStreamWarning, slog.String("error", err.Error()))
	}
	readsEnd := reaper.clock.Now().Add(reapStoredReadBudget)
	reaped := 0
	for _, candidate := range candidates {
		judged, deleted, err := r.deleteGone(ctx, candidate, func(judged goneCandidate) error {
			return reaper.Known.recordLastHeartbeat(ctx, judged.sessionID, judged.entry, reaper.KnownWrites)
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
		stored, bounded := 0, true
		if stream != nil {
			stored, bounded = reaper.storedAfterLastSeen(ctx, judged.sessionID, judged.entry.UpdatedAt, *stream, readsEnd)
		}
		reaper.Reaped.Inc()
		reaper.StoredAfterLastSeen.Add(int64(stored))
		level, deletion := slog.LevelWarn, reaperDeletedWarning
		if judged.entry.PathEnded() {
			level, deletion = slog.LevelInfo, reaperEndedNotice
		}
		r.logger().Log(ctx, level, deletion,
			slog.String("session_id", judged.sessionID),
			slog.Int64("last_seen", judged.entry.UpdatedAt),
			slog.String("age", now.Sub(time.UnixMilli(judged.entry.UpdatedAt)).String()),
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
			entry:     cs.entry,
			revision:  r.cache.FenceFor(epoch, sessionID),
		})
	}
	return candidates
}

func (r *SessionRegistry) deleteGone(ctx context.Context, candidate goneCandidate, beforeDelete func(judged goneCandidate) error) (judged goneCandidate, deleted bool, err error) {
	r.mu.RLock()
	kv, epoch := r.watcher.Handle()
	r.mu.RUnlock()
	judged = candidate
	if judged.revision == 0 {
		revision, entry, err := r.judgeGone(ctx, kv, candidate.sessionID)
		if err != nil || revision == 0 {
			return judged, false, err
		}
		judged.revision, judged.entry = revision, entry
	}
	if beforeDelete != nil {
		if err := beforeDelete(judged); err != nil {
			return judged, false, err
		}
	}
	revision := judged.revision
	read, readAnswered, readErr := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) { return kv.ReadFromLeader(ctx, candidate.sessionID) })
	registration := readAnswered && readErr == nil && r.endsRegistration(candidate.sessionID, read, revision)
	r.mu.Lock()
	r.beginOwnDeleteLocked(candidate.sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(candidate.sessionID)
	_, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, candidate.sessionID, jetstream.LastRevision(revision))
	})
	if !answered {
		return judged, false, fmt.Errorf("delete session %s's record at revision %d: %w", candidate.sessionID, revision, err)
	}
	if bus.IsCASConflict(err) {
		return judged, false, nil
	}
	if err != nil {
		return judged, false, err
	}
	r.mu.Lock()
	r.cache.Evict(r.watcher, epoch, candidate.sessionID, revision+1)
	r.unlockAndNotify()
	if registration {
		eventline.NewSessionEnd(candidate.sessionID, eventline.SessionEndReaped).Write()
	}
	return judged, true, nil
}

func (r *SessionRegistry) judgeGone(ctx context.Context, kv bus.KeyValue, sessionID string) (revision uint64, entry SessionEntry, err error) {
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(sessionID) })
	eventline.APIError("SessionRegistry.judgeGone", "DIRECT.GET", err)
	if !answered {
		return 0, SessionEntry{}, fmt.Errorf("read session %s's record before deleting it: %w", sessionID, err)
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, SessionEntry{}, nil
	}
	if err != nil {
		return 0, SessionEntry{}, err
	}
	stored, err := DecodeEntry(sessionID, got.Value())
	if err != nil {
		return 0, SessionEntry{}, fmt.Errorf("judge session %s's record before deleting it: %w", sessionID, err)
	}
	if r.stateOf(stored, r.now()) != Gone {
		return 0, SessionEntry{}, nil
	}
	return got.Revision(), stored, nil
}

func (reaper SessionReaper) deleteConsumer(ctx context.Context, sessionID string) {
	if reaper.DeleteConsumer == nil {
		return
	}
	reaper.DeleteConsumer(ctx, sessionID)
}

func (reaper SessionReaper) streamState(ctx context.Context) (*nats.StreamState, error) {
	if reaper.Client == nil {
		return nil, nil
	}
	js := reaper.Client.JS()
	if js == nil {
		return nil, errors.New("the client has no JetStream context")
	}
	info, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	eventline.APIError("SessionReaper.streamState", "STREAM.INFO", err)
	if err != nil {
		return nil, err
	}
	return &info.State, nil
}

func (reaper SessionReaper) storedAfterLastSeen(ctx context.Context, sessionID string, lastSeen int64, stream nats.StreamState, readsEnd time.Time) (count int, bounded bool) {
	if stream.Msgs == 0 {
		return 0, false
	}
	if lastSeen <= 0 {
		return 0, true
	}
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, sessionID)
	for _, own := range bus.SessionOwnSubjects(sessionID) {
		walk := &storedWalk{reaper: reaper, after: time.UnixMilli(lastSeen), last: stream.LastSeq, readsEnd: readsEnd}
		complete := walk.countOwn(ctx, own)
		count += walk.counted
		bounded = bounded || walk.leftOut
		if !complete {
			return count, true
		}
	}
	return count, bounded
}

type storedWalk struct {
	reaper   SessionReaper
	after    time.Time
	last     uint64
	readsEnd time.Time
	reads    int
	counted  int
	leftOut  bool
}

type storedOutcome uint8

const (
	storedFound storedOutcome = iota
	storedNone
	storedStopped
)

func (w *storedWalk) countOwn(ctx context.Context, own string) (complete bool) {
	if !strings.ContainsAny(own, "*>") {
		return w.count(ctx, own)
	}
	if _, outcome := w.newest(ctx, own); outcome != storedFound {
		return outcome != storedStopped
	}
	subjects, outcome := storedRead(ctx, w, func(ctx context.Context) ([]string, error) {
		subjects, _, err := w.reaper.Client.StoredSubjects(ctx, own)
		return subjects, err
	})
	for _, subject := range subjects {
		if !bus.ConcreteSubject(subject) {
			w.leftOut = true
			continue
		}
		if !w.count(ctx, subject) {
			return false
		}
	}
	return outcome != storedStopped
}

func (w *storedWalk) newest(ctx context.Context, own string) (uint64, storedOutcome) {
	newest, outcome := storedRead(ctx, w, func(ctx context.Context) (bus.StoredMessage, error) {
		return w.reaper.Client.LastStoredMessage(ctx, own)
	})
	if outcome == storedFound && !newest.Time.After(w.after) {
		return 0, storedNone
	}
	return newest.Sequence, outcome
}

func (w *storedWalk) count(ctx context.Context, subject string) (complete bool) {
	newest, outcome := w.newest(ctx, subject)
	if outcome != storedFound {
		return outcome != storedStopped
	}
	end := min(newest, w.last)
	stored, outcome := storedRead(ctx, w, func(ctx context.Context) (bus.StoredMessage, error) {
		return w.reaper.Client.FirstStoredMessageSince(ctx, subject, w.after.Add(time.Nanosecond))
	})
	for outcome == storedFound && stored.Sequence <= end {
		w.counted++
		if stored.Sequence == end {
			break
		}
		next := stored.Sequence + 1
		stored, outcome = storedRead(ctx, w, func(ctx context.Context) (bus.StoredMessage, error) {
			return w.reaper.Client.NextStoredMessage(ctx, subject, next)
		})
	}
	return outcome != storedStopped
}

func storedRead[T any](ctx context.Context, w *storedWalk, read func(ctx context.Context) (T, error)) (T, storedOutcome) {
	var none T
	if w.reads >= reapStoredMessageCap || w.reaper.clock.Now().After(w.readsEnd) || ctx.Err() != nil {
		return none, storedStopped
	}
	w.reads++
	readCtx, cancel := w.reaper.clock.WithDeadline(ctx, w.readsEnd)
	defer cancel()
	shown, release := envoyclock.WithShownDeadline(readCtx)
	defer release()
	switch answer, err := read(shown); {
	case errors.Is(err, nats.ErrMsgNotFound):
		return none, storedNone
	case err != nil:
		return none, storedStopped
	default:
		return answer, storedFound
	}
}
