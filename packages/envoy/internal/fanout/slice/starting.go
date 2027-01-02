package slice

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const countTimeout = time.Minute

type starting struct {
	list   StoredList
	work   *logWork
	search *ownSearch
	asked  bool
	marked bool
	noted  bool
}

func (st *starting) moved() bool { return st.list.Origin.From.LogID != "" }

// isFirstList says whether an entry is the first list of a session that had none, which a session writes also when it
// comes back after its last list has ended by age.
func (c *core) isFirstList(list StoredList) bool {
	return !look.FirstRowAt(nil, c.logID, list.asEntry(), 0).Lost
}

func (c *core) listRead(s *session, list StoredList, m route.Message, work *logWork) {
	c.answering.resolve(s.name)
	if list.Entry.Kind == route.EntryMoveBackEnd {
		c.wakes.movedBack(s)
	}
	c.oweSubagentGap(s, list, m, work)
	st := &starting{list: list, work: work}
	change := list.Entry.Change
	known := st.moved() && s.row.FromChange == change
	switch {
	case known && s.row.FromListLogSeq == list.Entry.Seq, (known || !st.moved()) && !c.isFirstList(list):
		return
	case slices.ContainsFunc(s.starts, func(before *starting) bool { return before.list.Entry.Change == change }):
		return
	}
	c.wakes.oweReady(s, list)
	work.open++
	s.starts = append(s.starts, st)
	c.takeStart(s)
}

func (c *core) oweSubagentGap(s *session, list StoredList, m route.Message, work *logWork) {
	note := s.row.SubagentBeforeList
	if note == nil || list.Entry.Kind != route.EntryList && list.Entry.Kind != route.EntryOwnEnd {
		return
	}
	gap := native.FanoutGap{Reason: native.FanoutGapSubagentMailBeforeList, Since: uint64(note.StoredAt / 1e6)}
	o := c.ownGap(s, list, gap, m, nil)
	if o == nil || slices.ContainsFunc(s.open, func(owed *openCopy) bool { return owed.copy.MessageID == o.copy.MessageID }) {
		return
	}
	o.work = work
	work.open++
	s.open = append(s.open, o)
}

func (s *session) starting() *starting {
	if len(s.starts) == 0 {
		return nil
	}
	return s.starts[0]
}

// servedIn says whether a copy proves that the session's start in the stay change was copied. One from before a
// recovery of the mailboxes does not: the copies behind it can be lost.
func (c *core) servedIn(s *session, change uint64) bool {
	return s.row.Copy > c.stores.Mailboxes.StreamThrough && s.row.Change == change && (!s.row.Gap || s.row.LogSeq != 0)
}

func (c *core) takeStart(s *session) {
	st := s.starting()
	if st == nil || st.asked || !c.ready(s) {
		return
	}
	if slices.ContainsFunc(c.marks, func(w markWrite) bool { return w.s == s }) {
		c.later(func() { c.takeStart(s) })
		return
	}
	st.asked = true
	entry := st.list.Entry
	b := s.behind
	switch {
	case st.moved() && s.row.FromChange != entry.Change:
		c.askMove(s, st)
	case b != nil && b.mark.ListWriteID == entry.WriteID && b.mark.Reason == native.FanoutBehindMailWaited:
		c.endStart(s)
	case b != nil && b.mark.Change == entry.Change && b.mark.ListLogSeq < entry.Seq:
		c.markStart(s, st, min(b.mark.LogSeq, entry.Seq), nil)
	case s.inLine(entry.Seq) != 0:
		c.markStart(s, st, s.inLine(entry.Seq), nil)
	default:
		c.askWaiting(s, st)
	}
}

func (c *core) askAgain(s *session, st *starting, err error) {
	slog.WarnContext(c.ctx, "fanout: where a session's mail starts cannot be read yet", "slice", c.cfg.Slice, "session", s.name, "list", st.list.Entry.Seq, "error", err)
	st.asked = false
	c.later(func() { c.takeStart(s) })
}

func (c *core) askMove(s *session, st *starting) {
	c.work(func(ctx context.Context) func() {
		log, err := storeOf(ctx, c.d.Log, bus.Stream)
		if err != nil {
			return func() { c.askAgain(s, st, err) }
		}
		return func() { c.markMove(s, st, log.first) }
	})
}

func (c *core) markMove(s *session, st *starting, first uint64) {
	from := st.list.Origin.From
	id, _ := look.ParseIdentity(from.LogID)
	through, known := c.stores.Log.Bound(id)
	start := min(from.Seq, through)
	if !known {
		start = 0
	}
	at := max(min(start+1, st.list.Entry.Seq), first)
	if (!known || start+1 < first) && !c.servedIn(s, st.list.Entry.Change) && c.tellBeforeMark(s, st, at, first-1) {
		return
	}
	c.markStart(s, st, at, nil)
}

// tellBeforeMark says whether a moved session still has to be told that mail from before its start has ended. The
// mark waits for the answer: a mark that stands says that everything below it is settled.
func (c *core) tellBeforeMark(s *session, st *starting, at, last uint64) bool {
	gap := native.FanoutGap{Reason: native.FanoutGapBeforeFirstCopy, LastLostLogSeq: last, Since: look.NewJudge().RowLostSince(c.now())}
	change := st.list.Entry.Change
	if s.proof.tells(gap, change) {
		return false
	}
	o := c.ownGap(s, st.list, gap, route.Message{LogID: c.logID, Seq: at}, nil)
	if o == nil {
		return false
	}
	o.byID = true
	o.answered = func() { c.markStart(s, st, at, nil) }
	o.refuse = func() {
		s.open = slices.DeleteFunc(s.open, func(other *openCopy) bool { return other == o })
		c.ask(s, look.Asked{Since: gap.Since}, last, nil)
		c.markStart(s, st, at, nil)
	}
	first := 0
	if s.sent != nil {
		first = 1
	}
	s.open = slices.Insert(s.open, first, o)
	c.send(s)
	return true
}

func (c *core) markStart(s *session, st *starting, from uint64, counts *native.FanoutNewSession) {
	entry := st.list.Entry
	mark := native.FanoutBehind{
		LogID: c.logID, LogSeq: from, List: st.list.Raw, ListLogSeq: entry.Seq, ListLogID: c.logID, ListWriteID: entry.WriteID,
		ListCountFrom: from, Change: entry.Change, Reason: native.FanoutBehindMailWaited, NewSession: counts,
	}
	if from == entry.Seq {
		mark.LogAt = entry.StoredAt
	}
	if s.behind != nil {
		mark.OwesSince = s.behind.mark.OwesSince
	}
	if s.stood != nil {
		mark.OwesSince = min(cmp.Or(mark.OwesSince, s.stood.asked.Since), s.stood.asked.Since)
	}
	if _, err := mark.Encode(); err != nil {
		slog.ErrorContext(c.ctx, "fanout: a session's start cannot be marked and holds its slice's place",
			"slice", c.cfg.Slice, "session", s.name, "log_seq", from, "error", err)
		c.r.count.formsRefused.Add(1)
		return
	}
	for i := range s.lists {
		if s.lists[i].Entry.Seq == entry.Seq {
			s.lists[i].from = from
		}
	}
	marked := &behind{mark: mark, search: st.search}
	if s.behind != nil {
		marked.turn = s.behind.turn
	}
	s.behind, st.marked = marked, true
	c.d.Writer.TakeBack(s.name)
	c.marks = append(c.marks, markWrite{s: s})
}

func (c *core) startWaits(s *session) bool {
	b, st := s.behind, s.starting()
	switch {
	case st != nil:
		if st.marked && b.stored && !st.noted {
			st.noted = true
			c.noteStart(s, st)
		}
		return true
	case s.stood != nil:
		b.untold = true
		return true
	case b.mark.NewSession == nil:
		return b.mark.Reason == native.FanoutBehindMailWaited && b.mark.ListLogSeq > c.applied && s.row.FromChange != b.mark.Change
	case b.compared:
		return false
	case !c.ready(s):
		b.asks = true
		return true
	}
	b.compared = true
	c.compareWaiting(s, b)
	return true
}

func (c *core) noteStart(s *session, st *starting) {
	if !st.moved() {
		c.endStart(s)
		return
	}
	s.row.FromChange, s.row.FromListLogSeq = st.list.Entry.Change, st.list.Entry.Seq
	c.rowOwed(s, due{then: func() { c.endStart(s) }})
	c.send(s)
}

// giveRemovals queues the words of the projects that the session's first list removed, behind the mail from before that
// list: no pass reads the list again, and a word that came first would say that everything below the list is served.
func (c *core) giveRemovals(s *session) {
	b := s.behind
	for _, o := range b.removals {
		o.owed = &owing{of: b, left: 1, done: func(error) {}}
		b.left++
		s.open = append(s.open, o)
	}
	b.removals = nil
}

func (c *core) gapAtStart(s *session, gap native.FanoutGap, told func()) {
	var o *openCopy
	if list, ok := s.listAt(max(c.applied, s.behind.mark.ListLogSeq)); ok {
		o = c.ownGap(s, list, gap, route.Message{LogID: c.logID, Seq: s.behind.mark.LogSeq}, nil)
	}
	if o == nil {
		told()
		return
	}
	o.byID, o.answered = true, told
	at := 0
	if s.sent != nil {
		at = 1
	}
	s.open, s.gapFirst = slices.Insert(s.open, at, o), true
}

func (c *core) endStart(s *session) {
	st := s.starting()
	s.starts = s.starts[1:]
	c.front.complete(st.work)
	if b := s.behind; b != nil && b.stored && !b.joined {
		s.open = slices.DeleteFunc(s.open, func(o *openCopy) bool {
			live := !o.own && o.work != nil
			if live {
				c.front.complete(o.work)
				o.work = nil
			}
			return live
		})
		if !b.told {
			c.tellMarked(s)
		}
	}
	c.takeStart(s)
	c.endServed(s)
	c.send(s)
}

// inLine is the number of the oldest message below seq whose copy for the session is not stored yet, and 0 for none.
func (s *session) inLine(seq uint64) (oldest uint64) {
	for _, o := range s.open {
		if !o.own && o.work != nil && o.m.Seq < seq && (oldest == 0 || o.m.Seq < oldest) {
			oldest = o.m.Seq
		}
	}
	return oldest
}

// askWaiting counts the mail on the session's own names and marks the session behind at once, from the lowest number on
// that it can be owed. The search for that mail can take minutes, and the slice's place would wait for it at the list.
func (c *core) askWaiting(s *session, st *starting) {
	entry, owed := st.list.Entry, uint64(1)
	if c.servedIn(s, entry.Change) {
		owed = s.row.LogSeq + 1
	}
	before := s.row.List
	if before != nil && before.StoredAt >= entry.StoredAt {
		before = s.row.PreviousList
	}
	if before != nil && before.StoredAt >= entry.StoredAt {
		before = nil
	}
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, countTimeout)
		defer cancel()
		search := newOwnSearch(c.d.Log, s.name)
		counts, err := search.count(ctx)
		if err == nil && before != nil {
			var behind uint64
			behind, err = behindEntry(ctx, search.log, *before, entry.Seq)
			owed = max(owed, behind)
		}
		waits := false
		if err == nil {
			waits, err = search.reaches(ctx, owed)
		}
		c.r.holds.mailCounted(s.name)
		c.r.queue.put(func() {
			switch {
			case err != nil:
				c.askAgain(s, st, err)
			case !waits || owed >= entry.Seq:
				c.endStart(s)
			default:
				st.search = search
				c.markStart(s, st, min(max(owed, counts.LogFirst), entry.Seq), &counts)
			}
		})
	}()
}

// behindEntry is the number of the first message that the log stored after before had ended by age, and that of the
// first list where that is lower. While before counted, it decided where the session's mail went.
func behindEntry(ctx context.Context, log *look.StreamLeader, before native.FanoutListEntry, list uint64) (uint64, error) {
	m, err := log.Since(ctx, time.Unix(0, before.StoredAt).Add(look.Kept))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return list, nil
	}
	return min(m.Seq, list), err
}

func (c *core) compareWaiting(s *session, b *behind) {
	if b.search == nil {
		b.search = newOwnSearch(c.d.Log, s.name)
	}
	mark, search := b.mark, b.search
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		c.r.holds.compareDue(s.name)
		found, err := search.run(c.ctx, *mark.NewSession)
		c.r.queue.put(func() {
			switch {
			case s.behind != b:
				return
			case err != nil:
				slog.WarnContext(c.ctx, "fanout: a new session's waiting mail cannot be searched for yet", "slice", c.cfg.Slice, "session", s.name, "error", err)
				b.compared = false
				c.later(func() {
					if s.behind == b && !b.compared {
						c.tellMarked(s)
					}
				})
				return
			}
			b.search = nil
			c.waitingFound(s, mark, found)
			c.tellMarked(s)
			c.send(s)
		})
	}()
}

// waitingFound compares what the search found with the mark's counts, and then has the mark name the first message that
// the session is still owed from before its list, or else the list.
func (c *core) waitingFound(s *session, mark native.FanoutBehind, found [native.FanoutNewSessionNames][]uint64) {
	waiting, lost := []uint64{}, false
	for i, numbers := range found {
		lost = lost || uint64(len(numbers)) < mark.NewSession.Counts[i].Count
		waiting = append(waiting, numbers...)
	}
	waiting = slices.DeleteFunc(waiting, func(seq uint64) bool { return seq < mark.LogSeq || seq >= mark.ListLogSeq })
	slices.Sort(waiting)
	c.r.own.waits(s.name, waiting)
	next := mark.ListLogSeq
	if len(waiting) > 0 {
		next = waiting[0]
	}
	rise := func() {
		c.changeMark(s, func(stands native.FanoutBehind) native.FanoutBehind {
			if stands.NewSession != nil && stands.LogSeq < next {
				stands.LogSeq, stands.LogAt, stands.ListCountFrom = next, 0, next
			}
			return stands
		}, func(error) {})
	}
	switch {
	case !lost:
		rise()
	case c.servedIn(s, mark.Change):
		c.ask(s, s.behind.owedSince(), next-1, rise)
	default:
		c.gapAtStart(s, native.FanoutGap{Reason: native.FanoutGapBeforeFirstCopy, LastLostLogSeq: next - 1, Since: look.NewJudge().RowLostSince(c.now())}, rise)
	}
}
