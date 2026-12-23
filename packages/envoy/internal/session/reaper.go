package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// reapStoredMessageCap is the read cap: it bounds the reads one walk makes on one subject, its
// seek's reads included (storedWalk). A reaped session's stored-message count walks each form of
// its agent subject, so it can make twice the cap's reads while both forms are read.
// reapStoredReadBudget is the pass-wide read budget: the time a whole pass spends on those counts,
// measured on one clock (readBudget). A pass holds no caller's deadline, but it shares one bus
// with every delivery this listener makes, and counts that read a whole retention window per
// record would take that bus away from them. Each read is cancelled at the read budget's deadline
// as well, on the same clock, since a stored-message read waits 10 s of its own otherwise
// (bus.Client.NextStoredMessage), which is twice the budget for every count a pass makes. A count
// that stopped at either bound says so on its log line, so the number is never read as the whole
// of what was stored.
const (
	reapStoredMessageCap = 500
	reapStoredReadBudget = 5 * time.Second
)

const (
	reaperAgeWarning    = "session reaper could not settle the session bucket's maximum age"
	reaperDeleteWarning = "session reaper kept a record it could not delete"
)

// SessionReaper is what a pass of the session reaper reads the stream through, counts on, and
// deletes a reaped session's consumer with. A zero value counts nothing, reads nothing and
// deletes no consumer: the pass still deletes and logs, which is what a test that cares only
// about the deletes builds.
type SessionReaper struct {
	Client              *bus.Client
	Reaped              *metrics.Counter
	StoredAfterLastSeen *metrics.Counter
	Known               *KnownSessions
	KnownWrites         bus.Sent
	DeleteConsumer      func(ctx context.Context, sessionID string)
}

type goneCandidate struct {
	sessionID string
	lastSeen  int64
	revision  uint64
}

// StartSessionReaper runs a pass at each tick of interval until ctx ends, and returns a channel
// closed once it has returned: a pass in flight when ctx ends finishes first, as store's reapers
// do (store.Registry.StartReaper). The listener's shutdown waits on it before it drains NATS,
// since a pass reads and writes the bus.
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

// ReapSessions is one pass of the session reaper, and returns how many records it deleted.
//
// It first writes the deployment's maximum age on the bucket and reads back the age the bucket
// really carries (applyMaxAge), so an age raised or rolled back by another process reaches this
// listener within one pass and with no restart, and a record stands for as long as the deployment
// says before the bucket's own backstop drops it.
//
// Then it deletes every record past the gone horizon, each at exactly the revision the pass
// judged (deleteGone). A session that registered again in between keeps its record: the delete is
// refused, the pass counts and logs nothing for it, and the next pass judges the new record on
// its own age. Only a delete that succeeded is logged and counted, so the line and the counter
// name sessions whose records this listener really took away.
//
// Before each delete it writes the judged record's heartbeat, its UpdatedAt, into the session's
// known-session record where that record holds an older last_seen (SessionReaper.Known,
// KnownSessions.recordLastHeartbeat), so a send to the session and its stopped answer, which read
// that record once the entry is gone, answer the session's last heartbeat. A write that did not
// land keeps the entry, logged, for the next pass to write and delete again; a delete that loses
// after the write landed keeps the entry of the session that came back, and the record keeps
// the heartbeat written, which is no later than that registration's.
//
// The consumer of each record the pass deleted is deleted with it (SessionReaper.DeleteConsumer),
// so a session's consumer lives as long as its session: a record kept, whether because the delete
// was refused or because the session is live or unresponsive, keeps its consumer and the position
// it holds. A session that registered again between this pass's record delete and that consumer
// delete keeps one too: the deleter confirms against the leader of the session bucket's stream
// that no record stands before it removes anything, records the consumer's resume floor, and
// after the delete reads the record again and gives the consumer back, at that floor, to a
// session whose record is there (cmd/listener's sessionDelivery.deleteConsumer), since the pass
// deleted the record of the session it judged gone and not of the one that registered after it.
//
// Nothing here fails the pass: an age it could not write, a bucket that did not answer a delete
// and a stored-message count that failed are each logged and the pass goes on, since the next
// tick asks the same questions again. A consumer the deleter could not remove is logged by that
// deleter and reported to the pass not at all: the consumer stands until the stream's inactive
// threshold takes it, as every session consumer did before, and the records behind this one are
// reaped whatever became of it.
func (r *SessionRegistry) ReapSessions(ctx context.Context, reaper SessionReaper) int {
	return r.reapSessions(ctx, reaper, envoyclock.Real())
}

// reaperClock is the module clock used for both stored-read budget arithmetic and cancellation.
type reaperClock interface {
	Now() time.Time
	WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc)
}

// reapSessions is ReapSessions with the pass's read budget measured and enforced on clk.
func (r *SessionRegistry) reapSessions(ctx context.Context, reaper SessionReaper, clk reaperClock) int {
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
	// One budget for the whole pass, not one per record: a pass that reaped sixty records with a
	// budget each could spend sixty times it on the one bus every delivery this listener makes
	// crosses, and the next tick would already be due. The deadline and every read's cancellation
	// use the same clock, independently of the registry's record-age clock.
	budget := readBudget{clock: clk, deadline: clk.Now().Add(reapStoredReadBudget)}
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
		stored, bounded := reaper.storedAfterLastSeen(ctx, candidate.sessionID, candidate.lastSeen, stream, budget)
		reaper.Reaped.Inc()
		reaper.StoredAfterLastSeen.Add(int64(stored))
		r.logger().Warn("session reaper deleted the record of a session that reached the gone horizon with no clean stop",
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

func (reaper SessionReaper) storedAfterLastSeen(ctx context.Context, sessionID string, lastSeen int64, stream nats.StreamState, budget readBudget) (count int, bounded bool) {
	if reaper.Client == nil || stream.LastSeq == 0 || lastSeen <= 0 {
		return 0, false
	}
	for _, subject := range contracts.TopicForms(contracts.LegacyAgentSubject(sessionID)) {
		stored, partial := reaper.storedOnAfter(ctx, subject, lastSeen, stream, budget)
		count += stored
		if partial {
			return count, true
		}
	}
	return count, false
}

func (reaper SessionReaper) storedOnAfter(ctx context.Context, subject string, lastSeen int64, stream nats.StreamState, budget readBudget) (count int, bounded bool) {
	walk := &storedWalk{
		reaper:  reaper,
		subject: subject,
		after:   time.UnixMilli(lastSeen),
		stream:  stream,
		budget:  budget,
	}
	first, outcome := walk.firstAfter(ctx)
	if outcome != storedFound {
		return 0, outcome != storedNone
	}
	for seq := first; seq <= stream.LastSeq; {
		stored, outcome := walk.next(ctx, seq)
		if outcome != storedFound {
			return count, outcome == storedStopped
		}
		count++
		seq = stored.Sequence + 1
	}
	return count, false
}

// readBudget is the pass-wide absolute deadline for stored-message counts (reapStoredReadBudget)
// and the module clock that both measures what remains and cancels each read at that deadline.
type readBudget struct {
	clock    reaperClock
	deadline time.Time
}

// left is how long the budget has left on its clock; below zero once it has run out.
func (b readBudget) left() time.Duration { return b.deadline.Sub(b.clock.Now()) }

// storedWalk is one reaped session's walk of the notification stream: what it looks for, and what
// it has left to look with. The seek and the count share one walk, so the read cap bounds the
// whole of its reading on its subject and not each phase of it; the read budget is the pass's,
// shared by every walk the pass makes.
type storedWalk struct {
	reaper  SessionReaper
	subject string
	after   time.Time
	stream  nats.StreamState
	budget  readBudget
	reads   int
}

type storedOutcome uint8

const (
	storedFound storedOutcome = iota
	storedNone
	// storedStopped: the read cap (reapStoredMessageCap), the pass-wide read budget's deadline
	// (reapStoredReadBudget), ctx, or a read that failed ended the walk, so what it counted is a
	// part of what was stored.
	storedStopped
)

// next reads the first message at or after seq on the walk's subject, and spends one of the
// walk's reads against the read cap (reapStoredMessageCap). Each read is also cancelled at the
// pass-wide read budget's deadline (readBudget, reapStoredReadBudget), on that budget's clock: the
// pass carries no caller's deadline, and a stored-message read given none waits out its own 10 s
// (bus.Client's storedMessageWait), twice the time budget of every count a pass makes.
//
// A message past the last sequence the pass read for the stream is one stored since that read,
// which this count does not reach for: it is the end of the walk, as no message at all is.
func (w *storedWalk) next(ctx context.Context, seq uint64) (bus.StoredMessage, storedOutcome) {
	if w.reads >= reapStoredMessageCap || w.budget.left() < 0 || ctx.Err() != nil {
		return bus.StoredMessage{}, storedStopped
	}
	w.reads++
	readCtx, cancel := w.budget.clock.WithDeadline(ctx, w.budget.deadline)
	defer cancel()
	shown, release := envoyclock.WithShownDeadline(readCtx)
	defer release()
	stored, err := w.reaper.Client.NextStoredMessage(shown, w.subject, seq)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return bus.StoredMessage{}, storedNone
	case err != nil:
		return bus.StoredMessage{}, storedStopped
	case stored.Sequence > w.stream.LastSeq:
		return bus.StoredMessage{}, storedNone
	}
	return stored, storedFound
}

func (w *storedWalk) firstAfter(ctx context.Context) (uint64, storedOutcome) {
	lo, stride := w.stream.FirstSeq, uint64(1)
	var hi uint64
	for hi == 0 {
		if lo > w.stream.LastSeq {
			return lo, storedFound
		}
		seq := w.stream.LastSeq
		if gap := w.stream.LastSeq - lo; stride-1 < gap {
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
