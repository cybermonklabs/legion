package sessionmailruns

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type endKnown struct {
	endWithin time.Duration
	endAt     time.Time
	endSent   bool
	goodbye   bool
	over      bool
}

func (w *world) judgeStops(within time.Duration) {
	if within == 0 {
		within = w.bound
	}
	w.endWithin, w.endAt = within, time.Now()
	w.dropWaiting()
	w.check()
}

func (w *world) judgeListEnd(c call) {
	p := w.paceOf(c.verb)
	switch {
	case p.waits() && p.open.list.Start:
		w.fail("end for good", "%s goes out while the sign-in has no answer", c)
	case !w.ending:
		w.fail("stop", "%s goes out, and the host has not ended the session", c)
	case c.list.End != w.listID:
		w.fail("end for good", "%s names another list than %s", c, w.listID)
	}
	w.endSent = true
}

func (w *world) judgeGoodbye() {
	w.goodbye = true
	if !w.stopping && !w.ending {
		w.fail("stop", "the presence ends, and the host has not said so")
	}
}

func (w *world) owesEnd() []debt {
	if !w.stopping && !w.ending || !w.up {
		return nil
	}
	var out []debt
	if !w.goodbye {
		out = append(out, debt{key: "goodbye", statement: "stop", text: "the presence does not end within the bound", from: w.endAt.Add(w.endWithin), within: time.Millisecond})
	}
	open := w.paceOf(native.SessionCallVerbList).open
	if w.ending && !w.endSent && w.listID != "" && (open == nil || !open.list.Start) {
		out = append(out, debt{key: "end", statement: "end for good", text: "the end of the list does not go out", within: atOnce})
	}
	return out
}

func (h *hostRecord) savedGapOf(mailbox string, seq uint64) bool {
	return slices.ContainsFunc(h.gaps, func(g native.SessionMailGap) bool { return g.MailboxID == mailbox && g.LastLost >= seq })
}

func (w *world) judgeOtherReceipt() {
	for _, c := range w.stores.box.copies {
		if c.seq <= w.stores.record.place.Seq {
			c.message.elsewhere = true
		}
	}
}

func (w *world) judgeQuiet() {
	running := w.out != nil && w.up && !w.stopping && !w.ending
	w.over = true
	if !running {
		return
	}
	s := w.stores
	for i := range s.box.copies {
		c := &s.box.copies[i]
		if c.gap || !s.stands(c) || !s.sees(w.rights, c.message.project) || c.seq <= firstNumber {
			continue
		}
		if !w.host.handled[c.message.id] && !c.message.elsewhere && !slices.Contains(s.record.refused, c.seq) && !w.host.savedGapOf(s.box.id, c.seq) {
			w.failOnce("given", c.message.name+" is neither handled nor refused in the end")
		}
	}
	if len(s.record.gaps) > 0 {
		w.failOnce("gap", "the service still has a gap that nobody confirmed: "+gapName(s.record.gaps[0].SessionMailGap))
	}
	if place := s.record.place.Seq; place < s.box.last {
		w.failOnce("place", "the place is "+native.FormatSequence(place)+" in the end, and the last copy is "+native.FormatSequence(s.box.last))
	}
	var waits []string
	for _, c := range w.host.Changes {
		waits = append(waits, c.ID+" "+w.data.shortTopic(c.Topic))
	}
	if len(waits) > 0 {
		w.failOnce("wish", "a word of the host has no answer in the end: "+waits[0])
	}
	if s.list == nil {
		w.failOnce("list in the end", "the service has no list in the end")
		return
	}
	if !sameTopics(s.list.topics, w.host.follows) {
		w.fail("list in the end", "the list has %v, and the host follows %v", w.short(s.list.topics), w.short(w.host.follows))
	}
	if w.host.List == nil || w.host.List.At != s.list.SessionListBase {
		w.failOnce("list in the end", "the host has saved another list than the service has")
	}
	if w.host.ListWasAsked {
		w.failOnce("the mark", "the mark still stands in the end")
	}
}
