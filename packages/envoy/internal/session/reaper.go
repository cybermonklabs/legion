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
)

const (
	reapStoredMessageCap = 500
	reapStoredReadBudget = 5 * time.Second
)

const (
	reaperAgeWarning     = "session reaper could not settle the session bucket's maximum age"
	reaperListWarning    = "session reaper could not list the subjects that hold a message under a project or a per-session form, so its counts leave them out"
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
	round, err := reaper.storedRound(ctx)
	if err != nil {
		r.logger().Warn(reaperListWarning, slog.String("error", err.Error()))
	}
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
		stored, bounded := reaper.storedAfterLastSeen(ctx, candidate.sessionID, candidate.lastSeen, round)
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

type storedRound struct {
	stream   nats.StreamState
	readsEnd time.Time
	own      map[string][]string
	unlisted bool
}

func (reaper SessionReaper) storedRound(ctx context.Context) (storedRound, error) {
	round := storedRound{stream: reaper.streamState(ctx), readsEnd: reaper.clock.Now().Add(reapStoredReadBudget)}
	if round.stream.LastSeq == 0 {
		return round, nil
	}
	filters := []string{contracts.AgentTopicPrefix + "*.*"}
	for _, prefix := range contracts.PerSessionFormPrefixes() {
		filters = append(filters, prefix+">")
	}
	listCtx, cancel := reaper.clock.WithDeadline(ctx, round.readsEnd)
	defer cancel()
	shown, release := envoyclock.WithShownDeadline(listCtx)
	defer release()
	own, _, err := reaper.Client.StoredSessionSubjects(shown, filters...)
	round.own, round.unlisted = own, err != nil
	return round, err
}

func (reaper SessionReaper) storedAfterLastSeen(ctx context.Context, sessionID string, lastSeen int64, round storedRound) (count int, bounded bool) {
	if round.stream.LastSeq == 0 || lastSeen <= 0 {
		return 0, false
	}
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, sessionID)
	for _, subject := range append([]string{contracts.LegacyAgentSubject(sessionID)}, round.own[sessionID]...) {
		stored, partial := reaper.storedOnAfter(ctx, subject, time.UnixMilli(lastSeen), round)
		count += stored
		if partial {
			return count, true
		}
	}
	return count, round.unlisted
}

func (reaper SessionReaper) storedOnAfter(ctx context.Context, subject string, after time.Time, round storedRound) (count int, bounded bool) {
	walk := &storedWalk{reaper: reaper, subject: subject, after: after, first: round.stream.FirstSeq, readsEnd: round.readsEnd}
	newest, outcome := walk.newest(ctx)
	if outcome != storedFound {
		return 0, outcome == storedStopped
	}
	if !newest.Time.After(after) {
		return 0, false
	}
	walk.last = min(newest.Sequence, round.stream.LastSeq)
	first, outcome := walk.firstAfter(ctx)
	if outcome != storedFound {
		return 0, outcome != storedNone
	}
	for seq := first; seq <= walk.last; {
		stored, outcome := walk.next(ctx, seq)
		if outcome != storedFound {
			return count, outcome == storedStopped
		}
		count++
		seq = stored.Sequence + 1
	}
	return count, false
}

type storedWalk struct {
	reaper      SessionReaper
	subject     string
	after       time.Time
	first, last uint64
	readsEnd    time.Time
	reads       int
}

type storedOutcome uint8

const (
	storedFound storedOutcome = iota
	storedNone
	storedStopped
)

func (w *storedWalk) newest(ctx context.Context) (bus.StoredMessage, storedOutcome) {
	return w.ask(ctx, w.reaper.Client.LastStoredMessage)
}

func (w *storedWalk) next(ctx context.Context, seq uint64) (bus.StoredMessage, storedOutcome) {
	if w.reads >= reapStoredMessageCap {
		return bus.StoredMessage{}, storedStopped
	}
	w.reads++
	stored, outcome := w.ask(ctx, func(ctx context.Context, subject string) (bus.StoredMessage, error) {
		return w.reaper.Client.NextStoredMessage(ctx, subject, seq)
	})
	if outcome == storedFound && stored.Sequence > w.last {
		return bus.StoredMessage{}, storedNone
	}
	return stored, outcome
}

func (w *storedWalk) ask(ctx context.Context, read func(ctx context.Context, subject string) (bus.StoredMessage, error)) (bus.StoredMessage, storedOutcome) {
	if w.reaper.clock.Now().After(w.readsEnd) || ctx.Err() != nil {
		return bus.StoredMessage{}, storedStopped
	}
	readCtx, cancel := w.reaper.clock.WithDeadline(ctx, w.readsEnd)
	defer cancel()
	shown, release := envoyclock.WithShownDeadline(readCtx)
	defer release()
	switch stored, err := read(shown, w.subject); {
	case errors.Is(err, nats.ErrMsgNotFound):
		return bus.StoredMessage{}, storedNone
	case err != nil:
		return bus.StoredMessage{}, storedStopped
	default:
		return stored, storedFound
	}
}

func (w *storedWalk) firstAfter(ctx context.Context) (uint64, storedOutcome) {
	lo, stride := w.first, uint64(1)
	var hi uint64
	for hi == 0 {
		if lo > w.last {
			return lo, storedFound
		}
		seq := w.last
		if gap := w.last - lo; stride-1 < gap {
			seq = lo + stride - 1
		}
		stored, outcome := w.next(ctx, seq)
		switch {
		case outcome == storedStopped:
			return 0, storedStopped
		case outcome == storedNone || stored.Time.After(w.after):
			if seq == lo {
				return lo, storedFound
			}
			hi = seq
		default:
			lo = stored.Sequence + 1
			stride *= 2
		}
	}
	for lo < hi {
		mid := lo + (hi-lo)/2
		stored, outcome := w.next(ctx, mid)
		switch {
		case outcome == storedStopped:
			return 0, storedStopped
		case outcome == storedNone || stored.Time.After(w.after):
			hi = mid
		default:
			lo = stored.Sequence + 1
		}
	}
	return lo, storedFound
}
