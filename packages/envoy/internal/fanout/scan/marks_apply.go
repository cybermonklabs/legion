package scan

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The mark step. At a WriteMark the partition's goroutine answers what reads no mark state (the
// setting, the start guard, an owner ENVOY_FANOUT_OWNER_LANES does not list, and a publication id the
// body's decoder refuses) at once, ahead of every hold; otherwise, or where the start guard's first
// probe has no result yet, it calls SetPending at the mark's position P and hands the mark to a job
// of the loop, which waits for that result before the gate decides. The job reads the record and
// the copy, the owner's end key where the record reads absent, as a tombstone or ended, and the
// session's heads (readHeads), decides by marks.ApplyMark, writes the copy and then the record,
// settles a put whose answer is lost by Decision 2's resend rule, and answers on the owner's lane.
// A record write refused for room writes the copy back and answers refused: full. An Applied answer
// waits until the partition has stored every copy below P and the session hold holds none of the
// session's sources below it, and goes nowhere once part (2)'s batch bound settled the mark.

// The resends of a put whose outcome is unknown: from markResendFirst, doubling up to
// markResendLast, as the end retry list's are.
const (
	markResendFirst = time.Second
	markResendLast  = time.Minute
)

// markRounds is how many times a job decides its mark again from a record a leader read shows,
// after a refused first put or a put settled lost, before it leaves the mark to the owner's retry.
const markRounds = 3

// markJob is one mark the loop applies off the partition's goroutine: the mark's session, owner and
// source, its decoded body, the session's view before the core decided it and that view's pending
// form, the heads view's candidates, ENVOY_MAILBOXES' identity as the partition's checkpoint names
// it, and whether part (2)'s batch bound has settled it with no answer.
type markJob struct {
	sid, owner string
	src        protocol.Source
	mark       native.MarkSource
	before     protocol.MarkView
	pending    marks.Pending
	candidates []headCandidate
	mailboxes  string
	bound      atomic.Bool
}

// position is the job's P as a mark record names it.
func (j *markJob) position() native.MarkPosition {
	return native.MarkPosition{StreamID: j.src.StreamID, Seq: j.src.Seq}
}

// lane is the owner's lane.
func (j *markJob) lane() string { return native.OwnerWakePrefix + j.owner }

// echo is the mark's echo in each answer.
func (j *markJob) echo() native.MarkEcho {
	return native.MarkEcho{Key: j.src.Subject, BindingGeneration: j.mark.BindingGeneration, N: j.mark.N, PublicationID: j.mark.PublicationID}
}

// stepMark is the mark step of w, the WriteMark the core decided for src; before is the session's
// pending view as it stood before the core took src. A mark decided while this process's own put is
// in flight waits for that put's outcome (stepDeferred): the core kept the view.
func (p *Partition) stepMark(src protocol.Source, before marks.Pending, w protocol.Write) {
	l := p.marks
	if _, own := before.(marks.PendingOwnPut); own {
		l.deferred[w.Session] = append(l.deferred[w.Session], deferredMark{src: src, w: w})
		return
	}
	sid := w.Session
	prior := l.view(sid)
	owner, _, err := native.ParseMarkSubject(src.Subject)
	if err != nil {
		p.setMarkedBack(sid, prior)
		p.log.Warn("a mark source's subject names no owner; it is settled with no answer", "seq", src.Seq, "subject", src.Subject, "error", err)
		return
	}
	job := &markJob{sid: sid, owner: owner, src: src, before: prior, pending: before, mailboxes: p.checkpoint.MailboxStreamID}
	if off, refused := l.offBeforeState(owner); refused && !l.awaitsProbe(off) {
		p.setMarkedBack(sid, prior)
		job.mark = native.MarkSource{Owner: owner, Session: sid}
		if body, err := native.DecodeMarkSource(src.Subject, src.Data); err == nil {
			job.mark = body
		}
		p.runs.Go(func() { l.refuseOff(p.running, job, off) })
		return
	}
	mark, err := native.DecodeMarkSource(src.Subject, src.Data)
	var bad *native.ErrBadPublicationID
	switch {
	case errors.As(err, &bad):
		p.setMarkedBack(sid, prior)
		job.mark = bad.Mark
		job.mark.PublicationID = ""
		p.runs.Go(func() {
			l.answer(p.running, job, l.answerKey(p.running), native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalBadPublicationID}})
		})
		return
	case err != nil:
		p.setMarkedBack(sid, prior)
		p.log.Warn("a mark source's body is no mark; it is settled with no answer", "seq", src.Seq, "subject", src.Subject, "error", err)
		return
	}
	job.mark = mark
	job.candidates = candidates(p.core.State(), sid)
	view := ownPutView(prior, owner, src.Position())
	l.mu.Lock()
	l.setView(sid, view)
	l.jobs[sid] = job
	l.mu.Unlock()
	l.pending.SetPending(sid, src.Position())
	p.runs.Go(func() { l.run(p.running, job) })
}

// deferredMark is a mark the core decided while its session's view waited on this process's own
// put: its source and the WriteMark the core decided for it.
type deferredMark struct {
	src protocol.Source
	w   protocol.Write
}

// stepDeferred takes the oldest mark of each session that waited on its own put once that put's
// outcome has set the session's view, so the mark is decided from the record the outcome leaves:
// the core's view becomes this process's put of that mark, as the core sets it for a mark it
// decides, and the mark step takes it from the view the outcome left. It runs on the partition's
// goroutine after the views hand-off has made the outcomes' EndPending calls, with no commit
// between, so short of part (2)'s batch bound the mark's SetPending holds the checkpoint below its
// source.
func (p *Partition) stepDeferred() {
	l := p.marks
	for _, sid := range slices.Sorted(maps.Keys(l.deferred)) {
		before := p.core.MarkPending(sid)
		if _, own := before.(marks.PendingOwnPut); own {
			continue
		}
		next := l.deferred[sid]
		d := next[0]
		if len(next) == 1 {
			delete(l.deferred, sid)
		} else {
			l.deferred[sid] = next[1:]
		}
		if owner, _, err := native.ParseMarkSubject(d.src.Subject); err == nil {
			if err := p.core.SetMarked(sid, ownPutView(l.view(sid), owner, d.src.Position())); err != nil {
				p.log.Error("a mark that waited on its session's own put names a view the core refuses; it is settled with no answer", "session", sid, "seq", d.src.Seq, "error", err)
				continue
			}
		}
		p.stepMark(d.src, before, d.w)
	}
}

// ownPutView is the pending view of this process's own put of owner's mark at pos, over prior.
func ownPutView(prior protocol.MarkView, owner string, pos protocol.Position) protocol.PendingView {
	view := protocol.PendingView{Kind: marks.PendingOwnPut{}, Owner: owner, P: pos}
	switch v := prior.(type) {
	case protocol.SettledView:
		view.Prior = v
	case protocol.PendingView:
		view.Prior = v.Prior
	}
	return view
}

// setMarkedBack sets sid's view on the core back to v, the view before the core decided a mark it
// then refused with no write.
func (p *Partition) setMarkedBack(sid string, v protocol.MarkView) {
	if err := p.core.SetMarked(sid, v); err != nil {
		p.log.Error("a mark's view could not be set back", "session", sid, "error", err)
	}
}

// refuseOff answers job's mark refused off: keyed by wake-key where the gate past the setting and
// the guard reads it, and by the process key otherwise.
func (l *marksLoop) refuseOff(ctx context.Context, job *markJob, off Off) {
	key := processKey()
	if off.Reason == offUndeclared {
		key = l.answerKey(ctx)
	}
	l.answer(ctx, job, key, native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalOff}})
}

// answerKey is wake-key's bytes where the setting is on, the guard has answered and wake-key reads,
// and the process key otherwise; no wake-key is created to key an answer.
func (l *marksLoop) answerKey(ctx context.Context) []byte {
	if !l.cfg.Setting || !l.guard.Answered() {
		return processKey()
	}
	s, err := l.markStore(ctx)
	if err != nil {
		return processKey()
	}
	key, err := l.wakeKey(ctx, s)
	if err != nil {
		return processKey()
	}
	return key
}

// run applies job and posts its outcome; the job leaves the loop at its end.
func (l *marksLoop) run(ctx context.Context, job *markJob) {
	defer func() {
		l.mu.Lock()
		if l.jobs[job.sid] == job {
			delete(l.jobs, job.sid)
		}
		l.mu.Unlock()
	}()
	if hook := l.p.cfg.MarksHooks.BeforeMarkDecision; hook != nil {
		hook(job.sid)
	}
	l.apply(ctx, job)
}

// setBack posts job's session's view back to the view before the mark, with EndPending: the mark
// is decided with no write.
func (l *marksLoop) setBack(job *markJob) {
	l.post(viewChange{sid: job.sid, set: true, view: job.before, end: true})
}

// apply decides job's mark and acts on the decision.
func (l *marksLoop) apply(ctx context.Context, job *markJob) {
	p := l.p
	select {
	case <-l.guard.Probed():
	case <-ctx.Done():
		l.setBack(job)
		return
	}
	switch g := l.gate.MarksOn(ctx).(type) {
	case Off:
		l.setBack(job)
		l.refuseOff(ctx, job, g)
		return
	case Held:
		p.log.Info("a mark waits under a hold of the mark state; the owner's retry decides it", "session", job.sid, "seq", job.src.Seq, "gate", g)
		l.setBack(job)
		if g.Full {
			l.answer(ctx, job, l.answerKey(ctx), native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalFull}})
		}
		return
	}
	if l.sessionHeld(job.sid) {
		p.log.Info("a mark of a session the reconcile holds waits; the owner's retry decides it", "session", job.sid, "seq", job.src.Seq)
		l.setBack(job)
		return
	}
	s, err := l.markStore(ctx)
	if err != nil {
		p.log.Warn("the owner could not open its mark store for a mark; the owner's retry decides the mark", "session", job.sid, "seq", job.src.Seq, "error", err)
		l.setBack(job)
		return
	}
	key, err := l.wakeKey(ctx, s)
	if err != nil {
		p.log.Warn("the owner could not read wake-key for a mark; the owner's retry decides the mark", "session", job.sid, "seq", job.src.Seq, "error", err)
		l.setBack(job)
		return
	}
	term, err := l.term(ctx)
	if err != nil {
		p.log.Warn("the owner could not read envoy_fanout's identity for a mark's term; the owner's retry decides the mark", "session", job.sid, "error", err)
		l.setBack(job)
		return
	}
	for range markRounds {
		read, err := l.readMark(ctx, s, job.sid)
		if err != nil {
			p.log.Warn("the owner could not read a mark's record and copy; the owner's retry decides the mark", "session", job.sid, "seq", job.src.Seq, "error", err)
			l.setBack(job)
			return
		}
		d := l.decide(ctx, s, job, read, term)
		if !l.act(ctx, s, key, job, read, d) {
			return
		}
	}
	l.setBack(job)
}

// markRead is what a job read of its session's mark: the record and the copy at their leaders,
// the copy decoded where it holds a value, and what stands at the record's key (marks.Current).
type markRead struct {
	record  store.Record
	copy    store.FanoutKey
	decoded *native.MarkCopy
	cur     marks.Current
}

// readMark reads sid's record and copy. A record or copy that does not decode is an error: an
// undecodable key applies nothing, and a record that does not decode holds its session
// (holdUndecodable).
func (l *marksLoop) readMark(ctx context.Context, s MarkStore, sid string) (markRead, error) {
	var read markRead
	var err error
	if read.record, err = s.Record(ctx, sid); err != nil {
		return markRead{}, err
	}
	if read.copy, err = s.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+sid); err != nil {
		return markRead{}, err
	}
	if read.copy.Found {
		c, err := native.DecodeMarkCopy(read.copy.Value)
		if err != nil {
			l.holdUndecodable(ctx, s, sid)
			return markRead{}, err
		}
		read.decoded = &c
	}
	read.cur = marks.NoRecord{}
	switch c := read.decoded; {
	case read.record.Found:
		rec, err := native.DecodeMarkRecord(read.record.Value)
		if err != nil {
			l.holdUndecodable(ctx, s, sid)
			return markRead{}, err
		}
		read.cur = marks.Record{MarkRecord: rec}
	case c != nil && c.Tombstone != nil:
		read.cur = marks.Tombstone{MarkTombstone: *c.Tombstone}
	case c != nil && c.Record != nil && c.Prior != nil:
		// A create's copy with no record beside it, a crashed or refused create's or one this
		// restart replays: the tombstone it replaced still stands for the session.
		read.cur = marks.Tombstone{MarkTombstone: *c.Prior}
	}
	return read, nil
}

// endNeeded reports whether cur reads absent, as a tombstone or ended, where the mark reads the
// owner's end key before it decides.
func endNeeded(cur marks.Current) bool {
	r, ok := cur.(marks.Record)
	return !ok || r.Ended != nil
}

// unanswered reports whether heads hold a live head whose authority no read answered.
func unanswered(heads marks.Heads) bool {
	a, ok := heads.(marks.Authorities)
	return ok && slices.ContainsFunc(a.Live, func(x marks.Authority) bool { _, ok := x.(marks.Unanswered); return ok })
}

// decide is marks.ApplyMark's decision of job's mark over read, after the reads it names: the
// owner's end key where the record reads absent, as a tombstone or ended, and the heads, with the
// no-live-head listing before any decision; a decision that writes or answers nothing with a live
// head whose authority no read answered reads that head's parts and decides again, so a decision
// that needs no authority (a same-N retry) makes no part read.
func (l *marksLoop) decide(ctx context.Context, s MarkStore, job *markJob, read markRead, term native.MarkTerm) marks.MarkDecision {
	in := marks.MarkInput{
		Source: job.mark, P: job.position(), Term: term, MarkedAt: job.src.StoredAt, MarksOn: true,
		Heads: marks.HeadsNotRead{}, OwnerEnd: marks.EndKeyNotRead{}, Pending: job.pending,
	}
	if endNeeded(read.cur) {
		in.OwnerEnd = l.readEnd(ctx, s, job)
	}
	in.Heads, in.HeadsAt = l.readHeads(ctx, job.sid, job.candidates, false)
	parts := false
	for range 4 {
		d := marks.ApplyMark(read.cur, in)
		switch x := d.(type) {
		case marks.NeedReads:
			if x.What == marks.ReadOwnerEnd || x.What == marks.ReadBoth {
				in.OwnerEnd = l.readEnd(ctx, s, job)
			}
			if x.What == marks.ReadHeads || x.What == marks.ReadBoth {
				in.Heads, in.HeadsAt = l.readHeads(ctx, job.sid, job.candidates, parts)
			}
			continue
		case marks.Create, marks.Retake, marks.Raise, marks.Take, marks.NoAnswer:
			if !parts && unanswered(in.Heads) {
				parts = true
				in.Heads, in.HeadsAt = l.readHeads(ctx, job.sid, job.candidates, true)
				continue
			}
		}
		return d
	}
	return marks.NoAnswer{}
}

// ownerEnd is the owner's end key as the job read it, with its sequence.
type ownerEnd struct {
	seq uint64
	end native.MarkEnd
}

// readEnd reads the owner's end key of job's session at the leader: any answer but a value or a
// confirmed absence is EndKeyUnknown.
func (l *marksLoop) readEnd(ctx context.Context, s MarkStore, job *markJob) marks.OwnerEnd {
	read, err := s.EndKey(ctx, job.owner, job.sid)
	if err != nil {
		return marks.EndKeyUnknown{}
	}
	switch r := read.(type) {
	case store.EndKey:
		return marks.EndKey{MarkEnd: r.End}
	case store.NoEndKey:
		return marks.NoEndKey{}
	}
	return marks.EndKeyUnknown{}
}

// act acts on d, job's decision over read, and reports whether the job decides its mark again: a
// first put JetStream refused other than for room, or a put settled lost, leaves the view to the
// record a leader read shows.
func (l *marksLoop) act(ctx context.Context, s MarkStore, key []byte, job *markJob, read markRead, d marks.MarkDecision) bool {
	p := l.p
	switch d := d.(type) {
	case marks.Create:
		return l.writeMark(ctx, s, key, job, read, d.Write, true)
	case marks.Retake:
		return l.writeMark(ctx, s, key, job, read, d.Write, false)
	case marks.Raise:
		return l.writeMark(ctx, s, key, job, read, d.Write, false)
	case marks.Take:
		return l.writeMark(ctx, s, key, job, read, d.Write, false)
	case marks.EndMThenRefuse:
		return l.writeEnd(ctx, s, key, job, read, d.Write, read.record.Revision, d.End, native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalNotOwner}})
	case marks.WriteEndedM:
		end := native.EndAnswer{Session: job.sid, Echo: native.EndEcho{BindingGeneration: d.Write.BindingGeneration, N: d.Write.N, Case: native.MarkEndCaseM}, Ended: &native.MarkEndReport{Case: native.MarkEndCaseM, N: d.Write.N}}
		return l.writeEnd(ctx, s, key, job, read, d.Write, d.Revision, end, native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalNotOwner}})
	case marks.WritePendingEnd:
		return l.writePendingEnd(ctx, s, key, job, read, d)
	case marks.Reanswer:
		l.reanswer(ctx, s, key, job, read)
	case marks.AnswerStale:
		l.setBack(job)
		l.answer(ctx, job, key, native.MarkAnswer{Stale: &native.MarkStale{StandingN: d.StandingN}})
	case marks.AnswerEnded:
		l.setBack(job)
		ended := d.Ended
		l.answer(ctx, job, key, native.MarkAnswer{Ended: &ended})
	case marks.RefuseOff:
		l.setBack(job)
		l.answer(ctx, job, key, native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalOff}})
	case marks.RefuseNotOwner:
		l.setBack(job)
		l.answer(ctx, job, key, native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalNotOwner}})
	case marks.NoAnswer:
		l.setBack(job)
	default:
		p.log.Error("the mark core answered a decision the mark step does not act on", "session", job.sid, "decision", d)
		l.setBack(job)
	}
	return false
}

// putOutcome is how a record put settled: stored at revision; refused for room (full); a first put
// refused for another stated reason (refused) or a put settled lost to the record read shows (lost),
// after both of which the view takes the record a leader read shows; or not settled, since the
// owner stopped serving the partition (stopped) or the copy write failed before any put (err).
type putOutcome struct {
	stored   bool
	revision uint64
	full     bool
	refused  bool
	lost     bool
	stopped  bool
	err      error
}

// put writes w, the copy and then the record, and settles the record's put under Decision 2's
// resend rule: a put whose outcome is unknown or that the server held back is sent again, byte for
// byte at the same expected revision, with a backoff, and no leader read settles it but the one
// after a 10071, which settles it stored where the record holds the put's bytes and lost otherwise.
// The resends end only with the owner's stop.
func (l *marksLoop) put(ctx context.Context, s MarkStore, w store.MarkWrite) putOutcome {
	p := l.p
	result, err := s.Write(ctx, p.owner, w)
	if err != nil {
		return putOutcome{err: err}
	}
	first := true
	for wait := markResendFirst; ; wait = min(2*wait, markResendLast) {
		switch r := result.(type) {
		case store.Stored:
			return putOutcome{stored: true, revision: r.Revision}
		case store.Refused:
			switch {
			case r.Full():
				return putOutcome{full: true}
			case first:
				return putOutcome{refused: true}
			case r.WrongLastSequence():
				read, err := s.Record(ctx, w.Session)
				if err == nil && read.Found && bytes.Equal(read.Value, w.Record) {
					return putOutcome{stored: true, revision: read.Revision}
				}
				if err == nil {
					return putOutcome{lost: true}
				}
			}
		}
		first = false
		if ctx.Err() != nil || p.owner.Err() != nil {
			return putOutcome{stopped: true}
		}
		if p.clock.Sleep(ctx, wait) != nil {
			return putOutcome{stopped: true}
		}
		if result, err = s.PutRecordAgain(ctx, p.owner, w, w.RecordLast); err != nil {
			if ctx.Err() != nil || p.owner.Err() != nil {
				return putOutcome{stopped: true}
			}
			result = store.Unknown{Err: err}
		}
	}
}

// markWrite is the store's write of rec over read: the copy, rec with the tombstone a create
// replaces as its prior, and the record at the revision read.
func markWrite(sid string, read markRead, rec native.MarkRecord, create bool) (store.MarkWrite, error) {
	c := native.MarkCopy{Record: &rec}
	if t, ok := read.cur.(marks.Tombstone); ok && create {
		prior := t.MarkTombstone
		c.Prior = &prior
	}
	copyValue, err := native.EncodeMarkCopy(c)
	if err != nil {
		return store.MarkWrite{}, err
	}
	record, err := native.EncodeMarkRecord(rec)
	if err != nil {
		return store.MarkWrite{}, err
	}
	return store.MarkWrite{Session: sid, Copy: copyValue, CopyLast: read.copy.Revision, Record: record, RecordLast: read.record.Revision}, nil
}

// writeMark writes rec, the record of a create (create) or of a retake, raise or take, and acts on
// its outcome: stored, the view stands on rec and the mark is answered applied; refused for room,
// the copy is written back and the mark answered refused: full; otherwise as put says.
func (l *marksLoop) writeMark(ctx context.Context, s MarkStore, key []byte, job *markJob, read markRead, rec native.MarkRecord, create bool) bool {
	p := l.p
	rec = l.dropGoneEntries(ctx, s, job.sid, rec)
	w, err := markWrite(job.sid, read, rec, create)
	if err != nil {
		p.log.Error("a mark's record or copy does not encode; it is settled with no answer", "session", job.sid, "error", err)
		l.setBack(job)
		return false
	}
	out := l.put(ctx, s, w)
	switch {
	case out.stored:
		l.post(viewChange{sid: job.sid, set: true, view: protocol.Standing{Record: rec}, end: true})
		l.answerApplied(ctx, job, key)
	case out.full:
		l.writeBack(ctx, s, job, read, create)
		l.setBack(job)
		l.answer(ctx, job, key, native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalFull}})
	case out.refused, out.lost:
		return true
	case out.err != nil:
		p.log.Warn("a mark's copy write failed; no record put was sent, and the owner's retry decides the mark", "session", job.sid, "error", out.err)
		l.setBack(job)
	}
	return false
}

// writeBack writes job's copy back to its state before the mark after a record write refused for
// room, at the revision the copy write left: a create's prior tombstone, a purge of the key where it
// carried none, and for a retake, raise or take the record's value, or the copy as it stood where it
// holds an end the record lacks, at that end's version above the record's, so a plain start writes
// the end forward.
func (l *marksLoop) writeBack(ctx context.Context, s MarkStore, job *markJob, read markRead, create bool) {
	p := l.p
	var back []byte
	var err error
	switch r, standing := read.cur.(marks.Record); {
	case create:
		if t, ok := read.cur.(marks.Tombstone); ok {
			back, err = native.EncodeMarkCopy(native.MarkCopy{Tombstone: &t.MarkTombstone})
		}
	case read.decoded != nil && read.decoded.Record != nil && read.decoded.Record.Ended != nil && standing && r.Ended == nil:
		back = read.copy.Value
	case standing:
		rec := r.MarkRecord
		back, err = native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	}
	if err != nil {
		p.log.Error("a refused mark's copy could not be encoded to write back", "session", job.sid, "error", err)
		return
	}
	now, err := s.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+job.sid)
	if err == nil {
		_, err = s.WriteBack(ctx, p.owner, job.sid, back, now.Revision)
	}
	if err != nil {
		p.log.Warn("a refused mark's copy could not be written back; the reconcile settles it at the next start", "session", job.sid, "error", err)
	}
}

// writeEnd writes rec, the record ended at revision (0 where absent), copy first, so a deposed
// owner's write is refused; once stored, the session's view is the ended record, the end's answer
// is stored on the owner's lane and then the mark's.
func (l *marksLoop) writeEnd(ctx context.Context, s MarkStore, key []byte, job *markJob, read markRead, rec native.MarkRecord, revision uint64, end native.EndAnswer, mark native.MarkAnswer) bool {
	p := l.p
	rec = l.dropGoneEntries(ctx, s, job.sid, rec)
	copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	var record []byte
	if err == nil {
		record, err = native.EncodeMarkRecord(rec)
	}
	if err != nil {
		p.log.Error("an ended record or its copy does not encode; the mark is settled with no answer", "session", job.sid, "error", err)
		l.setBack(job)
		return false
	}
	out := l.put(ctx, s, store.MarkWrite{Session: job.sid, Copy: copyValue, CopyLast: read.copy.Revision, Record: record, RecordLast: revision})
	switch {
	case out.stored:
		l.post(viewChange{sid: job.sid, set: true, view: protocol.Ended{Record: rec}, end: true})
		l.answerEnd(ctx, job, key, end, marks.UnkeyedEnd{Case: marks.UnkeyedM, BindingGeneration: rec.BindingGeneration})
		l.answer(ctx, job, key, mark)
	case out.refused, out.lost:
		return true
	case out.full, out.err != nil:
		p.log.Warn("an ended record's write was refused; its copy stays ended and the owner's retry decides the mark", "session", job.sid, "full", out.full, "error", out.err)
		l.setBack(job)
	}
	return false
}

// writePendingEnd writes d's record, the written-back mark ended by its owner's stored end, at the
// written-back view's revision, copy first; once stored, the end's answer goes on the owner's lane
// with its case and N, the pending view ends, and the mark is answered not_owner with no live head,
// or ended by that end with one. A put settled lost found the deposed write landed, so the stored
// end is applied to the record the leader read shows (endOverLanded) and written at its revision.
func (l *marksLoop) writePendingEnd(ctx context.Context, s MarkStore, key []byte, job *markJob, read markRead, d marks.WritePendingEnd) bool {
	p := l.p
	rec := l.dropGoneEntries(ctx, s, job.sid, d.Write)
	copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	var record []byte
	if err == nil {
		record, err = native.EncodeMarkRecord(rec)
	}
	if err != nil {
		p.log.Error("a written-back mark's ended record does not encode; the mark is settled with no answer", "session", job.sid, "error", err)
		l.setBack(job)
		return false
	}
	endRead, endErr := s.EndKey(ctx, job.owner, job.sid)
	out := l.put(ctx, s, store.MarkWrite{Session: job.sid, Copy: copyValue, CopyLast: read.copy.Revision, Record: record, RecordLast: d.Revision})
	for range markRounds {
		if !out.lost || endErr != nil {
			break
		}
		next, w, ok := l.endOverLanded(ctx, s, job, endRead, d)
		if !ok {
			break
		}
		rec, out = next, l.put(ctx, s, w)
	}
	switch {
	case out.stored:
		l.post(viewChange{sid: job.sid, set: true, view: protocol.Ended{Record: rec}, end: true})
		if e, ok := endRead.(store.EndKey); ok && endErr == nil {
			keyName, _ := native.MarkEndKey(job.owner, job.sid, false)
			end := native.EndAnswer{Session: job.sid, Echo: native.EndEcho{Key: keyName, BindingGeneration: e.End.BindingGeneration, N: e.End.N, Case: e.End.Kind}, Ended: &d.Ended}
			place := marks.EndKeyPlace{Subject: "$KV." + native.EndsBucket + "." + keyName, Seq: e.Seq, StreamID: s.Identity().Ends}
			l.answerEnd(ctx, job, key, end, marks.KeyedEnd{Case: marks.KeyedCase(e.End.Kind), Place: place})
		}
		if _, live := l.liveHeads(ctx, job); live {
			ended := d.Ended
			l.answer(ctx, job, key, native.MarkAnswer{Ended: &ended})
		} else {
			l.answer(ctx, job, key, native.MarkAnswer{Refused: &native.MarkRefused{Reason: native.MarkRefusalNotOwner}})
		}
	case out.refused, out.lost:
		return true
	case out.full, out.err != nil:
		p.log.Warn("a written-back mark's ended record was refused; its copy stays ended and the owner's retry decides the mark", "session", job.sid, "full", out.full, "error", out.err)
		l.setBack(job)
	}
	return false
}

// endOverLanded is the owner's stored end applied to the record a leader read shows after the
// pending end's put settled lost, and the write of that ended record at the read record's revision,
// the copy first at its revision now; false where no end key was read, the read fails or shows no
// record, or the end writes none.
func (l *marksLoop) endOverLanded(ctx context.Context, s MarkStore, job *markJob, endRead store.EndKeyRead, d marks.WritePendingEnd) (native.MarkRecord, store.MarkWrite, bool) {
	e, ok := endRead.(store.EndKey)
	if !ok || d.Write.Ended == nil {
		return native.MarkRecord{}, store.MarkWrite{}, false
	}
	read, err := s.Record(ctx, job.sid)
	if err != nil || !read.Found {
		return native.MarkRecord{}, store.MarkWrite{}, false
	}
	landed, err := native.DecodeMarkRecord(read.Value)
	if err != nil {
		return native.MarkRecord{}, store.MarkWrite{}, false
	}
	act, ok := marks.ApplyEnd(marks.Record{MarkRecord: landed}, marks.EndInput{
		Session: job.sid, Source: marks.OwnerKey{Owner: job.owner, End: e.End}, At: d.Write.Ended.At, Position: job.position(),
		Term: d.Write.Term, HeadsAt: d.Write.Ended.Snapshot, Pending: marks.NotPending{},
	}).(marks.EndAct)
	if !ok || act.Write == nil {
		return native.MarkRecord{}, store.MarkWrite{}, false
	}
	rec := *act.Write
	copyNow, err := s.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+job.sid)
	if err != nil {
		return native.MarkRecord{}, store.MarkWrite{}, false
	}
	copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	var record []byte
	if err == nil {
		record, err = native.EncodeMarkRecord(rec)
	}
	if err != nil {
		return native.MarkRecord{}, store.MarkWrite{}, false
	}
	return rec, store.MarkWrite{Session: job.sid, Copy: copyValue, CopyLast: copyNow.Revision, Record: record, RecordLast: read.Revision}, true
}

// liveHeads reports whether the session's heads hold a live head, as the owner read answers it.
func (l *marksLoop) liveHeads(ctx context.Context, job *markJob) (marks.Heads, bool) {
	heads, _ := l.readHeads(ctx, job.sid, job.candidates, false)
	a, ok := heads.(marks.Authorities)
	return heads, ok && len(a.Live) > 0
}

// reanswer answers the record's own N again: the session's view takes the record read, the copy
// is written again where the record is newer than it, so a record that landed after the batch bound,
// or a deposed owner's create that landed after a write-back, is kept from absence retirement, and
// the mark is answered applied.
func (l *marksLoop) reanswer(ctx context.Context, s MarkStore, key []byte, job *markJob, read markRead) {
	p := l.p
	r := read.cur.(marks.Record)
	rec := r.MarkRecord
	l.post(viewChange{sid: job.sid, set: true, view: recordView(&rec), end: true})
	if c := read.decoded; c == nil || c.Record == nil || c.Record.Version < rec.Version {
		copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
		if err == nil {
			_, err = s.WriteBack(ctx, p.owner, job.sid, copyValue, read.copy.Revision)
		}
		if err != nil {
			p.log.Warn("the copy of a record newer than it could not be written again; the reconcile writes it at the next start", "session", job.sid, "error", err)
		}
	}
	l.answerApplied(ctx, job, key)
}

// answerApplied answers job's mark applied, once the partition lets it go (awaitAnswerable), with
// the last mail copy below P and the handled position of each context registered below P: each the
// heads view held registered when the mark was decided, and each it holds registered once the
// answer may go whose mailbox holds a copy or its registration marker below P, as a registration
// below P that the session hold held at the decision does once drained. Part (2)'s batch bound
// settles it with no answer, and a read of the heads view or a mailbox that fails sends none, for
// the owner's retry to decide.
func (l *marksLoop) answerApplied(ctx context.Context, job *markJob, key []byte) {
	p := l.p
	if job.bound.Load() {
		return
	}
	if err := l.awaitAnswerable(ctx, job.sid, job.src.Position()); err != nil || job.bound.Load() {
		return
	}
	now, err := l.sessionContexts(ctx, job.sid)
	if err != nil {
		p.log.Warn("the owner could not read the session's contexts once a mark's answer could go; it sends no answer, and the owner's retry decides the mark", "session", job.sid, "error", err)
		return
	}
	decided := map[protocol.ContextKey]bool{}
	var keys []protocol.ContextKey
	for _, c := range job.candidates {
		if c.status == listenerwire.FanoutContextStatusRegistered {
			decided[c.key] = true
			keys = append(keys, c.key)
		}
	}
	for _, c := range now {
		if c.status == listenerwire.FanoutContextStatusRegistered && !decided[c.key] {
			keys = append(keys, c.key)
		}
	}
	applied := &native.MarkApplied{P: job.src.Seq}
	for _, k := range keys {
		last, registered, err := l.lastBelow(ctx, k, job.src.Position())
		if err != nil {
			p.log.Warn("the owner could not read a context's last copy below a mark; it sends no answer, and the owner's retry decides the mark", "session", job.sid, "context", k.Context, "error", err)
			return
		}
		// A context registered since the decision whose mailbox shows no registration below P was
		// registered above P.
		if !registered && !decided[k] {
			continue
		}
		var handled uint64
		if h, ok := p.positions.Handled(k.Session, k.Context); ok && h.MailboxStreamID == job.mailboxes {
			handled = h.MailboxSeq
		}
		applied.Contexts = append(applied.Contexts, native.MarkAppliedContext{Context: k.Context, LastBelowP: last, Handled: handled})
	}
	slices.SortFunc(applied.Contexts, func(a, b native.MarkAppliedContext) int {
		switch {
		case a.Context < b.Context:
			return -1
		case a.Context > b.Context:
			return 1
		}
		return 0
	})
	l.answer(ctx, job, key, native.MarkAnswer{Applied: applied})
}

// lastBelow is the mailbox sequence of key's last mail copy whose source is below p, 0 for none,
// and whether key's mailbox shows it registered below p: such a copy, or its registration marker,
// which a registration that takes effect stores at its own source. A marker is never the last
// copy: the owner freezes the session once each context's handled mailbox_seq reaches it, and
// nothing makes that position reach a marker. The copy is the last the partition stored since its
// activation, and for a context with none a leader read of the newest message on its mailbox
// subject, taken where it is a copy below p, and otherwise a walk of the subject from its first
// message, as after a restart that replays p with later copies stored.
func (l *marksLoop) lastBelow(ctx context.Context, key protocol.ContextKey, p protocol.Position) (last uint64, registered bool, err error) {
	if seq, ok := l.ownCopyBelow(key, p); ok {
		return seq, true, nil
	}
	mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
	if err != nil {
		return 0, false, err
	}
	client := l.p.client
	newest, err := client.LastBySubject(ctx, native.MailboxStream, mailbox)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return 0, false, nil
	case err != nil:
		return 0, false, err
	}
	if marker, ok := below(newest, p); ok && marker == "" {
		return newest.Sequence, true, nil
	}
	for seq := uint64(1); ; {
		msg, err := client.NextBySubject(ctx, native.MailboxStream, mailbox, seq)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return last, registered, nil
		case err != nil:
			return 0, false, err
		}
		switch marker, ok := below(msg, p); {
		case !ok:
		case marker == "":
			last, registered = msg.Sequence, true
		case marker == native.MarkerRegistration:
			registered = true
		}
		seq = msg.Sequence + 1
	}
}

// below reports whether msg names a source below p, under p's stream identity, with its marker
// kind, "" for a mail copy: of the markers, only a registration marker names a source.
func below(msg bus.SubjectMessage, p protocol.Position) (marker string, ok bool) {
	h := nats.Header(msg.Header)
	if h.Get(native.HeaderSourceStreamID) != p.StreamID {
		return "", false
	}
	seq, err := strconv.ParseUint(h.Get(native.HeaderSourceSeq), 10, 64)
	return h.Get(native.HeaderMarker), err == nil && seq < p.Seq
}

// answer stores a, job's mark's answer with its session and echo, on the owner's lane under the id
// marks.MarkAnswerID gives with key.
func (l *marksLoop) answer(ctx context.Context, job *markJob, key []byte, a native.MarkAnswer) {
	a.Session, a.Echo = job.sid, job.echo()
	l.publish(ctx, job, marks.MarkAnswerID(key, job.sid, job.lane(), job.mark.N, job.mark.PublicationID), native.LaneMessage{MarkAnswer: &a})
}

// answerEnd stores a, the answer of end, on job's owner's lane under the id marks.EndAnswerID gives
// with key.
func (l *marksLoop) answerEnd(ctx context.Context, job *markJob, key []byte, a native.EndAnswer, end marks.AnswerEnd) {
	l.publish(ctx, job, marks.EndAnswerID(key, job.sid, job.lane(), a.Echo.N, end), native.LaneMessage{EndAnswer: &a})
}

// publish stores m on job's owner's lane in ENVOY_NOTIFICATIONS under id, on the replica's storage
// connection; one ENVOY_NOTIFICATIONS' duplicate window merges with a stored one is stored.
func (l *marksLoop) publish(ctx context.Context, job *markJob, id string, m native.LaneMessage) {
	p := l.p
	data, err := native.EncodeLaneMessage(m)
	if err != nil {
		p.log.Error("a lane message does not encode; it is not stored", "session", job.sid, "error", err)
		return
	}
	msg := &nats.Msg{Subject: job.lane(), Header: nats.Header{native.HeaderNatsMsgID: []string{id}}, Data: data}
	if _, err := p.js.PublishMsg(ctx, msg); err != nil {
		p.log.Warn("a lane message could not be stored; the owner's retry is answered again", "session", job.sid, "lane", job.lane(), "error", err)
	}
}
