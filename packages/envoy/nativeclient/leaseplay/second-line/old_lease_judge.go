package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (l *old_lease) closes(epoch uint64, now time.Time) {
	if epoch == 0 || slices.ContainsFunc(l.ends, func(e old_leaseEnd) bool { return e.epoch == epoch }) {
		return
	}
	l.ends = append(l.ends, old_leaseEnd{epoch: epoch, order: l.orders})
	l.news = l.now(now)
}

func (l *old_lease) learns(t *old_leaseTry, epoch uint64, who old_leaseWho, holder old_leaseHolder, now time.Time) {
	before := l.known
	if epoch > before.epoch {
		l.closes(before.epoch, now)
		l.known = old_leaseKnown{epoch: epoch}
		if who == old_leaseOurs && before.refusal > t.number {
			l.known.against = before.refusal
		}
	}
	if who != old_leaseOurs {
		l.closes(epoch, now)
	}
	isFreed := before.isFreed && who == old_leaseNobody && epoch == before.epoch
	l.known.who, l.known.holder, l.known.named = who, holder, epoch
	l.known.call, l.known.isFreed, l.known.isNewcomer = max(t.number, l.known.call), isFreed, false
	if epoch > before.epoch || who != before.who || holder != before.holder {
		l.known.old_moment, l.news = l.now(now), l.now(now)
		if who == old_leaseOurs {
			l.gone = old_moment{}
		}
	}
	if who != old_leaseOurs && before.who == old_leaseOurs {
		l.lost = l.now(now)
	}
	if who == old_leaseTwin && before.who != old_leaseTwin {
		l.pending = l.now(now)
	}
}

func (l *old_lease) loses(result string, now time.Time) {
	l.closes(l.known.epoch, now)
	l.known.who, l.known.holder, l.known.old_moment = old_leaseUnknown, old_leaseHolder{}, l.now(now)
	l.lost = l.now(now)
	if result == native.RoleEndResultClaimAgain {
		l.known.who = old_leaseAgain
		l.follows(now)
	}
}

func (l *old_lease) follows(now time.Time) {
	if l.gone.order <= l.claimed.order {
		l.gone = l.now(now)
	}
}

func (l *old_lease) comesBack(epoch uint64, now time.Time) {
	l.restored = old_leaseRestored{old_moment: l.now(now), epoch: epoch, highest: l.known.epoch}
	l.follows(now)
}

func (l *old_lease) isLater(t *old_leaseTry) bool {
	if l.known.isNewcomer {
		return t.order > l.known.order
	}
	return t.number >= l.known.call
}

func (l *old_lease) judges(t *old_leaseTry, isLast bool, now time.Time) {
	a := t.answer
	switch {
	case a.isBarred():
		l.barred = old_leaseBarred{old_moment: l.now(now), rights: l.changes, byRead: t.call.verb == native.RoleCallVerbRead}
	case t.call.verb == native.RoleCallVerbRelease:
		l.judgesRelease(t, now)
	case a.isRefusal():
		l.judgesRefusal(t, isLast, now)
	case a.result == native.RoleClaimResultHeld:
		l.judgesHeld(t, now)
	default:
		l.judgesLook(t, isLast, now)
	}
}

func (l *old_lease) judgesRelease(t *old_leaseTry, now time.Time) {
	epoch, live := t.call.epoch, l.epoch()
	if epoch == l.restored.epoch {
		l.follows(now)
	}
	switch {
	case t.answer.result != native.RoleEndResultDone:
		if live == epoch {
			l.loses(t.answer.result, now)
		}
	case live == epoch, l.isEnded(epoch) && l.endedBefore(epoch, t) && t.knew == l.known.epoch && l.isLater(t):
		asked := l.known.call
		l.learns(t, l.known.epoch, old_leaseNobody, old_leaseHolder{}, now)
		l.known.isFreed, l.known.call = true, asked
	}
}

func (l *old_lease) judgesRefusal(t *old_leaseTry, isLast bool, now time.Time) {
	who, isMine := l.whoIs(t.answer.holder), l.isMe(t.answer.holder)
	if isLast && l.known.who == old_leaseTwin && (isMine || who == old_leaseTwin) && !t.isFirst && t.order > max(l.word.order, l.lastRefused().order) {
		l.refused = append(l.refused[max(0, len(l.refused)-3):], l.now(now))
	}
	if isMine {
		if isLast {
			l.follows(now)
		}
		return
	}
	if who == old_leaseNobody {
		who = old_leaseHidden
	}
	isNew := who != t.who || t.answer.holder != t.holder
	if isLast && t.knew == l.known.epoch && (isNew || l.isLater(t)) {
		l.learns(t, l.known.epoch, who, t.answer.holder, now)
		l.known.refusal, l.known.call, l.known.isNewcomer = t.number, t.number, isNew
		l.known.old_moment, l.known.named = l.now(now), 0
	} else if held := t.held(); held != 0 && l.epoch() == held {
		l.loses(t.answer.result, now)
	}
	if isLast {
		l.serves(t, now)
	}
}

func (l *old_lease) judgesHeld(t *old_leaseTry, now time.Time) {
	epoch := t.answer.epoch
	l.wasHeld = true
	switch {
	case !l.isEnded(epoch):
		l.learns(t, epoch, old_leaseOurs, l.me, now)
		l.word.held = l.word.held || t.call.word == l.word.number
	case l.endedBefore(epoch, t):
		if l.epoch() != 0 && t.knew == l.known.epoch {
			l.loses(native.RoleEndResultClaimAgain, now)
		}
		if l.epoch() == 0 {
			l.comesBack(epoch, now)
		}
		l.follows(now)
	default:
		l.serves(t, now)
	}
}

func (l *old_lease) judgesLook(t *old_leaseTry, isLast bool, now time.Time) {
	a := t.answer
	who, holder, epoch := l.whoIs(a.holder), a.holder, a.epoch
	if who == old_leaseOurs && a.handedBack {
		who, holder = old_leaseNobody, old_leaseHolder{}
	}
	isNoLease := a.result == string(native.LeaseResultNoLease)
	if isNoLease {
		epoch = l.known.epoch
	}
	isOurs := l.epoch() != 0
	if who == old_leaseNobody && epoch <= l.known.epoch && (isOurs || l.known.who == old_leaseAgain) {
		who = old_leaseAgain
	}
	counts := false
	switch {
	case isNoLease:
		counts = t.knew == l.known.epoch && (isOurs || l.isLater(t))
	case epoch < l.known.epoch && isOurs:
		if t.knew == l.known.epoch {
			l.lowered = l.lowered.newest(t.old_moment)
		}
	case who == old_leaseOurs:
		counts = !l.isEnded(epoch)
		if !counts && l.endedBefore(epoch, t) {
			l.comesBack(epoch, now)
		}
	case epoch > l.known.epoch:
		counts = true
	case epoch == l.known.epoch:
		counts = isOurs || l.isLater(t) || a.holder.session == "" && l.known.named == epoch
	default:
		counts = t.knew == l.known.epoch && l.isLater(t) && (l.known.named != 0 || t.order > l.known.order)
	}
	if !counts {
		return
	}
	isAdopted := who == old_leaseOurs && l.epoch() != epoch
	l.wasHeld = l.wasHeld || who == old_leaseOurs
	l.learns(t, max(epoch, l.known.epoch), who, holder, now)
	l.known.named = epoch
	if isNoLease || who == old_leaseAgain {
		l.follows(now)
	}
	if isAdopted {
		l.adopted, l.word.held = l.now(now), true
	}
	if t.order > l.word.order && l.isWishOpen() && l.word.kind == old_leaseForces {
		l.answersForce(t, isLast, now)
	}
}

func (l *old_lease) answersForce(t *old_leaseTry, isLast bool, now time.Time) {
	who, blind := l.known.who, l.blindTry()
	if blind != nil && t.order < blind.order || blind == nil && t.answer.epoch == 0 && !isLast {
		return
	}
	switch {
	case who == old_leaseOurs:
		l.word.held = l.word.held || !l.isAdrift()
	case l.word.served.order != 0:
	case blind != nil:
		l.word.served = l.now(now)
	case l.word.found.order == 0 || l.word.found.epoch == 0 && !who.isTaken():
		l.word.found = old_leaseFound{old_moment: l.now(now), link: l.links, epoch: t.answer.epoch}
	}
}

func (l *old_lease) blindTry() *old_leaseTry {
	for i := len(l.tries) - 1; i >= 0; i-- {
		if t := &l.tries[i]; t.call.word == l.word.number && t.isBlind() {
			return t
		}
	}
	return nil
}

func (l *old_lease) serves(t *old_leaseTry, now time.Time) {
	if t.call.word == l.word.number && l.isWishOpen() {
		l.word.served = l.now(now)
	}
}

func (l *old_lease) givesWay() bool {
	f, blind := l.word.found, l.blindTry()
	return l.isForcing() && f.order != 0 && f.epoch == 0 && l.known.who.isTaken() && l.known.order > f.order &&
		(blind == nil || !blind.isOpen() || l.known.call > blind.number)
}

func (l *old_lease) decides(now time.Time) {
	if !l.isWishOpen() {
		return
	}
	who, isServed := l.known.who, l.word.served.order != 0
	switch {
	case l.word.held, l.isBarred(), isServed && l.epoch() != 0:
	case l.givesWay(), isServed && (who.isTaken() || l.isUnknownTooLong(now)):
		l.word.isLost = who != old_leaseTwin
	default:
		return
	}
	l.word.over = l.now(now)
}
