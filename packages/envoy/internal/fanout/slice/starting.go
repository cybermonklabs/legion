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
	// inLine says that the start waits for the copies of messages from before its list, which go out meanwhile.
	inLine bool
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
	case b != nil && b.owesFromBefore(entry):
		c.endStart(s)
	case s.inLine(entry.Seq):
		st.asked, st.inLine = false, true
		c.later(func() { c.takeStart(s) })
		c.send(s)
	default:
		c.askWaiting(s, st)
	}
}

// owesFromBefore says whether the mark already owes what the session's start at entry would mark.
func (b *behind) owesFromBefore(entry route.ListEntry) bool {
	own := b.mark.ListWriteID == entry.WriteID && b.mark.Reason == native.FanoutBehindMailWaited
	return b.mark.Change == entry.Change && (own || b.mark.LogSeq < entry.Seq)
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
	case b.comparing:
		return true
	case b.compared:
		return false
	case !c.ready(s):
		b.asks = true
		return true
	}
	b.comparing = true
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

// startsBelowRow says whether the row names a later list than the one whose start is not marked yet. The next owner
// would read that start again, and from such a row it could not tell where the session's last list before it had ended.
func (s *session) startsBelowRow() bool {
	st := s.starting()
	return st != nil && !st.marked && s.row.List != nil && s.row.List.LogSeq > st.list.ownSeq()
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
	c.writeRow(s)
}

// mayPass says whether the copy can go out although the session's start is not settled yet.
func (st *starting) mayPass(o *openCopy) bool {
	return st == nil || o.own || o.stood || st.inLine && o.m.Seq < st.list.Entry.Seq
}

// inLine says whether a copy of a message below seq waits for the session.
func (s *session) inLine(seq uint64) bool {
	return slices.ContainsFunc(s.open, func(o *openCopy) bool { return !o.own && o.m.Seq < seq })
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
		search := c.ownSearch(s)
		counts, err := search.count(ctx)
		if err == nil && before != nil {
			var behind uint64
			behind, err = behindEntry(ctx, search.log, *before, entry.Seq)
			owed = max(owed, behind)
		}
		waits := false
		if err == nil {
			waits, err = search.reaches(ctx, owed, entry.Seq)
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

func (c *core) ownSearch(s *session) *ownSearch {
	search := newOwnSearch(c.d.Log, s.name)
	search.stands = c.d.Stands
	return search
}

func (c *core) compareWaiting(s *session, b *behind) {
	if b.search == nil {
		b.search = c.ownSearch(s)
	}
	mark, search := b.mark, b.search
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		c.r.holds.compareDue(s.name)
		found, err := search.run(c.ctx, *mark.NewSession, mark.ListLogSeq)
		c.r.queue.put(func() {
			switch {
			case s.behind != b:
			case err != nil:
				if errors.Is(err, errSearchUnanswered) {
					c.r.count.searchesUnanswered.Add(1)
				}
				if !errors.Is(err, errShortConnection) {
					slog.WarnContext(c.ctx, "fanout: a new session's waiting mail cannot be searched for yet", "slice", c.cfg.Slice, "session", s.name, "error", err)
				}
				c.compareAgain(s, b)
			case !fewerThan(*mark.NewSession, found):
				c.waitingFound(s, mark, found, false)
			case c.signed:
				b.search = nil
				c.compareAgain(s, b)
			default:
				b.search = nil
				c.lookAtMissing(s, b, func() { c.waitingFound(s, mark, found, true) })
			}
		})
	}()
}

func fewerThan(counts native.FanoutNewSession, found [native.FanoutNewSessionNames][]uint64) bool {
	for i, numbers := range found {
		if uint64(len(numbers)) < counts.Counts[i].Count {
			return true
		}
	}
	return false
}

// compareAgain compares after a while, and not before a sign of loss is settled.
func (c *core) compareAgain(s *session, b *behind) {
	c.later(func() {
		switch {
		case s.behind != b:
		case c.signed:
			c.compareAgain(s, b)
		default:
			b.comparing = false
			c.tellMarked(s)
		}
	})
}

// lookAtMissing looks at the slice's own place before counted messages that the search did not find count as lost.
// Where the log's leader has lost them, another server can still hold them.
func (c *core) lookAtMissing(s *session, b *behind, lost func()) {
	placed, stood := c.placed, c.placedMessage
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, lookTimeout)
		defer cancel()
		found, err := c.d.Look.Place(ctx, placeOf(placed))
		c.r.queue.put(func() {
			switch {
			case s.behind != b:
			case err == nil && (found.Verdict == look.NoLoss || found.Verdict == look.EndedByAge):
				lost()
			case err == nil && found.Verdict == look.Sign:
				c.noteLoss(*signOfPlace(placed, found.Store, stood))
				c.compareAgain(s, b)
			default:
				slog.WarnContext(c.ctx, "fanout: a new session's missing mail is not judged yet", "slice", c.cfg.Slice, "session", s.name, "verdict", found.Verdict.String(), "error", err)
				c.compareAgain(s, b)
			}
		})
	}()
}

// waitingFound has the mark name the first message that the session is still owed from before its list, or else the
// list. Where counted messages are lost, the session is told first.
func (c *core) waitingFound(s *session, mark native.FanoutBehind, found [native.FanoutNewSessionNames][]uint64, lost bool) {
	waiting := slices.Concat(found[:]...)
	waiting = slices.DeleteFunc(waiting, func(seq uint64) bool { return seq < mark.LogSeq || seq >= mark.ListLogSeq })
	slices.Sort(waiting)
	c.r.own.waits(s.name, waiting)
	s.behind.search, s.behind.comparing, s.behind.compared = nil, false, true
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
	c.tellMarked(s)
	c.send(s)
}
