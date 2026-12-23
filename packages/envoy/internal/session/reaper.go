// The session reaper: the one loop that deletes a session's registration record, and the one
// place a session's absence from the bucket is decided. Nothing else may delete a record for a
// session that stopped answering - a lookup, a publish, a role-lane delivery and the role reaper
// all read a state instead (StateOf) - so a session that is merely unresponsive keeps its record,
// its claims and its messages until it is gone, and only this pass takes that record away.

package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// reapStoredMessageCap bounds the reads one reaped session's stored-message count makes on each
// form of its agent subject (so twice the cap per session while both forms are read), and
// reapStoredReadBudget bounds the time a whole pass spends on those counts. A pass holds no
// caller's deadline, but it shares one bus with every delivery this listener makes, and counts
// that read a whole retention window per record would take that bus away from them. Each read is
// held to the pass's own deadline as well, since a stored-message read waits 10 s of its own
// otherwise (bus.Client.NextStoredMessage), which is twice the budget for every count a pass
// makes. A count that stopped at either bound says so on its log line, so the number is never
// read as the whole of what was stored.
const (
	reapStoredMessageCap = 500
	reapStoredReadBudget = 5 * time.Second
)

// SessionReaper is what a pass of the session reaper reads the stream through, counts on, and
// deletes a reaped session's consumer with. A zero value counts nothing, reads nothing and
// deletes no consumer: the pass still deletes and logs, which is what a test that cares only
// about the deletes builds.
type SessionReaper struct {
	// Client reads the notification stream for the messages stored for a session the pass
	// deleted (storedAfterLastSeen). Nil leaves that count out and the log line's at zero.
	Client *bus.Client
	// Reaped counts the sessions that reached the gone horizon with no clean stop: one per
	// record this pass deleted. A session that unregistered itself leaves no record and is
	// counted nowhere.
	Reaped *metrics.Counter
	// StoredAfterLastSeen counts their messages stored after their last registration. It is not
	// a count of unread messages: the listener keeps no read receipt, so a message the session
	// took over its own subscription before it stalled and one it never saw are the same message
	// here.
	StoredAfterLastSeen *metrics.Counter
	// Known is the known-session store a gone entry's last heartbeat is written to before the
	// entry is deleted (KnownSessions.recordLastHeartbeat), and KnownWrites the series each bucket
	// write of that record write is counted on as it is sent. A nil Known writes no heartbeat, and a
	// nil KnownWrites counts nothing.
	Known       *KnownSessions
	KnownWrites bus.Sent
	// DeleteConsumer deletes the session consumer of a record this pass deleted, so a session's
	// consumer dies with its session rather than standing until the stream's inactive threshold
	// takes it (bus.SessionConsumers.Delete), which is the backstop for a session no pass ever
	// sees. It is called for a record the pass really deleted and for no other: a session that
	// registered again between the decision and the delete keeps its record and its consumer, as
	// does one that is merely live or unresponsive. Nil deletes nothing. The pass's own context
	// is handed to it, and the caller bounds the call as it bounds its other consumer calls
	// (cmd/listener sessionDelivery.deleteConsumer): a pass carries no caller's deadline, and the
	// records behind this one are not held up by a server that does not answer.
	//
	// It answers nothing, because the body behind it answers nothing: it logs what became of the
	// consumer - kept, deleted, or a call the server refused - and the pass has nothing to add
	// to those lines and nothing to decide on them.
	DeleteConsumer func(ctx context.Context, sessionID string)
}

// goneCandidate is one record a pass judged gone, with the revision the copy held for it when the
// pass judged it. The delete is conditioned on that revision, so a registration that lands
// between the decision and the delete keeps the session: the delete is refused and the record
// stands until a later pass judges it again.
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
			// A tick and the end can both be ready, and select picks either.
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
	// The age is settled under one request's budget, as it was before bus.SetKeyValueMaxAge sent
	// an unanswered read again: that resending is for the start, which fails if the age cannot be
	// set, and a pass that waited out the start's hang guard instead would hold its deletes back
	// for 36 s of a one-minute tick over a question the next tick asks again.
	ageCtx, cancelAge := context.WithTimeout(ctx, bus.RequestTimeout)
	err := r.applyMaxAge(ageCtx)
	cancelAge()
	if err != nil {
		r.logger().Warn("session reaper could not settle the session bucket's maximum age", slog.String("error", err.Error()))
	}
	now := r.now()
	candidates := r.goneCandidates(now)
	if len(candidates) == 0 {
		return 0
	}
	stream := reaper.streamState(ctx)
	// One budget for the whole pass, not one per record: a pass that reaped sixty records with a
	// budget each could spend sixty times it on the one bus every delivery this listener makes
	// crosses, and the next tick would already be due.
	deadline := time.Now().Add(reapStoredReadBudget)
	reaped := 0
	for _, candidate := range candidates {
		deleted, err := r.deleteGone(ctx, candidate, func(judged goneCandidate) error {
			return reaper.Known.recordLastHeartbeat(ctx, judged.sessionID, judged.lastSeen, reaper.KnownWrites)
		})
		if err != nil {
			r.logger().Warn("session reaper kept a record it could not delete",
				slog.String("session_id", candidate.sessionID),
				slog.String("error", err.Error()),
			)
			continue
		}
		if !deleted {
			continue // registered again between the pass's decision and its delete
		}
		reaped++
		reaper.deleteConsumer(ctx, candidate.sessionID)
		stored, bounded := reaper.storedAfterLastSeen(ctx, candidate.sessionID, candidate.lastSeen, stream, deadline)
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

// goneCandidates is every row of the copy whose last registration puts its session past the gone
// horizon, with the revision the copy holds for each. It takes the shared lock once and asks
// nothing of the bus while it holds it, as store's interest reaper collects its own candidates.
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

// deleteGone deletes candidate's record only while the bucket's latest revision is the one the
// pass judged it on, and reports whether it did. A registration that landed since makes JetStream
// refuse the delete with wrong last sequence (bus.IsCASConflict), and the record is kept: false and
// no error, as store's interest reaper keeps a row written again (store.Registry.deleteInterestAt).
//
// A copy that holds no revision for the key, because a watch moved the epoch since its read began
// (kvwatch.Copy.FenceFor), names none for the delete to be conditioned on, which a conditional
// delete cannot express. Such a record is read from the bucket and judged again on its own last
// registration (judgeGone), and deleted at the revision that read answered, so the delete is
// still of a record this pass judged gone and never of one written after it: a session that
// registered in between reads live or unresponsive and keeps its record, and a key the bucket no
// longer holds is no delete at all. Both answer false and no error, so a pass counts and logs
// only sessions whose records it really took away.
//
// beforeDelete, nil for nothing, is called with the record as the delete is fenced on - the
// candidate's revision and heartbeat, or, for a candidate judged again, the revision and the
// UpdatedAt of the record that judgement read, never the candidate's older time - immediately
// before the delete is sent, and an error it answers keeps the record and is the error.
//
// The reaped line goes only with a delete of the session's registration: a writer's put that
// DecodeEntry binds to the session, at the revision the delete is fenced on, which one read of the
// key from the bucket stream's leader proves between beforeDelete and the delete (writerRecordAt).
// A record the server wrote, and one that read could not prove, are deleted, counted and logged
// as any other, with no line.
//
// The copy is told what the delete did either way, so the row and the key's revision fence follow
// the bucket without waiting for the watcher's own delivery. From before the delete is sent until
// it returns, the session is marked as this registry's own delete (beginOwnDeleteLocked), so that
// delivery, when it comes before the copy is told, reports no delete another listener made
// (OnDelete). The mark begins after judgeGone, beforeDelete and the leader's read, which write no
// marker of this registry's: another listener's delete that lands during any of them is reported,
// and this delete, fenced on the revision it judged, then takes nothing away.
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
	registration := r.writerRecordAt(ctx, kv, candidate.sessionID, revision)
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
	if registration {
		eventline.NewSessionEnd(candidate.sessionID, eventline.SessionEndReaped).Write()
	}
	return true, nil
}

// writerRecordAt reports whether the bucket stream's leader holds, as sessionID's newest message, a
// writer's put at revision that DecodeEntry binds to sessionID (bus.KeyValue.ReadFromLeader): the
// proof that a delete fenced on revision ends the session's registration. The pass judged the
// record on its copy, whose entries carry none of the headers that tell a put the server wrote
// from a writer's (StoredByWriter), and judgeGone's direct get carries none either. A read that
// fails or does not answer proves nothing, and the delete goes on as it would without it.
func (r *SessionRegistry) writerRecordAt(ctx context.Context, kv bus.KeyValue, sessionID string, revision uint64) bool {
	read, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) { return kv.ReadFromLeader(ctx, sessionID) })
	return answered && err == nil && read.Kind == bus.LeaderPut && read.Revision == revision && r.recordOf(sessionID)(read.Value)
}

// judgeGone reads sessionID's record from the bucket and answers the revision to delete it at,
// with the UpdatedAt it carries, while that record's own last registration still puts the session
// past the gone horizon (StateOf), and 0 when it does not. It is how a candidate the pass can name
// no revision for is judged a second time, immediately before the delete that acts on it: the
// first judgement was made on the copy's row, and nothing but a reading of the record the bucket
// holds now may take that record away.
//
// A key the bucket no longer holds, and a record a registration has renewed since, are both 0:
// the caller deletes nothing, counts nothing and logs nothing for them. A value this build cannot
// read, and one that is not the session's registration (DecodeEntry), are dated by nothing the
// session wrote, and a record no reader can judge is not one this pass deletes: it is the error
// that reports the record kept.
func (r *SessionRegistry) judgeGone(ctx context.Context, kv bus.KeyValue, sessionID string) (revision uint64, lastSeen int64, err error) {
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(sessionID) })
	eventline.APIError("SessionRegistry.judgeGone", "DIRECT.GET", err)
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

// deleteConsumer deletes sessionID's session consumer, sessionID being a session whose record
// this pass has just deleted (SessionReaper.DeleteConsumer). A reaper that holds no deleter
// deletes no consumer, which is what a pass that only tests the deletes makes.
func (reaper SessionReaper) deleteConsumer(ctx context.Context, sessionID string) {
	if reaper.DeleteConsumer == nil {
		return
	}
	reaper.DeleteConsumer(ctx, sessionID)
}

// streamState is the sequence space the notification stream holds, read once per pass (one
// STREAM.INFO) for every stored-message count the pass makes. A reaper with no bus client, and a
// read that failed, leave it zero, which counts nothing: the pass's own work is the delete, and a
// count it could not make must not hold one up.
func (reaper SessionReaper) streamState(ctx context.Context) nats.StreamState {
	if reaper.Client == nil {
		return nats.StreamState{}
	}
	js := reaper.Client.JS()
	if js == nil {
		return nats.StreamState{}
	}
	info, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	eventline.APIError("SessionReaper.streamState", "STREAM.INFO", err)
	if err != nil {
		return nats.StreamState{}
	}
	return info.State
}

// storedAfterLastSeen counts the messages the notification stream holds on sessionID's own agent
// subject that it stored after lastSeen. It seeks the first of them (storedWalk.firstAfter) and
// reads forward from there (bus.Client.NextStoredMessage), stopping where the stream holds no
// more (nats.ErrMsgNotFound).
//
// The seek is what spends the count's reads on the messages that answer the question. The stream
// stores in sequence order, so the messages stored after the registration are the ones from one
// sequence on, and the walk finds that sequence in a read per doubling stride rather than a read
// per message skipped: a session with a retention window of older messages on its subject would
// otherwise spend the whole cap reaching the first message that counts, and be reported as having
// had nothing stored for it when hundreds were waiting.
//
// It is the messages stored after the session's last registration and nothing more. The listener
// keeps no read receipt, so it cannot say which of them the session read: a session takes its
// messages from its own consumer, whose acknowledgements this count does not read, and one that
// stalled after taking them leaves exactly the same stream behind as one that took none. The
// number says how much is stored for a session that stopped answering, not how much was lost.
//
// bounded reports a count that stopped at reapStoredMessageCap, at the pass's read deadline, at
// the end of ctx or at a read that failed, so a partial count is never read as the whole of what
// was stored.
func (reaper SessionReaper) storedAfterLastSeen(ctx context.Context, sessionID string, lastSeen int64, stream nats.StreamState, deadline time.Time) (count int, bounded bool) {
	if reaper.Client == nil || stream.LastSeq == 0 || lastSeen <= 0 {
		return 0, false
	}
	// The session's agent subject in either form, the session alone and under any project
	// (contracts.TopicForms), each walked on its own: its consumer filters on both.
	for _, subject := range contracts.TopicForms(contracts.LegacyAgentSubject(sessionID)) {
		stored, partial := reaper.storedOnAfter(ctx, subject, lastSeen, stream, deadline)
		count += stored
		if partial {
			return count, true
		}
	}
	return count, false
}

// storedOnAfter is storedAfterLastSeen for one subject.
func (reaper SessionReaper) storedOnAfter(ctx context.Context, subject string, lastSeen int64, stream nats.StreamState, deadline time.Time) (count int, bounded bool) {
	walk := &storedWalk{
		reaper:   reaper,
		subject:  subject,
		after:    time.UnixMilli(lastSeen),
		stream:   stream,
		deadline: deadline,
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

// storedWalk is one reaped session's walk of the notification stream: what it looks for, and what
// it has left to look with. The seek and the count share one walk, so the cap and the deadline
// bound the whole of that record's reading and not each phase of it.
type storedWalk struct {
	reaper   SessionReaper
	subject  string
	after    time.Time
	stream   nats.StreamState
	deadline time.Time
	reads    int
}

// storedOutcome is what one read of a walk's subject answered.
type storedOutcome uint8

const (
	// storedFound: a message on the subject at or after the sequence asked for, within the
	// sequence space the pass read for the stream.
	storedFound storedOutcome = iota
	// storedNone: the stream holds no such message, so there is nothing further out to find.
	storedNone
	// storedStopped: the read budget, the pass's deadline, ctx or a read that failed ended the
	// walk, so what it counted is a part of what was stored.
	storedStopped
)

// next reads the first message at or after seq on the walk's subject, and spends one of the
// walk's reads on it. Each read is held to the pass's own deadline: the pass carries no caller's
// deadline, and a stored-message read given none waits out its own 10 s (bus.Client's
// storedMessageWait), twice the budget of every count a pass makes.
//
// A message past the last sequence the pass read for the stream is one stored since that read,
// which this count does not reach for: it is the end of the walk, as no message at all is.
func (w *storedWalk) next(ctx context.Context, seq uint64) (bus.StoredMessage, storedOutcome) {
	if w.reads >= reapStoredMessageCap || time.Now().After(w.deadline) || ctx.Err() != nil {
		return bus.StoredMessage{}, storedStopped
	}
	w.reads++
	readCtx, cancel := context.WithDeadline(ctx, w.deadline)
	defer cancel()
	stored, err := w.reaper.Client.NextStoredMessage(readCtx, w.subject, seq)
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

// firstAfter is the sequence to count the walk's subject from: the lowest one whose next message
// on that subject the stream stored after the session's last registration, which is the first
// message that counts. The stream stores in sequence order, so every message the walk reads from
// there on counts too.
//
// It steps out from the subject's first message in strides that double, each stride one read
// whatever it skips, until a read lands at or past the registration; then it halves the stride it
// overshot in until the two ends meet. A subject the stream holds nothing of past that point
// answers the sequence beyond its last message, which counts nothing: a read that found no
// message says only that there is none further out, never that the ones behind it were older than
// the registration.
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
				// The stride began where the window does: no message of the subject was
				// stepped over, so this is the first sequence that counts.
				return lo, storedFound
			}
			hi = seq
		default:
			// Older than the registration, and so is every message of the subject below it.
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
