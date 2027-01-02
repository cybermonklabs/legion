package slice

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	countedMail  = 1000
	countTimeout = time.Minute
)

type starting struct {
	list   StoredList
	work   *logWork
	asked  bool
	marked bool
	noted  bool
}

func (st *starting) moved() bool { return st.list.Origin.From.LogID != "" }

func (c *core) listRead(s *session, list StoredList, m route.Message, work *logWork) {
	c.answering.resolve(s.name)
	if list.Entry.Kind == route.EntryMoveBackEnd {
		c.wakes.movedBack(s)
	}
	c.oweSubagentGap(s, list, m, work)
	st := &starting{list: list, work: work}
	change := list.Entry.Change
	switch {
	case st.moved() && !s.movesBy(list):
		return
	case !st.moved() && look.FirstRowAt(nil, c.logID, list.asEntry(), 0).Lost:
		return
	case slices.ContainsFunc(s.starts, func(before *starting) bool { return before.list.Entry.Change == change }):
		return
	}
	c.wakes.oweReady(s, list)
	work.open++
	s.starts = append(s.starts, st)
	c.takeStart(s)
}

// movesBy says whether list begins the session's move. Mail for its subagents from before the move went the old way, and
// from the move's number on the start copies it. A session that comes back later can name its move again, and by then
// nothing copies what its subagents got in between.
func (s *session) movesBy(list StoredList) bool {
	return list.Origin.From.LogID != "" && s.row.FromChange != list.Entry.Change
}

func (c *core) oweSubagentGap(s *session, list StoredList, m route.Message, work *logWork) {
	note := s.row.SubagentBeforeList
	if s.movesBy(list) || note == nil || list.Entry.Kind != route.EntryList && list.Entry.Kind != route.EntryOwnEnd {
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
	case st.moved() || c.servedIn(s, entry.Change) || b != nil && b.mark.ListWriteID == entry.WriteID && b.mark.Reason == native.FanoutBehindMailWaited:
		c.endStart(s)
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
	marked := &behind{mark: mark}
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
	if c.servedIn(s, b.mark.Change) {
		return false
	}
	c.compareWaiting(s, b)
	return true
}

func (c *core) noteStart(s *session, st *starting) {
	if !st.moved() {
		c.endStart(s)
		return
	}
	s.row.FromChange, s.row.FromListLogSeq = st.list.Entry.Change, st.list.Entry.Seq
	s.row.SubagentBeforeList = nil
	c.rowOwed(s, due{then: func() { c.endStart(s) }})
	c.send(s)
}

func (c *core) gapAtStart(s *session, gap native.FanoutGap) {
	list, ok := s.listAt(max(c.applied, s.behind.mark.ListLogSeq))
	if !ok {
		return
	}
	o := c.ownGap(s, list, gap, route.Message{LogID: c.logID, Seq: s.behind.mark.LogSeq}, nil)
	if o == nil {
		return
	}
	o.byID = true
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

func directNames(session string) [native.FanoutNewSessionNames][]string {
	return [...][]string{
		{contracts.LegacyAgentSubject(session), contracts.AgentSubject("*", session)},
		{native.DispatchAgentPrefix + "*." + session},
		{native.NoticePrefix + "*." + session},
		{native.GithubMergeStatePrefix + session + ".>"},
		{native.BrokerWakePrefix + session},
	}
}

func (c *core) askWaiting(s *session, st *starting) {
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, countTimeout)
		defer cancel()
		counts, from, err := countWaiting(ctx, c.d.Log, s.name, st.list.Entry.Seq)
		c.r.holds.mailCounted(s.name)
		c.r.queue.put(func() {
			switch {
			case err != nil:
				c.askAgain(s, st, err)
			case from == 0:
				c.endStart(s)
			default:
				c.markStart(s, st, from, &counts)
			}
		})
	}()
}

func countWaiting(ctx context.Context, js jetstream.JetStream, session string, list uint64) (counts native.FanoutNewSession, from uint64, err error) {
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		return counts, 0, err
	}
	for i, filters := range directNames(session) {
		name := &counts.Counts[i]
		for _, filter := range filters {
			answer, err := stream.Info(ctx, jetstream.WithSubjectFilter(filter))
			if err != nil {
				return counts, 0, err
			}
			log, err := logread.InfoOf(answer, bus.Stream)
			if err != nil {
				return counts, 0, err
			}
			for _, waiting := range answer.State.Subjects {
				name.Count += waiting
			}
			if name.LastSeq == 0 {
				name.LastSeq = log.Last
			}
			name.LastSeq = min(name.LastSeq, log.Last)
			if counts.LogFirst == 0 {
				counts.LogFirst = log.First
			}
		}
	}
	from = list
	waits := false
	for i, filters := range directNames(session) {
		if counts.Counts[i].Count == 0 {
			continue
		}
		for _, filter := range filters {
			first, err := nextOn(ctx, look.NewStreamLeader(js, bus.Stream), filter, 1)
			if err != nil {
				return counts, 0, err
			}
			if first != 0 && first < list {
				from, waits = min(from, first), true
			}
		}
	}
	log, err := storeOf(ctx, js, bus.Stream)
	if err != nil {
		return counts, 0, err
	}
	if !waits && log.first <= counts.LogFirst {
		return counts, 0, nil
	}
	return counts, from, nil
}

func nextOn(ctx context.Context, log *look.StreamLeader, filter string, from uint64) (uint64, error) {
	next, err := log.Next(ctx, filter, from)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, nil
	}
	return next, err
}

func (c *core) compareWaiting(s *session, b *behind) {
	mark := b.mark
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, countTimeout)
		defer cancel()
		c.r.holds.compareDue(s.name)
		lost, first, err := lostWaiting(ctx, c.d.Log, s.name, mark)
		c.r.queue.put(func() {
			switch {
			case s.behind != b:
				return
			case err != nil:
				slog.WarnContext(c.ctx, "fanout: a new session's waiting mail cannot be compared yet", "slice", c.cfg.Slice, "session", s.name, "error", err)
				b.compared = false
				c.later(func() {
					if s.behind == b && !b.compared {
						c.tellMarked(s)
					}
				})
				return
			case lost:
				b.from = first
				c.gapAtStart(s, native.FanoutGap{Reason: native.FanoutGapBeforeFirstCopy, LastLostLogSeq: first - 1, Since: look.NewJudge().RowLostSince(c.now())})
			}
			c.tellMarked(s)
			c.send(s)
		})
	}()
}

func lostWaiting(ctx context.Context, js jetstream.JetStream, session string, mark native.FanoutBehind) (lost bool, first uint64, err error) {
	var total uint64
	for _, name := range mark.NewSession.Counts {
		total += name.Count
	}
	for i, filters := range directNames(session) {
		name := mark.NewSession.Counts[i]
		if total > countedMail || name.Count == 0 {
			continue
		}
		var stand uint64
		for _, filter := range filters {
			for seq := mark.LogSeq; ; stand++ {
				next, err := nextOn(ctx, look.NewStreamLeader(js, bus.Stream), filter, seq)
				if err != nil {
					return false, 0, err
				}
				if next == 0 || next > name.LastSeq {
					break
				}
				seq = next + 1
			}
		}
		lost = lost || stand < name.Count
	}
	log, err := storeOf(ctx, js, bus.Stream)
	return lost || total > countedMail && log.first > mark.NewSession.LogFirst, log.first, err
}
