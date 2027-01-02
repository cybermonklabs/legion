package slice

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// asking is the stood_still gap that a session is owed. last is the newest number that ended unread, 0 where none
// did. Each of then runs once the gap is answered or the session's mark keeps the debt.
type asking struct {
	asked look.Asked
	last  uint64
	then  []func()
	gap   *openCopy
	sent  look.Asked
	kept  bool
}

func askedBack(from time.Time, written time.Time) look.Asked {
	return look.Asked{Since: uint64(from.UnixMilli()), Written: uint64(written.UnixMilli())}
}

// endedAsks is the gap for mail that ended by its age above the start of the look.
func (c *core) endedAsks() look.Asked {
	from := c.placeWritten.Add(-look.Kept)
	if at := c.stretch.start.StoredAt; at != 0 {
		from = time.Unix(0, at).Add(-look.LossMargin)
	}
	return askedBack(from, c.placeWritten)
}

func (b *behind) owedSince() look.Asked {
	from := b.written.Add(-look.Kept)
	if b.mark.LogAt != 0 {
		from = time.Unix(0, b.mark.LogAt)
	}
	return askedBack(from, b.written)
}

// askEach asks for a gap for each of the slice's own sessions that still gets mail by its newest entry through
// message at.
func (c *core) askEach(asked look.Asked, at, last uint64, then func() func()) {
	for name, s := range c.sessions {
		if !c.hears(name, at) {
			continue
		}
		own := asked
		if s.behind != nil {
			own = own.And(s.behind.owedSince())
		}
		if then == nil {
			c.ask(s, own, last, nil)
			continue
		}
		done := then()
		c.ask(s, own, last, func() {
			c.markPasses(s, last)
			done()
		})
	}
}

func (c *core) markPasses(s *session, last uint64) {
	if b := s.behind; b != nil && b.stored && !b.ending && b.mark.LogSeq <= last {
		c.changeMark(s, func(mark native.FanoutBehind) native.FanoutBehind {
			if mark.LogSeq <= last {
				mark = c.markMoved(s, mark, last+1)
			}
			return mark
		}, func(error) {})
	}
}

func (c *core) hears(name string, at uint64) bool {
	return look.HearsStoodStill(name, func(session string) (look.Entry, bool) {
		s := c.sessions[session]
		if s == nil {
			list, ok := c.othersPassed[session]
			return list.asEntry(), ok
		}
		list, ok := s.listAt(at)
		if !ok && len(s.lists) > 0 && c.hasEnded(s.lists[0]) {
			list, ok = s.lists[0], true
		}
		return list.asEntry(), ok
	})
}

func (c *core) hasEnded(list StoredList) bool {
	return list.Entry.StoredAt != 0 && list.firstSeq() < list.Entry.Seq && list.firstSeq() <= c.stretch.endedThrough ||
		list.Entry.StoredAt != 0 && c.now().Sub(time.Unix(0, list.Entry.StoredAt)) >= look.Ended
}

func (c *core) ask(s *session, asked look.Asked, last uint64, then func()) {
	if s.stood == nil {
		s.stood = &asking{asked: asked, last: last}
		c.untold[s] = true
	} else {
		merged := s.stood.asked.And(asked)
		if merged != s.stood.asked || last > s.stood.last {
			s.stood.kept = false
			c.untold[s] = true
		}
		s.stood.asked, s.stood.last = merged, max(s.stood.last, last)
	}
	if then != nil {
		s.stood.then = append(s.stood.then, then)
	}
	if s.stood.kept {
		c.stoodSettled(s)
	}
	c.tellStood(s)
}

func (c *core) stoodSettled(s *session) {
	delete(c.untold, s)
	then := s.stood.then
	s.stood.then = nil
	for _, each := range then {
		each()
	}
}

func (c *core) spares(s *session, a *asking) bool {
	return slices.ContainsFunc(s.proof.standing(), func(g standingGap) bool {
		return g.gap.Reason != native.FanoutGapCopyMissing && g.gap.Reason != native.FanoutGapSubagentMailBeforeList &&
			look.Spares(g.gap.Since, time.Unix(0, g.at), a.asked, c.now())
	})
}

// tellStood puts the gap that a session is owed before everything else that it gets. Where its id stands already in
// a gap that does not spare the session, the gap begins a millisecond earlier, since an entry with a standing id
// counts as written.
func (c *core) tellStood(s *session) {
	a := s.stood
	if a == nil || s.settling || !c.ready(s) {
		return
	}
	if s.proof == nil || s.proof.gapsFrom > a.asked.Since {
		if s.sent == nil {
			c.proveDeeper(s, c.stretch.start.Seq)
		}
		return
	}
	if c.spares(s, a) {
		c.stoodTold(s)
		return
	}
	if a.gap != nil && (a.gap == s.sent || a.sent == a.asked && slices.Contains(s.open, a.gap)) {
		return
	}
	s.open = slices.DeleteFunc(s.open, func(o *openCopy) bool { return o == a.gap })
	list, ok := s.listAt(max(c.applied, a.last))
	if !ok && len(s.lists) > 0 {
		list, ok = s.lists[0], true
	}
	gap := native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: a.last, Since: a.asked.Since}
	if ok {
		above := route.Message{LogID: c.logID, Seq: max(c.applied, a.last) + 1}
		a.gap = c.ownGap(s, list, gap, above, nil)
		for a.gap != nil && slices.ContainsFunc(s.proof.standing(), func(g standingGap) bool { return g.id == a.gap.copy.MessageID }) {
			gap.Since--
			a.gap = c.ownGap(s, list, gap, above, nil)
		}
	}
	if !ok || a.gap == nil {
		slog.ErrorContext(c.ctx, "fanout: a session has no entry by whose rights it can be told that its mail stood still", "slice", c.cfg.Slice, "session", s.name)
		c.stoodTold(s)
		return
	}
	a.gap.byID, a.gap.stood, a.gap.own, a.sent = true, true, false, a.asked
	at := 0
	if s.sent != nil {
		at = 1
	}
	s.open = slices.Insert(s.open, at, a.gap)
	c.send(s)
}

func (c *core) stoodAnswered(s *session, o *openCopy) {
	a := s.stood
	if a == nil || a.gap != o {
		return
	}
	a.gap = nil
	if told := a.sent; told.Since <= a.asked.Since && told.Written >= a.asked.Written {
		c.stoodTold(s)
		return
	}
	c.tellStood(s)
}

func (c *core) stoodTold(s *session) {
	c.stoodSettled(s)
	s.stood = nil
	c.endDebt(s)
	if b := s.behind; b != nil && b.untold {
		b.untold = false
		c.tellMarked(s)
	}
}

// endDebt takes a gap that the session has got out of its mark.
func (c *core) endDebt(s *session) {
	b := s.behind
	if s.stood != nil || b == nil || !b.stored || b.ending {
		return
	}
	if b.mark.OwesSince == 0 {
		c.endServed(s)
		return
	}
	c.changeMark(s, func(mark native.FanoutBehind) native.FanoutBehind {
		if s.stood == nil {
			mark.OwesSince = 0
		}
		return mark
	}, func(error) { c.endServed(s) })
}

// keepDebt stores the gap that a session is owed in its mark, so that the place can go on without its answer.
func (c *core) keepDebt(s *session) {
	a, b := s.stood, s.behind
	if a == nil || a.kept || b == nil || !b.stored || b.ending {
		return
	}
	since := a.asked.Since
	kept := func(error) {
		if s.stood == a && a.asked.Since == since {
			a.kept = true
			c.stoodSettled(s)
		}
	}
	if b.mark.OwesSince != 0 && b.mark.OwesSince <= since {
		kept(nil)
		return
	}
	c.changeMark(s, func(mark native.FanoutBehind) native.FanoutBehind {
		mark.OwesSince = min(cmp.Or(mark.OwesSince, since), since)
		return mark
	}, kept)
}

type agesRead struct {
	began   moment
	written []time.Time
}

// PlaceTimes says when a slice's place was last written, and gives the zero time for a place that is missing or
// cannot be decoded.
type PlaceTimes interface {
	PlaceWritten(ctx context.Context, slice int) (time.Time, error)
}

func readAges(ctx context.Context, places PlaceTimes, began moment) (agesRead, error) {
	read := agesRead{began: began, written: make([]time.Time, native.FanoutSlices)}
	for slice := range read.written {
		var err error
		if read.written[slice], err = places.PlaceWritten(ctx, slice); err != nil {
			return agesRead{}, err
		}
	}
	return read, nil
}

func (c *core) takeAges(read agesRead) {
	if asked, asks := look.Unchecked(read.written, read.began.wall); asks {
		slog.ErrorContext(c.ctx, "fanout: a slice's place was not written for a day, so each session is told that its mail stood still",
			"slice", c.cfg.Slice, "since", asked.Since, "written", asked.Written)
		c.askEach(asked, everyEntry, 0, nil)
	}
	c.ages = &read.began
}

func (c *core) readAgesAgain() {
	if c.agesBusy || c.ages != nil && c.clock().since(*c.ages) < c.cfg.AgesEvery-c.cfg.PlaceEvery {
		return
	}
	c.agesBusy = true
	began := c.clock()
	c.work(func(ctx context.Context) func() {
		read, err := readAges(ctx, c.d.State, began)
		return func() {
			c.agesBusy = false
			if err != nil {
				slog.WarnContext(c.ctx, "fanout: when the places were last written is not readable", "slice", c.cfg.Slice, "error", err)
				return
			}
			c.takeAges(read)
		}
	})
}

// leave holds what the owner of a slice must have done before it writes the slice's place.
type leave struct {
	now moment
	// ages is when the last answered reading of the eight places' times began, and nil for none.
	ages *moment
	// looked is when the last good look began, or when the place that was taken over was last written.
	looked moment
	// untold says that a session still waits for its gap.
	untold bool
	// old says that the message right above the start can have been there for more than half an hour, and led that a
	// good look under the log's present lead has succeeded.
	old, led bool
	// onEnded says that the slice's own place is a number whose message ended unread.
	onEnded bool
}

func (l leave) given() bool {
	return l.ages != nil && l.now.since(*l.ages) < time.Hour && l.now.since(l.looked) <= look.LookHolds &&
		!l.untold && (!l.old || l.led) && !l.onEnded
}

func (c *core) leave() leave {
	now := c.clock()
	next, old := c.stretch.next(), c.stretch.endedThrough > c.stretch.start.Seq || c.lostPlace
	if next != 0 && c.now().Sub(time.Unix(0, next)) > look.LookHolds {
		old = true
	}
	return leave{
		now: now, ages: c.ages, looked: c.lookedAt, untold: len(c.untold) > 0, old: old, led: c.led,
		onEnded: c.front.m == nil && c.front.p.LogSeq > c.stretch.start.Seq,
	}
}

func (c *core) passedOfOthers(passed map[string]StoredList) {
	c.othersPassed = maps.Clone(passed)
	maps.DeleteFunc(c.othersPassed, func(name string, _ StoredList) bool { return c.owns(name) })
}
