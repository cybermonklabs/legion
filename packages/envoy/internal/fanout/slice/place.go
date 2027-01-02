package slice

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type behind struct {
	mark   native.FanoutBehind
	stored bool
	joined bool
	ending bool
	left   int
	turn   uint64

	search    *ownSearch
	comparing bool
	compared  bool
	asks      bool
	told      bool
	untold    bool
	written   time.Time
}

type owing struct {
	of   *behind
	left int
	done func(error)
}

type markWrite struct {
	s    *session
	end  bool
	to   func(native.FanoutBehind) native.FanoutBehind
	done func(error)
}

func (c *core) pumpOwner() {
	switch {
	case c.ownerBusy:
	case c.renewal:
		c.renewClaim()
	case c.placeDue && c.writePlace():
	case len(c.marks) > 0:
		c.writeMark(c.marks[0])
	}
}

func (c *core) writePlace() bool {
	c.placeDue = false
	if c.looked == nil && c.stopCause == "" || !c.leave().given() {
		return false
	}
	p, m := c.placed, c.placedMessage
	if c.looked != nil && !c.signed && c.stand == nil {
		p, m = *c.looked, c.lookedMessage
	}
	moved := !c.written || !samePositions(p, c.placed)
	atEnd := c.read == p.LogSeq && c.stopCause == ""
	stands := c.stopCause != "" && p.LogSeq == c.placed.LogSeq && (c.stand != nil || time.Since(c.stoodSince) >= c.cfg.PlaceEvery)
	if p.LogSeq == c.placed.LogSeq {
		p.Stopped = c.placed.Stopped
	}
	switch {
	case stands && (p.Stopped == nil || p.Stopped.Cause != c.stopCause):
		p.Stopped = &native.FanoutStop{Cause: c.stopCause, Since: c.stoodSince.UnixNano()}
	case moved, atEnd && time.Since(time.Unix(0, c.placed.EmptyAt)) >= c.cfg.EmptyEvery:
	default:
		return false
	}
	c.ownerBusy = true
	owner := c.owner
	c.work(func(ctx context.Context) func() {
		if atEnd {
			log, err := storeOf(ctx, c.d.Log, bus.Stream)
			switch {
			case err == nil && log.id != c.stores.Log.Now.Stream:
				return func() { c.stop(ErrStoreChanged) }
			case err == nil && log.last <= p.LogSeq:
				p.EmptyAt = log.at.UnixNano()
			case !moved:
				return func() { c.ownerBusy = false }
			}
		}
		answer, err := c.d.State.WritePlace(ctx, c.cfg.Slice, p, owner)
		return func() { c.placeAnswered(p, m, answer, err) }
	})
	return true
}

func (c *core) placeAnswered(p native.FanoutPlace, m *route.Message, answer state.Answer, err error) {
	c.ownerBusy = false
	switch {
	case errors.Is(err, state.ErrOwnerNumberLowered):
		c.stop(err)
	case answer.Outcome == state.Refused:
		c.verifyClaim()
	case errors.Is(err, state.ErrFormRefused):
		slog.ErrorContext(c.ctx, "fanout: a slice's place does not fit its stored form, so the older one stays", "slice", c.cfg.Slice, "log_seq", p.LogSeq, "error", err)
		c.r.count.formsRefused.Add(1)
	case err != nil || answer.Outcome != state.Stored:
		slog.WarnContext(c.ctx, "fanout: a slice's place has no answer", "slice", c.cfg.Slice, "log_seq", p.LogSeq, "error", err)
	default:
		if p.LogSeq > c.placed.LogSeq {
			c.stoodSince = time.Now()
		}
		if c.stopCause == "" && (p.EmptyAt != 0 || c.read == c.front.p.LogSeq && p.LogSeq > c.placed.LogSeq) {
			c.storeChanged()
		}
		c.placed, c.placedMessage, c.written, c.placeWritten = p, m, true, time.Now()
		c.front.committed(p)
		c.wakes.passed(p)
		c.r.count.places.Add(1)
		for len(c.passing) > 0 && c.passing[0] <= p.LogSeq {
			passed := c.passing[0]
			c.passing = c.passing[1:]
			c.r.holds.listPassed(passed)
		}
	}
}

func (c *core) verifyClaim() {
	c.ownerBusy = true
	c.work(func(ctx context.Context) func() {
		owner, err := c.d.State.ReadOwner(ctx, c.cfg.Slice)
		return func() {
			switch {
			case err != nil && !errors.Is(err, nats.ErrKeyNotFound):
				c.later(c.verifyClaim)
			case owner.Process != c.owner.Process, owner != c.owner && !c.renewal:
				c.stop(ErrClaimLost)
			default:
				c.ownerBusy = false
			}
		}
	})
}

func (c *core) renewClaim() {
	c.ownerBusy = true
	c.work(func(ctx context.Context) func() {
		renewed, err := c.d.Renew(ctx, c.cfg.Slice)
		return func() {
			switch {
			case errors.Is(err, state.ErrOwnerNumberLowered):
				c.stop(err)
			case err != nil:
				c.later(c.verifyClaim)
			default:
				c.owner, c.ownerBusy, c.renewal = renewed, false, false
			}
		}
	})
}

func (c *core) writeMark(w markWrite) {
	if w.to != nil && w.s.behind == nil {
		c.marks = c.marks[1:]
		w.done(ErrNotBehind)
		return
	}
	c.ownerBusy = true
	owner, mark := c.owner, w.s.behind.mark
	if w.to != nil {
		mark = w.to(mark)
	}
	c.work(func(ctx context.Context) func() {
		var answer state.Answer
		var err error
		if w.end {
			answer, err = c.d.State.EndBehind(ctx, c.cfg.Slice, w.s.name, owner)
		} else {
			answer, err = c.d.State.WriteBehind(ctx, c.cfg.Slice, w.s.name, mark, owner)
		}
		return func() {
			c.ownerBusy = false
			switch {
			case errors.Is(err, state.ErrOwnerNumberLowered):
				c.stop(err)
			case answer.Outcome == state.Refused:
				c.verifyClaim()
			case errors.Is(err, state.ErrFormRefused):
				slog.ErrorContext(c.ctx, "fanout: a session's mark does not fit its stored form, so it is tried again and holds its slice's place",
					"slice", c.cfg.Slice, "session", w.s.name, "log_seq", mark.LogSeq, "error", err)
				c.r.count.formsRefused.Add(1)
				c.ownerBusy = true
				c.later(func() { c.ownerBusy = false })
			case err != nil || answer.Outcome != state.Stored:
				c.renewal = true
			case w.end:
				c.marks = c.marks[1:]
				c.markEnded(w.s)
			case w.to != nil:
				c.marks = c.marks[1:]
				w.s.behind.mark = mark
				w.done(nil)
			default:
				c.marks = c.marks[1:]
				c.markStored(w.s)
			}
		}
	})
}

// SetAsideCauses are the causes for which a slice sets a session aside, so that the pass over the old log gives the
// session its mail until it has caught up. Each names what made the slice do so, and the session's oldest open copy can
// wait for something else.
var SetAsideCauses = []string{windowFull, mailboxRefuses, copyUnclear, rightsUnreadable}

const (
	windowFull       = "window_full"
	mailboxRefuses   = "mailbox_refuses"
	copyUnclear      = "copy_unclear"
	rightsUnreadable = "rights_unreadable"
)

func reasonOf(cause string) string {
	switch cause {
	case mailboxRefuses:
		return native.FanoutBehindMailboxRefuses
	case rightsUnreadable:
		return native.FanoutBehindRightsNotReadable
	}
	return native.FanoutBehindCopiesInLine
}

func (c *core) fallBehind(s *session, cause string) {
	switch b := s.behind; {
	case b == nil:
	case b.ending:
		s.again = cause
		return
	case !b.stored:
		return
	default:
		c.startAgain(s)
		c.keepDebt(s)
		return
	}
	if len(s.open) == 0 {
		return
	}
	if refuse := s.open[0].refuse; refuse != nil {
		refuse()
		return
	}
	first := route.Message{LogID: c.logID, Seq: c.applied + 1}
	if at := slices.IndexFunc(s.open, func(o *openCopy) bool { return !o.stood }); at >= 0 {
		first = s.open[at].m
	}
	list, _ := s.listAt(first.Seq)
	mark := native.FanoutBehind{
		LogID: first.LogID, LogSeq: first.Seq, LogAt: first.StoredAt, List: list.Raw, ListLogSeq: list.Entry.Seq, ListLogID: c.logID,
		ListWriteID: list.Entry.WriteID, ListCountFrom: list.counts(), Change: list.Entry.Change, Reason: reasonOf(cause),
	}
	if s.stood != nil {
		mark.OwesSince = s.stood.asked.Since
	}
	if _, err := mark.Encode(); err != nil {
		slog.ErrorContext(c.ctx, "fanout: a session cannot be marked behind and holds its slice's place",
			"slice", c.cfg.Slice, "session", s.name, "log_seq", first.Seq, "error", err)
		c.r.count.formsRefused.Add(1)
		return
	}
	s.behind = &behind{mark: mark}
	c.r.count.setAside.add(cause)
	c.d.Writer.TakeBack(s.name)
	c.marks = append(c.marks, markWrite{s: s})
}

func (c *core) markStored(s *session) {
	s.behind.stored, s.behind.written = true, time.Now()
	c.keepDebt(s)
	c.endDebt(s)
	c.r.count.marks.Add(1)
	c.leaveToMark(s)
}

func (c *core) startAgain(s *session) {
	s.behind.joined = false
	c.d.Writer.TakeBack(s.name)
	c.leaveToMark(s)
}

func (c *core) leaveToMark(s *session) {
	var own, untold []*openCopy
	for _, o := range s.open {
		if o.stood && s.stood != nil && s.stood.gap == o {
			if s.sent != o {
				s.stood.gap = nil
			}
			continue
		}
		if o.own {
			if o.owed != nil {
				c.giveBack(o.owed)
				o.owed = nil
			}
			if reason := o.gap().Reason; reason == native.FanoutGapRowLost || reason == native.FanoutGapListMissing {
				if s.sent != o {
					untold = append(untold, o)
				} else {
					own = append(own, o)
				}
				continue
			}
			if o.work != nil {
				c.front.complete(o.work)
				o.work = nil
			}
			own = append(own, o)
			continue
		}
		if o.work != nil {
			c.front.complete(o.work)
		}
		if o.owed != nil {
			c.giveBack(o.owed)
		}
		o.work, o.owed = nil, nil
	}
	s.open, s.gapFirst = own, len(untold) > 0 || s.gapFirst && s.sent != nil && s.sent.own
	for _, o := range untold {
		c.oweByMark(s, o)
	}
	c.tellMarked(s)
	c.keepDebt(s)
	c.writeRow(s)
}

func (c *core) oweByMark(s *session, o *openCopy) {
	gap := o.gap()
	c.ask(s, look.Asked{Since: gap.Since, Written: uint64(c.now().UnixMilli())}, gap.LastLostLogSeq, func() {
		if o.work != nil {
			c.front.complete(o.work)
		}
		s.gapFirst = false
		c.writeRow(s)
	})
}

func (c *core) tellMarked(s *session) {
	if c.startWaits(s) {
		return
	}
	s.turn++
	s.behind.turn = s.turn
	s.behind.told = true
	if c.d.Marked != nil {
		c.d.Marked(s.name, s.behind.mark, s.behind.turn)
	}
}

func (c *core) gave(s *session, w *owing) {
	if w.left > 0 || w.done == nil {
		return
	}
	w.done(nil)
	w.done = nil
	w.of.left--
	c.endServed(s)
}

func (c *core) giveBack(w *owing) {
	if w.done != nil {
		w.done(ErrOwedAgain)
		w.done = nil
		w.of.left--
	}
}

func (s *session) owes(turn uint64) bool {
	return s != nil && s.behind != nil && s.behind.stored && !s.behind.joined && s.behind.turn == turn
}

func (c *core) owed(name string, turn uint64, m route.Message, copies []route.Copy, done func(error)) {
	s := c.sessions[name]
	if m.LogID == c.stores.Log.Now.Stream {
		m.LogID = c.logID
	}
	if !s.owes(turn) {
		done(ErrOwedAgain)
		return
	}
	given := bySession(m, copies)[name]
	if len(copies) == 0 {
		given = c.noCopy(s, m)
	}
	w := &owing{of: s.behind, left: len(given), done: done}
	s.behind.left++
	for _, o := range given {
		o.owed = w
		s.open = append(s.open, o)
	}
	c.gave(s, w)
	c.send(s)
}

func (c *core) caughtUp(name string, turn, through uint64) (joined bool, read uint64, err error) {
	s := c.sessions[name]
	switch {
	case !s.owes(turn):
		return false, c.applied, ErrOwedAgain
	case through < c.applied, c.applied < min(s.behind.mark.ListLogSeq, c.bound(s.behind.mark.ListLogID)):
		return false, c.applied, nil
	}
	s.behind.joined = true
	c.endServed(s)
	return true, c.applied, nil
}

func (c *core) standing() (uint64, map[string]native.FanoutBehind) {
	behind := make(map[string]native.FanoutBehind)
	for name, s := range c.sessions {
		if s.behind != nil && s.behind.stored {
			behind[name] = s.behind.mark
		}
	}
	return c.front.p.LogSeq, behind
}

func (c *core) rewriteMark(name string, mark native.FanoutBehind, done func(error)) {
	s := c.sessions[name]
	if s == nil || s.behind == nil || !s.behind.stored || s.behind.ending {
		done(ErrNotBehind)
		return
	}
	if _, err := mark.Encode(); err != nil {
		slog.ErrorContext(c.ctx, "fanout: a session's mark cannot be moved on",
			"slice", c.cfg.Slice, "session", s.name, "log_seq", mark.LogSeq, "error", err)
		c.r.count.formsRefused.Add(1)
		done(err)
		return
	}
	mark = withoutCounts(mark)
	c.changeMark(s, func(stands native.FanoutBehind) native.FanoutBehind {
		mark.OwesSince = stands.OwesSince
		return mark
	}, func(err error) {
		if err == nil && s.behind != nil {
			s.behind.written = time.Now()
		}
		done(err)
	})
}

// withoutCounts is the mark of a session that has its own mail from before its first list: an ordinary one.
func withoutCounts(mark native.FanoutBehind) native.FanoutBehind {
	if mark.NewSession != nil && mark.LogSeq > mark.ListLogSeq {
		mark.NewSession, mark.ListCountFrom = nil, mark.ListLogSeq
	}
	return mark
}

func (c *core) changeMark(s *session, to func(native.FanoutBehind) native.FanoutBehind, done func(error)) {
	c.marks = append(c.marks, markWrite{s: s, to: to, done: done})
}

func (c *core) markMoved(s *session, mark native.FanoutBehind, seq uint64) native.FanoutBehind {
	if mark.NewSession != nil {
		mark.LogSeq, mark.LogAt, mark.ListCountFrom = seq, 0, seq
		if mark = withoutCounts(mark); mark.NewSession != nil {
			return mark
		}
	}
	fits := func(list StoredList) bool { return list.Raw != nil && list.Entry.Change == mark.Change }
	list, ok := s.listAt(seq)
	ok = ok && fits(list)
	switch raised := seq > mark.LogSeq; {
	case ok:
	case !raised:
		seq = max(seq, min(mark.LogSeq, mark.ListCountFrom))
	case len(s.lists) > 0 && s.lists[0].Entry.WriteBefore != mark.ListWriteID && fits(s.lists[0]):
		list, ok = s.lists[0], true
	}
	mark.LogSeq, mark.LogAt = seq, 0
	switch {
	case ok && list.Entry.WriteID == mark.ListWriteID:
		mark.ListCountFrom = min(mark.ListCountFrom, list.counts())
	case ok:
		mark.List, mark.ListLogSeq, mark.ListLogID = list.Raw, list.Entry.Seq, c.logID
		mark.ListWriteID, mark.ListCountFrom = list.Entry.WriteID, list.counts()
	}
	return mark
}

func (c *core) owesFromStart(s *session, w *logWork) {
	mark, next := s.behind.mark, c.stretch.start.Seq+1
	if mark.LogSeq <= next {
		return
	}
	mark = c.markMoved(s, mark, next)
	w.open++
	s.behind.mark = mark
	c.changeMark(s, func(stands native.FanoutBehind) native.FanoutBehind { return stands }, func(error) { c.front.complete(w) })
}

func (c *core) endServed(s *session) {
	if b := s.behind; b != nil && b.joined && b.left == 0 && !b.ending && b.mark.OwesSince == 0 && s.stood == nil && s.starting() == nil {
		b.ending = true
		c.marks = append(c.marks, markWrite{s: s, end: true})
	}
}

func (c *core) markEnded(s *session) {
	s.behind = nil
	c.r.own.waits(s.name, nil)
	c.noneCanLand(s)
	c.r.count.marksEnded.Add(1)
	if cause := s.again; cause != "" {
		s.again = ""
		c.fallBehind(s, cause)
	}
}
