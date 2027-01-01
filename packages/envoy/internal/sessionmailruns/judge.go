package sessionmailruns

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	atOnce       = time.Second
	offFor       = 5 * time.Second
	givenUpAfter = 5 * time.Second
	beatGivenUp  = 10 * time.Second
	longestWait  = 24 * time.Hour
	mostOpen     = 16
	silentAfter  = 2 * time.Minute
	beatEvery    = 90 * time.Second
	clockGrain   = time.Millisecond
	beatAgain    = 40 * time.Second
	beatEarliest = time.Minute
	regularSlack = 2 * time.Second
)

var ownPauses = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

func aQuarterMore(d time.Duration) time.Duration { return min(d+d/4, longestWait) }

type judge struct {
	owedSince map[string]time.Time
	owedUntil map[string]time.Time
	told      map[string]bool
	// triesBefore, refusedBefore and lateBefore are what the pace of a call had counted when its answer came.
	triesBefore, refusedBefore, lateBefore int
	openLosses                             map[string]time.Time
	// mayLoseSince are the times of heartbeats with a late answer from which a loss may count, by the time from which it counts without them.
	mayLoseSince map[time.Time][]time.Time
	// putOff is how long the service cannot judge a topic, by the answers that the programs before this one have heard.
	putOff map[string]time.Time
	known
}

type known struct {
	pace      map[string]*pacing
	firstPage bool
	conn      int
	mailKnown
	listKnown
	toldKnown
	endKnown
}

type pacing struct {
	// ofMail says that only the mail part of a heartbeat has named the wait: the regular heartbeat goes on, since it keeps the presence.
	ofMail              bool
	open                *call
	tries, before       int
	from, until         time.Time
	heldFrom, heldUntil time.Time
	named, free         bool
	repairs             bool
	unfit               bool
	mayGoAnew           bool
	// anewUntil is until when a malformed call may go anew beside a heartbeat that came just before the regular one. Without one it may at any time.
	anewUntil time.Time
	// refused counts the tries since the last answer that the service has refused, or that a lost connection has cut off.
	refused int
	since   time.Time
	sent    time.Time
	least   int
	beats   bool
	last    string
	goes    int
	// late is 1 while an answer is taken in that came after its try was given up: a library may count that try or not.
	late int
	// unread says that the last answer could not be read, and mayHold is until when a library may keep a wait that the service has named in a
	// late answer to an older try.
	unread  bool
	mayHold time.Time
	// malformed is the last list that the service called so.
	malformed *native.SessionListRequest
	// askedBy is the last call that went out. It is settled once an older try of it has its answer while it is out, and mayWaitSince is since
	// when a library may count that goes by the newest try alone.
	askedBy      *call
	settled      bool
	mayWaitSince time.Time
	// mayBeginAnew says that a list has heard of the present wait whose place a sign-in has taken: the row of pauses may begin anew behind it.
	mayBeginAnew bool
}

type debt struct {
	key, statement, text string
	from                 time.Time
	within               time.Duration
}

func (w *world) newJudge() {
	w.owedSince, w.owedUntil, w.told, w.putOff = map[string]time.Time{}, map[string]time.Time{}, map[string]bool{}, map[string]time.Time{}
	w.mayLoseSince = map[time.Time][]time.Time{}
	w.known = newKnown()
}

func newKnown() known {
	return known{pace: map[string]*pacing{}, mailKnown: newMailKnown(), listKnown: newListKnown(), toldKnown: newToldKnown(), endKnown: endKnown{starts: map[string]bool{}, statesRights: map[string]bool{}, beatsOut: map[string]bool{}}}
}

func (w *world) failOnce(statement, text string) {
	if !w.told[statement+text] {
		w.told[statement+text] = true
		w.fail(statement, "%s", text)
	}
}

func (w *world) paceOf(key string) *pacing {
	p, ok := w.pace[key]
	if !ok {
		p = &pacing{}
		w.pace[key] = p
	}
	return p
}

func (c call) key() string {
	if c.refuse != nil {
		return c.verb + " " + native.FormatSequence(c.refuse.Seq)
	}
	return c.verb
}

func (p *pacing) waits() bool { return p.open != nil && time.Since(p.open.at) < givenUpAfter }

// mayWaitUntil is when the next call has to go at the latest.
func (p *pacing) mayWaitUntil() time.Time { return latest(p.until, p.mayHold) }

// idleRow counts the calls of one kind in a row whose answers settled nothing. From is when the last one that may go freely was answered, and
// sent is when those of the last ten minutes went out.
type idleRow struct {
	calls int
	from  time.Time
	sent  []time.Time
}

func (r *idleRow) hears(isIdle bool, sent time.Time) {
	if !isIdle {
		*r = idleRow{}
		return
	}
	r.sent = append(slices.DeleteFunc(r.sent, func(at time.Time) bool { return time.Since(at) >= idleSpan }), sent)
	if r.calls++; r.calls == mostIdle {
		r.from = time.Now()
	}
}

// until is when a library that has used up its calls of this minute has to send the next one.
func (r idleRow) until() time.Time {
	if r.calls < mostIdle {
		return time.Time{}
	}
	return r.from.Add(time.Since(r.from).Truncate(time.Minute) + time.Minute)
}

// judgeIdle holds the calls of a kind that settle nothing to 64 and 24 more for each minute begun, from whichever of them a library counts.
func (w *world) judgeIdle(c call, r idleRow) {
	for i, at := range r.sent {
		if n, span := len(r.sent)-i+1, time.Since(at); span < idleSpan && n > mostIdle+idlePerMinute*(1+int(span/time.Minute)) {
			w.fail("waits", "%s goes out as the %dth %s in a row whose answers settle nothing, within %v", c, n, c.verb, span)
			return
		}
	}
}

// idleHold is how long a due call may wait for calls of another kind that settle nothing.
func (w *world) idleHold() time.Duration {
	if w.idleLists.calls >= mostIdle {
		return idleHolds
	}
	return 0
}

// mayKeep lets a library hold the next call for a wait that the service has named in a late answer to an older try (rule 13).
func (p *pacing) mayKeep(now time.Time, wait time.Duration) {
	p.mayHold = latest(p.mayHold, now.Add(aQuarterMore(min(max(wait, time.Second), longestWait))))
}

func (p *pacing) fails(now time.Time) {
	pause := ownPauses[min(max(p.tries, p.goes-1)+p.late, len(ownPauses)-1)]
	p.late, p.unread = 0, false
	least := min(ownPauses[min(p.tries-p.before, len(ownPauses)-1)], ownPauses[max(min(p.least, len(ownPauses)-1), 0)])
	p.open, p.named, p.free, p.repairs = nil, false, false, false
	p.tries++
	p.least++
	p.from, p.until = now.Add(least), now.Add(aQuarterMore(pause))
	switch {
	case p.beats:
		p.from = now
	case p.settled:
		p.from = time.Time{}
	case !p.sent.IsZero():
		p.from = p.sent.Add(least)
	}
	p.keepsHold()
}

// isTryOf says that a receipt is out which says the same as this one.
func (p *pacing) isTryOf(r *native.SessionReceiptRequest) bool {
	if p.open == nil || p.open.receipt == nil {
		return false
	}
	newest := p.open.receipt
	return newest.MailboxID == r.MailboxID && newest.Places[sessionID] == r.Places[sessionID] && len(newest.Gaps) == len(r.Gaps)
}

// settles ends a call by the answer to an older try of it: the next call may go at once, and nothing stands still for this one.
func (p *pacing) settles() {
	if p.settled = true; !p.since.IsZero() {
		p.mayWaitSince, p.since = p.since, time.Time{}
	}
}

// mayStillWait says that a library which goes by the newest try alone may still have no answer to a settled call.
func (p *pacing) mayStillWait() bool {
	return !p.mayWaitSince.IsZero() && (p.open != nil || p.unfit || time.Now().Before(p.until.Add(atOnce)))
}

func (p *pacing) mustWait(now time.Time, wait time.Duration) {
	wait = min(max(wait, time.Second), longestWait)
	isOfMail := p.ofMail
	p.open, p.named, p.ofMail, p.free, p.repairs, p.least, p.goes = nil, true, false, false, false, 0, 0
	p.refused++
	p.from, p.until = now.Add(wait), now.Add(aQuarterMore(wait))
	if p.heldFrom.After(now) && !isOfMail {
		// A longer wait that an answer to another try has named still stands (rule 11).
		p.from, p.until = latest(p.from, p.heldFrom), latest(p.until, p.heldUntil)
	}
	p.heldFrom, p.heldUntil = p.from, p.until
}

// pausesBeats holds the next heartbeat for the wait that a refused one has named, and for no more than 30 seconds (rule 14 of the role list).
func (p *pacing) pausesBeats(now time.Time, wait time.Duration) {
	longest := ownPauses[len(ownPauses)-1]
	p.mustWait(now, min(wait, longest))
	p.until = latest(p.from, now.Add(longest))
	p.heldUntil = p.until
}

// holds keeps the next call for a wait that the service has named for another try, or for a list whose place this call has taken. The longer
// one of two such waits counts (rule 11).
func (p *pacing) holds(now time.Time, wait time.Duration) {
	wait = min(max(wait, time.Second), longestWait)
	p.heldFrom, p.heldUntil, p.ofMail = latest(p.heldFrom, now.Add(wait)), latest(p.heldUntil, now.Add(aQuarterMore(wait))), false
	p.keepsHold()
}

func (p *pacing) keepsHold() {
	if p.heldFrom.After(p.from) {
		p.from, p.until, p.named = p.heldFrom, latest(p.until, p.heldUntil), true
	}
}

// answered ends the pauses of a call. A wait that the service named for another try of it remains (rule 11).
func (p *pacing) answered() {
	from, until, ofMail := p.heldFrom, p.heldUntil, p.ofMail
	if *p = (pacing{mayHold: p.mayHold}); ofMail {
		return
	}
	switch now := time.Now(); {
	case from.After(now):
		p.heldFrom, p.heldUntil = from, until
		p.keepsHold()
	case until.After(now):
		p.until = until
	}
}

func (c call) isEnd() bool {
	return c.heartbeat != nil && c.heartbeat.End != "" || c.list != nil && c.list.End != ""
}

func (p *pacing) goesAnew(now time.Time) bool {
	return p.mayGoAnew && (p.anewUntil.IsZero() || !now.After(p.anewUntil))
}

// isBetweenBeats says that no regular heartbeat is due for a malformed call to go with. One just before it may have taken its place: then
// none goes when it would have been due.
func (w *world) isBetweenBeats(p *pacing, now time.Time) bool {
	return now.Before(w.regular.Add(-regularSlack)) || !p.anewUntil.IsZero() && now.After(w.regular.Add(regularSlack))
}

// isRegular says whether a regular heartbeat is due by now: counted from the last regular one, from the first one of this connection, or
// on from the connection before.
func (w *world) isRegular(now time.Time) bool {
	return w.isStillRegular(now) || slices.ContainsFunc([]time.Time{w.regular, w.regularUp, w.regularBefore}, func(at time.Time) bool {
		return !at.IsZero() && !now.Before(at.Add(-regularSlack))
	})
}

// isStillRegular says that a regular heartbeat is due now although another one went just before it. It may wait for the answer to that one.
func (w *world) isStillRegular(now time.Time) bool {
	return !w.regularStill.IsZero() && !now.Before(w.regularStill) && now.Before(latest(w.regularStill, w.beatOver).Add(regularSlack))
}

func (w *world) judgeCall(c call) {
	defer w.check()
	w.takesEarlierNumber(c)
	now, p := time.Now(), w.paceOf(w.keyOf(c))
	if c.conn != w.conn {
		w.fail("first answer", "%s goes out on connection %d, and %d is the present one", c, c.conn, w.conn)
		return
	}
	if c.rights != w.rights && !w.tellsRights && !(w.ending && c.isEnd() && c.rights == w.connRights) {
		w.fail("rights", "%s states the rights %q, and the session has %q", c, c.rights, w.rights)
	}
	isEnd := c.isEnd()
	if !isEnd && w.ending && (w.endSent || w.goodbye) {
		w.fail("end for good", "%s goes out after the end of the session", c)
	}
	if !isEnd && w.stopping && w.goodbye {
		w.fail("stop", "%s goes out after the end of the presence", c)
	}
	if c.verb == native.SessionCallVerbMail && p.open != nil && p.open.at.Before(w.mayLeaveAt) {
		w.givenUpRead, w.triesOfRead, p.open = p.open.requestID, nil, nil
	}
	if p.mayBeginAnew && !now.Before(p.heldFrom) {
		p.least, p.mayBeginAnew = 0, false
	}
	switch {
	case isEnd:
	case p.waits() && c.verb != callHeartbeat && !p.settled:
		w.fail("one at a time", "%s goes out while %s has no answer", c, p.open)
	case c.verb == callHeartbeat && (!p.named || p.ofMail) && w.isRegular(now), c.verb == callHeartbeat && p.ofMail && (p.tries > 0 || p.open != nil):
	case w.isEarly(c, p) && w.hurriesAtTheEnd(c, p):
	case w.isEarly(c, p):
		w.fail("waits", "%s goes out %s before its time", c, p.from.Sub(now))
	case p.unfit && !p.goesAnew(now) && w.isBetweenBeats(p, now) && !w.replacesOpenList(c) && !(c.list != nil && c.list.Start && w.signInIsAnother()):
		w.fail("waits", "%s goes out again before the next heartbeat, and the service called it malformed", c)
	}
	w.judgesOther(c)
	if c.receipt != nil && p.repairs && w.stepsForward(c) {
		p.least = 0
	}
	p.sent, p.beats, p.last, p.goes, p.mayHold = now, c.verb == callHeartbeat, c.requestID, p.goes+1, time.Time{}
	switch c.verb {
	case callHeartbeat:
		if w.answeredLate != nil {
			p.tries, p.least, w.answeredLate = 0, 0, nil
		}
		w.judgeHeartbeat(c)
	case native.SessionCallVerbList:
		w.judgeList(c)
	case native.SessionCallVerbMail:
		w.judgeRead(c)
	case native.SessionCallVerbReceipt:
		w.judgeReceipt(c)
	case native.SessionCallVerbRefuse:
		w.judgeRefusal(c)
	}
	if p.settled {
		// The answer to the older try has ended that row of pauses.
		p.least = 0
	}
	p.askedBy, p.settled = &c, false
	if p.open, p.free = &c, false; c.verb != callHeartbeat {
		p.unfit, p.mayGoAnew = false, false
	}
	if p.since.IsZero() {
		p.since = now
	}
	within := givenUpAfter
	if c.verb == callHeartbeat {
		within = beatGivenUp
	}
	w.locked(within, func() {
		if p.open == &c {
			p.fails(time.Now())
			w.hearsNothingOfIt(c)
		}
		w.check()
	})
}

// isEarly says that a call goes before its pause or its named wait is over, and brings nothing that may go at once.
func (w *world) isEarly(c call, p *pacing) bool {
	return time.Now().Before(p.from.Add(-clockGrain)) && !p.free && (p.named || !w.stepsForward(c) && !w.namesANewerOne(c))
}

func (w *world) judgeAnswer(c call, a answer, first bool) {
	defer w.check()
	p, now := w.paceOf(w.keyOf(c)), time.Now()
	if w.rights != w.connRights {
		return
	}
	if w.givenUpRead == c.requestID {
		return
	}
	if first && w.newerTry == c.requestID {
		w.newerTry, w.newerUntil = "", time.Time{}
	}
	if c.heartbeat != nil && p.open != nil && p.open.requestID == c.requestID {
		w.beatOver = now
	}
	latest := p.open != nil && p.open.requestID == c.requestID || w.data.Form.HearsLate && p.open == nil && p.last == c.requestID && !p.beats
	if first {
		w.startHeard(c, a)
		w.hearsHowItWent(c, a)
	}
	if c.isEnd() && a.isBadRequest() {
		if first {
			w.hearsUnfitEnd(c)
		}
		return
	}
	if w.ending && (w.endSent || w.goodbye) && !c.isEnd() {
		return
	}
	older := !latest && a.page != nil && w.triesOfRead[c.requestID] && w.data.Form.Tries != NewestTryAlone
	if !first || !latest && !older && !w.tryOfThisList(c) {
		if first && !latest && (c.refuse != nil || c.receipt != nil) && a.refusal != nil && a.refusal.Code == native.SessionCallRefusalOtherMailbox {
			w.mayHearOther(c)
			w.mayRead = true
		}
		if first && c.mail != nil && a.refusal != nil && a.refusal.Code == native.SessionCallRefusalUnavailable {
			p.mayKeep(now, time.Duration(a.refusal.RetryAfterMs)*time.Millisecond)
		}
		if first && a.page != nil && w.data.Form.Tries == FirstPageEndsTheRead {
			w.dropsPage(c, a.page)
		}
		if first && c.receipt != nil && a.places != nil && p.isTryOf(c.receipt) {
			if w.hearsPlace(c, a.places) {
				w.olderAnswered = p.open.requestID
				p.settles()
			}
		}
		if first && a.heartbeat != nil && c.heartbeat.End == "" {
			w.hearsLateBeat(c, a)
		}
		if first && w.replaced[c.requestID] && a.isBadRequest() {
			w.unfitEarlier[c.verb] = true
		}
		if first && w.replaced[c.requestID] && a.refusal != nil && a.refusal.Code == native.SessionCallRefusalUnavailable {
			p.holds(now, time.Duration(a.refusal.RetryAfterMs)*time.Millisecond)
			p.mayBeginAnew = true
		}
		if first && c.list != nil && a.list != nil && !p.named {
			if p.least = 0; p.open != nil {
				p.least = -1
			} else if !p.sent.IsZero() {
				p.from = p.sent.Add(ownPauses[0])
			}
		}
		return
	}
	if latest && p.open == nil {
		p.tries, p.least, p.late = max(p.tries-1, 0), max(p.least-1, 0), 1
	}
	if a.refusal != nil && (a.refusal.Code == native.SessionCallRefusalUnavailable || a.refusal.Code == native.SessionCallRefusalBadRequest) {
		if t, ok := w.tries[c.requestID]; ok {
			t.void = true
			w.tries[c.requestID] = t
		}
	}
	switch {
	case a.unreadable():
		if latest && w.olderAnswered != "" && w.olderAnswered == c.requestID {
			p.answered()
		} else if latest {
			if p.fails(now); c.receipt != nil {
				w.receiptUnread = now
			}
			if c.mail != nil && w.boxAt.After(c.at) {
				p.from, p.tries, p.least = now, 0, 0
			}
			if p.unread = true; a.stays != nil {
				w.offersGaps(c, a.stays)
			}
		}
		return
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalUnavailable:
		if wait := time.Duration(a.refusal.RetryAfterMs) * time.Millisecond; latest {
			p.mustWait(now, wait)
			w.holdsOtherRefusals(c)
		} else {
			p.holds(now, wait)
		}
		return
	case a.heartbeat != nil && a.isBadRequest():
		from := c.at
		if last := w.regular.Add(-beatEvery); !w.regular.IsZero() && last.Before(from) {
			from = last
		}
		p.open, p.tries, p.from, p.until = nil, 0, from.Add(beatEarliest), c.at.Add(beatEvery)
		w.unfit[callHeartbeat] = true
		return
	case a.heartbeat != nil && a.heartbeat.Refusal != nil:
		p.pausesBeats(now, time.Duration(a.heartbeat.Refusal.RetryAfterMs)*time.Millisecond)
		return
	case a.isBadRequest():
		w.hearsUnfit(c, latest)
		return
	case a.refusal != nil && c.verb == native.SessionCallVerbMail && a.refusal.Code == native.SessionCallRefusalNoList:
		lists := w.paceOf(native.SessionCallVerbList)
		if lists.open != nil {
			w.listMayWait = now.Add(aQuarterMore(ownPauses[0]))
		}
		isDue := lists.free && w.untilStored
		if w.mailNoList, w.untilStored, w.noListAt = true, true, now; !w.noList && lists.open == nil && !isDue {
			from, until, waits := lists.from, lists.until, lists.open == nil && !lists.from.IsZero()
			if first := now.Add(ownPauses[0]); !lists.named && until.Equal(w.changedUntil) && first.Before(from) {
				// The pause after changed holds the list no longer than the first pause of its new reason (rule 7).
				from = first
			}
			lists.tries, lists.late, lists.least, lists.sent = p.tries, p.late, 0, time.Time{}
			lists.fails(now)
			lists.tries, lists.least, lists.goes, lists.from = 0, 0, 0, now
			if waits {
				lists.from, lists.named = from, true
				if until.After(lists.until) {
					lists.until = until
				}
			}
		}
		p.fails(now)
		w.hearsOtherList()
		return
	}
	before := *p
	w.triesBefore, w.refusedBefore, w.lateBefore = p.tries, p.refused, p.late
	if older && before.open != nil {
		w.waitsForNewer(before)
	}
	if p.answered(); c.receipt != nil {
		w.leftSince = time.Time{}
	}
	if c.list != nil && before.unfit && w.regular.After(w.listMayWait) {
		w.listMayWait = w.regular
	}
	if !c.isEnd() {
		w.hearsFit(c)
	}
	switch {
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalOtherMailbox:
		if before.settled {
			w.mayHearOther(c)
		} else {
			w.hearsOther(c)
		}
		w.hearsNamed(a.refusal.MailboxID, c.at)
	case a.heartbeat != nil:
		w.hearsHeartbeat(c, a.heartbeat)
	case a.list != nil || a.refusal != nil:
		if t, carried := w.tries[c.requestID]; carried && w.otherLog != "" {
			w.overtaken = &overtaken{call: c, answer: a, carried: t}
			p.tries, p.before = before.tries, before.tries
			switch {
			case latest:
			case before.open != nil:
				if over := before.open.at.Add(givenUpAfter); over.After(p.until) {
					p.until = over
				}
			default:
				p.until = before.until
			}
			return
		}
		w.hearsList(c, a)
	case a.page != nil:
		if w.data.Form.Tries == FirstPageEndsTheRead {
			w.triesOfRead = nil
		}
		w.hearsPage(c, a.page)
		w.endsShort = a.endsShort
	case a.places != nil:
		if !w.hearsPlace(c, a.places) {
			*p = before
			p.fails(now)
			p.repairs, p.since = true, time.Time{}
		}
	case a.refused != nil:
		w.hearsRefused(c)
	}
}

func (w *world) judgeUp() {
	if !w.regular.IsZero() && w.regularBefore.IsZero() {
		w.regularBefore = w.regular
	}
	w.known.conn, w.upAt, w.regular, w.regularUp, w.answeredLate = w.conn, time.Now(), time.Time{}, time.Time{}, nil
	for _, r := range w.others {
		r.once = true
	}
	w.firstPage, w.changesFrom = false, time.Time{}
	w.idleLists = idleRow{}
	w.stands = append(w.stands, span{from: time.Now()})
	if w.owesRights {
		w.stoodUnder = nil
	}
	for key, p := range w.pace {
		p.open, p.unread = nil, false
		if key == native.SessionCallVerbList {
			if w.listMayWait = (time.Time{}); w.changedRow > 1 {
				w.listMayWait = w.changedUntil
			}
		}
		if key == callHeartbeat && !p.ofMail {
			// A heartbeat goes at once on each new connection, also within the wait that a refused one has named (rule 14 of the role list).
			p.named, p.heldFrom, p.heldUntil = false, time.Time{}, time.Time{}
		}
		if !p.named || key == callHeartbeat {
			p.free = true
		}
		if key == callHeartbeat && !p.named {
			// What was wrong with a heartbeat of the connection before holds back no repeat on this one.
			p.from = time.Time{}
		}
		if key != native.SessionCallVerbList || w.changedRow == 0 && w.context == w.rights {
			p.tries, p.least, p.goes = 0, 0, 0
		} else if w.changedRow < 2 {
			p.least = 0
		}
	}
	w.newReading()
	if w.wantsDown && w.wantsUnread && len(w.wants) > 0 {
		w.wants, w.wantsDown = append(w.wants, time.Now()), false
	}
	w.check()
}

func (w *world) judgeDown() {
	clear(w.starts)
	clear(w.statesRights)
	for _, p := range w.pace {
		if p.open != nil {
			w.hearsNothingOfIt(*p.open)
			p.open = nil
			p.refused++
		}
	}
	w.firstPage = false
	if len(w.tries) > 0 && !w.ending {
		last := w.tries[w.newestTry]
		w.cutList, w.cutAt = &last, time.Now()
	}
	waits := w.overtaken
	w.givesUpOpenList()
	if waits != nil && w.saveOut {
		w.givenUp = waits
	}
	w.newReading()
	w.check()
}

func (w *world) judgeRights() {
	w.judgeDown()
	w.cutList = nil
	w.newRights()
	w.check()
}

func (w *world) judgeHalt() {
	maps.Copy(w.putOff, w.laterFrom)
	w.known = newKnown()
	clear(w.owedSince)
	clear(w.owedUntil)
}

func (w *world) judgeStart(env Env) {
	w.known = newKnown()
	w.startsWith(env.Saved)
}

// inOrder goes through a map by its keys, so that one run has one verdict.
func inOrder[V any](m map[string]V) iter.Seq2[string, V] {
	return func(yield func(string, V) bool) {
		for _, key := range slices.Sorted(maps.Keys(m)) {
			if v, ok := m[key]; ok && !yield(key, v) {
				return
			}
		}
	}
}

func (w *world) check() {
	if w.out == nil || w.over {
		clear(w.owedSince)
		clear(w.owedUntil)
		return
	}
	w.watchWishes()
	w.reached = max(w.reached, w.number)
	if n := len(w.stands); n > 0 && !w.up && w.stands[n-1].to.IsZero() {
		w.stands[n-1].to = time.Now()
	}
	w.mayForget()
	w.watchesTheMail()
	w.readiesMark()
	now, owed := time.Now(), map[string]bool{}
	debts := slices.Concat(w.owesMail(), w.owesList(), w.owesWords(), w.owesEnd())
	slices.SortStableFunc(debts, func(a, b debt) int { return cmp.Compare(a.key, b.key) })
	for _, d := range debts {
		owed[d.key] = true
		since, ok := w.owedSince[d.key]
		if !ok || since.After(now) {
			since = now
		}
		since = latest(since, d.from)
		w.owedSince[d.key] = since
		until := since.Add(d.within)
		if now.After(until) {
			w.failOnce(d.statement, d.text)
			continue
		}
		if !w.owedUntil[d.key].Equal(until) {
			w.owedUntil[d.key] = until
			w.locked(time.Until(until)+time.Millisecond, w.check)
		}
	}
	for key := range maps.Clone(w.owedSince) {
		if !owed[key] {
			delete(w.owedSince, key)
			delete(w.owedUntil, key)
		}
	}
}
