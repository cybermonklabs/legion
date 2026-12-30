package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

var old_leaseVerbs = []string{native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbRelease}

func old_leaseVerb(verb string) int { return slices.Index(old_leaseVerbs, verb) }

func old_longer(d time.Duration, part uint32) time.Duration {
	return d + d/4*time.Duration(min(part, old_leaseWhole))/old_leaseWhole
}

func old_leaseDoubled(least time.Duration, run int, most time.Duration, part uint32) time.Duration {
	return old_longer(min(least<<min(max(run-1, 0), 16), most), part)
}

func old_later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (w old_leaseWait) until() time.Time {
	if w.at.IsZero() {
		return time.Time{}
	}
	named := max(time.Second, min(w.wait, maxWaitMs*time.Millisecond))
	return w.at.Add(namedWait(named, func(d time.Duration) time.Duration { return old_longer(d, w.part) }))
}

func (l *old_lease) waitUntil(verb string) time.Time { return l.waits[old_leaseVerb(verb)].until() }

func (l *old_lease) holdUntil(verb string) time.Time {
	u, named := l.unsents[old_leaseVerb(verb)], l.waitUntil(verb)
	if u.link != l.links || u.order <= max(l.word.order, l.gone.order, l.news.order, l.restored.order, l.beat.order) {
		return named
	}
	if l.ending.order != 0 {
		return old_later(named, u.at.Add(old_leaseEndRepeat))
	}
	return old_later(named, u.at.Add(old_leaseDoubled(l.limits.repeat, u.run, l.limits.repeatMost*4/5, u.part)))
}

func (l *old_lease) canCall() bool { return l.isOnline && l.linkRights == l.changes }

func (l *old_lease) isPresent(t *old_leaseTry) bool { return t.link == l.links && t.rights == l.changes }

func (l *old_lease) pauseAfter(t *old_leaseTry, run int) time.Time {
	return t.at.Add(old_leaseDoubled(l.limits.repeat, run, l.limits.repeatMost*4/5, t.part))
}

func (l *old_lease) looksSince(order uint64) (n int) {
	for i := len(l.asked) - 1; i >= 0 && l.asked[i].went > max(order, l.link.order); i-- {
		n++
		if a := l.asked[i]; i > 0 && a.news > l.asked[i-1].went && a.cause >= a.news {
			break
		}
	}
	return n
}

func (l *old_lease) again(t *old_leaseTry) time.Time {
	switch {
	case !l.isPresent(t):
		return l.link.at
	case t.isOpen():
		return l.pauseAfter(t, t.run)
	}
	return t.answered.at
}

func (l *old_lease) placeUntil(order uint64) (at time.Time) {
	for _, verb := range old_leaseVerbs {
		if t := l.latest(verb); t != nil && l.isPresent(t) && (t.isOpen() || t.answered.order > order) {
			at = old_later(at, t.first.Add(l.limits.repeat))
		}
	}
	return at
}

func (l *old_lease) paced() time.Time {
	run, from := 0, l.gone.at
	for i := len(l.followed) - 1; i >= 0 && from.Sub(l.followed[i].went) < l.limits.quiet; i-- {
		run, from = run+1, l.followed[i].reason
	}
	if run == 0 {
		return l.gone.at
	}
	return l.gone.at.Add(old_leaseDoubled(l.limits.repeat, run, l.limits.claimMost, l.followed[len(l.followed)-1].part))
}

func (l *old_lease) refusals() []old_moment {
	i := slices.IndexFunc(l.refused, func(r old_moment) bool { return r.order > max(l.word.order, l.pending.order) })
	if i < 0 {
		return nil
	}
	return l.refused[i:]
}

func (l *old_lease) lastRefused() old_moment {
	if refusals := l.refusals(); len(refusals) != 0 {
		return refusals[len(refusals)-1]
	}
	return l.pending
}

type old_leaseTurn struct {
	call   old_leaseCall
	at     time.Time
	is     bool
	passes bool

	isForForce bool
}

func (l *old_lease) releaseTurn(now time.Time, mail old_leaseMail) (turn old_leaseTurn) {
	live, isEnding := l.epoch(), l.ending.order != 0
	call := old_leaseCall{verb: native.RoleCallVerbRelease, mode: native.RoleReleaseModeRelease, epoch: live}
	if l.word.kind == old_leaseHandsBack {
		call.mode = native.RoleReleaseModeHandBack
	}
	since, isAtOnce := uint64(0), l.isBarred()
	turn = old_leaseTurn{call: call, at: now, is: true, passes: isEnding}
	switch {
	case live != 0 && l.isWanted() && !l.isBarred():
		if turn.is = l.isAdrift() && !isEnding; !turn.is {
			return turn
		}
		isAtOnce = true
	case live == 0:
		if turn.is = l.isRestoredHeld(); !turn.is {
			return turn
		}
		turn.call.epoch, turn.at, since, isAtOnce = l.restored.epoch, l.restored.at, l.restored.order, true
	}
	t := l.latest(native.RoleCallVerbRelease)
	if t != nil && l.isPresent(t) && t.call.epoch == turn.call.epoch && (t.order > since || t.isOpen()) {
		turn.at = l.again(t)
		return turn
	}
	if !isAtOnce && (mail.owed || mail.open || isEnding && l.canStillWin()) {
		turn.at, turn.is = mail.by, !mail.by.IsZero()
	}
	return turn
}

func (l *old_lease) isGoneSince(t *old_leaseTry) bool {
	return l.gone.order != 0 && (t == nil || l.gone.order > t.order)
}

func (l *old_lease) hasReason(t *old_leaseTry) bool {
	return l.isGoneSince(t) && (t == nil || t.answer.isDefinite() || l.lost.order > t.order || slices.ContainsFunc(l.tries, func(r old_leaseTry) bool {
		return r.call.verb == native.RoleCallVerbRelease && r.call.epoch == l.restored.epoch && r.answer.isDefinite() && r.answered.order > t.order
	}))
}

func (l *old_lease) claimsAfter(turn old_leaseTurn, t *old_leaseTry, cause old_moment) old_leaseTurn {
	isNewer := cause.order != 0 && (t == nil || cause.order > t.order)
	turn.is, turn.call.cause = true, cause.order
	switch {
	case l.hasReason(t):
		turn.at, turn.call.cause = old_later(cause.at, l.paced()), l.gone.order
	case t != nil && !t.answer.isDefinite() && (!isNewer || t.call.word == turn.call.word):
		if turn.at = old_later(cause.at, l.again(t)); !isNewer {
			turn.call.cause = t.call.cause
		}
	default:
		turn.at, turn.is = cause.at, isNewer
	}
	return turn
}

func (l *old_lease) claimTurn(now time.Time) (turn old_leaseTurn) {
	if !l.isWanted() || l.isBarred() || l.ending.order != 0 || l.isGivingUp(now) {
		return turn
	}
	turn.call = old_leaseCall{verb: native.RoleCallVerbClaim, mode: native.RoleClaimModeSoft}
	if !l.wasHeld {
		turn.call.previous = l.previous
	}
	if l.isWishOpen() {
		if wish := l.wishTurn(turn); wish.is || !l.isForcing() || !l.isRenewing() && !l.isDoubted() {
			return wish
		}
	}
	return l.ownTurn(turn)
}

func (l *old_lease) claimOfWord() *old_leaseTry {
	for i := len(l.tries) - 1; i >= 0; i-- {
		if t := &l.tries[i]; t.call.verb == native.RoleCallVerbClaim && t.call.word == l.word.number {
			return t
		}
	}
	return nil
}

func (l *old_lease) wishTurn(turn old_leaseTurn) old_leaseTurn {
	t, f, since := l.claimOfWord(), l.word.found, l.word.old_moment
	if l.isForcing() {
		turn.call.mode, turn.call.seen = native.RoleClaimModeHard, f.epoch
		since = f.old_moment
	}
	turn.call.word = l.word.number
	if t == nil || t.order < since.order {
		turn.at, turn.is = since.at, !l.isForcing() || f.epoch != 0 || l.isFoundFree()
		return turn
	}
	if l.isForcing() && f.epoch == 0 {
		return turn
	}
	var cause old_moment
	if t.answer.isDefinite() || t.isBlind() {
		cause = t.answered.newest(l.word.served)
	}
	turn = l.claimsAfter(turn, t, cause)
	if l.known.who == old_leaseUnknown && (t.answer.isDefinite() || l.word.served.order != 0) {
		turn.at = old_later(turn.at, l.known.at.Add(l.limits.loss))
	}
	return turn
}

func (l *old_lease) isFoundFree() bool {
	f, u := l.word.found, l.unsents[old_leaseVerb(native.RoleCallVerbClaim)]
	if f.link != l.links || u.order > f.order || l.waitUntil(native.RoleCallVerbClaim).After(f.at) || l.placeUntil(f.order).After(f.at) {
		return false
	}
	return !slices.ContainsFunc(l.tries, func(t old_leaseTry) bool { return t.order > f.order })
}

func (l *old_lease) isAsking() bool {
	return l.known.who == old_leaseUnknown && l.isWanted() && (l.heard.kind != old_heardLost || l.heard.word != l.word.number)
}

func (l *old_lease) isRenewing() bool {
	return l.epoch() != 0 && l.isWanted() && l.rights.order != 0 && l.renewed.at.Before(l.rights.at.Add(l.limits.late))
}

func (l *old_lease) isDoubted() bool {
	return l.epoch() != 0 && l.lowered.order == l.looked.order && l.lowered.order > max(l.known.order, l.renewed.order)
}

func (l *old_lease) ownTurn(turn old_leaseTurn) old_leaseTurn {
	t := l.latest(native.RoleCallVerbClaim)
	switch {
	case l.known.who == old_leaseUnknown:
		return turn
	case l.epoch() != 0:
		cause := l.link.newest(l.adopted)
		if l.isDoubted() {
			cause = cause.newest(l.lowered)
		}
		if l.isRenewing() && l.beat.order > l.known.order {
			cause = cause.newest(l.beat)
		}
		if l.renewed.order > cause.order {
			return turn
		}
		return l.claimsAfter(turn, t, cause)
	case l.known.who == old_leaseTwin, l.heard.kind == old_heardPending && !l.isGoneSince(t):
		return l.pendingTurn(turn, t)
	}
	return l.claimsAfter(turn, t, l.link)
}

func (l *old_lease) pendingTurn(turn old_leaseTurn, t *old_leaseTry) old_leaseTurn {
	last, part := l.lastRefused(), uint32(0)
	since := last.at
	if t != nil {
		if t.order > last.order && !t.answer.isDefinite() {
			return l.claimsAfter(turn, t, old_moment{})
		}
		since, part = old_later(since, t.answered.at), t.part
	}
	turn.at, turn.is = since.Add(old_leaseDoubled(l.limits.repeat, 1+len(l.refusals()), l.limits.claimMost, part)), true
	if l.link.order > last.order && (t == nil || t.order < l.link.order) {
		turn.at = l.link.at
	}
	if l.isGoneSince(t) {
		turn.at = old_later(turn.at, l.paced())
	}
	return turn
}

type old_leaseQuestion struct {
	at      time.Time
	isFirst bool
	cause   uint64
}

func (l *old_lease) asks(since old_moment) old_leaseQuestion {
	r := l.latest(native.RoleCallVerbRead)
	if r == nil || r.order < since.order {
		return old_leaseQuestion{at: since.at, isFirst: true, cause: since.order}
	}
	q := old_leaseQuestion{at: l.again(r), cause: r.call.cause}
	switch {
	case !l.isPresent(r), !r.isOpen() && !r.answer.isDefinite():
	case !r.isOpen() && l.news.order > r.order:
		q.at, q.cause = l.news.at, l.news.order
	default:
		q.at = l.pauseAfter(r, l.looksSince(since.order))
	}
	return q
}

func (l *old_lease) forceLook(now time.Time) (q old_leaseQuestion, is bool) {
	if !l.isForcing() || l.isGivingUp(now) {
		return q, false
	}
	t, f := l.claimOfWord(), l.word.found
	since := f.old_moment
	switch {
	case f.order == 0:
		return l.asks(l.word.old_moment), true
	case f.epoch != 0:
		return q, false
	case t != nil && t.order > f.order:
		since = old_moment{order: t.order, at: l.again(t)}
		if r := l.latest(native.RoleCallVerbRead); t.answer.isRefusal() {
			since.at = old_later(l.paced(), l.pauseAfter(r, 1))
		}
	case l.isFoundFree():
		return q, false
	}
	since.at = old_later(since.at, l.holdUntil(native.RoleCallVerbClaim))
	return l.asks(since), true
}

func (l *old_lease) mayArrive() bool {
	return l.claimed.order != 0 && l.looked.at.Before(l.claimed.at.Add(l.limits.late))
}

func (l *old_lease) lookTurn(now time.Time, mail old_leaseMail) (turn old_leaseTurn) {
	turn.call = old_leaseCall{verb: native.RoleCallVerbRead}
	asks := func(q old_leaseQuestion) {
		turn.call.cause = max(turn.call.cause, q.cause)
		if !turn.is || q.at.Before(turn.at) {
			turn.at, turn.is = q.at, true
		}
	}
	var force old_leaseQuestion
	needs := func(is bool, since old_moment) {
		if !is || l.looked.order >= since.order {
			return
		}
		if r := l.latest(native.RoleCallVerbRead); r != nil && l.isPresent(r) && !r.answer.isDefinite() && since != l.word.old_moment {
			if since = l.looked; turn.isForForce && !force.isFirst {
				return
			}
		}
		asks(l.asks(since))
	}
	if l.ending.order != 0 {
		isUnsure := l.known.who == old_leaseUnknown || l.canStillWin()
		if turn.is, turn.passes = isUnsure && (mail.owed || !l.isWanted()), true; turn.is {
			turn.at = l.ending.at
			if r := l.latest(native.RoleCallVerbRead); r != nil && r.order > l.ending.order && l.isPresent(r) {
				turn.at = r.at.Add(old_leaseEndRepeat)
			}
		}
		return turn
	}
	if force, turn.isForForce = l.forceLook(now); turn.isForForce {
		asks(force)
	}
	if l.isAsking() {
		q := l.asks(l.known.old_moment)
		if q.isFirst {
			turn = old_leaseTurn{call: old_leaseCall{verb: native.RoleCallVerbRead}, passes: true}
		}
		asks(q)
	}
	isAway, live := !l.isWanted() || l.isBarred(), l.epoch() != 0
	needs(l.isBarred() && !l.barred.byRead, l.barred.old_moment)
	needs(!l.claims() && !live && l.canStillWin(), l.word.old_moment)
	needs(live && l.known.against != 0, l.known.old_moment)
	needs(isAway && l.mayArrive() && l.link.at.Sub(l.said) >= l.limits.repeat, l.link)
	needs((live || l.mayArrive()) && !l.isRenewing() && l.beat.at.Sub(l.said) >= l.limits.repeat, l.beat)
	return turn
}

func (l *old_lease) turns(now time.Time, mail old_leaseMail) []old_leaseTurn {
	look, release, claim := l.lookTurn(now, mail), l.releaseTurn(now, mail), l.claimTurn(now)
	switch {
	case look.passes && l.ending.order == 0, look.isForForce:
		return []old_leaseTurn{look, release, claim}
	case l.isWishOpen():
		return []old_leaseTurn{release, claim, look}
	}
	return []old_leaseTurn{release, look, claim}
}

func (l *old_lease) next(now time.Time, mail old_leaseMail) (due old_leaseDue) {
	wake := func(at time.Time) {
		if at.After(now) && (due.at.IsZero() || at.Before(due.at)) {
			due.at = at
		}
	}
	for i := range l.tries {
		if t := &l.tries[i]; t.isOpen() && l.isPresent(t) {
			due.await = append(due.await, t.number)
		}
	}
	if l.known.who == old_leaseUnknown && l.isWanted() {
		wake(l.known.at.Add(l.limits.loss))
	}
	if !l.canCall() {
		return due
	}
	place := l.placeUntil(l.orders)
	for _, turn := range l.turns(now, mail) {
		if !turn.is {
			continue
		}
		at := old_later(turn.at, l.holdUntil(turn.call.verb))
		if !turn.passes {
			at = old_later(at, place)
		}
		if at.After(now) {
			wake(at)
		} else if due.call.verb == "" {
			due.call = turn.call
		}
	}
	return due
}

func (l *old_lease) stillSince(now time.Time, mail old_leaseMail) (verb string, since time.Time, isNamed bool) {
	for _, turn := range l.turns(now, mail) {
		if !turn.is {
			continue
		}
		var at time.Time
		i := old_leaseVerb(turn.call.verb)
		w, u, t := l.waits[i], l.unsents[i], l.latest(turn.call.verb)
		isPaused := w.until().After(now)
		switch {
		case isPaused:
			at = w.at
		case t != nil && t.isOpen():
			at = t.silent
		case u.run != 0:
			at = u.since
		}
		if !at.IsZero() && (since.IsZero() || at.Before(since)) {
			verb, since, isNamed = turn.call.verb, at, isPaused
		}
	}
	return verb, since, isNamed
}
