package scan

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
)

// The ends frontier (marks.EndsFrontier), which the partition's goroutine owns. After each drain of
// the views hand-off, and in each checkpoint commit before it reads the frontier, the partition
// weighs what holds its end checks (holdsEnds) and observes the frontier: a hold that begins with
// no frontier sets it from the owed time, the stored time of the oldest source the partition owes
// as INFRA-8633's lag gauge reads it (ReadOwedNow, LastOwedRead), and a partition that holds
// nothing clears it. Every checkpoint commit carries it as ends_frontier_at.

// frontierState is the marks loop's ends frontier and the facts holdsEnds weighs, each changed on
// the partition's goroutine alone but state, posted and published.
type frontierState struct {
	value marks.EndsFrontier
	// gated and row are what the last drain copied: whether the reconcile's gate is shut, and the
	// row of the partition's last reading of its state.
	gated bool
	row   endsRow
	// endCWaits are the sessions whose end (c) waits on an authority read that has not answered.
	endCWaits map[string]bool
	// pending are the partition's pending views, by session.
	pending map[string]protocol.PendingView
	// recovered is the checkpoint the activation read, which the owed read counts from until the
	// owner's first commit; stored is the ends_frontier_at of the last checkpoint that landed, the
	// recovered one's until the first commit.
	recovered listenerwire.FanoutCheckpoint
	stored    time.Time

	// state is the partition's last reading of its state (marks_endstate.go), nil before the first.
	state atomic.Pointer[endsReading]
	// posted are the end (c) waits put on the hand-off, under postMu.
	postMu sync.Mutex
	posted map[string]bool
	// published is the frontier and the stored one as MarkStats reads them, nil until the
	// activation has read its checkpoint record.
	published atomic.Pointer[frontierReading]
}

// frontierReading is a published frontier: the partition's and the last landed commit's, zero for
// none.
type frontierReading struct {
	at, stored time.Time
}

// owedSkew is what the frontier takes off a nothing-owed read's server time: twice the bound
// between a server's clock and a program's, since two servers' clocks can differ by twice it.
const owedSkew = 2 * contracts.ClockSkewBound

// holdsEnds reports whether the partition defers an end check for the position through, from what it
// keeps in memory alone. A state in which no mark can stand defers none, whatever else holds. A state
// that lets no end apply defers each, and so does one the partition has not read yet, so no commit
// clears the frontier between an activation and that read. Otherwise these defer one: the activation's
// hold, until the reconcile's listings have returned and each listed session is settled or held; a
// session the reconcile has not settled or holds in markheld.<sid>; the reconcile's gate as the last
// drain copied it; a view a write-back left pending; a mark's own put still in flight once the
// checkpoint may pass its source; and a session whose end (c) waits on an authority read. It runs on
// the partition's goroutine.
func (l *marksLoop) holdsEnds(through uint64) bool {
	if !l.configured {
		return false
	}
	r, f := &l.restore, &l.frontier
	if f.row.noMark() {
		return false
	}
	if f.row.holds() || !r.listed || len(r.unsettled) > 0 || len(r.held) > 0 || f.gated || len(f.endCWaits) > 0 {
		return true
	}
	for _, v := range f.pending {
		switch v.Kind.(type) {
		case marks.PendingWrittenBack:
			return true
		case marks.PendingOwnPut:
			if v.P.StreamID != l.p.identity || v.P.Seq <= through {
				return true
			}
		}
	}
	return false
}

// EndsFrontierAt is the partition's ends frontier, false while it holds nothing: what each
// checkpoint commit carries. It reads the partition's value alone.
func (l *marksLoop) EndsFrontierAt() (time.Time, bool) {
	return l.frontier.value.At()
}

// commitsThrough is the position the partition's next checkpoint commits.
func (p *Partition) commitsThrough() uint64 {
	if p.kept != nil {
		return p.kept.through
	}
	return p.settled
}

// observeFrontier observes the frontier after a drain of the views hand-off: it copies the gate and
// the row of the partition's state, and a hold that begins with no frontier sets it from a read of the
// oldest owed source made now (owedFrontier).
func (p *Partition) observeFrontier(ctx context.Context) {
	l := p.marks
	if !l.configured {
		return
	}
	f := &l.frontier
	f.gated, f.row = l.restore.gated.Load(), l.lastEndsRow()
	next, needOwed := f.value.Observe(l.holdsEnds(p.commitsThrough()))
	if needOwed {
		next = p.owedFrontier(ctx, next)
	}
	l.setFrontier(next)
}

// observeAtCommit observes the frontier for the position through that a commit names, with no input
// or output: a hold that begins with no frontier there takes the time as for a failed read.
func (p *Partition) observeAtCommit(through uint64) {
	l := p.marks
	if !l.configured {
		return
	}
	next, needOwed := l.frontier.value.Observe(l.holdsEnds(through))
	if needOwed {
		next = p.frontierFromMemory(next)
	}
	l.setFrontier(next)
}

// owedFrontier sets f from the partition's oldest owed source read now: its stored time, or the
// hold's start where nothing is owed; a read that fails takes the time from memory.
func (p *Partition) owedFrontier(ctx context.Context, f marks.EndsFrontier) marks.EndsFrontier {
	read, err := p.ReadOwedNow(ctx)
	if err != nil {
		p.log.Warn("a hold of the partition's ends began and its oldest owed source could not be read; the ends frontier takes the last answered read", "error", err)
		return p.frontierFromMemory(f)
	}
	at := p.clock.Now()
	if read.Outcome == OwedSource {
		at = read.StoredAt
	}
	next, err := f.Set(at)
	if err != nil {
		return p.frontierFromMemory(f)
	}
	return next
}

// frontierFromMemory sets f as for a failed read: from the last answered read since the
// acquisition under the partition's identity of ENVOY_NOTIFICATIONS (marks.OwedTime), or else to
// the earliest time, keeping the oldest owed source for one move.
func (p *Partition) frontierFromMemory(f marks.EndsFrontier) marks.EndsFrontier {
	if at, ok := marks.OwedTime(p.owedReading(), p.identity, owedSkew); ok {
		if next, err := f.Set(at); err == nil {
			return next
		}
	}
	seq, streamID := p.oldestOwedSource()
	if next, err := f.SetEarliest(seq, streamID); err == nil {
		return next
	}
	next, _ := f.Set(marks.EarliestFrontierAt)
	return next
}

// owedReading is the last answered owed read's outcome alone (LastOwedRead), never the owed fields
// a later nothing-owed read left in place.
func (p *Partition) owedReading() marks.OwedReading {
	read, ok := p.LastOwedRead()
	switch {
	case !ok:
		return marks.NoAnsweredRead{}
	case read.Answered == OwedSource:
		return marks.OwedAnswer{StoredTime: read.StoredAt, Identity: read.StreamID}
	case read.Answered == OwedNothing:
		return marks.NothingOwedAnswer{ServerTime: read.NothingOwedAt, Identity: read.NothingOwedStreamID}
	}
	return marks.NoAnsweredRead{}
}

// oldestOwedSource is the oldest source the committed checkpoint owes, read from it alone: the
// lowest held source it names, or else the first source above it; with no checkpoint, the first
// source the stream holds.
func (p *Partition) oldestOwedSource() (uint64, string) {
	c := p.owedCheckpoint()
	switch {
	case c.LowestHeldSeq != nil:
		return *c.LowestHeldSeq, c.LowestHeldStreamID
	case c.SourceStreamID != "":
		return c.SourceSeq + 1, c.SourceStreamID
	}
	return 1, p.identity
}

// owedCheckpoint is the committed checkpoint the owed read counts from: the owner's last commit, or
// before its first the checkpoint its activation read.
func (p *Partition) owedCheckpoint() listenerwire.FanoutCheckpoint {
	if p.committed {
		return p.checkpoint
	}
	return p.marks.frontier.recovered
}

// activateFrontier takes the frontier at the activation, before the partition takes a source: the
// ends_frontier_at of the checkpoint record it read, recovered, and where that holds none, the
// activation's hold sets one from that checkpoint.
func (p *Partition) activateFrontier(ctx context.Context, recovered *listenerwire.FanoutCheckpoint) {
	l := p.marks
	f := &l.frontier
	if recovered != nil {
		f.recovered, f.stored = *recovered, recovered.EndsFrontierAt
	}
	if l.configured && !f.stored.IsZero() {
		f.value, _ = f.value.Resume(f.stored)
	}
	p.observeFrontier(ctx)
	l.publishFrontier()
}

// frontierLanded keeps at, the ends_frontier_at of a checkpoint that landed.
func (l *marksLoop) frontierLanded(at time.Time) {
	if l.frontier.stored.Equal(at) {
		return
	}
	l.frontier.stored = at
	l.publishFrontier()
}

// setFrontier keeps next as the partition's frontier.
func (l *marksLoop) setFrontier(next marks.EndsFrontier) {
	if next == l.frontier.value {
		return
	}
	l.frontier.value = next
	l.publishFrontier()
}

// publishFrontier publishes the frontier and the stored one for MarkStats.
func (l *marksLoop) publishFrontier() {
	at, _ := l.frontier.value.At()
	l.frontier.published.Store(&frontierReading{at: at, stored: l.frontier.stored})
}

// moveFrontier takes a kept move once an owed read under the kept identity answers: the kept
// source's stored time, or the first retained source's (StoredTimeAt); an answer under another
// identity drops the move. It runs with each of R7's periodic reads, read and err its outcome.
func (p *Partition) moveFrontier(ctx context.Context, read OwedRead, err error) {
	l := p.marks
	seq, kept, ok := l.frontier.value.KeptMove()
	if !ok || err != nil {
		return
	}
	identity, at := read.StreamID, read.StoredAt
	if read.Outcome == OwedNothing {
		identity, at = read.NothingOwedStreamID, read.NothingOwedAt
	}
	if identity == kept {
		if at, _, err = p.StoredTimeAt(ctx, seq); err != nil {
			p.log.Warn("the ends frontier's kept source could not be read; it moves at a later read", "seq", seq, "error", err)
			return
		}
	}
	next, err := l.frontier.value.Move(at, identity)
	if err != nil {
		return
	}
	l.setFrontier(next)
}

// noteView keeps sid's view where it is pending; l.mu is held.
func (l *marksLoop) noteView(sid string, v protocol.MarkView) {
	f := &l.frontier
	pv, ok := v.(protocol.PendingView)
	if !ok {
		delete(f.pending, sid)
		return
	}
	if f.pending == nil {
		f.pending = map[string]protocol.PendingView{}
	}
	f.pending[sid] = pv
}

// noteEndCWait puts on the views hand-off whether session sid's end (c) waits on an authority read
// that has not answered, where that changed; from any goroutine.
func (l *marksLoop) noteEndCWait(sid string, waiting bool) {
	f := &l.frontier
	f.postMu.Lock()
	if f.posted[sid] == waiting {
		f.postMu.Unlock()
		return
	}
	if waiting {
		if f.posted == nil {
			f.posted = map[string]bool{}
		}
		f.posted[sid] = true
	} else {
		delete(f.posted, sid)
	}
	f.postMu.Unlock()
	l.post(viewChange{sid: sid, endCWait: &waiting})
}

// serveEndCWait keeps a posted end (c) wait; on the partition's goroutine.
func (l *marksLoop) serveEndCWait(sid string, waiting bool) {
	f := &l.frontier
	if !waiting {
		delete(f.endCWaits, sid)
		return
	}
	if f.endCWaits == nil {
		f.endCWaits = map[string]bool{}
	}
	f.endCWaits[sid] = true
}

// endsLag is the partition's lag on ends at now, from the earlier of its frontier and the last
// landed commit's, 0 while neither is set; false until the activation has read its checkpoint
// record. It counts Unix seconds and nanoseconds, since time.Time.Sub caps near 292 years and
// EarliestFrontierAt lies about 2,025 years back.
func (l *marksLoop) endsLag(now time.Time) (float64, bool) {
	r := l.frontier.published.Load()
	if r == nil {
		return 0, false
	}
	from := r.at
	if !r.stored.IsZero() && (from.IsZero() || r.stored.Before(from)) {
		from = r.stored
	}
	if from.IsZero() {
		return 0, true
	}
	return float64(now.Unix()-from.Unix()) + float64(now.Nanosecond()-from.Nanosecond())/float64(time.Second), true
}
