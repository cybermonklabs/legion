package scan

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The move back's end (m). Partition.Retire calls the replica's retire-end hook on the session's
// partition's goroutine once the heads view holds each of the session's contexts retired, and the
// hook's body, RetireEnd, decides there only from what the marks loop keeps in memory: the
// session's pending view and its mark's job. Its reads and writes run on a job of the loop
// (retireEnd), so the partition's copying never waits on them, and a later call answers what the
// job came to. The job ends the session's mark only once leader reads of its stored heads show each
// context retired, whatever the core's forwarding status, and decides the end by marks.ApplyEnd
// with the snapshot of envoy_context_records it then reads: a standing record, a mark applied after
// retire's requests were published included, and a write-back's pending view, by compare-and-set at
// the revision the reconcile read, are written ended (m), copy first, under Decision 2's resend rule
// (marksLoop.put), and the end's answer stored on the owner's lane; a record already ended (m) has
// that answer stored again under the same id. A write refused for room keeps its ended copy and
// leaves retire not done until room returns.

// retireJob is the end (m) a call of RetireEnd started: finished once the job has ended, and done
// where it found the session's stored heads retired and either ended its mark (m) with the answer
// stored or found no mark standing.
type retireJob struct {
	finished, done bool
}

// RetireEnd is the replica's retire-end hook's body on session sid's partition, on its goroutine:
// it reports done only once a job of the marks loop has found every stored head of the session
// retired at its leader and has ended the session's mark (m) with the end's answer stored on the
// owner's lane, or found no mark standing. While the session's view is pending for this process's
// own put, or its mark's job still runs, it reports not done, so the end is decided from the record
// as that write's outcome leaves it and no answer of that mark follows retire's done; while the
// reconcile has not settled the session it reports not done; a write-back's pending view it decides
// at once. Where the partition last read a state in which no mark can stand, the job decides alone,
// since a reconcile that cannot list the mark stores there settles no session. Each call that finds
// no job running answers the last job's outcome once, and a call after a done or a not done starts a
// new job.
func (p *Partition) RetireEnd(_ context.Context, sid string) (bool, error) {
	l := p.marks
	if !l.configured {
		return true, nil
	}
	if !l.lastEndsRow().noMark() {
		switch p.MarkPending(sid).(type) {
		case marks.PendingOwnPut, marks.ReconcileUnsettled:
			return false, nil
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.jobs[sid] != nil {
		return false, nil
	}
	if job, ok := l.retires[sid]; ok {
		if !job.finished {
			return false, nil
		}
		delete(l.retires, sid)
		if job.done {
			return true, nil
		}
	}
	if l.retires == nil {
		l.retires = map[string]*retireJob{}
	}
	job := &retireJob{}
	l.retires[sid] = job
	p.runs.Go(func() {
		done := l.retireEnd(p.running, sid)
		l.mu.Lock()
		job.finished, job.done = true, done
		l.mu.Unlock()
	})
	return false, nil
}

// retireEnd is the job of retire's end (m) of session sid, and reports whether it is done. It reads
// the partition's state first: where no mark can stand it is done with no end, and where the state
// lets no end apply it is not done. Under a shut gate, a session the reconcile has not settled and a
// pending put of this process it does nothing. A compare-and-set refused because another write landed
// first, a deposed owner's written-back create among them, or a put settled lost, is decided again
// from the record a leader read then shows, never reporting done while that read shows a standing
// record.
func (l *marksLoop) retireEnd(ctx context.Context, sid string) bool {
	p := l.p
	if row := l.endsState(ctx); row != endsApply {
		return row.noMark()
	}
	if l.gateHeld(ctx) {
		return false
	}
	contexts, err := l.sessionContexts(ctx, sid)
	if err != nil || !l.storedRetired(ctx, contexts) {
		return false
	}
	s, key, term, ready := l.endsReady(ctx)
	if !ready {
		return false
	}
	pending := p.MarkPending(sid)
	switch pending.(type) {
	case marks.PendingOwnPut, marks.ReconcileUnsettled:
		return false
	}
	_, writtenBack := pending.(marks.PendingWrittenBack)
	for range markRounds {
		read, err := l.readMark(ctx, s, sid)
		if err != nil {
			p.log.Warn("the owner could not read a session's record and copy for retire's end (m); retire is not done", "session", sid, "error", err)
			return false
		}
		heads, headsAt, err := l.endHeads(ctx, sid)
		if err != nil {
			return false
		}
		act, ok := marks.ApplyEnd(read.cur, marks.EndInput{
			Session: sid, Source: marks.Retire{}, At: p.clock.Now(), Position: headsAt, Term: term,
			Heads: heads, HeadsAt: headsAt, Pending: pending,
		}).(marks.EndAct)
		if !ok {
			return false
		}
		if act.Write == nil {
			return l.retireOver(ctx, key, sid, read.cur, writtenBack)
		}
		rec := l.dropGoneEntries(ctx, s, sid, *act.Write)
		revision := read.record.Revision
		if act.EndsPending {
			revision = act.Revision
		}
		out, err := l.writeEnded(ctx, s, sid, read, rec, revision)
		switch {
		case err != nil:
			return false
		case out.refused, out.lost:
			pending = marks.NotPending{}
			continue
		case out.full:
			p.log.Warn("retire's end (m) was refused for room; its copy stays ended and retire is not done until room returns", "session", sid)
			return false
		case !out.stored:
			return false
		}
		l.post(viewChange{sid: sid, set: true, view: protocol.Ended{Record: rec}, end: writtenBack})
		return l.storeEndAnswer(ctx, key, sid, rec) == nil
	}
	return false
}

// retireOver is retire's end over cur, where it writes no record: a written-back view whose
// deposed write landed takes that record and ends; a record ended (m) has its end's answer stored
// again; and where no mark stands retire is done with no end.
func (l *marksLoop) retireOver(ctx context.Context, key []byte, sid string, cur marks.Current, writtenBack bool) bool {
	r, ok := cur.(marks.Record)
	if !ok {
		return true
	}
	rec := r.MarkRecord
	if writtenBack {
		l.post(viewChange{sid: sid, set: true, view: recordView(&rec), end: true})
	}
	if rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM {
		return true
	}
	return l.storeEndAnswer(ctx, key, sid, rec) == nil
}

// storedRetired reports whether leader reads of the stored heads of contexts show each retired: a
// head key that reads absent was collected, a head whose raw status is not retired, one that keeps
// Lost among them, is live, and a read that fails or does not decode proves nothing.
func (l *marksLoop) storedRetired(ctx context.Context, contexts []sessionContext) bool {
	for _, c := range contexts {
		head, ok, err := l.readStoredContextHead(ctx, c.key, c.revision)
		if err != nil || ok && marks.HeadLifeOf(head) == marks.Live {
			return false
		}
	}
	return true
}

// storeEndAnswer stores the answer of rec's end (m) on its owner's lane under the id
// marks.EndAnswerID gives with key, a function of its inputs alone, so a store again after a crash
// or a takeover merges with one ENVOY_NOTIFICATIONS' duplicate window holds. An error is an answer
// not known stored.
func (l *marksLoop) storeEndAnswer(ctx context.Context, key []byte, sid string, rec native.MarkRecord) error {
	p := l.p
	n := rec.Ended.N
	a := native.EndAnswer{Session: sid, Echo: native.EndEcho{BindingGeneration: rec.BindingGeneration, N: n, Case: native.MarkEndCaseM}, Ended: &native.MarkEndReport{Case: native.MarkEndCaseM, N: n}}
	data, err := native.EncodeLaneMessage(native.LaneMessage{EndAnswer: &a})
	if err != nil {
		p.log.Error("retire's end (m) answer does not encode; it is not stored", "session", sid, "error", err)
		return err
	}
	lane := native.OwnerWakePrefix + rec.Owner
	id := marks.EndAnswerID(key, sid, lane, n, marks.UnkeyedEnd{Case: marks.UnkeyedM, BindingGeneration: rec.BindingGeneration})
	if _, err := p.js.PublishMsg(ctx, &nats.Msg{Subject: lane, Header: nats.Header{native.HeaderNatsMsgID: []string{id}}, Data: data}); err != nil {
		p.log.Warn("retire's end (m) answer could not be stored; retire is not done until it is", "session", sid, "lane", lane, "error", err)
		return err
	}
	return nil
}
