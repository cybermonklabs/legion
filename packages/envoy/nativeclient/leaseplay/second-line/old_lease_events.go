package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (l *old_lease) begins(now time.Time) old_leaseStance {
	l.orders++
	stood := l.mail()
	l.decides(now)
	return stood
}

func (l *old_lease) claim(byForce bool, now time.Time) old_leaseOut {
	stood := l.begins(now)
	kind := old_leaseClaims
	if byForce {
		kind = old_leaseForces
	}
	l.word = old_leaseWord{old_moment: l.now(now), number: l.word.number + 1, kind: kind}
	l.barred = old_leaseBarred{}
	return l.concludes(stood, now)
}

func (l *old_lease) letsGo(back bool, now time.Time) old_leaseOut {
	stood := l.begins(now)
	kind := old_leaseReleases
	if back {
		kind = old_leaseHandsBack
	}
	l.word = old_leaseWord{old_moment: l.now(now), number: l.word.number + 1, kind: kind}
	l.heard, l.denied = old_leaseNotice{}, old_leaseNotice{}
	return l.concludes(stood, now)
}

func (l *old_lease) connects(now time.Time) old_leaseOut {
	stood := l.begins(now)
	l.links++
	l.link, l.isOnline, l.linkRights = l.now(now), true, l.changes
	return l.concludes(stood, now)
}

func (l *old_lease) disconnects(now time.Time) old_leaseOut {
	stood := l.begins(now)
	l.isOnline = false
	return l.concludes(stood, now)
}

func (l *old_lease) changesRights(now time.Time) old_leaseOut {
	stood := l.begins(now)
	l.changes++
	l.rights = l.now(now)
	return l.concludes(stood, now)
}

func (l *old_lease) beats(now time.Time) old_leaseOut {
	stood := l.begins(now)
	l.beat = l.now(now)
	return l.concludes(stood, now)
}

func (l *old_lease) waited(now time.Time) old_leaseOut {
	return l.concludes(l.begins(now), now)
}

func (l *old_lease) finishes(now time.Time) old_leaseOut {
	stood := l.begins(now)
	if l.ending.order == 0 {
		l.ending = l.now(now)
	}
	return l.concludes(stood, now)
}

func (l *old_lease) unsent(call old_leaseCall, part uint32, now time.Time) {
	l.orders++
	u := &l.unsents[old_leaseVerb(call.verb)]
	since, run := u.since, 1
	switch {
	case u.run == 0:
		since = now
	case u.link == l.links:
		run = u.run + 1
	}
	*u = old_leaseUnsent{old_moment: l.now(now), since: since, link: l.links, run: run, part: part}
}

func (l *old_lease) sent(call old_leaseCall, part uint32, now time.Time) uint64 {
	l.orders++
	l.numbers++
	t := old_leaseTry{
		old_moment: l.now(now), number: l.numbers, link: l.links, rights: l.changes, call: call, part: part, run: 1, first: now, silent: now,
		knew: l.known.epoch, who: l.known.who, holder: l.known.holder,
	}
	if u := &l.unsents[old_leaseVerb(call.verb)]; u.run != 0 {
		t.silent = u.since
		*u = old_leaseUnsent{}
	}
	if old := l.latest(call.verb); old != nil && old.isOpen() {
		t.silent = old.silent
		isSame := old.link == t.link && old.call.word == call.word && old.call.epoch == call.epoch
		if call.verb == native.RoleCallVerbClaim {
			isSame = isSame && old.call.mode == call.mode && !l.hasReason(old)
		}
		if isSame {
			t.run = old.run + 1
			if old.call.cause == call.cause {
				t.first = old.first
			}
		}
	}
	switch call.verb {
	case native.RoleCallVerbRead:
		l.asked = append(l.asked[max(0, len(l.asked)-3):], old_leaseAsked{went: l.orders, cause: call.cause, news: l.news.order})
		for i := range l.tries {
			if l.canWin(&l.tries[i]) {
				t.could = append(t.could, l.tries[i].number)
			}
		}
	case native.RoleCallVerbClaim:
		t.isFirst = call.word != 0 && !slices.ContainsFunc(l.tries, func(x old_leaseTry) bool {
			return x.call.verb == native.RoleCallVerbClaim && x.call.word == call.word
		})
		if l.gone.order > l.claimed.order && !t.isFirst {
			l.followed = append(l.followed[max(0, len(l.followed)-4):], old_leaseFollowed{reason: l.gone.at, went: now, part: part})
		}
		l.claimed = l.now(now)
	}
	l.tries = append(l.tries, t)
	l.forgets(now)
	return t.number
}

func (l *old_lease) answered(number uint64, a old_leaseAnswer, now time.Time) old_leaseOut {
	stood := l.begins(now)
	t := l.tried(number)
	if t == nil || !t.isOpen() || t.rights != l.changes || t.link != l.links || a.result == "" {
		return l.concludes(stood, now)
	}
	isLast := !slices.ContainsFunc(l.tries, func(x old_leaseTry) bool {
		return x.call.verb == t.call.verb && x.number > number
	})
	t.answer, t.answered = a, l.now(now)
	if !a.isDefinite() {
		w := old_leaseWait{at: now, wait: a.wait, part: t.part}
		if kept := &l.waits[old_leaseVerb(t.call.verb)]; w.until().After(kept.until()) {
			*kept = w
		}
		return l.concludes(stood, now)
	}
	l.said = now
	switch t.call.verb {
	case native.RoleCallVerbRead:
		if l.isMe(a.holder) && a.epoch > l.known.epoch && !slices.ContainsFunc(l.tries, func(x old_leaseTry) bool {
			return x.call.verb == native.RoleCallVerbClaim && x.order > t.order
		}) {
			l.finds = append(l.finds, old_leaseFind{epoch: a.epoch, could: slices.Clone(t.could)})
		}
		if t.order > l.looked.order {
			l.looked = t.old_moment
		}
	case native.RoleCallVerbClaim:
		if t.order > l.renewed.order {
			l.renewed = t.old_moment
		}
	}
	judged := *t
	l.judges(&judged, isLast, now)
	out := l.concludes(stood, now)
	l.forgets(now)
	return out
}

func (l *old_lease) mailEnds(e old_leaseMailEnd, now time.Time) old_leaseOut {
	stood := l.begins(now)
	if live := l.epoch(); live != 0 && e.epoch == live && (e.rights == l.changes || e.isPage) {
		l.judges(&old_leaseTry{call: old_leaseCall{verb: native.RoleCallVerbRelease, epoch: e.epoch}, answer: old_leaseAnswer{result: e.result}}, true, now)
	}
	return l.concludes(stood, now)
}

func (l *old_lease) isNotAllowed(rights uint64, now time.Time) old_leaseOut {
	stood := l.begins(now)
	if rights == l.changes {
		l.judges(&old_leaseTry{answer: old_leaseAnswer{result: string(native.LeaseResultNotAllowed)}}, true, now)
	}
	return l.concludes(stood, now)
}

func (l *old_lease) concludes(stood old_leaseStance, now time.Time) old_leaseOut {
	l.decides(now)
	out := old_leaseOut{epoch: l.epoch(), words: l.tells(now)}
	if stance := l.mail(); stance != stood {
		out.mail = stance.step
	}
	return out
}

func (l *old_lease) mail() old_leaseStance {
	live, who := l.epoch(), l.known.who
	isGoing := l.isWanted() && !l.isBarred() && !l.isAdrift()
	switch {
	case who.isTaken(), who == old_leaseNobody && l.known.isFreed && !l.isWanted():
		return old_leaseStance{step: old_leaseDrop}
	case live != 0 && isGoing && l.canCall() && l.ending.order == 0:
		return old_leaseStance{step: old_leaseHold, epoch: live, link: l.links}
	case isGoing && who != old_leaseUnknown && (live != 0 || l.lastTold().kind == old_heardHeld):
		return old_leaseStance{step: old_leaseSuspend, epoch: live}
	}
	return old_leaseStance{step: old_leaseLeave, epoch: live}
}

func (l *old_lease) lastTold() old_leaseNotice {
	if l.denied.order > l.heard.order {
		return l.denied
	}
	return l.heard
}

func (l *old_lease) belief(now time.Time) (old_leaseHeard, old_leaseHolder) {
	who, last := l.known.who, l.lastTold().kind
	isNews := l.known.order > max(l.word.order, l.barred.order) || l.word.served.order > l.barred.order
	switch {
	case !l.claims():
	case l.isBarred():
		return old_heardNotAllowed, old_leaseHolder{}
	case l.epoch() != 0:
		if l.isWanted() && !l.isAdrift() {
			return old_heardHeld, old_leaseHolder{}
		}
	case l.isWishOpen() && last != old_heardHeld:
	case who == old_leaseTwin && isNews && l.isWanted():
		return old_heardPending, l.known.holder
	case (who == old_leaseOther || who == old_leaseHidden) && isNews:
		return old_heardLost, l.known.holder
	case who == old_leaseNobody && last == old_heardHeld && !l.known.isFreed,
		l.isUnknownTooLong(now) && (last == old_heardHeld || last == old_heardPending || l.word.isLost):
		return old_heardLost, old_leaseHolder{}
	}
	return old_heardNothing, old_leaseHolder{}
}

func (l *old_lease) tells(now time.Time) []old_leaseNotice {
	n, last, isNew := old_leaseNotice{old_moment: l.now(now), word: l.word.number}, l.lastTold(), false
	switch n.kind, n.holder = l.belief(now); n.kind {
	case old_heardNothing:
	case old_heardHeld:
		isNew = last.kind != old_heardHeld
	case old_heardLost:
		isNamed := n.holder.session != "" && n.holder != l.heard.holder
		isNew = l.heard.kind != old_heardLost || l.heard.word != n.word || isNamed && (l.heard.holder.session != "" || l.word.over.order == l.orders)
	default:
		isNew = last.kind != n.kind || last.word != n.word
	}
	switch {
	case !isNew:
		return nil
	case n.kind == old_heardNotAllowed:
		l.denied = n
	default:
		l.heard = n
	}
	return []old_leaseNotice{n}
}
