package scan

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The absence check's results, by kind (Partition.CheckAbsence): a retirement request keeps its
// retry path with the guard of its origin, a release read reads its context's authority at the
// leader and hands the release back through the views hand-off, and a marked session's wake, a
// re-wake or a lapse wake decided at now, goes on its owner's lane (storeMarkWakes).

// dispatchAbsence acts on owed, the writes the core's tick owed, with the retirement requests the
// owner could not store before and again, those its resolution answers to be sent again
// (store.Owner.ResolveRetirements), which carry no origin and are weighed as absence requests. A
// request of origin absence goes only while the core still owes it
// (protocol.Partition.RetirementOwed: its context registered at its revision, and no presence of
// its session since), and one sent again, queued or answered, only while the session's mark view
// owes it too (protocol.Partition.AbsenceRetirementOwed): one no longer owed is dropped, and the
// core owes it again only if it becomes owed. A request of an end (b) or a move back needs the
// context's current revision alone, so catch-up can retire a wire-registered head that carries a
// loss mark.
func (p *Partition) dispatchAbsence(ctx context.Context, now time.Time, owed, again []protocol.Write) error {
	queued := append(p.retirements, again...)
	p.retirements = nil
	var fresh, wakes []protocol.Write
	for _, w := range owed {
		switch w.Kind {
		case protocol.WriteRetirement:
			fresh = append(fresh, w)
		case protocol.WriteReadReleased:
			p.readReleased(w)
		case protocol.WriteMarkWake:
			if decided := p.cfg.MarksHooks.MarkWakeDecided; decided != nil {
				decided(w)
			}
			wakes = append(wakes, w)
		}
	}
	if !p.marks.wakesHeld() {
		p.storeMarkWakes(now, wakes)
	}
	for i, w := range append(queued, fresh...) {
		key := protocol.ContextKey{Session: w.Session, Context: w.Context}
		st, ok := p.core.Context(key)
		switch w.Origin {
		case protocol.OriginEndB, protocol.OriginMoveBack:
			if !ok || st.Revision != w.Revision {
				continue
			}
		default:
			if !p.core.RetirementOwed(w.Session, w.Context, w.Revision) {
				continue
			}
			if i < len(queued) && !p.core.AbsenceRetirementOwed(key, w.Revision) {
				continue
			}
			if _, pending := p.pending[w.Session]; pending || p.marks.absenceHeld(w.Session) {
				p.retirements = append(p.retirements, w)
				continue
			}
		}
		if _, err := p.owner.RequestRetirement(ctx, w.Session, w.Context, w.Revision); err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			p.log.Warn("the owner could not store a retirement request; it requests it again at its next check",
				"session", w.Session, "context", w.Context, "revision", w.Revision, "origin", w.Origin, "error", err)
			p.retirements = append(p.retirements, w)
		}
	}
	return nil
}

// readReleased answers w, a release read of a held context of a session with a standing mark: off
// the partition's goroutine it reads the context's authority parts at envoy_context_records' leader
// (marksLoop.leaderAuthority) and, where the record keeps an end (b) of the owner and binding those
// parts name, that end's end keys at envoy_session_ends' leader (marksLoop.keyNamedEnds), and posts
// the result beside the record it read under, which keeps such an end only while one of its keys
// still names it; the hand-off weighs it (marks.ReleasedBy) and releases the context only while that
// record still stands, so a read that answers after a new view grants nothing. A read that fails
// leaves the context held, since an unread key is no evidence of an end, and the core's next release
// read reads again.
func (p *Partition) readReleased(w protocol.Write) {
	l := p.marks
	key := protocol.ContextKey{Session: w.Session, Context: w.Context}
	standing, ok := l.view(w.Session).(protocol.Standing)
	if !ok {
		return
	}
	st, ok := p.core.Context(key)
	if !ok {
		return
	}
	p.runs.Go(func() {
		auth := l.leaderAuthority(p.running, key, st.Parts, st.Revision)
		record, read := l.keyNamedEnds(p.running, w.Session, standing.Record, auth)
		if !read {
			return
		}
		l.post(viewChange{key: key, released: &releaseRead{record: record, auth: auth}})
	})
}

func (l *marksLoop) keyNamedEnds(ctx context.Context, sid string, rec native.MarkRecord, auth marks.Authority) (native.MarkRecord, bool) {
	d, ok := auth.(marks.Decoded)
	if !ok {
		return rec, true
	}
	var s MarkStore
	kept := make([]native.MarkPriorEnd, 0, len(rec.PriorEnds))
	for _, e := range rec.PriorEnds {
		if e.Case != native.MarkEndCaseB || e.Owner != d.Owner() || e.BindingGeneration != d.BindingGeneration() {
			kept = append(kept, e)
			continue
		}
		if s == nil {
			var err error
			if s, err = l.markStore(ctx); err != nil {
				return rec, false
			}
		}
		named, decided := endKeyStillNames(ctx, s, sid, e)
		if !decided {
			return rec, false
		}
		if named {
			kept = append(kept, e)
		}
	}
	rec.PriorEnds = kept
	return rec, true
}

func endKeyStillNames(ctx context.Context, s MarkStore, sid string, e native.MarkPriorEnd) (named, decided bool) {
	for _, operator := range []bool{false, true} {
		key, err := native.MarkEndKey(e.Owner, sid, operator)
		if err != nil {
			continue
		}
		switch r := s.ReadEndKey(ctx, key).(type) {
		case store.EndKeyUnknown:
			return false, false
		case store.EndKey:
			if r.End.Kind == e.Case && r.End.BindingGeneration == e.BindingGeneration && r.End.N == e.N {
				return true, true
			}
		}
	}
	return false, true
}

// releaseRead is a release read's result: the authority it read and the standing record of the
// session's view it read under, without each end (b) of that authority's owner and binding that no
// end key still names.
type releaseRead struct {
	record native.MarkRecord
	auth   marks.Authority
}

// grantRelease grants c's release where its session's view still stands on the record the read was
// made under and marks.ReleasedBy answers released over that record as the read found its end keys;
// l.mu is held.
func (p *Partition) grantRelease(c viewChange) {
	standing, ok := p.marks.views[c.key.Session].(protocol.Standing)
	if !ok || standing.Record.Version != c.released.record.Version || standing.Record.N != c.released.record.N {
		return
	}
	if from, released := marks.ReleasedBy(c.released.record, c.released.auth); released {
		p.core.Release(c.key, from)
	}
}

// readAges gives the core, at a check of absence once the handled replay has passed its counting
// start (store.PositionReader.HandledComplete), each registered context of each marked session's
// handled position, 0 where it names another ENVOY_MAILBOXES than the checkpoint's, and, once per
// activation or recovery in place, the first data copy above it (store.FirstWaitingCopy), read off
// the partition's goroutine and handed to the core through the views hand-off. A read that fails
// leaves that context's age pending, and the next check reads it again.
func (p *Partition) readAges(ctx context.Context) {
	l := p.marks
	if !l.configured || p.positions == nil {
		return
	}
	complete, err := p.positions.HandledComplete(ctx)
	if err != nil {
		p.log.Warn("the owner could not read whether its handled replay is complete; it reads again at its next check", "error", err)
		return
	}
	if !complete {
		return
	}
	type waitingRead struct {
		key     protocol.ContextKey
		mailbox string
		after   uint64
	}
	var reads []waitingRead
	state := p.core.State()
	for _, sid := range l.markedSessions() {
		for _, c := range candidates(state, sid) {
			if c.status != listenerwire.FanoutContextStatusRegistered {
				continue
			}
			var handled uint64
			if h, ok := p.positions.Handled(c.key.Session, c.key.Context); ok && h.MailboxStreamID == p.checkpoint.MailboxStreamID {
				handled = h.MailboxSeq
			}
			p.core.HandledPosition(c.key, handled)
			if mailbox, err := native.SessionMailboxSubject(c.key.Session, c.key.Context); err == nil {
				reads = append(reads, waitingRead{key: c.key, mailbox: mailbox, after: handled})
			}
		}
	}
	l.mu.Lock()
	done := l.ageRead
	l.mu.Unlock()
	if done || len(reads) == 0 || !l.ageReading.CompareAndSwap(false, true) {
		return
	}
	p.runs.Go(func() {
		defer l.ageReading.Store(false)
		failed := false
		for _, r := range reads {
			w, err := store.FirstWaitingCopy(p.running, p.client, r.mailbox, r.after)
			if err != nil {
				failed = true
				p.log.Warn("the owner could not read a marked context's oldest waiting copy; its age read stays pending", "session", r.key.Session, "context", r.key.Context, "error", err)
				continue
			}
			l.post(viewChange{sid: r.key.Session, key: r.key, waiting: w})
		}
		if !failed {
			l.mu.Lock()
			l.ageRead = true
			l.mu.Unlock()
		}
	})
}
