package scan

import (
	"context"
	"time"
)

// EndsFrontier is p's ends frontier, false while it holds nothing; on p's goroutine.
func (p *Partition) EndsFrontier() (time.Time, bool) { return p.marks.EndsFrontierAt() }

// HoldsEnds is holdsEnds for the position p's next checkpoint commits; on p's goroutine.
func (p *Partition) HoldsEnds() bool { return p.marks.holdsEnds(p.commitsThrough()) }

// EndsRow reads p's state now and answers its row of the copy rules' table "What each state allows
// an end".
func (p *Partition) EndsRow(ctx context.Context) int { return int(p.marks.endsState(ctx)) }

// LastEndsRow is the row of p's last reading of its state, 0 where none stands.
func (p *Partition) LastEndsRow() int { return int(p.marks.lastEndsRow()) }

// ReadWakeKey reads wake-key as any act of p does.
func (p *Partition) ReadWakeKey(ctx context.Context) error {
	_, err := p.marks.readWakeKey(ctx)
	return err
}

// DrainMarks reads p's state as a pass of the ends step does, which a stepped partition does not
// run, then serves its views hand-off and observes its frontier, as each drain does; on p's
// goroutine.
func (p *Partition) DrainMarks(ctx context.Context) {
	p.marks.endsState(ctx)
	p.serveMarks()
	p.observeFrontier(ctx)
}

// ShutGate shuts or opens the reconcile's gate, as a reconcile pass sets it.
func (p *Partition) ShutGate(shut bool) { p.marks.restore.gated.Store(shut) }

// RestoreChange is a reconcile's change of a session's state as PostRestore puts it on the views
// hand-off: the listing flag raised with the sessions Listing names unsettled, the session settled,
// held in markheld.<sid> or settled from it.
type RestoreChange struct {
	Listing                      []string
	Listed, Settle, Hold, Unhold bool
}

// PostRestore puts c, a change of session sid, on p's views hand-off as the reconcile does.
func (p *Partition) PostRestore(sid string, c RestoreChange) {
	p.marks.postRestore(sid, restoreChange{listing: c.Listing, listed: c.Listed, settle: c.Settle, hold: c.Hold, unhold: c.Unhold})
}

// NoteEndCWait puts on p's views hand-off whether session sid's end (c) waits on an authority read
// that has not answered, as the ends step does.
func (p *Partition) NoteEndCWait(sid string, waiting bool) { p.marks.noteEndCWait(sid, waiting) }

// Partition is the owner a's steps make, before its activation has read anything.
func (a *Acquisition) Partition() *Partition { return a.p }
