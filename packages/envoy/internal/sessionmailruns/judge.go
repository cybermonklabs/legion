package sessionmailruns

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	atOnce       = time.Second
	offFor       = 5 * time.Second
	givenUpAfter = 5 * time.Second
	longestWait  = 24 * time.Hour
	mostOpen     = 16
	silentAfter  = 2 * time.Minute
	beatEvery    = 90 * time.Second
	clockGrain   = time.Millisecond
	beatAgain    = 40 * time.Second
	beatEarliest = time.Minute
)

var ownPauses = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

func aQuarterMore(d time.Duration) time.Duration { return min(d+d/4, longestWait) }

type judge struct {
	owedSince   map[string]time.Time
	owedUntil   map[string]time.Time
	told        map[string]bool
	triesBefore int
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
	open                *call
	tries, before       int
	from, until         time.Time
	heldFrom, heldUntil time.Time
	named, free         bool
	repairs             bool
	unfit               bool
	since               time.Time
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
	return known{pace: map[string]*pacing{}, mailKnown: newMailKnown(), listKnown: newListKnown(), toldKnown: newToldKnown(), endKnown: endKnown{starts: map[string]bool{}}}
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

func (p *pacing) fails(now time.Time) {
	least, pause := ownPauses[min(p.tries-p.before, len(ownPauses)-1)], ownPauses[min(p.tries, len(ownPauses)-1)]
	p.open, p.named, p.free, p.repairs = nil, false, false, false
	p.tries++
	p.from, p.until = now.Add(least), now.Add(aQuarterMore(pause))
	p.keepsHold()
}

func (p *pacing) mustWait(now time.Time, wait time.Duration) {
	wait = min(max(wait, time.Second), longestWait)
	p.open, p.named, p.free, p.repairs = nil, true, false, false
	p.from, p.until = now.Add(wait), now.Add(aQuarterMore(wait))
}

func (p *pacing) holds(now time.Time, wait time.Duration) {
	wait = min(max(wait, time.Second), longestWait)
	p.heldFrom, p.heldUntil = now.Add(wait), now.Add(aQuarterMore(wait))
	p.keepsHold()
}

func (p *pacing) keepsHold() {
	if p.heldFrom.After(p.from) {
		p.from, p.until, p.named = p.heldFrom, latest(p.until, p.heldUntil), true
	}
}

func (p *pacing) answered() {
	*p = pacing{}
}

func (c call) isEnd() bool {
	return c.heartbeat != nil && c.heartbeat.End != "" || c.list != nil && c.list.End != ""
}

func (w *world) judgeCall(c call) {
	defer w.check()
	now, p := time.Now(), w.paceOf(c.key())
	if c.conn != w.conn {
		w.fail("first answer", "%s goes out on connection %d, and %d is the present one", c, c.conn, w.conn)
		return
	}
	if c.rights != w.rights {
		w.fail("rights", "%s states the rights %q, and the session has %q", c, c.rights, w.rights)
	}
	isEnd := c.isEnd()
	if !isEnd && w.ending && (w.endSent || w.goodbye) {
		w.fail("end for good", "%s goes out after the end of the session", c)
	}
	if !isEnd && w.stopping && w.goodbye {
		w.fail("stop", "%s goes out after the end of the presence", c)
	}
	switch {
	case isEnd:
	case p.waits() && c.verb != callHeartbeat:
		w.fail("one at a time", "%s goes out while %s has no answer", c, p.open)
	case now.Before(p.from.Add(-clockGrain)) && !p.free && (p.named || !w.stepsForward(c)):
		w.fail("waits", "%s goes out %s before its time", c, p.from.Sub(now))
	case p.unfit && !w.replacesOpenList(c):
		w.fail("waits", "%s goes out again before the next heartbeat, and the service called it malformed", c)
	}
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
	p.open, p.free = &c, false
	if p.since.IsZero() {
		p.since = now
	}
	w.locked(givenUpAfter, func() {
		if p.open == &c {
			p.fails(time.Now())
		}
		w.check()
	})
}

func (w *world) judgeAnswer(c call, a answer, first bool) {
	defer w.check()
	p, now := w.paceOf(c.key()), time.Now()
	if w.rights != w.connRights {
		return
	}
	latest := p.open != nil && p.open.requestID == c.requestID
	if first {
		w.startHeard(c, a)
	}
	if w.ending && (w.endSent || w.goodbye) && !c.isEnd() {
		return
	}
	if !first || !latest && !w.tryOfThisList(c) {
		return
	}
	switch {
	case a.unreadable():
		if latest {
			p.fails(now)
		}
		return
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalUnavailable:
		if wait := time.Duration(a.refusal.RetryAfterMs) * time.Millisecond; latest {
			p.mustWait(now, wait)
		} else {
			p.holds(now, wait)
		}
		return
	case a.heartbeat != nil && a.heartbeat.Refusal != nil && a.heartbeat.Refusal.Code != native.HeartbeatRefusalUnavailable:
		p.open, p.unfit = nil, c.isEnd()
		w.unfit[callHeartbeat] = true
		return
	case a.heartbeat != nil && a.heartbeat.Refusal != nil:
		p.mustWait(now, time.Duration(a.heartbeat.Refusal.RetryAfterMs)*time.Millisecond)
		return
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalBadRequest:
		w.hearsUnfit(c)
		return
	case a.refusal != nil && c.verb == native.SessionCallVerbMail && a.refusal.Code == native.SessionCallRefusalNoList:
		lists := w.paceOf(native.SessionCallVerbList)
		from, until, waits := lists.from, lists.until, lists.open == nil && !lists.from.IsZero()
		lists.tries = p.tries
		lists.fails(now)
		if waits {
			lists.from, lists.named = from, true
			if until.After(lists.until) {
				lists.until = until
			}
		}
		p.fails(now)
		w.hearsOtherList()
		return
	}
	before := *p
	w.triesBefore = p.tries
	p.answered()
	w.hearsFit(c)
	switch {
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalOtherMailbox:
		w.hearsMailbox(a.refusal.MailboxID, c.at)
	case a.heartbeat != nil:
		w.hearsHeartbeat(c, a.heartbeat)
	case a.list != nil || a.refusal != nil:
		if t, carried := w.tries[c.requestID]; carried && w.otherLog != "" {
			w.overtaken = &overtaken{call: c, answer: a, carried: t}
			*p = pacing{tries: before.tries, before: before.tries}
			switch {
			case latest:
			case before.open != nil:
				p.until = before.open.at.Add(givenUpAfter)
			default:
				p.until = before.until
			}
			return
		}
		w.hearsList(c, a)
	case a.page != nil:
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
	w.known.conn, w.upAt = w.conn, time.Now()
	w.firstPage = false
	for key, p := range w.pace {
		p.open = nil
		if !p.named || key == callHeartbeat {
			p.free = true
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
	w.givesUpOpenList()
	w.newReading()
	w.check()
}

func (w *world) judgeRights() {
	w.judgeDown()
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

func (w *world) check() {
	if w.out == nil || w.over {
		clear(w.owedSince)
		clear(w.owedUntil)
		return
	}
	w.watchWishes()
	now, owed := time.Now(), map[string]bool{}
	for _, d := range slices.Concat(w.owesMail(), w.owesList(), w.owesWords(), w.owesEnd()) {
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
