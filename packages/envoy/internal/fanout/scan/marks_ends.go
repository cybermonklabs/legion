package scan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The ends step. The partition reads its sessions' end keys, end.<owner>.<sid> and their .op form,
// through its end durable (store.EndReader), and derives each marked session's end (c) from leader
// reads of its stored context heads. One goroutine of the marks loop (runEnds) applies them off the
// partition's goroutine: an end key that its stored header block fails, or whose value does not
// decode, is withheld and deleted at its keep; every other is decided by marks.ApplyEnd over the
// record and copy read at their leaders, written copy first, answered on the owner lane and kept in
// an answered key. An end that cannot apply yet, of a session whose own put is in flight, one whose
// write was refused for room, whose reads failed or whose derivation waits on an authority read,
// waits in the end retry list, tried again with a backoff from one second to one minute, and every
// other end and source goes on. An end the reader delivers while the marks gate is shut is not
// taken: the reader reads every end key again once the gate opens.

// The defaults of MarksLoopConfig's keeps.
const (
	// DefaultEndKeyKeep is how long an end key stays after fan-out's answer to it, and an ended (a)
	// or (b) record after the write that ended it.
	DefaultEndKeyKeep = 96 * time.Hour
	// DefaultEndedStreamAge is how long a record ended by (c) or (m) stays after the end's write.
	DefaultEndedStreamAge = 72 * time.Hour
	// DefaultTombstoneKeep is how long a tombstone stays after its record's deletion.
	DefaultTombstoneKeep = 96 * time.Hour
)

// The end retry list's backoff, and the longest the ends step waits between two passes.
const (
	endRetryFirst = time.Second
	endRetryLast  = time.Minute
	endsIdle      = time.Second
)

// headsWait bounds how long the ends step waits for the partition's goroutine to hand it a
// session's heads view.
const headsWait = 10 * time.Second

// endWork is one entry of the end retry list: an end key the reader took (delivery), or the end (c)
// check of session sid; with its tries so far and when it is tried next.
type endWork struct {
	delivery *store.EndDelivery
	sid      string
	attempt  int
	due      time.Time
}

// seq is the stream sequence of w's end key, 0 for an end (c) check.
func (w *endWork) seq() uint64 {
	if w.delivery == nil {
		return 0
	}
	return w.delivery.Seq
}

// endsState is the ends step's state, which the marks loop holds.
type endsState struct {
	reader *store.EndReader
	// gateOn is whether the ends step last found the gate open and took ends; missed whether the
	// reader delivered an end it did not take since its last reset.
	gateOn  atomic.Bool
	missed  atomic.Bool
	started atomic.Bool
	wake    chan struct{}

	mu   sync.Mutex
	work map[string]*endWork
	// busy are the sessions with an end being applied: the ends of one session apply in order, one
	// at a time, and those of other sessions beside it.
	busy map[string]bool
	// named is the identity of envoy_session_ends that both ends-identity records were last read
	// naming.
	named string
	removals
}

// endOutcome is what one try of an entry of the retry list came to: done, tried again after its
// backoff (endRetry), or waiting for its session's view to change (endWait).
type endOutcome int

const (
	endDone endOutcome = iota
	endRetry
	endWait
)

// session is the session w's end or end (c) check is of.
func (w *endWork) session() string {
	if w.delivery == nil {
		return w.sid
	}
	k, _ := native.ParseEndKey(w.delivery.Key)
	return k.Session
}

// workKey is the retry list's key of an end key's work, or of session sid's end (c) check.
func endKeyWork(key string) string { return "k:" + key }
func endCWork(sid string) string   { return "c:" + sid }

// startEnds starts the ends step beside the partition's steps until the partition halts.
func (l *marksLoop) startEnds() {
	if !l.configured || !l.cfg.Setting {
		return
	}
	e := &l.ends
	e.mu.Lock()
	e.work, e.busy, e.wake = map[string]*endWork{}, map[string]bool{}, make(chan struct{}, 1)
	e.removals.init()
	e.mu.Unlock()
	e.started.Store(true)
	l.p.runs.Go(func() { l.runEnds(l.p.running) })
}

// signal wakes the ends step.
func (e *endsState) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// put keeps w under k, due at once.
func (e *endsState) put(k string, w *endWork) {
	e.mu.Lock()
	if e.work != nil {
		e.work[k] = w
	}
	e.mu.Unlock()
	e.signal()
}

// takeEnd is the end reader's take: an end key of one of the partition's sessions goes on the
// retry list, due at once, in place of an earlier delivery of the same key; one the reader delivers
// while the gate is shut is not taken, and the reader reads it again once the gate opens.
func (l *marksLoop) takeEnd(d store.EndDelivery) {
	k, err := native.ParseEndKey(d.Key)
	if err != nil || native.FanoutPartition(k.Session, l.p.cfg.Partitions) != l.p.partition {
		return
	}
	e := &l.ends
	if !e.gateOn.Load() {
		l.p.log.Warn("PROBE takeEnd dropped, gate off", "key", d.Key, "seq", d.Seq)
		e.missed.Store(true)
		return
	}
	l.p.log.Warn("PROBE takeEnd put", "key", d.Key, "seq", d.Seq, "stream", d.StreamID)
	e.put(endKeyWork(d.Key), &endWork{delivery: &d})
}

// checkEndC puts session sid's end (c) check on the retry list, where the partition holds a view of
// the session.
func (l *marksLoop) checkEndC(sid string) {
	if !l.ends.started.Load() || l.view(sid) == nil {
		return
	}
	l.ends.put(endCWork(sid), &endWork{sid: sid})
}

// viewSettled is the ends step's part of a view the partition sets for session sid: each end of
// the session is due at once, and its end (c) is checked again. l.mu is held.
func (l *marksLoop) viewSettled(sid string) {
	e := &l.ends
	if !e.started.Load() {
		return
	}
	e.mu.Lock()
	for _, w := range e.work {
		if w.delivery != nil && w.session() == sid {
			w.due = time.Time{}
		}
	}
	if _, ok := l.views[sid].(protocol.Standing); ok {
		e.work[endCWork(sid)] = &endWork{sid: sid}
	}
	e.mu.Unlock()
	e.signal()
}

// runEnds runs the ends step until ctx ends.
func (l *marksLoop) runEnds(ctx context.Context) {
	e := &l.ends
	defer func() {
		if e.reader != nil {
			e.reader.Stop()
		}
	}()
	activated := false
	for ctx.Err() == nil {
		next := l.endsPass(ctx, &activated)
		wait := endsIdle
		if !next.IsZero() {
			wait = min(wait, max(next.Sub(l.p.clock.Now()), time.Millisecond))
		}
		select {
		case <-ctx.Done():
		case <-e.wake:
		case <-l.p.clock.After(wait):
		case <-time.After(endsIdle):
		}
	}
}

// endsPass is one pass of the ends step and answers when it is due next, zero for no sooner than
// endsIdle. While the gate is shut it takes no end. Once it opens, the reader opens on the
// partition's end durable, the answered walk runs before any end is answered, every marked
// session's end (c) is checked, and the reader reads every end key again; then each entry of the
// retry list that is due is tried, and the removals that are due run.
func (l *marksLoop) endsPass(ctx context.Context, activated *bool) time.Time {
	p := l.p
	e := &l.ends
	t0 := time.Now()
	g, on := l.gate.MarksOn(ctx).(On)
	l.probeSlow("MarksOn", t0)
	if !on {
		if e.gateOn.Load() {
			l.p.log.Warn("PROBE endsPass gate not on", "answer", g)
		}
		e.gateOn.Store(false)
		return time.Time{}
	}
	if e.reader == nil {
		t1 := time.Now()
		reader, err := p.owner.ReadEnds(ctx, l.takeEnd, l.cfg.EndReaderHooks)
		l.probeSlow("ReadEnds", t1)
		if err != nil {
			if ctx.Err() == nil {
				p.log.Warn("the owner could not open its end reader; it opens it again", "error", err)
			}
			return time.Time{}
		}
		e.reader = reader
	}
	if !e.gateOn.Load() {
		if !e.walkedOnce() {
			if hook := p.cfg.MarksHooks.BeforeAnsweredWalk; hook != nil {
				hook(p.partition, true)
			}
			t2 := time.Now()
			walked := l.walkAnswered(ctx)
			l.probeSlow("walkAnswered", t2)
			if !walked {
				l.p.log.Warn("PROBE endsPass walkAnswered false")
				return time.Time{}
			}
		}
		if !*activated {
			*activated = true
			if hook := p.cfg.MarksHooks.BeforeTakeoverEndC; hook != nil {
				hook(p.partition)
			}
		}
		l.p.log.Warn("PROBE endsPass gate opens: read again", "marked", l.markedSessions())
		e.gateOn.Store(true)
		e.missed.Store(false)
		e.reader.ReadAgain()
		for _, sid := range l.markedSessions() {
			l.checkEndC(sid)
		}
	}
	if e.missed.Swap(false) {
		e.reader.ReadAgain()
	}
	l.tryDue(ctx)
	t3 := time.Now()
	next := l.removalsDue(ctx)
	l.probeSlow("removalsDue", t3)
	return next
}

func (l *marksLoop) probeSlow(what string, start time.Time) {
	if took := time.Since(start); took > 3*time.Second {
		l.p.log.Warn("PROBE slow", "what", what, "took", took)
	}
}

// tryDue tries each entry of the retry list that is due, oldest due first and within a session in
// order: each session's first due entry goes to a goroutine of its own, unless one of its entries is
// being tried, so an end whose write does not settle holds up only the later ends of its session.
func (l *marksLoop) tryDue(ctx context.Context) {
	e := &l.ends
	now := l.p.clock.Now()
	type due struct {
		k string
		w *endWork
	}
	var ready []due
	e.mu.Lock()
	for k, w := range e.work {
		if !w.due.After(now) && !e.busy[w.session()] {
			ready = append(ready, due{k, w})
		}
	}
	slices.SortFunc(ready, func(a, b due) int {
		if c := a.w.due.Compare(b.w.due); c != 0 {
			return c
		}
		return cmp.Compare(a.w.seq(), b.w.seq())
	})
	var tried []due
	for _, r := range ready {
		if s := r.w.session(); !e.busy[s] {
			e.busy[s] = true
			tried = append(tried, r)
		}
	}
	e.mu.Unlock()
	for _, r := range tried {
		l.p.runs.Go(func() {
			var out endOutcome
			t4 := time.Now()
			if r.w.delivery != nil {
				out = l.applyKeyed(ctx, r.w)
			} else {
				out = l.applyEndC(ctx, r.w.sid)
			}
			l.p.log.Warn("PROBE tried", "work", r.k, "out", out, "attempt", r.w.attempt, "took", time.Since(t4))
			e.mu.Lock()
			if e.work[r.k] == r.w {
				if out == endDone {
					delete(e.work, r.k)
				} else {
					r.w.due = l.p.clock.Now().Add(min(endRetryFirst<<min(r.w.attempt, 6), endRetryLast))
					r.w.attempt++
				}
			}
			delete(e.busy, r.w.session())
			e.mu.Unlock()
			e.signal()
		})
	}
}

// endsReady is the marks store, wake-key, the owner's term and envoy_session_ends' identity, where
// both ends-identity records name it; false where any of them does not read yet.
func (l *marksLoop) endsReady(ctx context.Context) (MarkStore, []byte, native.MarkTerm, bool) {
	s, err := l.markStore(ctx)
	if err != nil {
		return nil, nil, native.MarkTerm{}, false
	}
	key, err := l.wakeKey(ctx, s)
	if err != nil {
		return nil, nil, native.MarkTerm{}, false
	}
	term, err := l.term(ctx)
	if err != nil {
		return nil, nil, native.MarkTerm{}, false
	}
	return s, key, term, l.endsIdentityNamed(ctx, s)
}

// endsIdentityNamed reports whether both ends-identity records, envoy_fanout's and
// envoy_session_marks', name envoy_session_ends' identity as the adapter reads it: no end is
// answered under an identity they do not both name.
func (l *marksLoop) endsIdentityNamed(ctx context.Context, s MarkStore) bool {
	e := &l.ends
	ends := s.Identity().Ends
	e.mu.Lock()
	named := e.named
	e.mu.Unlock()
	if named == ends {
		return true
	}
	ta := time.Now()
	fanout, err := s.ReadFanoutKey(ctx, native.EndsIdentityKey)
	l.probeSlow("ends-identity in envoy_fanout", ta)
	if err != nil || !fanout.Found {
		l.p.log.Warn("PROBE ends-identity fanout", "found", fanout.Found, "error", err)
		return false
	}
	tb := time.Now()
	marked, err := s.ReadMarksKey(ctx, native.EndsIdentityKey)
	l.probeSlow("ends-identity in envoy_session_marks", tb)
	if err != nil || !marked.Found {
		return false
	}
	a, errA := native.DecodeIdentityRecord(fanout.Value)
	b, errB := native.DecodeIdentityRecord(marked.Value)
	if errA != nil || errB != nil || a.StreamID != ends || b.StreamID != ends {
		return false
	}
	e.mu.Lock()
	e.named = ends
	e.mu.Unlock()
	return true
}

// applyKeyed applies w's end key.
func (l *marksLoop) applyKeyed(ctx context.Context, w *endWork) endOutcome {
	p := l.p
	d := *w.delivery
	k, err := native.ParseEndKey(d.Key)
	if err != nil {
		return endDone
	}
	s, key, term, ready := l.endsReady(ctx)
	if !ready {
		l.p.log.Warn("PROBE applyKeyed not ready", "key", d.Key)
		return endRetry
	}
	if d.StreamID != s.Identity().Ends {
		// The reader and the adapter read the stream's identity on timers of their own: an end the
		// reader took under the identity it reads now waits for the adapter to read it too, and one
		// under any other was read before a restore the reader has read again from 1.
		if d.StreamID == l.ends.reader.Identity() {
			l.p.log.Warn("PROBE applyKeyed stream id differs, retry", "key", d.Key, "d", d.StreamID, "adapter", s.Identity().Ends)
			return endRetry
		}
		l.p.log.Warn("PROBE applyKeyed stream id differs, done", "key", d.Key, "d", d.StreamID, "adapter", s.Identity().Ends)
		return endDone
	}
	block, err := s.EndBlock(ctx, d.Seq)
	if err != nil {
		if errors.Is(err, bus.ErrNoMessage) {
			l.p.log.Warn("PROBE applyKeyed no message at seq, done", "key", d.Key, "seq", d.Seq)
			return endDone
		}
		p.log.Warn("the owner could not read an end key's header block; it reads it again", "key", d.Key, "seq", d.Seq, "error", err)
		return endRetry
	}
	check := listenerwire.CheckOwnerEndKey
	if k.Operator {
		check = listenerwire.CheckOperatorEndKey
	}
	if err := check(block); err != nil || d.End.Kind == "" {
		p.log.Warn("an end key fails the end reader's header rule or its codec; it is withheld and deleted at its keep", "key", d.Key, "seq", d.Seq, "error", err)
		l.withhold(d)
		return endDone
	}
	pending := l.p.MarkPending(k.Session)
	switch pending.(type) {
	case marks.PendingOwnPut, marks.ReconcileUnsettled:
		l.p.log.Warn("PROBE applyKeyed pending wait", "key", d.Key, "pending", fmt.Sprintf("%T", pending))
		return endWait
	}
	var source marks.EndSource = marks.OwnerKey{Owner: k.Owner, End: d.End}
	if k.Operator {
		source = marks.OperatorKey{Owner: k.Owner, End: d.End}
	}
	place := marks.EndKeyPlace{Subject: "$KV." + native.EndsBucket + "." + d.Key, Seq: d.Seq, StreamID: d.StreamID}
	answered, err := l.answeredNames(ctx, s, k, d)
	if err != nil {
		l.p.log.Warn("PROBE applyKeyed answeredNames err", "key", d.Key, "error", err)
		return endRetry
	}
	return l.applyEnd(ctx, s, key, term, k.Session, k.Owner, source, native.MarkPosition{StreamID: d.StreamID, Seq: d.Seq}, pending, answered,
		marks.KeyedEnd{Case: marks.KeyedCase(d.End.Kind), Place: place}, &d)
}

// applyEnd decides the end of session sid from source over its record and copy read now, and acts
// on the decision; answerEnd is the end's answer id input, keyed the end key d where it has one.
// An end with no position of its own, an end (c), applies at envoy_context_records' identity and
// last sequence, where its heads were read.
func (l *marksLoop) applyEnd(ctx context.Context, s MarkStore, key []byte, term native.MarkTerm, sid, owner string, source marks.EndSource,
	position native.MarkPosition, pending marks.Pending, answered bool, answerEnd marks.AnswerEnd, d *store.EndDelivery) endOutcome {
	p := l.p
	for range markRounds {
		read, err := l.readMark(ctx, s, sid)
		if err != nil {
			p.log.Warn("the owner could not read a session's record and copy for an end; the end waits in the retry list", "session", sid, "error", err)
			return endRetry
		}
		heads, headsAt, err := l.endHeads(ctx, sid)
		if err != nil {
			l.p.log.Warn("PROBE applyEnd endHeads err", "session", sid, "error", err)
			return endRetry
		}
		at := position
		if at.StreamID == "" {
			at = headsAt
		}
		decision := marks.ApplyEnd(read.cur, marks.EndInput{
			Session: sid, Source: source, At: p.clock.Now(), Position: at, Term: term,
			Heads: heads, HeadsAt: headsAt, Pending: pending, Answered: answered,
		})
		act, ok := decision.(marks.EndAct)
		if !ok {
			l.p.log.Warn("PROBE applyEnd decision", "session", sid, "decision", fmt.Sprintf("%T", decision), "pending", fmt.Sprintf("%T", pending))
			return endRetry
		}
		l.p.log.Warn("PROBE applyEnd act", "session", sid, "write", act.Write != nil, "answer", act.Answer != nil, "held", act.Held)
		if act.Write != nil {
			rec := l.dropGoneEntries(ctx, s, sid, *act.Write)
			revision := read.record.Revision
			if act.EndsPending {
				revision = act.Revision
			}
			out, err := l.writeEnded(ctx, s, sid, read, rec, revision)
			if err != nil {
				return endDone
			}
			switch {
			case out.refused, out.lost:
				continue
			case out.full:
				p.log.Warn("an end's write was refused for room; its copy stays ended and the end waits in the retry list", "session", sid)
				return endRetry
			case !out.stored:
				l.p.log.Warn("PROBE applyEnd write not stored", "session", sid)
				return endRetry
			}
			_, writtenBack := pending.(marks.PendingWrittenBack)
			l.post(viewChange{sid: sid, set: true, view: recordView(&rec), end: act.EndsPending || writtenBack})
		}
		if act.Answer != nil && !act.AnswerAfterHeld {
			job := &markJob{sid: sid, owner: owner}
			a := *act.Answer
			l.publish(ctx, job, marks.EndAnswerID(key, sid, job.lane(), a.Echo.N, answerEnd), native.LaneMessage{EndAnswer: &a})
			if d != nil && !answered {
				l.writeAnswered(ctx, s, *d)
			}
		}
		l.requestRetirements(ctx, sid, act.Requests)
		if len(act.Held) > 0 {
			return endRetry
		}
		return endDone
	}
	return endRetry
}

// writeEnded writes rec, the record an end writes, at revision, copy first, settled under Decision
// 2's resend rule (marksLoop.put). An error is a record or copy that does not encode.
func (l *marksLoop) writeEnded(ctx context.Context, s MarkStore, sid string, read markRead, rec native.MarkRecord, revision uint64) (putOutcome, error) {
	copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	var record []byte
	if err == nil {
		record, err = native.EncodeMarkRecord(rec)
	}
	if err != nil {
		l.p.log.Error("an ended record or its copy does not encode; the end applies nothing", "session", sid, "error", err)
		return putOutcome{}, err
	}
	return l.put(ctx, s, store.MarkWrite{Session: sid, Copy: copyValue, CopyLast: read.copy.Revision, Record: record, RecordLast: revision}), nil
}

// requestRetirements requests each retirement an end owes, by the path of an absence retirement
// (store.Owner.RequestRetirement, under the copy fence); one that fails goes to the partition's
// queued retirement requests, which the next check of absence sends again while the context holds
// that revision.
func (l *marksLoop) requestRetirements(ctx context.Context, sid string, requests []marks.Retirement) {
	p := l.p
	for _, r := range requests {
		if _, err := p.owner.RequestRetirement(ctx, sid, r.Context, r.Revision); err != nil {
			p.log.Warn("the owner could not store an end (b)'s retirement request; its next check of absence requests it again", "session", sid, "context", r.Context, "revision", r.Revision, "error", err)
			w := protocol.Write{Kind: protocol.WriteRetirement, Session: sid, Context: r.Context, Revision: r.Revision, Origin: protocol.OriginEndB}
			l.post(viewChange{sid: sid, retire: &w})
		}
	}
}

// answeredKey is the answered key of end key k: answered.<owner>.<sid> or its .op form.
func answeredKey(k native.EndKey) string {
	key := native.AnsweredKeyPrefix + k.Owner + "." + k.Session
	if k.Operator {
		key += native.EndOperatorSuffix
	}
	return key
}

// answeredNames reports whether k's answered key names d's sequence under its identity.
func (l *marksLoop) answeredNames(ctx context.Context, s MarkStore, k native.EndKey, d store.EndDelivery) (bool, error) {
	read, err := s.ReadFanoutKey(ctx, answeredKey(k))
	if err != nil {
		return false, err
	}
	if !read.Found {
		return false, nil
	}
	a, err := native.DecodeEndAnswered(read.Value)
	if err != nil {
		return false, nil
	}
	return a.EndSeq == d.Seq && a.EndsStreamID == d.StreamID, nil
}

// writeAnswered writes d's answered key with the answer's time, d's sequence and identity, and
// schedules the end key's delete at its keep.
func (l *marksLoop) writeAnswered(ctx context.Context, s MarkStore, d store.EndDelivery) {
	p := l.p
	k, err := native.ParseEndKey(d.Key)
	if err != nil {
		return
	}
	at := p.clock.Now()
	value, err := native.EncodeEndAnswered(native.EndAnswered{AnsweredAt: at, EndSeq: d.Seq, EndsStreamID: d.StreamID})
	if err != nil {
		p.log.Error("an answered key does not encode", "key", d.Key, "error", err)
		return
	}
	akey := answeredKey(k)
	read, err := s.ReadFanoutKey(ctx, akey)
	if err == nil {
		_, err = p.owner.WriteOwnKey(ctx, akey, value, read.Revision)
	}
	if err != nil {
		p.log.Warn("the owner could not write an end's answered key; the end is answered again at its next reset", "key", akey, "error", err)
		return
	}
	l.schedule(akey, native.EndAnswered{AnsweredAt: at, EndSeq: d.Seq, EndsStreamID: d.StreamID})
}

// endHeads are session sid's stored heads as an end reads them, from the heads view: each
// context whose head in force is registered or keeps a loss mark, with its verified decode, which
// the view or an earlier read holds; a context with none is left out, so no end waits on an
// authority read; and HeadsAt, envoy_context_records' identity and last sequence at its leader.
func (l *marksLoop) endHeads(ctx context.Context, sid string) ([]marks.StoredHead, native.MarkPosition, error) {
	contexts, err := l.sessionContexts(ctx, sid)
	if err != nil {
		return nil, native.MarkPosition{}, err
	}
	status, err := l.p.client.StreamStatus(ctx, store.ContextRecordsStream, "")
	if err != nil {
		return nil, native.MarkPosition{}, err
	}
	var heads []marks.StoredHead
	for _, c := range contexts {
		if c.status != listenerwire.FanoutContextStatusRegistered && c.status != protocol.StatusLost {
			continue
		}
		auth, ok := l.knownAuthority(c)
		if !ok {
			continue
		}
		heads = append(heads, marks.StoredHead{Context: c.key.Context, Revision: c.revision, Wire: marks.WireRegistered, Lost: c.status == protocol.StatusLost, Authority: marks.Decoded{ContextAuthority: auth}})
	}
	return heads, native.MarkPosition{StreamID: status.ID, Seq: status.LastSequence}, nil
}

// knownAuthority is c's verified decode, which the heads view or an earlier read holds.
func (l *marksLoop) knownAuthority(c sessionContext) (native.ContextAuthority, bool) {
	if c.authority != nil {
		return *c.authority, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	auth, ok := l.decoded[c.key]
	return auth, ok
}

// sessionContext is a context of a session as the heads view holds it: its key, the status of its
// head in force, the revision of the newest head read, its authority parts and its verified decode.
type sessionContext struct {
	key       protocol.ContextKey
	status    listenerwire.FanoutContextStatus
	revision  uint64
	parts     uint64
	authority *native.ContextAuthority
}

// headsRequest asks the partition's goroutine for session sid's contexts in its heads view.
type headsRequest struct {
	sid   string
	reply chan []sessionContext
}

// answer answers r from state.
func (r *headsRequest) answer(state protocol.State) {
	var out []sessionContext
	for key, st := range state.Contexts {
		if key.Session == r.sid {
			out = append(out, sessionContext{key: key, status: st.Status, revision: st.Revision, parts: st.Parts, authority: st.Scope.Authority})
		}
	}
	slices.SortFunc(out, func(a, b sessionContext) int {
		switch {
		case a.key.Context < b.key.Context:
			return -1
		case a.key.Context > b.key.Context:
			return 1
		}
		return 0
	})
	r.reply <- out
}

// sessionContexts is session sid's contexts in the heads view, which the partition's goroutine
// hands over at its next serve of the views hand-off.
func (l *marksLoop) sessionContexts(ctx context.Context, sid string) ([]sessionContext, error) {
	r := &headsRequest{sid: sid, reply: make(chan []sessionContext, 1)}
	l.post(viewChange{sid: sid, heads: r})
	ctx, cancel := l.p.clock.WithTimeout(ctx, headsWait)
	defer cancel()
	select {
	case out := <-r.reply:
		return out, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// applyEndC checks session sid's end (c) and reports whether the check is done: where its standing
// view's contexts all retired by the session's own stored retirement (marks.EndCDue over leader
// reads of its stored heads), the record read now is written ended (c), copy first, and answered.
// A derivation that a head's unanswered or unknown authority holds waits on the retry list; a
// pending view is checked again once its write settles.
func (l *marksLoop) applyEndC(ctx context.Context, sid string) endOutcome {
	p := l.p
	if _, unsettled := p.MarkPending(sid).(marks.ReconcileUnsettled); unsettled {
		return endWait
	}
	standing, ok := l.view(sid).(protocol.Standing)
	if !ok {
		l.noteEndCWait(sid, false)
		return endDone
	}
	contexts, err := l.sessionContexts(ctx, sid)
	if err != nil {
		l.p.log.Warn("PROBE applyEndC sessionContexts err", "session", sid, "error", err)
		return endRetry
	}
	heads, unattributed, err := l.endCHeads(ctx, contexts)
	if err != nil {
		p.log.Warn("the owner could not read a marked session's stored heads for its end (c); it reads them again", "session", sid, "error", err)
		return endRetry
	}
	rec := standing.Record
	if !marks.EndCDue(rec.Owner, rec.BindingGeneration, heads, unattributed) {
		if unattributed {
			l.noteEndCWait(sid, true)
			return endRetry
		}
		l.noteEndCWait(sid, false)
		return endDone
	}
	l.noteEndCWait(sid, false)
	s, key, term, ready := l.endsReady(ctx)
	if !ready {
		return endRetry
	}
	return l.applyEnd(ctx, s, key, term, sid, rec.Owner, marks.OwnRetirement{}, native.MarkPosition{}, marks.NotPending{}, false,
		marks.UnkeyedEnd{Case: marks.UnkeyedC, BindingGeneration: rec.BindingGeneration}, nil)
}

// endCHeads reads each of contexts' stored head at envoy_context_records' leader, as end (c) weighs
// it: a head key that reads absent is no head, a value that does not decode is Unreadable, which
// counts as live, and each head's owner and binding are its verified decode's, from the heads view,
// an earlier read or a leader read of its parts. A head whose authority is void names no owner; an
// unreadable head whose authority is unknown, and a live head whose authority read does not
// answer, leave the derivation unattributed.
func (l *marksLoop) endCHeads(ctx context.Context, contexts []sessionContext) (heads []marks.HeadState, unattributed bool, err error) {
	for _, c := range contexts {
		headKey, err := native.ContextHeadKey(c.key.Session, c.key.Context)
		if err != nil {
			continue
		}
		value, ok, err := l.contextRecords().Value(ctx, headKey, c.revision)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			continue
		}
		life := marks.Unreadable
		parts := c.parts
		head, decodeErr := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](value)
		if decodeErr == nil {
			life, parts = marks.HeadLifeOf(head), head.Parts
		}
		auth, known := l.knownAuthority(c)
		if !known {
			if life == marks.Unreadable {
				unattributed = true
				continue
			}
			switch a := l.leaderAuthority(ctx, c.key, parts, c.revision).(type) {
			case marks.Decoded:
				auth = a.ContextAuthority
			case marks.Unanswered:
				if life == marks.Live {
					unattributed = true
				}
				continue
			default:
				continue
			}
		}
		heads = append(heads, marks.HeadState{Context: c.key.Context, Owner: auth.Owner(), Binding: auth.BindingGeneration(), Projects: auth.Projects(), Revision: c.revision, State: life})
	}
	return heads, unattributed, nil
}
