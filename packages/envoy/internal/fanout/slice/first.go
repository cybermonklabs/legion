package slice

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const quietAfter = 2 * time.Minute

type readLane struct {
	open, limit int
	waiting     []*session
}

type changedRow struct {
	s        *session
	revision uint64
}

func (c *core) storeChanged() {
	c.storesChanged = true
	for len(c.changed) > 0 && c.storing < c.cfg.QuietReads {
		row := c.changed[0]
		c.changed = c.changed[1:]
		switch s := row.s; {
		case s.revision != row.revision, s.writing, len(s.waiting) > 0, c.longEnded(s):
		case s.judged, s.judging:
			c.rowOwed(s, due{})
		default:
			c.readForRow(row)
		}
	}
}

func (c *core) longEnded(s *session) bool {
	ended := func(list *native.FanoutListEntry) bool {
		return list != nil && look.NewJudge().Row(*list, look.Known{}, look.Bounds{ID: c.logID, At: c.now()}).Lost
	}
	return ended(s.named) || ended(s.row.List)
}

func (c *core) readForRow(row changedRow) {
	s := row.s
	s.judging, s.wanted = true, false
	c.storing++
	known := s.row.Copy
	c.work(func(ctx context.Context) func() {
		c.r.holds.newestDue(s.name)
		newest, err := c.newestCopy(ctx, s.name, known)
		return func() {
			if err != nil && !s.wanted {
				slog.WarnContext(c.ctx, "fanout: a session's newest copy is not readable, so its changed row waits", "slice", c.cfg.Slice, "session", s.name, "error", err)
				c.storing--
				s.judging = false
				c.changed = append(c.changed, row)
				c.later(c.storeChanged)
				return
			}
			s.waiting = append(s.waiting, due{then: func() {
				c.storing--
				c.storeChanged()
			}})
			c.judge(s, newest, err)
		}
	})
}

func (c *core) ready(s *session) bool {
	if s.judged {
		return true
	}
	if s.judging {
		s.wanted = true
		return false
	}
	s.judging = true
	lane := &c.reading
	if s.row.StoredAt == 0 || time.Since(time.Unix(0, s.row.StoredAt)) > quietAfter {
		lane = &c.quiet
	}
	lane.waiting = append(lane.waiting, s)
	c.readNewest(lane)
	return false
}

func (c *core) readNewest(lane *readLane) {
	for len(lane.waiting) > 0 && lane.open < lane.limit {
		s := lane.waiting[0]
		lane.waiting = lane.waiting[1:]
		lane.open++
		known := s.row.Copy
		c.work(func(ctx context.Context) func() {
			c.r.holds.newestDue(s.name)
			newest, err := c.newestCopy(ctx, s.name, known)
			return func() {
				lane.open--
				c.readNewest(lane)
				c.judge(s, newest, err)
			}
		})
	}
}

func (c *core) judge(s *session, newest storedEntry, err error) {
	switch {
	case err != nil:
		s.judging = false
		slog.ErrorContext(c.ctx, "fanout: a session's newest copy is not readable, so the session waits",
			"slice", c.cfg.Slice, "session", s.name, "copy", s.row.Copy, "error", err)
		c.later(func() {
			if c.ready(s) {
				c.send(s)
			}
		})
	case newest.Answer.Seq < s.row.Copy:
		c.doubt(s)
	default:
		c.judged(s, newest)
	}
}

func (c *core) judged(s *session, newest storedEntry) {
	c.r.count.rowReads.Add(1)
	s.judging, s.judged = false, true
	told := slices.ContainsFunc(newest.gaps, func(gap copywrite.Result) bool { return gap.Gap.Reason == native.FanoutGapRowLost })
	if c.rowLost(s, newest.Answer.Seq) && !told {
		c.r.count.rowsLost.Add(1)
		s.gapFirst = c.oweRowLost(s)
	}
	switch {
	case newest.Answer.Seq > s.row.Copy:
		c.landed(s, newest)
	case newest.below != nil:
		s.reachedBy(*newest.below)
	}
	c.takeStart(s)
	if b := s.behind; b != nil && b.asks {
		b.asks = false
		c.tellMarked(s)
	}
	c.send(s)
	c.writeRow(s)
}

func (c *core) rowLost(s *session, newest uint64) bool {
	switch {
	case s.named != nil:
		var passed look.Known
		if s.passed != nil {
			passed = look.Known{LogID: c.logID, Seq: s.passed.Entry.Seq, StoredAt: s.passed.Entry.StoredAt}
		}
		found := look.NewJudge().Row(*s.named, passed, look.Bounds{ID: c.logID, At: c.now()})
		if found.Older {
			c.r.count.passedNewer.Add(1)
			slog.ErrorContext(c.ctx, "fanout: a row names an older list entry than the newest that its slice has passed",
				"slice", c.cfg.Slice, "session", s.name, "named", s.named.LogSeq, "passed", passed.Seq)
		}
		return found.Lost
	case s.passed != nil:
		return look.MissingRow(c.began, c.logID, s.passed.Entry.Seq, []look.Entry{s.passed.asEntry()})
	case s.entry != nil:
		return look.FirstRowAt(c.began, c.logID, s.entry.asEntry(), newest).Lost
	}
	return false
}

func (c *core) now() time.Time {
	if c.clockAt.IsZero() {
		return time.Now()
	}
	return c.clockAt.Add(time.Since(c.taken))
}

func (l StoredList) asEntry() look.Entry {
	return look.Entry{
		Kind: l.Entry.Kind, Successor: l.Entry.Successor, Seq: l.Entry.Seq, FirstSeq: l.Entry.FirstSeq, FirstWrite: l.Origin.FirstWrite,
		Before: l.Origin.Before, WriteBefore: l.Entry.WriteBefore, RestsOn: l.Origin.RestsOn,
	}
}

func (c *core) oweRowLost(s *session) bool {
	next := route.Message{LogID: c.logID, Seq: c.front.p.LogSeq + 1}
	if len(s.open) > 0 {
		next = s.open[0].m
	}
	list, ok := s.listAt(max(next.Seq, c.applied))
	if !ok {
		return false
	}
	gap := c.ownGap(s, list, native.FanoutGap{Reason: native.FanoutGapRowLost, Since: look.NewJudge().RowLostSince(c.now())}, next, nil)
	if gap == nil {
		return false
	}
	gap.rowLost = true
	s.open = slices.DeleteFunc(s.open, func(o *openCopy) bool {
		told, err := native.DecodeFanoutGap(o.copy.Body)
		if o.copy.Kind != native.SessionLiveGap || err != nil || told.Reason != native.FanoutGapListChainBroken {
			return false
		}
		if o.work != nil {
			c.front.complete(o.work)
		}
		return true
	})
	s.open = slices.Insert(s.open, 0, gap)
	return true
}

func (c *core) ownGap(s *session, list StoredList, gap native.FanoutGap, m route.Message, work *logWork) *openCopy {
	if list.Entry.Rights == nil {
		return nil
	}
	told, err := route.Gap(s.name, list.Entry, gap, c.logID)
	if err != nil {
		slog.ErrorContext(c.ctx, "fanout: a gap that a session is owed cannot be written", "slice", c.cfg.Slice, "session", s.name, "reason", gap.Reason, "error", err)
		return nil
	}
	if work != nil {
		work.open++
	}
	return &openCopy{copy: told, m: m, last: true, own: true, work: work}
}

func (c *core) sincePlace() uint64 {
	return cmp.Or(uint64(c.placed.LogAt/1e6), look.NewJudge().RowLostSince(c.now()))
}

func (c *core) lookAtLists(start Start, passed map[string]StoredList) []route.ListEntry {
	place := start.Place.LogSeq
	oldest := make(map[string]StoredList)
	var fromPlace []route.ListEntry
	for _, list := range start.Lists {
		name := list.Entry.Session
		if _, ok := passed[name]; ok {
			continue
		}
		if first, ok := oldest[name]; !ok || list.firstSeq() < first.firstSeq() {
			oldest[name] = list
		}
	}
	for name, list := range oldest {
		first := list.firstSeq()
		switch {
		case first <= place:
			entry := list.Entry
			entry.Seq = place
			fromPlace = append(fromPlace, entry)
			if c.owns(name) {
				list.from = place
				c.session(name).addList(list)
			}
		case c.owns(name) && (list.Origin.RestsOn != 0 || list.Entry.Kind != route.EntryList):
			c.session(name).missing = &missingList{at: list.Entry.Seq, last: first - 1}
		}
	}
	return fromPlace
}

func (c *core) tellStoodStill(unread look.Range, passed map[string]StoredList) {
	if unread.Last == 0 {
		return
	}
	slog.ErrorContext(c.ctx, "fanout: mail ended by its age before the slice read it", "slice", c.cfg.Slice, "first", unread.First, "last", unread.Last)
	newest := func(session string) (look.Entry, bool) {
		list, ok := passed[session]
		return list.asEntry(), ok
	}
	work := c.front.add(unread.Last, c.now().Add(-look.NewJudge().Kept).UnixNano(), 1)
	c.read, c.applied = unread.Last, unread.Last
	for name, list := range passed {
		if !c.owns(name) || !look.HearsStoodStill(name, newest) {
			continue
		}
		s := c.session(name)
		if s.behind != nil || s.row.LogID == c.logID && s.row.LogSeq >= unread.Last {
			continue
		}
		gap := native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: unread.Last, Since: c.sincePlace()}
		if o := c.ownGap(s, list, gap, route.Message{LogID: c.logID, Seq: unread.Last + 1}, work); o != nil {
			o.from = unread.First
			s.open = append(s.open, o)
			c.send(s)
		}
	}
	c.front.complete(work)
}
