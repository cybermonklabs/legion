package sessionmailruns

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type endKnown struct {
	endWithin time.Duration
	// ownBound says that the host has named no bound: then the library's own counts, which is at most endWithin.
	ownBound    bool
	endAt       time.Time
	endSent     bool
	endAnswered bool
	goodbye     bool
	upAt        time.Time
	listEnd     endTries
	presenceEnd endTries
	gone        bool
	over        bool
	starts      map[string]bool
	// statesRights are the lists under new rights that have no start and no answer that can be read.
	statesRights map[string]bool
	beatWasOpen  bool
	// beatsOut are the heartbeats without an answer that can be read: one of them can still be written after the end.
	beatsOut map[string]bool
	// lateBeat says that a heartbeat from before the end had its answer after the end went out: it can have been written after it. beatAnswered
	// is when the last one had its answer: in the moment of the end, no library can tell which of the two came first.
	lateBeat     bool
	beatAnswered time.Time
	endsNone     bool
	// hurried says that the last receipt before the end has gone out in its pause.
	hurried bool
	// readBesideTheSignIn says that a read has gone out while the session ends and a sign-in for another log is owed. It takes the place of the
	// one after that sign-in.
	readBesideTheSignIn bool
}

type endTries struct {
	conn        int
	first, last time.Time
	latest      time.Duration
}

const (
	endAgainLeast = 250 * time.Millisecond
	endAgainShort = time.Second / 3
	endAgainMost  = time.Second
	// ownShare is how long a library goes on with its ends at the least where the host has named no bound.
	ownShare = 5 * time.Second
)

// goes notes a try. The time between two of them counts on one connection alone (rule 14).
func (e *endTries) goes(left time.Duration, conn int) (tooSoon time.Duration) {
	now := time.Now()
	if e.first.IsZero() {
		e.first, e.latest = now, min(endAgainMost, max(endAgainShort, left/4))
	} else if conn == e.conn {
		tooSoon = e.last.Add(endAgainLeast).Sub(now)
	}
	e.last, e.conn = now, conn
	return tooSoon
}

func (e *endTries) again(key, statement, text string, up, over time.Time) []debt {
	from, within := e.last.Add(e.latest), 10*time.Millisecond
	if from.Before(up) {
		from, within = up, atOnce
	}
	if e.first.IsZero() || !from.Before(over) {
		return nil
	}
	return []debt{{key: key + " " + e.last.String(), statement: statement, text: text, from: from, within: within}}
}

func (w *world) judgeStops(within time.Duration) {
	if w.ownBound = within == 0; w.ownBound {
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
	if !a.unreadable() {
		if w.lateBeat = w.lateBeat || w.goodbye && w.beatsOut[c.requestID]; w.beatsOut[c.requestID] {
			w.beatAnswered = time.Now()
		}
		delete(w.beatsOut, c.requestID)
	}
	if c.list == nil {
		return
	}
	if !a.unreadable() {
		delete(w.statesRights, c.requestID)
	}
	started := w.starts[c.requestID]
	if _, ok := w.starts[c.requestID]; ok && a.unreadable() {
		w.starts[c.requestID] = false
	} else {
		delete(w.starts, c.requestID)
	}
	temporary := a.refusal != nil && (a.refusal.Code == native.SessionCallRefusalUnavailable || a.refusal.Code == native.SessionCallRefusalBadRequest)
	if started && w.ending && !w.endSent && a.list != nil && a.list.List != nil {
		w.listID = a.list.List.ListID
	}
	if started && !a.unreadable() && !temporary {
		clear(w.starts)
	}
	if !a.unreadable() && !temporary {
		clear(w.statesRights)
	}
	if c.list.End != "" && a.list != nil {
		w.endAnswered = true
	}
}

// startIsOut says whether a try of the sign-in is out that nobody has heard an answer to. One whose answer could not be read may have
// made a list, so the library may wait for it or not.
func (w *world) startIsOut() bool {
	return slices.Contains(slices.Collect(maps.Values(w.starts)), true)
}

func (w *world) boundLeft() time.Duration { return time.Until(w.endAt.Add(w.endWithin)) }

// triesUntil is until when an end without an answer has to go again.
func (w *world) triesUntil(e endTries) time.Time {
	over := w.endAt.Add(w.endWithin)
	if own := e.first.Add(ownShare); w.ownBound && own.Before(over) {
		return own
	}
	return over
}

func (w *world) judgeListEnd(c call) {
	tooSoon := w.listEnd.goes(w.boundLeft(), c.conn)
	switch {
	case !w.ending:
		w.fail("stop", "%s goes out, and the host has not ended the session", c)
	case w.listID == "":
		w.fail("end for good", "%s names a list, and no answer of this program has named one", c)
	case c.list.End != w.listID:
		w.fail("end for good", "%s names another list than %s", c, w.listID)
	case w.endAnswered:
		w.fail("end for good", "%s goes out again, and the service has answered it", c)
	case w.startIsOut() && w.boundLeft() > givenUpAfter:
		w.fail("end for good", "%s goes out while the sign-in has no answer", c)
	case !w.endSent && w.boundLeft() > givenUpAfter && w.holdsTheEnd() != "":
		w.fail("end for good", "%s goes out, and %s", c, w.holdsTheEnd())
	case tooSoon > clockGrain:
		w.fail("end for good", "%s goes out again %s before its time", c, tooSoon)
	}
	w.endSent = true
}

func (w *world) judgeGoodbye() {
	first, tooSoon := !w.goodbye, w.presenceEnd.goes(w.boundLeft(), w.conn)
	w.goodbye = true
	if w.ending && tooSoon > clockGrain {
		w.fail("end for good", "the end of the presence goes out again %s before its time", tooSoon)
	}
	if first {
		w.beatWasOpen, w.endsNone = w.paceOf(callHeartbeat).open != nil, w.listID == ""
		w.lateBeat = time.Since(w.beatAnswered) <= clockGrain
	}
	if w.gone && !w.beatWasOpen && len(w.beatsOut) == 0 && !w.lateBeat {
		w.fail("stop", "the presence ends again, and the service has answered its end")
	}
	if w.gone {
		clear(w.beatsOut)
		w.lateBeat = false
	}
	switch waits := w.waitsAtStop(); {
	case !w.stopping && !w.ending:
		w.fail("stop", "the presence ends, and the host has not said so")
	case first && w.ending && w.startIsOut() && w.boundLeft() > givenUpAfter:
		w.fail("end for good", "the presence ends while the sign-in has no answer")
	case first && w.ending && !w.endSent && w.boundLeft() > givenUpAfter && w.holdsTheEnd() != "":
		w.fail("end for good", "the presence ends, and %s", w.holdsTheEnd())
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
	if w.pageComesTooLate() || w.paceOf(native.SessionCallVerbReceipt).unfit || w.receiptComesTooLate() || w.otherHolds(native.SessionCallVerbReceipt) {
		return ""
	}
	if w.newestOwed() {
		return "no receipt has named " + w.nameOf(w.newest.MessageID) + ", which is handled"
	}
	for name, state := range inOrder(w.gaps) {
		if state == gapSaved {
			return "no receipt has confirmed " + name
		}
	}
	if place, known := w.place(); known && w.firstPage && w.knowsPlace && place.Seq > w.confirmed && !w.mayHoldAt(w.confirmed) {
		return "no receipt has named the place " + native.FormatSequence(place.Seq)
	}
	return ""
}

// holdsTheEnd says what an end for good still has to wait for, within its bound: an open call, and a receipt or a
// refusal that can still go.
func (w *world) holdsTheEnd() string {
	for _, x := range w.items {
		if x.open {
			return "the host still has " + x.name
		}
	}
	if w.pageComesTooLate() || !w.firstPage && len(w.starts) == 0 && w.signInHoldsThePage() {
		return ""
	}
	for _, r := range inOrder(w.refusals) {
		if !r.over && r.seq > 0 && !w.lostItsNumber(r, r.seq) && !w.otherHolds(native.SessionCallVerbRefuse) && !w.comesTooLate(r) {
			return "the refusal of " + r.message.name + " has no answer"
		}
	}
	return w.waitsAtStop()
}

// comesTooLate says that a refusal has to wait until the bound of the end is over, so no end need wait for it.
func (w *world) comesTooLate(r *refusalOwed) bool {
	p, over := w.paceOf(r.key()), w.endAt.Add(w.endWithin)
	return p.named && p.until.After(over) || p.unfit && w.regular.After(over)
}

// hurriesAtTheEnd lets one receipt go in its own pause while the session ends and no more than 5 seconds are left.
func (w *world) hurriesAtTheEnd(c call, p *pacing) bool {
	if c.receipt == nil || p.named || w.hurried || !w.stopping && !w.ending || w.boundLeft() > givenUpAfter {
		return false
	}
	w.hurried = true
	return true
}

func (w *world) owesEnd() []debt {
	if !w.stopping && !w.ending || !w.up || !w.upAt.Add(3*w.data.World.AnswerAfter.d()).Before(w.endAt.Add(w.endWithin)) {
		return nil
	}
	var out []debt
	quiet := w.waitsAtStop() == ""
	for key, p := range w.pace {
		quiet = quiet && p.open == nil && !(key == native.SessionCallVerbReceipt && p.tries > 0)
	}
	if !w.goodbye {
		out = append(out, debt{key: "goodbye", statement: "stop", text: "the presence does not end within the bound", from: w.endAt.Add(w.endWithin - w.data.World.AnswerAfter.d()), within: time.Millisecond})
		if w.stopping && quiet && !w.mayHoldTheEnd() && !w.paceOf(native.SessionCallVerbReceipt).unfit {
			out = append(out, debt{key: "goodbye now", statement: "stop", text: "the presence does not end, and nothing is left to wait for", from: w.pageForAReceipt(), within: atOnce})
		}
	}
	if from, isDue := w.lastPageBy(); isDue {
		out = append(out, debt{key: "page at the end", statement: "end for good", text: "no read goes out for the page that the receipt for " + w.nameOf(w.newest.MessageID) + " needs", from: from, within: atOnce + w.idleHold()})
	}
	switch {
	case !w.ending || w.listID == "" || w.endAnswered || w.endsNone:
	case !w.endSent && len(w.starts) == 0 && w.holdsTheEnd() == "" && !w.mayHoldTheEnd():
		out = append(out, debt{key: "end", statement: "end for good", text: "the end of the list does not go out", from: w.pageForAReceipt(), within: atOnce})
	case !w.endSent:
		out = append(out, debt{key: "end at last", statement: "end for good", text: "the end of the list does not go out within the bound", from: w.endAt.Add(w.endWithin), within: time.Millisecond})
	default:
		out = append(out, w.listEnd.again("end again", "end for good", "the end of the list has no answer, and does not go out again", w.upAt, w.triesUntil(w.listEnd))...)
	}
	switch {
	case !w.ending || w.gone:
	case w.goodbye:
		out = append(out, w.presenceEnd.again("goodbye again", "end for good", "the end of the presence has no answer, and does not go out again", w.upAt, w.triesUntil(w.presenceEnd))...)
	case w.endSent || w.listID == "" && len(w.starts) == 0 && w.holdsTheEnd() == "" && !w.mayHoldTheEnd():
		out = append(out, debt{key: "goodbye beside", statement: "end for good", text: "the presence does not end, and nothing holds it any more", from: w.pageForAReceipt(), within: atOnce})
	}
	return out
}

func (h *hostRecord) savedGapOf(mailbox string, seq uint64) bool {
	return slices.ContainsFunc(h.gaps, func(g native.SessionMailPageGap) bool { return g.MailboxID == mailbox && g.LastLost >= seq })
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
		if c.gap || c.passed || c.unheard && c.seq <= s.record.place.Seq || !s.stands(c) || !s.sees(w.rights, c.message.project) || c.seq <= w.data.World.FirstNumber {
			continue
		}
		if !w.host.handled[c.message.id] && !c.message.elsewhere && !slices.Contains(s.record.refused, c.seq) && !s.refusedOnce[c.message.id] && !w.host.savedGapOf(s.box.id, c.seq) {
			w.failOnce("given", c.message.name+" is neither handled nor refused in the end")
		}
	}
	if p := w.paceOf(native.SessionCallVerbReceipt); len(s.record.gaps) > 0 && !p.named && !time.Now().Before(p.until) {
		w.failOnce("gap", "the service still has a gap that nobody confirmed: "+gapName(s.record.gaps[0].GapID))
	}
	if place := s.record.place.Seq; max(place, w.confirmed) < s.box.last && !w.paceOf(native.SessionCallVerbReceipt).repairs && s.list != nil && s.list.rights == w.rights {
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
	if w.context != w.rights && time.Now().Before(w.restateBy) {
		return
	}
	if s.list.rights == w.rights && !sameTopics(s.list.topics, w.notOwn(w.host.follows)) {
		w.fail("list in the end", "the list has %v, and the host follows %v", w.short(s.list.topics), w.short(w.host.follows))
	}
	if w.host.List == nil || s.list.rights == w.rights && w.host.List.At != s.list.SessionListBase {
		w.failOnce("list in the end", "the host has saved another list than the service has")
	}
	if w.host.ListWasAsked {
		w.failOnce("the mark", "the mark still stands in the end")
	}
}

// notOwn leaves out the session's own names, which no list has.
func (w *world) notOwn(topics []string) []string {
	return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return w.data.how(topic).Own })
}

// receiptComesTooLate says that the next try of a receipt can fall into the presence's own share: an end need not wait for it (rule 14).
func (w *world) receiptComesTooLate() bool {
	p := w.paceOf(native.SessionCallVerbReceipt)
	return p.open == nil && (p.tries > 0 || p.named) && p.until.After(w.endAt.Add(w.endWithin-time.Second))
}

// pageComesTooLate says that the service has named a wait for the first read of this connection that is over only after the bound: no
// receipt and no refusal can go, so an end need not wait for one.
func (w *world) pageComesTooLate() bool {
	p := w.paceOf(native.SessionCallVerbMail)
	return !w.firstPage && p.open == nil && p.named && p.from.After(w.endAt.Add(w.endWithin))
}

// pageForAReceipt is until when an end may wait for the first page of this connection because a receipt needs that page: until its read is
// given up, or has to go. The zero time says that none does, or that no page can come (rule 14).
func (w *world) pageForAReceipt() time.Time {
	place, known := w.place()
	if w.firstPage || !known || !w.knowsPlace || place.Seq <= w.confirmed || w.signInHoldsThePage() {
		return time.Time{}
	}
	if p := w.paceOf(native.SessionCallVerbMail); p.open != nil {
		return p.open.at.Add(givenUpAfter)
	}
	return w.firstReadAtTheEndBy()
}

// mayWaitForItsRights says that a list under new rights is out while the session ends, and that a receipt needs the page behind it. The end may
// wait for its answer, and need not (rule 14).
func (w *world) mayWaitForItsRights() bool {
	if !w.ending || w.firstPage || len(w.statesRights) == 0 {
		return false
	}
	place, known := w.place()
	return w.newestOwed() || slices.Contains(slices.Collect(maps.Values(w.gaps)), gapSaved) || known && w.knowsPlace && place.Seq > w.confirmed
}

// signInHoldsThePage says that the first page of this connection has to wait for a sign-in. One for another log holds it no longer once the
// session ends (rule 14).
func (w *world) signInHoldsThePage() bool {
	if w.ending && w.first != nil && !w.owesNames && !w.owesRights && !w.noList && !w.mailNoList && !w.recovers {
		return false
	}
	return w.owesStart || w.owesRights || w.noList || w.mailNoList || w.otherLogSure
}

// firstReadAtTheEndBy is when the first read of a connection has to go at the latest while the session ends. Where another log is named, it may
// wait for the answer to the list that is out, until that one is given up.
func (w *world) firstReadAtTheEndBy() time.Time {
	by := w.firstReadBy(w.paceOf(native.SessionCallVerbMail).mayWaitUntil())
	if list := w.paceOf(native.SessionCallVerbList); list.open != nil && (w.owesStart || w.otherLogSure) {
		by = latest(by, list.open.at.Add(givenUpAfter))
	}
	return by
}

// lastPageBy is when the read for a receipt that needs the first page of this connection has to go before the end, if one is due.
func (w *world) lastPageBy() (time.Time, bool) {
	p := w.paceOf(native.SessionCallVerbMail)
	if !w.ending || w.endSent || w.goodbye || w.firstPage || !w.newestOwed() || w.signInHoldsThePage() || p.open != nil || p.unfit {
		return time.Time{}, false
	}
	by := latest(w.firstReadAtTheEndBy(), latest(w.pageUntil, w.newerUntil))
	return by, by.Before(w.endAt.Add(w.endWithin - givenUpAfter))
}

// mayHoldTheEnd says that a receipt has no answer yet, that the first place of this program still has none, or that a refusal waits which need not
// be waited for. The end may wait for it, and need not.
func (w *world) mayHoldTheEnd() bool {
	if w.mayWaitForItsRights() || w.pageComesTooLate() || w.receiptComesTooLate() || w.paceOf(native.SessionCallVerbReceipt).waits() || w.mailNoList && !w.noList && !w.firstPage || w.otherHolds(native.SessionCallVerbReceipt) || w.otherHolds(native.SessionCallVerbRefuse) || w.paceOf(native.SessionCallVerbReceipt).unfit {
		return true
	}
	for _, r := range w.refusals {
		if !r.over && (w.stopping || w.paceOf(r.key()).unfit || w.comesTooLate(r)) {
			return true
		}
	}
	receipt := w.paceOf(native.SessionCallVerbReceipt)
	if receipt.unfit || !w.firstPage {
		return false
	}
	_, known := w.place()
	return known && !w.knowsPlace || receipt.tries > 0 || receipt.named
}
