package sessionmailruns

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	atOnce       = time.Second
	offFor       = 5 * time.Second
	givenUpAfter = 5 * time.Second
	listGivenUp  = 10 * time.Second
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

var (
	ownPauses     = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
	unheardPauses = []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second}
)

func aQuarterMore(d time.Duration) time.Duration { return min(d+d/4, longestWait) }

type judge struct {
	owedSince   map[string]time.Time
	owedUntil   map[string]time.Time
	told        map[string]bool
	triesBefore int
	lateBefore  int
	openLosses  map[string]time.Time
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
	since               time.Time
	sent                time.Time
	least               int
	beats               bool
	last                string
	goes                int
	// late is 1 while an answer is taken in that came after its try was given up: a library may count that try or not.
	late int
	// unread says that the last answer could not be read, and mayHold is until when a library may keep a wait that the service has named in a
	// late answer to an older try.
	unread  bool
	mayHold time.Time
	// replaced is when the named wait of a list is over that a sign-in may replace, and own is the pause that the call had before that wait.
	replaced time.Time
	own      ownPause
}

type ownPause struct {
	from, until time.Time
	named       bool
}

type debt struct {
	key, statement, text string
	from                 time.Time
	within               time.Duration
}

func (w *world) newJudge() {
	w.owedSince, w.owedUntil, w.told = map[string]time.Time{}, map[string]time.Time{}, map[string]bool{}
	w.known = newKnown()
}

func newKnown() known {
	return known{pace: map[string]*pacing{}, mailKnown: newMailKnown(), listKnown: newListKnown(), toldKnown: newToldKnown(), endKnown: endKnown{starts: map[string]bool{}, beatsOut: map[string]bool{}}}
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

func (p *pacing) waits() bool { return p.open != nil && time.Since(p.open.at) < p.open.givenUpAfter() }

func (c call) givenUpAfter() time.Duration {
	switch {
	case c.verb == callHeartbeat:
		return beatGivenUp
	case c.list != nil && !c.isEnd():
		return listGivenUp
	}
	return givenUpAfter
}

// mayWaitUntil is when the next call has to go at the latest.
func (p *pacing) mayWaitUntil() time.Time { return latest(p.until, p.mayHold) }

// mayKeep lets a library hold the next call for a wait that the service has named in a late answer to an older try (rule 13).
func (p *pacing) mayKeep(now time.Time, wait time.Duration) {
	p.mayHold = latest(p.mayHold, now.Add(aQuarterMore(min(max(wait, time.Second), longestWait))))
}

func (p *pacing) fails(now time.Time) { p.failsBetween(now, ownPauses, ownPauses) }

func (p *pacing) failsUseless(now time.Time, c call) {
	if c.list != nil && !c.isEnd() {
		p.failsBetween(now, ownPauses, unheardPauses)
		return
	}
	p.fails(now)
}

func (p *pacing) failsBetween(now time.Time, shortest, longest []time.Duration) {
	pause := longest[min(max(p.tries, p.goes-1)+p.late, len(longest)-1)]
	p.late, p.unread = 0, false
	least := min(shortest[max(min(p.tries-p.before, len(shortest)-1), 0)], shortest[max(min(p.least, len(shortest)-1), 0)])
	p.open, p.named, p.free, p.repairs = nil, false, false, false
	p.tries++
	p.least++
	p.from, p.until = now.Add(least), now.Add(aQuarterMore(pause))
	switch {
	case p.beats:
		p.from = now
	case !p.sent.IsZero():
		p.from = p.sent.Add(least)
	}
	p.keepsHold()
}

func (p *pacing) mustWait(now time.Time, wait time.Duration) {
	wait = min(max(wait, time.Second), longestWait)
	p.open, p.named, p.ofMail, p.free, p.repairs, p.least, p.goes = nil, true, false, false, false, 0, 0
	p.from, p.until = now.Add(wait), now.Add(aQuarterMore(wait))
	p.heldFrom, p.heldUntil = p.from, p.until
}

func (p *pacing) holds(now time.Time, wait time.Duration) {
	wait = min(max(wait, time.Second), longestWait)
	p.heldFrom, p.heldUntil, p.ofMail = now.Add(wait), now.Add(aQuarterMore(wait)), false
	p.keepsHold()
}

func (p *pacing) keepsHold() {
	if p.heldFrom.After(p.from) {
		if !p.waitsForReplaced() {
			p.own = ownPause{p.from, p.until, p.named}
		}
		p.from, p.until, p.named = p.heldFrom, latest(p.until, p.heldUntil), true
	}
}

func (p *pacing) waitsForReplaced() bool { return !p.replaced.IsZero() && p.from.Equal(p.replaced) }

// mayBeReplaced notes that the named wait belongs to a list whose place an owed sign-in takes. The longer one of two such waits counts.
func (p *pacing) mayBeReplaced() { p.replaced = latest(p.replaced, p.heldFrom) }

// goesForReplaced drops the named wait of a list for the sign-in that takes its place (rule 13).
func (p *pacing) goesForReplaced() {
	if p.waitsForReplaced() {
		p.from, p.until, p.named, p.heldFrom, p.heldUntil = p.own.from, p.own.until, p.own.named, time.Time{}, time.Time{}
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

// isRegular says whether a regular heartbeat is due by now: counted from the last regular one, from the first one of this connection, or
// on from the connection before.
func (w *world) isRegular(now time.Time) bool {
	if !w.regularStill.IsZero() && !now.Before(w.regularStill) && now.Before(w.regularStill.Add(regularSlack)) {
		return true
	}
	return slices.ContainsFunc([]time.Time{w.regular, w.regularUp, w.regularBefore}, func(at time.Time) bool {
		return !at.IsZero() && !now.Before(at.Add(-regularSlack))
	})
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
	if c.verb == native.SessionCallVerbMail && w.afterRecovery && p.open != nil && p.open.at.Before(w.signedAt) {
		w.givenUpRead, w.triesOfRead, p.open = p.open.requestID, nil, nil
	}
	if c.list != nil && c.list.Start {
		p.goesForReplaced()
	}
	switch {
	case isEnd:
	case p.waits() && c.verb != callHeartbeat:
		w.fail("one at a time", "%s goes out while %s has no answer", c, p.open)
	case c.verb == callHeartbeat && (!p.named || p.ofMail) && w.isRegular(now), c.verb == callHeartbeat && p.ofMail && (p.tries > 0 || p.open != nil):
	case w.isEarly(c, p) && w.hurriesAtTheEnd(c, p):
	case w.isEarly(c, p):
		w.fail("waits", "%s goes out %s before its time", c, p.from.Sub(now))
	case p.unfit && !p.mayGoAnew && time.Now().Before(w.regular.Add(-regularSlack)) && !w.replacesOpenList(c):
		w.fail("waits", "%s goes out again before the next heartbeat, and the service called it malformed", c)
	}
	w.judgesOther(c)
	if c.receipt != nil && p.repairs && w.stepsForward(c) {
		p.least = 0
	}
	p.sent, p.beats, p.last, p.goes, p.mayHold = now, c.verb == callHeartbeat, c.requestID, p.goes+1, time.Time{}
	switch c.verb {
	case callHeartbeat:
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
	if p.open, p.free = &c, false; c.verb != callHeartbeat {
		p.unfit, p.mayGoAnew = false, false
	}
	if p.since.IsZero() {
		p.since = now
	}
	pauses := ownPauses
	if c.list != nil && !isEnd {
		pauses = unheardPauses
	}
	w.locked(c.givenUpAfter(), func() {
		if p.open == &c {
			p.failsBetween(time.Now(), pauses, pauses)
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
	latest := p.open != nil && p.open.requestID == c.requestID || w.data.Form.HearsLate && p.open == nil && p.last == c.requestID && !p.beats
	if first {
		w.startHeard(c, a)
		w.hearsHowItWent(c, a)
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
		if first && c.receipt != nil && a.places != nil && p.open != nil && p.open.receipt != nil && p.open.receipt.MailboxID == c.receipt.MailboxID && p.open.receipt.Places[sessionID] == c.receipt.Places[sessionID] && len(p.open.receipt.Gaps) == len(c.receipt.Gaps) {
			if w.hearsPlace(c, a.places) {
				w.olderAnswered = p.open.requestID
			}
		}
		if first && a.heartbeat != nil && a.heartbeat.Mail != nil && a.heartbeat.Mail.MailboxID == w.box && a.heartbeat.Mail.Newest[sessionID] > w.number {
			w.mayRead, w.mayReach = true, max(w.mayReach, a.heartbeat.Mail.Newest[sessionID])
		}
		if first && a.heartbeat != nil && a.heartbeat.Mail != nil && a.heartbeat.Mail.MailboxID != "" && a.heartbeat.Mail.MailboxID != w.box {
			w.hearsOldBeat(a.heartbeat.Mail)
		}
		if first && a.heartbeat != nil && c.heartbeat.End == "" {
			w.mayConfirm(c, a.heartbeat.Mail)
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
			p.failsUseless(now, c)
			p.unread = true
		}
		return
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalUnavailable:
		if wait := time.Duration(a.refusal.RetryAfterMs) * time.Millisecond; latest {
			p.mustWait(now, wait)
			w.holdsOtherRefusals(c)
		} else if p.holds(now, wait); c.list != nil && !c.list.Start && (w.owesStart || w.otherLog != "") {
			p.mayBeReplaced()
		}
		return
	case a.heartbeat != nil && a.heartbeat.Refusal != nil && a.heartbeat.Refusal.Code != native.HeartbeatRefusalUnavailable:
		p.open, p.unfit = nil, c.isEnd()
		if !p.unfit {
			from := c.at
			if last := w.regular.Add(-beatEvery); !w.regular.IsZero() && last.Before(from) {
				from = last
			}
			p.tries, p.from, p.until = 0, from.Add(beatEarliest), c.at.Add(beatEvery)
		}
		w.unfit[callHeartbeat] = true
		return
	case a.heartbeat != nil && a.heartbeat.Refusal != nil:
		p.mustWait(now, time.Duration(a.heartbeat.Refusal.RetryAfterMs)*time.Millisecond)
		return
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalBadRequest:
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
			lists.tries, lists.before, lists.late, lists.least, lists.sent = p.tries, 0, p.late, 0, time.Time{}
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
	w.triesBefore, w.lateBefore = p.tries, p.late
	if older && before.open != nil {
		w.waitsForNewer(before)
	}
	p.answered()
	if c.list != nil && before.unfit && w.regular.After(w.listMayWait) {
		w.listMayWait = w.regular
	}
	w.hearsFit(c)
	switch {
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalOtherMailbox:
		w.hearsOther(c)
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
				if over := before.open.at.Add(before.open.givenUpAfter()); over.After(p.until) {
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
	w.known.conn, w.upAt, w.regular, w.regularUp = w.conn, time.Now(), time.Time{}, time.Time{}
	for _, r := range w.others {
		r.once = true
	}
	w.firstPage, w.changesFrom = false, time.Time{}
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
		if !p.named || key == callHeartbeat {
			p.free = true
		}
		if key != native.SessionCallVerbList || w.changedRow == 0 && w.context == w.rights {
			p.tries, p.before, p.least, p.goes = 0, 0, 0, 0
		} else if w.changedRow < 2 {
			p.least = 0
		}
	}
	w.newReading()
	w.check()
}

func (w *world) judgeDown() {
	clear(w.starts)
	for _, p := range w.pace {
		p.open = nil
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
	w.takesNoPage()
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
