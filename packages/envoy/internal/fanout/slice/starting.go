package slice

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
	gap    *native.FanoutGap
}

func (st *starting) moved() bool { return st.list.Origin.From.LogID != "" }

func (c *core) listRead(s *session, list StoredList, m route.Message, work *logWork) {
	c.oweSubagentGap(s, list, m, work)
	st := &starting{list: list, work: work}
	change := list.Entry.Change
	switch {
	case st.moved() && s.row.FromChange == change:
		return
	case !st.moved() && look.FirstRowAt(nil, c.logID, list.asEntry(), 0).Lost:
		return
	case slices.ContainsFunc(s.starts, func(before *starting) bool { return before.list.Entry.Change == change }):
		return
	}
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

func (s *session) servedIn(change uint64) bool {
	return s.row.Copy != 0 && s.row.Change == change && (!s.row.Gap || s.row.LogSeq != 0)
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
	case st.moved() || s.servedIn(entry.Change) || b != nil && b.mark.ListWriteID == entry.WriteID:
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
	start := min(from.Seq, through, st.list.Entry.Seq)
	if !known {
		start = 0
	}
	if (!known || start+1 < first) && !s.servedIn(st.list.Entry.Change) {
		st.gap = &native.FanoutGap{Reason: native.FanoutGapBeforeFirstCopy, LastLostLogSeq: first - 1, Since: look.NewJudge().RowLostSince(c.now())}
	}
	c.markStart(s, st, max(start, first), nil)
}

func (c *core) markStart(s *session, st *starting, from uint64, counts *native.FanoutNewSession) {
	entry := st.list.Entry
	mark := native.FanoutBehind{
		LogID: c.logID, LogSeq: from, List: st.list.Raw, ListLogSeq: entry.Seq, ListLogID: c.logID, ListWriteID: entry.WriteID,
		ListCountFrom: from, Change: entry.Change, Reason: native.FanoutBehindMailWaited, NewSession: counts,
	}
	if _, err := mark.Encode(); err != nil {
		slog.ErrorContext(c.ctx, "fanout: a session's start cannot be marked and holds its slice's place",
			"slice", c.cfg.Slice, "session", s.name, "log_seq", from, "error", err)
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
	case b.mark.NewSession == nil:
		return b.mark.Reason == native.FanoutBehindMailWaited && b.mark.ListCountFrom < b.mark.ListLogSeq &&
			b.mark.ListLogSeq > c.applied && s.row.FromChange != b.mark.Change
	case b.compared:
		return false
	case !c.ready(s):
		b.asks = true
		return true
	}
	b.compared = true
	if s.servedIn(b.mark.Change) {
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
	s.row.FromChange = st.list.Entry.Change
	if st.gap != nil {
		c.gapAtStart(s, *st.gap)
	}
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
			info, err := stream.Info(ctx, jetstream.WithSubjectFilter(filter))
			if err != nil {
				return counts, 0, err
			}
			for _, waiting := range info.State.Subjects {
				name.Count += waiting
			}
			if name.LastSeq == 0 {
				name.LastSeq = info.State.LastSeq
			}
			name.LastSeq = min(name.LastSeq, info.State.LastSeq)
			if counts.LogFirst == 0 {
				counts.LogFirst = info.State.FirstSeq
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
			first, err := nextOn(ctx, js, filter, 1)
			if err != nil {
				return counts, 0, err
			}
			if first != 0 && first < list {
				from, waits = min(from, first), true
			}
		}
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return counts, 0, err
	}
	if !waits && info.State.FirstSeq <= counts.LogFirst {
		return counts, 0, nil
	}
	return counts, from, nil
}

func nextOn(ctx context.Context, js jetstream.JetStream, filter string, from uint64) (uint64, error) {
	body, err := json.Marshal(struct {
		Seq  uint64 `json:"seq"`
		Next string `json:"next_by_subj"`
	}{from, filter})
	if err != nil {
		return 0, err
	}
	prefix := js.Options().APIPrefix
	if prefix == "" {
		prefix = jetstream.DefaultAPIPrefix
	}
	answer, err := js.Conn().RequestWithContext(ctx, prefix+"STREAM.MSG.GET."+bus.Stream, body)
	if err != nil {
		return 0, err
	}
	var found struct {
		Error *struct {
			Code        int    `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
		Message struct {
			Seq uint64 `json:"seq"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &found); err != nil {
		return 0, err
	}
	switch {
	case found.Error == nil:
		return found.Message.Seq, nil
	case found.Error.Code == 404:
		return 0, nil
	}
	return 0, fmt.Errorf("slice: the next message on %s from %d: %s", filter, from, found.Error.Description)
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
				next, err := nextOn(ctx, js, filter, seq)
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
