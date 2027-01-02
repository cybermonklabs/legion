package slice

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrGiven ends Run once StorePlace has returned nil: the slice is given back and stores nothing more.
var ErrGiven = errors.New("slice: the slice is given back")

// ErrEnded is the answer of StorePlace where Run has ended for another reason.
var ErrEnded = errors.New("slice: the slice has ended")

// Move gives the slice its next connections: on puts them in place, on the slice's own goroutine. The claim is
// renewed before the next write under it, since an earlier write without an answer can still be stored. A copy
// that still waits is judged again before it goes out on them. Move ends a stand.
func (r *Runner) Move(on func()) {
	r.queue.put(func() {
		r.core.takeBack()
		on()
		r.core.outdate()
		r.core.renewal, r.core.stand = true, nil
		r.core.causes()
	})
}

// Stand sends no copy any more until the next Move, and stores the place with stop and with neither position
// moved.
func (r *Runner) Stand(stop native.FanoutStop) {
	r.queue.put(func() {
		r.core.stand, r.core.placeDue = &stop, true
		r.core.takeBack()
		r.core.causes()
	})
}

// OwedAnew asks the old-log pass again for all that a session is owed, where the pass judged some of it on
// connections that the slice no longer has. An older turn changes nothing.
func (r *Runner) OwedAnew(session string, turn uint64) {
	r.queue.put(func() {
		if s := r.core.sessions[session]; s.owes(turn) {
			r.core.fallBehind(s, native.FanoutBehindCopiesInLine)
		}
	})
}

// Settle ends the reads and the sending, and returns once each copy, row and mark under way has its answer, or
// once ctx or Run ends.
func (r *Runner) Settle(ctx context.Context) {
	settled := make(chan struct{})
	r.queue.put(func() { r.core.endReads(settled) })
	select {
	case <-settled:
	case <-r.done:
	case <-ctx.Done():
	}
}

// StorePlace looks at the log once more and stores both positions in one write, and Run then ends with ErrGiven.
// A look under a new lead of the log compares every number since the last good one, so a look that takes more than
// half of ctx's time is not waited for. Then, and where the rules for the place forbid a write, the older place
// stays, from which the next owner reads more. After an error the slice reads and sends again.
func (r *Runner) StorePlace(ctx context.Context) error {
	answer := make(chan error, 2)
	r.queue.put(func() { r.core.giveBackSlice(answer) })
	if end, ends := ctx.Deadline(); ends {
		defer time.AfterFunc(time.Until(end)/2, func() {
			r.queue.put(func() {
				if r.core.ending != nil {
					r.core.ending.looked, r.core.ending.late = true, true
				}
			})
		}).Stop()
	}
	select {
	case err := <-answer:
		return err
	case <-r.done:
	case <-ctx.Done():
		r.queue.put(func() {
			r.core.goOn()
			answer <- ctx.Err()
		})
	}
	select {
	case err := <-answer:
		return err
	case <-r.done:
	}
	select {
	case err := <-answer:
		return err
	default:
		return ErrEnded
	}
}

// reading is one stretch of reading the log or the mailboxes. What it brings counts while it is the present one.
type reading struct {
	ctx  context.Context
	end  context.CancelFunc
	room chan uint64
}

func (c *core) newReading() *reading {
	in := &reading{room: make(chan uint64, 1)}
	in.ctx, in.end = context.WithCancel(c.ctx)
	return in
}

func (c *core) readLogFrom(next uint64) {
	c.log, c.limit = c.newReading(), 0
	c.workers.Add(1)
	go c.readLog(c.log, next, c.owner.Process)
}

func (c *core) readMailFrom(next uint64) {
	c.mail = c.newReading()
	c.workers.Add(1)
	go c.readMail(c.mail, next)
}

type ending struct {
	settled chan struct{}
	answer  chan<- error
	looked  bool
	late    bool
	waits   bool
}

func (c *core) endReads(settled chan struct{}) {
	c.log.end()
	c.mail.end()
	c.ending = &ending{settled: settled}
	c.causes()
}

func (c *core) giveBackSlice(answer chan<- error) {
	if c.ending == nil {
		c.endReads(nil)
	}
	c.ending.answer = answer
}

func (c *core) goOn() {
	c.ending = nil
	if !c.holed {
		c.readLogFrom(c.read + 1)
	}
	if c.front.holding {
		c.readMailFrom(c.front.mail + 1)
	}
	c.causes()
}

func (c *core) isSettled() bool {
	return len(c.front.unknown) == 0 && c.rowsOpen == 0 && len(c.rowQueue) == 0 && len(c.marks) == 0 && !c.ownerBusy && !c.renewal
}

func (c *core) pumpEnding() {
	e := c.ending
	if e == nil {
		return
	}
	if e.settled != nil && c.isSettled() {
		close(e.settled)
		e.settled = nil
	}
	if e.answer == nil || c.watching && !e.late || c.ownerBusy || e.waits {
		return
	}
	switch {
	case !e.looked:
		e.looked = true
		c.watch()
	case c.looked != nil && !c.signed && c.stand == nil && c.leave().given() && !samePositions(*c.looked, c.placed):
		e.waits = true
		c.later(func() { e.waits, c.placeDue = false, true })
	default:
		if c.placed.LogSeq < c.front.p.LogSeq {
			slog.WarnContext(c.ctx, "fanout: a slice is given back with an older place than it has completed",
				"slice", c.cfg.Slice, "log_seq", c.placed.LogSeq, "completed", c.front.p.LogSeq)
		}
		e.answer <- nil
		c.stop(ErrGiven)
	}
}

func samePositions(a, b native.FanoutPlace) bool {
	return a.LogSeq == b.LogSeq && a.MailboxSeq == b.MailboxSeq && a.NamedSeq == b.NamedSeq && a.LookSeq == b.LookSeq
}
