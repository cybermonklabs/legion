package nativeclient

import (
	"slices"
	"time"
)

type lostCheck struct {
	me       lostHolder
	previous string
	now      time.Time
	order    int

	word                      int
	isOpen, isForce, isDenied bool
	isTold                    bool
	isWanted                  bool
	isStandIn                 bool
	isServed                  bool
	last                      string

	top, over  uint64
	who, named lostWho
	holder     lostHolder
	keeps      bool
	asked      int
	settled    time.Time
	askedAt    time.Time
	learned    int
	at         time.Time
	stateAsked int
	read       int
	heldAt     int
	backAt     int
	twinAt     int
	since      time.Time
	sinceOrder int
	isUnheard  bool
	found      uint64
	isBlind    bool
	findsFrom  int
	sawNobody  bool
	under      uint64

	calls                            []*lostCall
	rights                           int
	claimTill, readTill, releaseTill time.Time
	releaseWaits                     uint64
	restored                         uint64
	restoredAt                       int
	isOnline                         bool
	isEnding                         bool
	idle                             time.Time

	wrong    []string
	isUntold bool
}

type lostWho int

const (
	lostUnknown lostWho = iota
	lostNobody
	lostMe
	lostTwin
	lostOther
)

type lostHolder struct{ session, process string }

type lostCall struct {
	verb   string
	isHard bool
	epoch  uint64
	names  string
	isSlow bool

	at          time.Time
	rights      int
	order, word int
	knewTop     uint64
	knewHolder  lostHolder
	answered    bool
	waits       bool
	toldAt      int
	isByLast    bool
	isOvertaken bool
	isKept      bool
}

type lostAnswer struct {
	result             string
	epoch              uint64
	holder             lostHolder
	isLive, handedBack bool
	wait               time.Duration
}

const (
	lostPlace = 5 * time.Second
	lostAgain = 40 * time.Second
	lostSlack = 200 * time.Millisecond
	lostIdle  = 2 * time.Minute

	lostAtOnce = "the host's wish ends with lost, and by what is known the role can still be won"
	lostLater  = "the host's wish has ended, and by what is known the role could still be won"
	lostUntold = "the host's wish is open, another process of the session has the role, and the host has last heard lost"
)

func newLostCheck(me lostHolder, previous string, now time.Time, isNamed bool) *lostCheck {
	l := &lostCheck{me: me, previous: previous, isOnline: true}
	l.says(now, isNamed, false)
	return l
}

func (l *lostCheck) tick(now time.Time) {
	l.passes(now)
	l.order++
}

func (l *lostCheck) says(now time.Time, claims, byForce bool) {
	l.tick(now)
	l.word, l.isWanted, l.isOpen, l.isForce, l.isDenied, l.isTold = l.order, claims, claims, byForce, false, false
	l.found, l.isBlind, l.isServed, l.isStandIn, l.isUntold, l.sawNobody, l.findsFrom, l.heldAt, l.backAt, l.twinAt = 0, false, false, false, false, false, l.order, 0, 0, 0
	if !claims || l.last == "lost" || l.last == "pending" {
		l.last = ""
	}
	l.moves()
}

func (l *lostCheck) moves() { l.idle = l.now }

func (l *lostCheck) goes(now time.Time, c *lostCall) *lostCall {
	l.tick(now)
	c.at, c.rights, c.order, c.word, c.knewTop, c.knewHolder = now, l.rights, l.order, l.word, l.top, l.holder
	l.calls = append(l.calls[max(0, len(l.calls)-400):], c)
	if c.verb == "claim" {
		l.isOpen = l.isOpen || l.isWanted && l.last == "lost"
		l.moves()
	}
	return c
}

func (l *lostCheck) isUnsent(now time.Time) {
	l.tick(now)
	l.moves()
}

func (l *lostCheck) links(now time.Time, isOnline bool) {
	l.tick(now)
	l.isOnline = isOnline
	l.moves()
}

func (l *lostCheck) changesRights(now time.Time) {
	l.tick(now)
	l.isDenied = false
	l.rights++
	l.moves()
}

func (l *lostCheck) ends(now time.Time) {
	l.tick(now)
	l.isEnding = true
}

func (l *lostCheck) lastClaim() *lostCall {
	for _, c := range slices.Backward(l.calls) {
		if c.verb == "claim" && c.word == l.word {
			return c
		}
	}
	return nil
}

func (l *lostCheck) learns(c *lostCall, who lostWho, holder lostHolder, keeps bool) {
	l.under, l.at = 0, l.now
	if who != l.who || holder != l.holder || keeps != l.keeps {
		l.moves()
	}
	l.who, l.holder, l.keeps, l.asked, l.learned, l.stateAsked, l.isUnheard = who, holder, keeps, c.order, l.order, c.order, false
	l.askedAt = c.at
}

func (l *lostCheck) names(a lostAnswer) lostWho {
	switch {
	case a.holder == lostHolder{}:
		return lostNobody
	case a.holder == l.me:
		return lostMe
	case a.holder.session == l.me.session:
		return lostTwin
	}
	return lostOther
}

func (l *lostCheck) loses(epoch uint64, who lostWho) {
	if l.over = max(l.over, epoch); epoch != l.under || l.who != lostMe {
		return
	}
	l.who, l.holder, l.keeps, l.since, l.sinceOrder, l.isUnheard = who, lostHolder{}, false, l.now, l.order, who == lostUnknown
}

func (l *lostCheck) answered(now time.Time, c *lostCall, a lostAnswer) {
	l.tick(now)
	isLast := c == l.lastClaim()
	if a.result == "wait" {
		till := now.Add(min(a.wait+a.wait/4, 24*time.Hour))
		switch c.verb {
		case "claim":
			l.claimTill, c.waits, c.toldAt = lostMax(l.claimTill, till), true, l.order
		case "read":
			l.readTill = lostMax(l.readTill, till)
		case "release":
			l.releaseTill, l.releaseWaits, c.waits = lostMax(l.releaseTill, till), c.epoch, true
		}
		l.weighs()
		return
	}
	switch c.answered = true; {
	case c.verb == "claim", c.verb == "release":
		l.moves()
	case c.verb == "read":
		l.settled = lostMax(l.settled, c.at)
		if who := l.names(a); a.result != "not_allowed" && who != l.named {
			l.named = who
			l.moves()
		}
	}
	switch {
	case a.result == "not_allowed" && c.rights != l.rights:
	case a.result == "not_allowed":
		l.isDenied, l.isStandIn, l.isForce, l.who, l.holder, l.keeps, l.isUnheard = true, true, false, lostUnknown, lostHolder{}, false, false
	case c.verb == "claim" && a.result == "held":
		if l.isServed = l.isServed || c.word == l.word; c.word == l.word {
			l.heldAt = l.order
		}
		if a.epoch > l.top || a.epoch == l.top && a.epoch > l.over {
			l.top = a.epoch
			l.learns(c, lostMe, l.me, false)
			l.under = a.epoch
			if c.word == l.word {
				l.isOpen = false
			}
		} else if c.word == l.word && l.who == lostMe {
			l.isOpen = false
		} else if c.word == l.word && c.knewTop >= a.epoch {
			l.found, l.isBlind, l.findsFrom = 0, false, l.order
		}
		l.previous = ""
	case c.verb == "claim" && a.result == "refused":
		l.isRefused(c, a, isLast)
	case c.isSlow && l.names(a) != lostMe:
	case c.verb == "read" && (a.result == "lease" || a.result == "no_lease"):
		l.looked(c, a)
	case a.result == "superseded" && c.epoch != 0:
		l.loses(c.epoch, lostUnknown)
	case a.result == "claim_again" && c.epoch != 0, c.verb == "release" && a.result == "done":
		if l.loses(c.epoch, lostNobody); a.result == "done" && c.epoch == l.restored && c.order > l.restoredAt && c.knewTop == l.top {
			l.learns(c, lostNobody, lostHolder{}, false)
			l.learned = c.order
		}
	}
	l.weighs()
}

func (l *lostCheck) isRefused(c *lostCall, a lostAnswer, isLast bool) {
	who := l.names(a)
	switch {
	case who == lostMe:
	case a.handedBack:
		l.backAt = l.order
	case who == lostTwin:
		l.twinAt = l.order
	}
	if who == lostMe || !isLast {
		return
	}
	if c.knewHolder == l.me {
		l.over = max(l.over, c.knewTop)
	}
	keeps := l.isKept(who, a)
	switch {
	case who == lostNobody:
		who, keeps = lostOther, !c.isHard
	case who == lostOther && !c.isHard:
		isFirst := l.isPrevious(a.holder) && c.names != a.holder.session && !slices.ContainsFunc(l.calls, func(o *lostCall) bool { return o.isByLast && o.order < c.order && o.word == c.word })
		c.isByLast = l.isPrevious(a.holder)
		keeps = !(a.handedBack && a.isLive) && !isFirst
	}
	c.isKept = keeps
	switch c.isOvertaken = c.knewTop != l.top; {
	case c.knewTop == l.top && (a.holder == lostHolder{} || a.holder != c.knewHolder || c.order > l.asked && !(l.who == lostNobody && l.learned > c.order)):
		l.learns(c, who, a.holder, keeps)
	case c.knewTop == l.top:
	case a.holder == l.holder && c.order > l.stateAsked:
		l.keeps, l.stateAsked = keeps, c.order
	}
}

func (l *lostCheck) isPrevious(h lostHolder) bool {
	return l.previous != "" && h.session == l.previous && h.process == l.me.process
}

func (l *lostCheck) isKept(who lostWho, a lostAnswer) bool {
	return who == lostOther && a.isLive && !a.handedBack && !l.isPrevious(a.holder)
}

func (l *lostCheck) looked(c *lostCall, a lostAnswer) {
	l.read = max(l.read, c.order)
	who := l.names(a)
	if who == lostMe && a.handedBack {
		who, a.holder = lostNobody, lostHolder{}
	}
	if c.order > l.findsFrom && l.found == 0 && !l.isBlind {
		l.found, l.isBlind = a.epoch, a.epoch == 0
		l.moves()
	}
	l.sawNobody = l.sawNobody || c.word == l.word && a.epoch == 0
	keeps := l.isKept(who, a)
	isOver := who == lostMe && (a.epoch <= l.over || a.epoch < l.top)
	switch {
	case a.epoch > l.top:
		l.top = a.epoch
		l.learns(c, who, a.holder, keeps)
	case isOver:
		l.restored, l.restoredAt = a.epoch, l.order
		l.found, l.isBlind, l.findsFrom = 0, false, l.order
		return
	case a.epoch == l.top && a.epoch != 0:
		isFreed := l.who == lostNobody && who != lostNobody
		if c.order < l.asked && !(who == lostNobody && l.under == a.epoch) || isFreed && c.order < l.learned {
			return
		}
		l.learns(c, who, a.holder, keeps)
	case c.knewTop != l.top || c.order < l.asked || l.isUnheard && c.order < l.sinceOrder:
		return
	default:
		l.learns(c, who, a.holder, keeps)
	}
	if l.under = a.epoch; who == lostMe && c.word == l.word && !l.hasReleaseOut(a.epoch) {
		l.isOpen = false
	}
}

func (l *lostCheck) hasReleaseOut(epoch uint64) bool {
	done := 0
	for _, c := range l.calls {
		if c.verb == "release" && c.epoch == epoch && c.answered {
			done = max(done, c.order)
		}
	}
	return slices.ContainsFunc(l.calls, func(c *lostCall) bool {
		return c.verb == "release" && c.epoch == epoch && !c.answered && !c.waits && c.order > done
	})
}

func (l *lostCheck) mayEnd() bool {
	claim := l.lastClaim()
	isAnswered := claim != nil && claim.answered || l.isServed
	isPassed := claim != nil && claim.isHard && claim.epoch == 0 && l.read > claim.order
	if l.isTooEarly() || l.isBack() {
		return false
	}
	switch {
	case l.who == lostUnknown:
		return (claim == nil || isAnswered && (claim == nil || !claim.isOvertaken) || isPassed) && l.isUnheard && !l.now.Before(l.since.Add(lostPlace-lostSlack))
	case l.who != lostOther || !l.keeps:
		return false
	case isAnswered || isPassed:
		return true
	case l.asked < l.word:
		return false
	case claim == nil && l.isForce && l.found != 0:
		return l.top > l.found || l.sawNobody
	case claim != nil && claim.isHard && claim.epoch != 0:
		return l.top > claim.epoch
	}
	return claim == nil || !l.isClaimOut(l.deciding()) && (claim.waits || !l.now.After(l.claimTill))
}

func (l *lostCheck) isTooEarly() bool {
	claim := l.lastClaim()
	isAnswer := claim != nil && claim.isKept && !claim.isOvertaken && !l.isClaimOut(claim.at, claim.order)
	return l.heldAt == 0 && l.isClaimOut(l.deciding()) && !isAnswer
}

func (l *lostCheck) isBack() bool {
	hasAskedAgain := slices.ContainsFunc(l.calls, func(c *lostCall) bool {
		return c.verb == "read" && c.order > l.twinAt && !l.now.Before(c.at.Add(lostPlace-lostSlack))
	})
	return l.asked < l.backAt || l.asked < l.twinAt && !hasAskedAgain
}

func (l *lostCheck) deciding() (at time.Time, order int) {
	if l.who == lostOther && l.keeps {
		return l.askedAt, l.asked
	}
	return l.settled, l.read
}

func (l *lostCheck) isClaimOut(at time.Time, order int) bool {
	return slices.ContainsFunc(l.calls, func(c *lostCall) bool {
		return c.verb == "claim" && !c.answered && at.Before(c.at.Add(lostPlace)) && (!c.waits || order < c.toldAt)
	})
}

func lostMax(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (l *lostCheck) weighs() {
	if l.isOpen && l.isTold && l.mayEnd() {
		l.isOpen = false
	}
}

func (l *lostCheck) hears(now time.Time, word string) {
	l.tick(now)
	last := l.last
	switch word {
	case "held", "pending", "not_allowed":
		l.last = word
	case "lost":
		l.last, l.isTold = word, true
		l.isOpen = l.isOpen && !l.isStandIn
		if l.isOpen && !l.isEnding && (last == "pending" && !l.mayEnd() || last == "" && l.isTooEarly()) {
			l.isOpen, l.wrong = false, append(l.wrong, lostAtOnce)
			return
		}
		l.moves()
		l.weighs()
	}
}

func (l *lostCheck) heldBack() (till time.Time) {
	forGood := l.now.Add(time.Hour)
	if l.isForce && l.found == 0 && (!l.isBlind || l.lacksRead()) {
		return forGood
	}
	if till = l.claimTill; l.isForce || l.who == lostUnknown {
		till = lostMax(till, l.readTill)
	}
	if l.releaseWaits >= l.top || l.releaseWaits == l.restored {
		till = lostMax(till, l.releaseTill)
	}
	for _, c := range l.calls {
		if c.verb != "release" || c.answered || c.waits || !l.hasReleaseOut(c.epoch) {
			continue
		}
		if c.epoch >= l.top {
			return forGood
		}
		till = lostMax(till, c.at.Add(lostAgain))
	}
	return till
}

func (l *lostCheck) passes(now time.Time) {
	l.now = now
	if l.weighs(); !l.isOpen || !l.isTold || l.isEnding || l.isDenied || !l.isOnline || l.who == lostMe {
		return
	}
	if l.who == lostTwin && !l.isForce && l.asked > l.word && l.last == "lost" && !l.isUntold && now.After(l.at.Add(lostSlack)) {
		l.isUntold, l.wrong = true, append(l.wrong, lostUntold)
	}
	switch till := l.heldBack(); {
	case till.After(now.Add(lostIdle)) && !till.Equal(l.claimTill):
		l.moves()
	case now.After(l.idle.Add(lostIdle)) && now.After(till.Add(lostIdle)):
		l.isOpen, l.wrong = false, append(l.wrong, lostLater)
	}
}

func (l *lostCheck) lacksRead() bool {
	return slices.ContainsFunc(l.calls, func(c *lostCall) bool {
		return c.verb == "read" && !c.answered && c.order > l.read && l.now.Sub(c.at) > lostSlack
	})
}
