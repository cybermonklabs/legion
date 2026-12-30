package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (l *lease) begins(now time.Time) leaseStance {
	l.orders++
	stood := l.mail()
	l.decides(now)
	return stood
}

func (l *lease) claim(byForce bool, now time.Time) leaseOut {
	stood := l.begins(now)
	kind := leaseClaims
	if byForce {
		kind = leaseForces
	}
	l.word = leaseWord{moment: l.now(now), number: l.word.number + 1, kind: kind}
	l.barred = leaseBarred{}
	return l.concludes(stood, now)
}

func (l *lease) letsGo(back bool, now time.Time) leaseOut {
	stood := l.begins(now)
	kind := leaseReleases
	if back {
		kind = leaseHandsBack
	}
	l.word = leaseWord{moment: l.now(now), number: l.word.number + 1, kind: kind}
	l.heard, l.denied = leaseNotice{}, leaseNotice{}
	return l.concludes(stood, now)
}

func (l *lease) connects(now time.Time) leaseOut {
	stood := l.begins(now)
	l.links++
	l.link, l.isOnline, l.linkRights = l.now(now), true, l.changes
	return l.concludes(stood, now)
}

func (l *lease) disconnects(now time.Time) leaseOut {
	stood := l.begins(now)
	l.isOnline = false
	return l.concludes(stood, now)
}

func (l *lease) changesRights(now time.Time) leaseOut {
	stood := l.begins(now)
	l.changes++
	l.rights = l.now(now)
	return l.concludes(stood, now)
}

func (l *lease) beats(now time.Time) leaseOut {
	stood := l.begins(now)
	l.beat = l.now(now)
	return l.concludes(stood, now)
}

func (l *lease) waited(now time.Time) leaseOut {
	return l.concludes(l.begins(now), now)
}

func (l *lease) finishes(bound time.Duration, now time.Time) leaseOut {
	stood := l.begins(now)
	if l.ending.order == 0 {
		l.ending, l.bound = l.now(now), bound
	}
	l.bound = min(l.bound, bound)
	return l.concludes(stood, now)
}

func (l *lease) unsent(call leaseCall, part uint32, now time.Time) {
	l.orders++
	u := &l.unsents[leaseVerb(call.verb)]
	since, run := u.since, 1
	switch {
	case u.run == 0:
		since = now
	case u.link == l.links:
		run = u.run + 1
	}
	*u = leaseUnsent{moment: l.now(now), since: since, link: l.links, run: run, part: part}
}

func (l *lease) sent(call leaseCall, part uint32, now time.Time) uint64 {
	l.orders++
	l.numbers++
	t := leaseTry{
		moment: l.now(now), number: l.numbers, link: l.links, rights: l.changes, call: call, part: part, run: 1, first: now, silent: now,
		knew: l.known.epoch, who: l.known.who, holder: l.known.holder,
	}
	if u := &l.unsents[leaseVerb(call.verb)]; u.run != 0 {
		t.silent = u.since
		*u = leaseUnsent{}
	}
	old, isAgain := l.latest(call.verb), false
	if old != nil && !old.answer.isDefinite() {
		isAgain = old.call.word == call.word && old.call.epoch == call.epoch
		switch call.verb {
		case native.RoleCallVerbClaim:
			isAgain = isAgain && old.call.mode == call.mode && !l.hasReason(old)
		case native.RoleCallVerbRelease:
			isAgain = isAgain && l.isOut(old)
		}
	}
	if old != nil && old.isOpen() {
		t.silent = old.silent
		if isAgain && old.link == t.link {
			t.run = old.run + 1
			if old.call.cause == call.cause {
				t.first = old.first
			}
		}
	}
	switch call.verb {
	case native.RoleCallVerbRead:
		l.asked = append(l.asked[max(0, len(l.asked)-3):], leaseAsked{went: l.orders, cause: call.cause, news: l.news.order, looked: l.looked.order})
		for i := range l.tries {
			if l.canWin(&l.tries[i]) {
				t.could = append(t.could, l.tries[i].number)
			}
		}
	case native.RoleCallVerbClaim:
		t.isFirst = call.word != 0 && !slices.ContainsFunc(l.tries, func(x leaseTry) bool {
			return x.call.verb == native.RoleCallVerbClaim && x.call.word == call.word
		})
		switch n, reason := len(l.followed), l.reason(); {
		case reason.order > l.claimed.order && !t.isFirst:
			l.followed = append(l.followed[max(0, n-4):], leaseFollowed{reason: reason.at, went: l.now(now), part: part})
		case isAgain && n != 0 && l.followed[n-1].went.order == l.claimed.order:
			l.followed[n-1].went = l.now(now)
		}
		l.claimed = l.now(now)
	}
	l.tries = append(l.tries, t)
	l.forgets(now)
	return t.number
}

func (l *lease) answered(number uint64, a leaseAnswer, now time.Time) leaseOut {
	stood := l.begins(now)
	t := l.tried(number)
	if t == nil || !t.isOpen() || t.rights != l.changes || t.link != l.links || a.result == "" {
		return l.concludes(stood, now)
	}
	isLast := !slices.ContainsFunc(l.tries, func(x leaseTry) bool {
		return x.call.verb == t.call.verb && x.number > number
	})
	t.answer, t.answered = a, l.now(now)
	if !a.isDefinite() {
		w := leaseWait{at: now, wait: a.wait, part: t.part}
		if kept := &l.waits[leaseVerb(t.call.verb)]; w.until().After(kept.until()) {
			*kept = w
		}
		return l.concludes(stood, now)
	}
	l.said = now
	switch t.call.verb {
	case native.RoleCallVerbRead:
		if l.isMe(a.holder) && a.epoch > l.known.epoch && !slices.ContainsFunc(l.tries, func(x leaseTry) bool {
			return x.call.verb == native.RoleCallVerbClaim && x.order > t.order
		}) {
			l.finds = append(l.finds, leaseFind{epoch: a.epoch, could: slices.Clone(t.could)})
		}
	case native.RoleCallVerbClaim:
		if t.order > l.renewed.order {
			l.renewed = t.moment
		}
	}
	judged := *t
	l.judges(&judged, isLast, now)
	if judged.call.verb == native.RoleCallVerbRead && judged.order > l.looked.order {
		l.looked = judged.moment
	}
	out := l.concludes(stood, now)
	l.forgets(now)
	return out
}

func (l *lease) mailEnds(e leaseMailEnd, now time.Time) leaseOut {
	stood := l.begins(now)
	if live := l.epoch(); live != 0 && e.epoch == live && (e.rights == l.changes || e.isPage) {
		l.judges(&leaseTry{call: leaseCall{verb: native.RoleCallVerbRelease, epoch: e.epoch}, answer: leaseAnswer{result: e.result}}, true, now)
	}
	return l.concludes(stood, now)
}

func (l *lease) isNotAllowed(rights uint64, now time.Time) leaseOut {
	stood := l.begins(now)
	if rights == l.changes {
		l.judges(&leaseTry{answer: leaseAnswer{result: string(native.LeaseResultNotAllowed)}}, true, now)
	}
	return l.concludes(stood, now)
}

func (l *lease) concludes(stood leaseStance, now time.Time) leaseOut {
	l.decides(now)
	out := leaseOut{epoch: l.epoch(), words: l.tells(now)}
	if stance := l.mail(); stance != stood {
		out.mail = stance.step
	}
	return out
}

func (l *lease) mail() leaseStance {
	live, who := l.epoch(), l.known.who
	isGoing := l.isWanted() && !l.isBarred() && !l.isAdrift()
	switch {
	case who.isTaken(), who == leaseNobody && l.known.isFreed && !l.isWanted():
		return leaseStance{step: leaseDrop}
	case live != 0 && isGoing && l.canCall() && l.ending.order == 0:
		return leaseStance{step: leaseHold, epoch: live, link: l.links}
	case isGoing && who != leaseUnknown && (live != 0 || l.lastTold().kind == heardHeld):
		return leaseStance{step: leaseSuspend, epoch: live}
	}
	return leaseStance{step: leaseLeave, epoch: live}
}

func (l *lease) lastTold() leaseNotice {
	if l.denied.order > l.heard.order {
		return l.denied
	}
	return l.heard
}

func (l *lease) belief(now time.Time) (leaseHeard, leaseHolder) {
	who, last := l.known.who, l.lastTold().kind
	isNews := l.known.order > max(l.word.order, l.barred.order) || l.word.served.order > l.barred.order
	switch {
	case !l.claims():
	case l.isBarred():
		return heardNotAllowed, leaseHolder{}
	case l.epoch() != 0:
		if l.isWanted() && !l.isAdrift() {
			return heardHeld, leaseHolder{}
		}
	case l.isWishOpen() && last != heardHeld:
	case who == leaseTwin && isNews && l.isWanted():
		return heardPending, l.known.holder
	case (who == leaseOther || who == leaseHidden) && isNews:
		return heardLost, l.known.holder
	case who == leaseNobody && last == heardHeld && !l.known.isFreed,
		l.isUnknownTooLong(now) && (last == heardHeld || last == heardPending || l.word.isLost):
		return heardLost, leaseHolder{}
	}
	return heardNothing, leaseHolder{}
}

func (l *lease) tells(now time.Time) []leaseNotice {
	n, last, isNew := leaseNotice{moment: l.now(now), word: l.word.number}, l.lastTold(), false
	switch n.kind, n.holder = l.belief(now); n.kind {
	case heardNothing:
	case heardHeld:
		isNew = last.kind != heardHeld
	case heardLost:
		isNamed := n.holder.session != "" && n.holder != l.heard.holder
		isNew = l.heard.kind != heardLost || l.heard.word != n.word || isNamed && (l.heard.holder.session != "" || l.word.over.order == l.orders)
	default:
		isNew = last.kind != n.kind || last.word != n.word
	}
	if !isNew {
		return nil
	}
	if last.kind == heardPending && n.kind != heardPending {
		l.pending.until = n.moment
	}
	switch {
	case n.kind == heardNotAllowed:
		l.denied = n
	default:
		l.heard = n
	}
	return []leaseNotice{n}
}
