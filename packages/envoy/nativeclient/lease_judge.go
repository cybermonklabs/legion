package nativeclient

import (
	"cmp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (l *lease) closes(epoch uint64, now time.Time) {
	if epoch == 0 || slices.ContainsFunc(l.ends, func(e leaseEnd) bool { return e.epoch == epoch }) {
		return
	}
	l.ends = append(l.ends, leaseEnd{epoch: epoch, order: l.orders})
	l.news = l.now(now)
}

func (l *lease) learns(t *leaseTry, epoch uint64, who leaseWho, holder leaseHolder, now time.Time) {
	before := l.known
	if epoch > before.epoch {
		l.closes(before.epoch, now)
		l.known = leaseKnown{epoch: epoch}
		if who == leaseOurs && before.refusal > t.number {
			l.known.against = before.refusal
		}
	}
	if who != leaseOurs {
		l.closes(epoch, now)
	}
	isFreed := before.isFreed && who == leaseNobody && epoch == before.epoch
	l.known.who, l.known.holder, l.known.named = who, holder, epoch
	l.known.call, l.known.isFreed, l.known.isNewcomer = max(t.number, l.known.call), isFreed, false
	if epoch > before.epoch || who != before.who || holder != before.holder {
		l.known.moment, l.news = l.now(now), l.now(now)
		if who == leaseOurs {
			l.gone = moment{}
		}
	}
	if who != leaseOurs && before.who == leaseOurs {
		l.lost = l.now(now)
	}
	if who == leaseTwin && before.who != leaseTwin {
		l.pends(now)
	}
}

func (l *lease) pends(now time.Time) {
	began, last := l.pending.order, l.lastPended()
	l.pending.moment = l.now(now)
	switch {
	case l.heard.kind != heardPending && (l.pending.until.order == 0 || now.Sub(l.pending.until.at) >= l.times.ClaimQuiet):
		l.pending.row = l.orders
	case last.order < l.claimed.order && l.word.order < began:
		l.waitsLonger(now)
	}
}

func (l *lease) waitsLonger(now time.Time) {
	l.pended = append(l.pended[max(0, len(l.pended)-3):], l.now(now))
}

func (l *lease) loses(result string, now time.Time) {
	who := leaseUnknown
	if result == native.RoleEndResultClaimAgain {
		who = leaseAgain
		l.follows(now)
	}
	l.closes(l.known.epoch, now)
	l.known.who, l.known.holder, l.known.moment = who, leaseHolder{}, l.now(now)
	l.lost = l.now(now)
}

func (l *lease) follows(now time.Time) {
	if l.gone = l.reason(); l.gone.order <= l.claimed.order {
		l.gone = l.now(now)
	}
}

func (l *lease) comesBack(epoch uint64, now time.Time) {
	since := l.orders
	if l.restored.epoch == epoch && l.isRestoredHeld() {
		since = l.restored.since
	}
	l.restored = leaseRestored{moment: l.now(now), epoch: epoch, highest: l.known.epoch, since: since}
	l.follows(now)
}

func (l *lease) isLater(t *leaseTry) bool {
	if l.known.isNewcomer {
		return t.order > l.known.order
	}
	return t.number >= l.known.call
}

func (l *lease) judges(t *leaseTry, isLast bool, now time.Time) {
	a := t.answer
	if t.call.verb == native.RoleCallVerbClaim && isLast && l.known.who == leaseTwin && !t.isFirst && t.order > max(l.word.order, l.lastPended().order) {
		l.waitsLonger(now)
	}
	switch {
	case a.isBarred():
		if !l.isBarred() {
			l.barred = leaseBarred{moment: l.now(now), rights: l.changes}
		}
		l.barred.byRead = l.barred.byRead || t.call.verb == native.RoleCallVerbRead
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

func (l *lease) judgesRelease(t *leaseTry, now time.Time) {
	epoch, live := t.call.epoch, l.epoch()
	if live == 0 && epoch == l.restored.epoch {
		l.follows(now)
	}
	switch {
	case t.answer.result != native.RoleEndResultDone:
		if live == epoch {
			l.loses(t.answer.result, now)
		}
	case live == epoch, l.isEnded(epoch) && l.endedBefore(epoch, t) && t.knew == l.known.epoch && t.number >= l.known.call:
		asked, news := max(l.known.call, t.number), l.news
		if live == epoch {
			asked = l.known.call
		}
		l.learns(t, l.known.epoch, leaseNobody, leaseHolder{}, now)
		l.known.isFreed, l.known.call = true, asked
		if live != epoch {
			l.news = news
		}
	}
}

func (l *lease) doubts(t *leaseTry, now time.Time) {
	if t.order <= l.lowered.went {
		return
	}
	if l.lowered.order <= l.claimed.order || l.lowered.went < l.known.order {
		l.lowered.moment = l.now(now)
	}
	l.lowered.went = t.order
}

func (l *lease) judgesRefusal(t *leaseTry, isLast bool, now time.Time) {
	who, isMine := l.whoIs(t.answer.holder), l.isMe(t.answer.holder)
	if isMine {
		if isLast {
			l.follows(now)
		}
		return
	}
	if who == leaseNobody {
		who = leaseHidden
	}
	isNew := who != t.who || t.answer.holder != t.holder
	if isLast && t.knew == l.known.epoch {
		l.known.refused = l.orders
	}
	isLower := l.known.named != 0 && l.known.named < l.known.epoch
	isFreedSince := slices.ContainsFunc(l.released, func(e leaseEnd) bool { return e.epoch == cmp.Or(t.named, t.knew) && t.order < e.order })
	if isLast && t.knew == l.known.epoch && (isNew || !isFreedSince && (isLower || l.isLater(t))) {
		l.learns(t, l.known.epoch, who, t.answer.holder, now)
		l.known.refusal, l.known.call, l.known.isNewcomer = t.number, t.number, isNew
		l.known.moment, l.known.named = l.now(now), 0
		if !isNew {
			l.known.named = t.named
		}
	} else if held := t.held(); held != 0 && l.epoch() == held {
		l.loses(t.answer.result, now)
	}
	if isLast {
		l.serves(t, now)
	}
}

func (l *lease) judgesHeld(t *leaseTry, now time.Time) {
	epoch := t.answer.epoch
	l.wasHeld = true
	if t.order > l.barred.order {
		l.barred = leaseBarred{}
	}
	switch {
	case !l.isEnded(epoch):
		l.learns(t, epoch, leaseOurs, l.me, now)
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

func (l *lease) judgesLook(t *leaseTry, isLast bool, now time.Time) {
	a := t.answer
	who, holder, epoch := l.whoIs(a.holder), a.holder, a.epoch
	if who == leaseOurs && a.handedBack {
		who, holder = leaseNobody, leaseHolder{}
	}
	isNoLease := a.result == string(native.LeaseResultNoLease)
	if isNoLease {
		epoch = l.known.epoch
	}
	if who == leaseNobody && !isNoLease && !slices.ContainsFunc(l.released, func(e leaseEnd) bool { return e.epoch == epoch }) {
		l.released = append(l.released[max(0, len(l.released)-3):], leaseEnd{epoch: epoch, order: l.orders})
	}
	isOurs := l.epoch() != 0
	if who == leaseNobody && epoch <= l.known.epoch && (isOurs || l.known.who == leaseAgain) {
		who = leaseAgain
	}
	counts := false
	switch {
	case isNoLease:
		counts = t.knew == l.known.epoch && (isOurs || l.isLater(t))
	case epoch < l.known.epoch && isOurs:
		l.doubts(t, now)
	case who == leaseOurs:
		counts = !l.isEnded(epoch)
		if !counts && l.endedBefore(epoch, t) {
			l.comesBack(epoch, now)
		}
	case epoch > l.known.epoch:
		counts = true
	case who.isTaken() && slices.ContainsFunc(l.released, func(e leaseEnd) bool { return e.epoch == epoch && t.order < e.order }):
	case epoch == l.known.epoch:
		counts = isOurs || l.isLater(t) || a.holder.session == "" && l.known.named == epoch
	default:
		counts = t.knew == l.known.epoch && l.isLater(t) && t.order > l.known.refused
	}
	if !counts {
		return
	}
	if isNoLease || who == leaseAgain {
		l.follows(now)
	}
	isAdopted := who == leaseOurs && l.epoch() != epoch
	l.wasHeld = l.wasHeld || who == leaseOurs
	l.learns(t, max(epoch, l.known.epoch), who, holder, now)
	l.known.named = epoch
	if isAdopted {
		l.adopted, l.word.held = l.now(now), l.word.held || t.order > l.word.order
	}
	switch isAfter := t.order > l.word.order && l.isWishOpen(); {
	case isAfter && l.word.kind == leaseForces:
		l.answersForce(t, isLast, now)
	case isAfter && who == leaseOurs:
		l.word.held = l.word.held || !l.isAdrift()
	}
}

func (l *lease) answersForce(t *leaseTry, isLast bool, now time.Time) {
	who, blind := l.known.who, l.blindTry()
	if blind != nil && t.order < blind.order || blind == nil && t.answer.epoch == 0 && !isLast {
		return
	}
	switch {
	case who == leaseOurs:
		l.word.held = l.word.held || !l.isAdrift()
	case blind != nil:
		l.word.served = l.now(now)
	case l.word.found.order == 0 || l.word.found.epoch == 0 && !who.isTaken():
		l.word.found = leaseFound{moment: l.now(now), link: l.links, epoch: t.answer.epoch}
	}
}

func (l *lease) blindTry() *leaseTry {
	for i := len(l.tries) - 1; i >= 0; i-- {
		if t := &l.tries[i]; t.call.word == l.word.number && t.isBlind() {
			return t
		}
	}
	return nil
}

func (l *lease) serves(t *leaseTry, now time.Time) {
	if t.call.word == l.word.number && l.isWishOpen() {
		l.word.served = l.now(now)
	}
}

func (l *lease) givesWay() bool {
	f, blind := l.word.found, l.blindTry()
	return l.isForcing() && f.order != 0 && f.epoch == 0 && l.known.who.isTaken() && l.known.order > f.order &&
		(blind == nil || !blind.isOpen() || l.known.call > blind.number)
}

func (l *lease) decides(now time.Time) {
	if !l.isWishOpen() {
		return
	}
	who, isServed := l.known.who, l.word.served.order != 0
	switch {
	case l.word.held, l.isBarred(), isServed && l.epoch() != 0:
	case l.givesWay(), isServed && (who.isTaken() || l.isUnknownTooLong(now)):
		l.word.isLost = who != leaseTwin
	default:
		return
	}
	l.word.over = l.now(now)
}
