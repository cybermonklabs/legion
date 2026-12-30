package sessionmailruns

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type endKnown struct {
	endWithin   time.Duration
	endAt       time.Time
	endSent     bool
	endAnswered bool
	goodbye     bool
	gone        bool
	over        bool
	starts      map[string]bool
}

func (w *world) judgeStops(within time.Duration) {
	if within == 0 {
		within = w.bound
	}
	w.endWithin, w.endAt = within, time.Now()
	w.dropWaiting()
	w.check()
}

func (w *world) startHeard(c call, a answer) {
	if c.heartbeat != nil && c.heartbeat.End != "" && a.heartbeat != nil && a.heartbeat.Presence == native.HeartbeatPresenceEnded {
		w.gone = true
	}
	if c.list == nil {
		return
	}
	delete(w.starts, c.requestID)
	temporary := a.refusal != nil && (a.refusal.Code == native.SessionCallRefusalUnavailable || a.refusal.Code == native.SessionCallRefusalBadRequest)
	if !a.unreadable() && !temporary {
		clear(w.starts)
	}
	if c.list.End != "" && a.list != nil {
		w.endAnswered = true
	}
}

func (w *world) boundLeft() time.Duration { return time.Until(w.endAt.Add(w.endWithin)) }

func (w *world) judgeListEnd(c call) {
	p := w.paceOf(c.verb)
	switch {
	case !w.ending:
		w.fail("stop", "%s goes out, and the host has not ended the session", c)
	case w.listID == "":
		w.fail("end for good", "%s names a list, and no answer of this program has named one", c)
	case c.list.End != w.listID:
		w.fail("end for good", "%s names another list than %s", c, w.listID)
	case len(w.starts) > 0 && w.boundLeft() > givenUpAfter:
		w.fail("end for good", "%s goes out while the sign-in has no answer", c)
	case w.endSent && (p.waits() || time.Now().Before(p.from) && !p.free):
		w.fail("end for good", "%s goes out again before its time", c)
	}
	w.endSent = true
}

func (w *world) judgeGoodbye() {
	first := !w.goodbye
	w.goodbye = true
	if w.gone {
		w.fail("stop", "the presence ends again, and the service has answered that it ended")
	}
	switch waits := w.waitsAtStop(); {
	case !w.stopping && !w.ending:
		w.fail("stop", "the presence ends, and the host has not said so")
	case first && w.ending && len(w.starts) > 0 && w.boundLeft() > givenUpAfter:
		w.fail("end for good", "the presence ends while the sign-in has no answer")
	case first && w.stopping && waits != "" && w.boundLeft() > givenUpAfter:
		w.fail("stop", "the presence ends %s before the bound is over, and %s", w.boundLeft(), waits)
	}
}

func (w *world) waitsAtStop() string {
	for _, x := range w.items {
		if x.open {
			return "the host still has " + x.name
		}
	}
	if w.newestUnsaid() {
		return "no receipt has named " + w.nameOf(w.newest.MessageID) + ", which is handled"
	}
	for name, state := range w.gaps {
		if state == gapSaved {
			return "no receipt has confirmed " + name
		}
	}
	if place, known := w.place(); known && w.firstPage && w.knowsPlace && place.Seq > w.confirmed {
		return "no receipt has named the place " + native.FormatSequence(place.Seq)
	}
	return ""
}

func (w *world) owesEnd() []debt {
	if !w.stopping && !w.ending || !w.up {
		return nil
	}
	var out []debt
	quiet := w.waitsAtStop() == ""
	for _, p := range w.pace {
		quiet = quiet && p.open == nil
	}
	if !w.goodbye {
		out = append(out, debt{key: "goodbye", statement: "stop", text: "the presence does not end within the bound", from: w.endAt.Add(w.endWithin), within: time.Millisecond})
		if w.stopping && quiet {
			out = append(out, debt{key: "goodbye now", statement: "stop", text: "the presence does not end, and nothing is left to wait for", within: atOnce})
		}
	}
	p := w.paceOf(native.SessionCallVerbList)
	switch {
	case !w.ending || w.listID == "" || w.endAnswered:
	case !w.endSent && len(w.starts) == 0:
		out = append(out, debt{key: "end", statement: "end for good", text: "the end of the list does not go out", within: atOnce})
	case !w.endSent:
		out = append(out, debt{key: "end at last", statement: "end for good", text: "the end of the list does not go out within the bound", from: w.endAt.Add(w.endWithin), within: time.Millisecond})
	case p.open == nil && !p.unfit && time.Until(p.until) < w.boundLeft()-atOnce:
		out = append(out, debt{key: "end again " + p.until.String(), statement: "end for good", text: "the end of the list has no answer, and does not go out again", from: p.until, within: atOnce})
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
	unheard := slices.DeleteFunc(slices.Clone(s.list.topics), func(topic string) bool { return !w.host.ended[topic] })
	if !sameTopics(s.list.topics, slices.Concat(w.host.follows, unheard)) {
		w.fail("list in the end", "the list has %v, and the host follows %v", w.short(s.list.topics), w.short(w.host.follows))
	}
	if w.host.List == nil || w.host.List.At != s.list.SessionListBase {
		w.failOnce("list in the end", "the host has saved another list than the service has")
	}
	if w.host.ListWasAsked {
		w.failOnce("the mark", "the mark still stands in the end")
	}
}
