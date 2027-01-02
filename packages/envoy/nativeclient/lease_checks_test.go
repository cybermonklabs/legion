package nativeclient

import (
	"cmp"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type checkedAnswer struct {
	asked, heard uint64
	who          leaseWho
	epoch        uint64
	handedBack   bool
	yields       bool
}

type checkedRelease struct {
	asked, heard uint64
	epoch        uint64
	isAnswered   bool
	isDone       bool
}

type leaseChecked struct {
	lease
	wrong func(what string)
	odd   func(what string)
	seen  leaseSeen

	lost      *lostCheck
	lostCalls map[uint64]*lostCall
	lostTold  int
	tellsLost bool
}

type leaseSeen struct {
	play   string
	events uint64
	at     time.Time
	mail   leaseMail
	step   leaseStance

	word, lostAt, rightsAt, barredAt uint64
	forcedFor, softFor, claimAsked   uint64
	toldAt, toldEpoch, heldFor       uint64
	ownEpoch                         uint64
	isBroken                         bool
	isWishOver                       bool
	kind                             leaseWordKind
	told                             leaseHeard
	barredIn                         uint64
	linkedAt, claimedAt, unnamedAt   time.Time
	isEnding                         bool

	answers  []checkedAnswer
	releases []checkedRelease
	gone     checkedGone
	calls    map[uint64]uint64
	over     map[uint64]uint64
	learned  map[uint64]moment
}

type checkedGone struct {
	epoch, heard uint64
	heartbeats   int
}

var leaseMoreChecks []func(c *leaseChecked, now time.Time) string

var leaseWrongs struct {
	sync.Mutex
	isTold map[string]bool
}

func (c *leaseChecked) tellsOnce(t testing.TB, play func() string) {
	c.seen.play = t.Name()
	c.odd = func(what string) { t.Errorf("%s: %s", what, play()) }
	c.wrong = func(what string) {
		leaseWrongs.Lock()
		defer leaseWrongs.Unlock()
		if leaseWrongs.isTold == nil {
			leaseWrongs.isTold = map[string]bool{}
		}
		if key := t.Name() + what; !leaseWrongs.isTold[key] {
			leaseWrongs.isTold[key] = true
			t.Errorf("%s: %s", what, play())
		}
	}
}

func (c *leaseChecked) notes(now time.Time) {
	if c.seen.events++; c.seen.calls == nil {
		c.seen.calls, c.seen.over, c.seen.learned = map[uint64]uint64{}, map[uint64]uint64{}, map[uint64]moment{}
	}
	c.seen.at = now
	if c.lost == nil {
		c.lost, c.lostCalls = newLostCheck(lostHolder(c.me), c.previous, now, false), map[uint64]*lostCall{}
	}
}

func (c *leaseChecked) checksLost(now time.Time) {
	if c.lost == nil {
		return
	}
	c.lost.passes(now)
	for _, what := range c.lost.wrong[c.lostTold:] {
		if c.tellsLost && c.wrong != nil {
			c.wrong("16: " + what)
		}
	}
	c.lostTold = len(c.lost.wrong)
}

func lostAnswerOf(a leaseAnswer) lostAnswer {
	x := lostAnswer{result: a.result, epoch: a.epoch, holder: lostHolder(a.holder), isLive: a.holder.session != "" && !a.isAway, handedBack: a.handedBack, wait: max(a.wait, time.Second)}
	switch {
	case a.isBarred():
		x.result = "not_allowed"
	case !a.isDefinite():
		x.result = "wait"
	}
	return x
}

func (c *leaseChecked) lostMail(now time.Time, epoch uint64, result string) {
	c.lost.answered(now, c.lost.goes(now, &lostCall{verb: "page", epoch: epoch}), lostAnswer{result: result})
}

func (c *leaseChecked) unsent(call leaseCall, part uint32, now time.Time) {
	c.notes(now)
	c.lost.isUnsent(now)
	c.lease.unsent(call, part, now)
}

func (c *leaseChecked) takes(out leaseOut) leaseOut {
	if out.mail != leaseNoStep {
		if c.seen.step = (leaseStance{step: out.mail, epoch: out.epoch}); out.mail == leaseHold {
			c.seen.step.link = c.links
		}
	}
	if c.wrong != nil && c.word.isLost && c.word.over.order == c.orders && c.known.who == leaseUnknown && c.looked.order > c.ousted.order {
		c.wrong("15: the wish ends without a name, though the look behind the superseded has its answer")
	}
	for _, w := range out.words {
		c.lost.hears(c.seen.at, map[leaseHeard]string{heardHeld: "held", heardPending: "pending", heardLost: "lost", heardNotAllowed: "not_allowed"}[w.kind])
		var x checkedAnswer
		if n := len(c.seen.answers); n != 0 {
			x = c.seen.answers[n-1]
		}
		switch isAnswered := c.seen.claimAsked > c.seen.word; {
		case w.kind == heardHeld:
			c.seen.isWishOver = c.seen.isWishOver || x.who == leaseOurs && x.asked > c.seen.word
		case w.kind != heardLost:
		case c.seen.isWishOver, c.seen.told != heardHeld,
			w.holder.session == "" && isAnswered,
			x.who.isTaken() && !x.yields && x.asked > c.seen.word && (isAnswered || c.waitUntil(native.RoleCallVerbClaim).After(c.seen.at)):
			c.seen.lostAt = c.seen.events
		}
		c.seen.told = w.kind
		if w.kind == heardHeld {
			c.seen.toldAt, c.seen.toldEpoch, c.seen.isBroken = c.seen.events, c.epoch(), false
		}
	}
	if c.wrong != nil && c.seen.isBroken && c.seen.told == heardHeld && c.epoch() > max(c.seen.ownEpoch, c.seen.toldEpoch) {
		c.wrong("11: a new hold follows another holder's, and the host has heard of neither")
	}
	c.seen.ownEpoch = max(c.seen.ownEpoch, c.epoch())
	return out
}

func (c *leaseChecked) claim(byForce bool, now time.Time) leaseOut {
	c.notes(now)
	c.seen.isWishOver = false
	if c.seen.word, c.seen.kind = c.seen.events, leaseClaims; byForce {
		c.seen.kind = leaseForces
	}
	c.lost.says(now, true, byForce)
	return c.takes(c.lease.claim(byForce, now))
}

func (c *leaseChecked) letsGo(back bool, now time.Time) leaseOut {
	c.notes(now)
	if c.seen.word, c.seen.kind, c.seen.told = c.seen.events, leaseReleases, heardNothing; back {
		c.seen.kind = leaseHandsBack
	}
	c.lost.says(now, false, false)
	return c.takes(c.lease.letsGo(back, now))
}

func (c *leaseChecked) connects(now time.Time) leaseOut {
	c.notes(now)
	c.seen.linkedAt = now
	c.lost.links(now, true)
	return c.takes(c.lease.connects(now))
}

func (c *leaseChecked) disconnects(now time.Time) leaseOut {
	c.notes(now)
	c.lost.links(now, false)
	return c.takes(c.lease.disconnects(now))
}

func (c *leaseChecked) changesRights(now time.Time) leaseOut {
	c.notes(now)
	c.seen.rightsAt = c.seen.events
	c.lost.changesRights(now)
	c.lost.links(now, false)
	return c.takes(c.lease.changesRights(now))
}

func (c *leaseChecked) beats(now time.Time) leaseOut {
	c.notes(now)
	c.seen.gone.heartbeats++
	return c.takes(c.lease.beats(now))
}

func (c *leaseChecked) waited(now time.Time) leaseOut {
	c.notes(now)
	return c.takes(c.lease.waited(now))
}

func (c *leaseChecked) finishes(bound time.Duration, now time.Time) leaseOut {
	c.notes(now)
	c.seen.isEnding = true
	c.lost.ends(now)
	return c.takes(c.lease.finishes(bound, now))
}

func (c *leaseChecked) answered(number uint64, a leaseAnswer, now time.Time) leaseOut {
	c.notes(now)
	t, isForWish, isRefusal, isRead := c.tried(number), false, false, false
	before := c.lease.clone()
	before.waited(now)
	isNamed := c.lost != nil && c.lost.who == lostOther && c.lost.asked > c.lost.word
	if t != nil && t.isOpen() && c.isPresent(t) && a.isDefinite() {
		c.notesAnswer(t.call, c.seen.calls[number], a)
		isRead = t.call.verb == native.RoleCallVerbRead
		isForWish = t.call.verb == native.RoleCallVerbClaim && t.call.word != 0 && c.seen.calls[number] > c.seen.word
		isRefusal = isForWish && c.seen.calls[number] == c.seen.claimAsked && c.endsWish(t.call, a)
	}
	if t != nil && t.isOpen() && c.isPresent(t) && a.result != "" && c.lostCalls[number] != nil {
		c.lost.answered(now, c.lostCalls[number], lostAnswerOf(a))
	}
	out := c.takes(c.lease.answered(number, a, now))
	c.seen.isWishOver = c.seen.isWishOver || isForWish && c.epoch() != 0
	if isRead && c.seen.calls[number] > c.seen.word && a.epoch != 0 && a.epoch == c.epoch() && !a.handedBack {
		c.seen.isWishOver = true
	}
	if isForWish && a.result == native.RoleClaimResultHeld && a.epoch == c.epoch() {
		c.seen.heldFor = c.seen.word
	}
	if c.wrong != nil && c.seen.heldFor == c.seen.word && c.seen.word != 0 && c.seen.toldAt < c.seen.word && c.seen.step.step == leaseHold {
		c.wrong("12: the host's word is answered with a hold, and the host has not heard held since")
	}
	if c.wrong != nil && before.isWishOpen() && !c.isWishOpen() && c.seen.calls[number] < c.seen.word && a.isDefinite() && !a.isBarred() && !isNamed {
		c.wrong("14: the answer to a call from before the host's word ends its wish")
	}
	if isRefusal && c.seen.told == heardLost {
		c.seen.lostAt = c.seen.events
	}
	return out
}

func (c *leaseChecked) mailEnds(e leaseMailEnd, now time.Time) leaseOut {
	c.notes(now)
	if e.isPage || e.rights == c.changes {
		c.notesEnd(e.epoch)
	}
	if e.isPage || e.rights == c.changes {
		c.lostMail(now, e.epoch, e.result)
	}
	return c.takes(c.lease.mailEnds(e, now))
}

func (c *leaseChecked) isNotAllowed(rights uint64, now time.Time) leaseOut {
	if c.notes(now); rights == c.changes {
		c.seen.barredAt, c.seen.barredIn = c.seen.events, rights
	}
	if rights == c.changes {
		c.lostMail(now, 0, "not_allowed")
	}
	return c.takes(c.lease.isNotAllowed(rights, now))
}

func (c *leaseChecked) sent(call leaseCall, part uint32, now time.Time) uint64 {
	if c.wrong != nil && c.seen.isEnding && call.verb == native.RoleCallVerbClaim {
		c.wrong("13: a claim goes after the program has begun to end")
	}
	c.notes(now)
	if c.wrong != nil && call.verb == native.RoleCallVerbRelease {
		if what := c.checksRelease(call.epoch, now); what != "" {
			c.wrong(what)
		}
	}
	if call.verb == native.RoleCallVerbClaim && call.word != 0 {
		switch isHard := call.mode == native.RoleClaimModeHard; {
		case !isHard && c.seen.forcedFor == call.word:
			c.seen.softFor = call.word
		case isHard && call.seen == 0 && !c.seen.unnamedAt.Equal(now) && c.wrong != nil:
			c.wrong("10: a claim by force without an epoch goes, and no soft one has just been refused without a name")
		case isHard && c.seen.softFor == call.word && c.wrong != nil:
			c.wrong("10: a claim by force goes after a soft one for the same word")
		case isHard:
			c.seen.forcedFor, c.seen.unnamedAt = call.word, time.Time{}
		}
	}
	if call.verb == native.RoleCallVerbClaim {
		c.seen.claimedAt = now
	}
	number := c.lease.sent(call, part, now)
	c.lostCalls[number] = c.lost.goes(now, &lostCall{verb: call.verb, epoch: cmp.Or(call.epoch, call.seen), isHard: call.mode == native.RoleClaimModeHard, names: call.previous, isSlow: call.isSlow})
	if c.seen.calls[number] = c.seen.events; call.verb == native.RoleCallVerbRelease {
		c.seen.releases = append(c.seen.releases, checkedRelease{asked: c.seen.events, epoch: call.epoch})
	}
	return number
}

func (c *leaseChecked) notesEnd(epoch uint64) {
	if c.seen.over[epoch] == 0 {
		c.seen.over[epoch] = c.seen.events
	}
}

func (c *leaseChecked) notesAnswer(call leaseCall, asked uint64, a leaseAnswer) {
	switch {
	case a.isBarred():
		c.seen.barredAt, c.seen.barredIn = c.seen.events, c.changes
		return
	case call.verb == native.RoleCallVerbRelease:
		if c.notesEnd(call.epoch); a.result == native.RoleEndResultClaimAgain && call.epoch > c.seen.gone.epoch {
			c.seen.gone = checkedGone{epoch: call.epoch, heard: c.seen.events}
		}
		for i := range c.seen.releases {
			if r := &c.seen.releases[i]; r.asked == asked {
				r.isAnswered, r.heard = true, c.seen.events
				r.isDone = a.result == native.RoleEndResultDone
			}
		}
		return
	}
	x := checkedAnswer{asked: asked, heard: c.seen.events, who: c.whoIs(a.holder), epoch: a.epoch, handedBack: a.handedBack}
	x.yields = x.who == leaseOther && (a.handedBack || a.isAway && call.verb == native.RoleCallVerbRead)
	if call.verb == native.RoleCallVerbClaim {
		c.seen.claimAsked = max(c.seen.claimAsked, asked)
	}
	switch {
	case a.result == native.RoleClaimResultHeld:
		if x.who = leaseOurs; asked > c.seen.barredAt {
			c.seen.barredAt = 0
		}
	case a.isRefusal() && x.who == leaseOurs:
		x.who = leaseNobody
	case a.isRefusal() && x.who == leaseNobody:
		if x.who = leaseHidden; call.mode != native.RoleClaimModeHard {
			c.seen.unnamedAt, c.seen.softFor = c.seen.at, 0
		}
	}
	for epoch := range c.seen.learned {
		if epoch < x.epoch {
			c.notesEnd(epoch)
		}
	}
	if x.epoch != 0 && (x.who != leaseOurs || x.handedBack) {
		c.notesEnd(x.epoch)
	}
	if x.epoch != 0 && c.seen.learned[x.epoch].order == 0 {
		c.seen.learned[x.epoch] = moment{order: c.seen.events, at: c.seen.at}
	}
	last := c.latest(native.RoleCallVerbClaim)
	isOvertaken := call.verb == native.RoleCallVerbClaim && last != nil && asked < c.seen.calls[last.number]
	for _, m := range c.seen.learned {
		isOvertaken = isOvertaken || m.order > asked
	}
	if x.who.isTaken() && (x.epoch > c.seen.ownEpoch || x.epoch == 0 && asked > c.seen.toldAt && !isOvertaken) || x.who == leaseNobody && x.epoch > c.seen.ownEpoch {
		c.seen.isBroken = true
	}
	c.seen.answers = append(c.seen.answers, x)
}

func (c *leaseChecked) isRefusedNow() bool {
	return c.seen.barredAt != 0 && c.seen.barredIn == c.changes
}

func (c *leaseChecked) endsWish(call leaseCall, a leaseAnswer) bool {
	who := c.whoIs(a.holder)
	if !a.isRefusal() || a.isBarred() || who != leaseOther && who != leaseNobody {
		return false
	}
	if call.mode == native.RoleClaimModeHard {
		return who == leaseOther && !a.handedBack && !a.isAway
	}
	return !a.handedBack || a.isAway
}

func (c *leaseChecked) isWantedAsSeen() bool {
	isOver := c.seen.told == heardLost && (c.seen.lostAt > c.seen.word || c.lost != nil && !c.lost.isOpen)
	return (c.seen.kind == leaseClaims || c.seen.kind == leaseForces) && !isOver
}

func (c *leaseChecked) lastSeen(by func(x checkedAnswer) uint64) (found checkedAnswer, is bool) {
	since := uint64(0)
	if c.seen.barredAt != 0 && c.seen.barredAt < c.seen.rightsAt {
		since = c.seen.rightsAt
	}
	for _, x := range c.seen.answers {
		if x.asked > since && (!is || by(x) >= by(found)) {
			found, is = x, true
		}
	}
	return found, is
}

func (c *leaseChecked) isFreeAsSeen() bool {
	for _, by := range []func(x checkedAnswer) uint64{
		func(x checkedAnswer) uint64 { return x.asked },
		func(x checkedAnswer) uint64 { return x.epoch },
	} {
		x, is := c.lastSeen(by)
		if c.seen.told == heardLost && (!is || x.who != leaseNobody && !x.yields) {
			return false
		}
		if is && (x.who.isTaken() && !x.yields || x.who == leaseOurs && !x.handedBack && c.seen.over[x.epoch] == 0) {
			return false
		}
	}
	return true
}

func (c *leaseChecked) next(now time.Time, mail leaseMail) leaseDue {
	c.checksLost(now)
	if c.seen.mail = mail; c.wrong != nil {
		for _, check := range []func(now time.Time) string{c.checksFree, c.checksHold, c.checksUnwanted, c.checksForgotten, c.checksEnd} {
			if what := check(now); what != "" {
				c.wrong(what)
			}
		}
	}
	if c.odd != nil {
		for _, check := range leaseMoreChecks {
			if what := check(c, now); what != "" {
				c.odd(what)
			}
		}
	}
	return c.lease.next(now, mail)
}

func (c *leaseChecked) comes(now time.Time, isIt func(call leaseCall) bool) bool {
	l := c.lease.clone()
	hasToWait := l.waitUntil(native.RoleCallVerbClaim).After(now) || l.waitUntil(native.RoleCallVerbRelease).After(now)
	for range 40 {
		due := l.next(now, c.seen.mail)
		switch {
		case due.call.verb != "" && isIt(due.call):
			return true
		case due.call.verb != "":
			l.sent(due.call, 0, now)
		case due.at.IsZero():
			return false
		default:
			now = due.at
			if slices.ContainsFunc(l.waited(now).words, func(n leaseNotice) bool { return n.kind == heardLost }) {
				return true
			}
		}
	}
	return hasToWait
}

func (c *leaseChecked) checksFree(now time.Time) string {
	claim := c.lease.latest(native.RoleCallVerbClaim)
	isClaiming := claim != nil && claim.isOpen() && c.isPresent(claim)
	if !c.isWantedAsSeen() || c.isRefusedNow() && c.seen.barredAt > c.seen.word || !c.isFreeAsSeen() || !c.canCall() || c.seen.isEnding || isClaiming {
		return ""
	}
	if c.comes(now, func(call leaseCall) bool {
		return call.verb == native.RoleCallVerbClaim || call.verb == native.RoleCallVerbRelease || c.seen.kind == leaseForces
	}) {
		return ""
	}
	return "1: the role is wanted, allowed and free, and no claim has a time"
}

func (c *leaseChecked) checksHold(time.Time) string {
	live := c.epoch()
	if live == 0 || !c.canCall() || c.seen.isEnding {
		return ""
	}
	if isHeld, runs := c.seen.told == heardHeld, c.seen.step == (leaseStance{step: leaseHold, epoch: live, link: c.links}); isHeld != runs {
		return fmt.Sprintf("2: the host's last word is held: %t, and the mail runs: %t", isHeld, runs)
	}
	return ""
}

func (c *leaseChecked) checksUnwanted(now time.Time) string {
	isAsked := c.isWantedAsSeen() && (!c.isRefusedNow() || c.seen.barredAt < c.seen.word)
	if !c.canCall() || c.seen.isEnding || isAsked && !c.isRefusedNow() {
		return ""
	}
	epoch := c.epoch()
	if x, is := c.lastSeen(func(x checkedAnswer) uint64 { return x.asked }); epoch == 0 && is && x.who == leaseOurs && !x.handedBack && c.seen.over[x.epoch] != 0 {
		isOver := c.seen.over[x.epoch] < x.asked
		isBeside := slices.ContainsFunc(c.seen.releases, func(r checkedRelease) bool {
			return (isOver || r.epoch == x.epoch) && r.isDone && r.asked < x.asked && r.heard > x.asked
		})
		if !isOver && !isBeside {
			return ""
		}
		if look := c.latest(native.RoleCallVerbRead); isBeside && look != nil && now.Before(look.at.Add(7*time.Minute)) {
			return ""
		}
		if !slices.ContainsFunc(c.seen.releases, func(r checkedRelease) bool {
			return r.asked > x.asked && (r.epoch == x.epoch && r.isAnswered || r.epoch > x.epoch && r.isDone)
		}) && !slices.ContainsFunc(c.seen.answers, func(y checkedAnswer) bool { return y.epoch > x.epoch && y.heard > x.heard }) {
			epoch = x.epoch
		}
	}
	if gone := c.seen.gone; epoch != c.epoch() && gone.epoch > epoch && gone.heartbeats < 2 && now.Before(c.seen.claimedAt.Add(c.times.ClaimLate)) {
		if x, _ := c.lastSeen(func(x checkedAnswer) uint64 { return x.asked }); x.heard < gone.heard {
			return ""
		}
	}
	isBusy := (c.seen.mail.owed || c.seen.mail.open) && c.seen.mail.by.IsZero() && c.seen.learned[epoch].order < c.seen.word
	if epoch == 0 || isBusy || c.comes(now, func(call leaseCall) bool {
		return call.verb == native.RoleCallVerbRelease && call.epoch == epoch || c.epoch() == 0 && call.verb == native.RoleCallVerbRead || isAsked && (call.verb == native.RoleCallVerbClaim || c.seen.kind == leaseForces)
	}) {
		return ""
	}
	return "4: an epoch is held that is not wanted or not allowed, and its release has no time"
}

func (c *leaseChecked) checksRelease(epoch uint64, now time.Time) string {
	isAgain := slices.ContainsFunc(c.seen.releases, func(r checkedRelease) bool { return r.epoch == epoch })
	if !c.seen.mail.owed && !c.seen.mail.open || c.isRefusedNow() || c.seen.isEnding || isAgain || c.seen.over[epoch] != 0 {
		return ""
	}
	by := c.seen.mail.by
	if m := c.seen.learned[epoch]; m.order > c.seen.word {
		by = later(m.at.Add(10*time.Second), c.seen.linkedAt.Add(5*time.Second))
	}
	if by.IsZero() || now.Before(by) {
		return "5: a release goes with something owed or open, before its epoch's latest time"
	}
	return ""
}

func (c *leaseChecked) checksEnd(now time.Time) string {
	if !c.seen.isEnding {
		return ""
	}
	isGone := c.epoch() == 0 && slices.ContainsFunc(c.seen.answers, func(x checkedAnswer) bool {
		return x.who.isTaken() && !slices.ContainsFunc(c.seen.answers, func(y checkedAnswer) bool {
			return y.who == leaseNobody && (y.asked > x.heard || y.asked > x.asked && y.epoch >= x.epoch)
		})
	}) ||
		!c.isWantedAsSeen() && slices.ContainsFunc(c.seen.releases, func(r checkedRelease) bool { return r.isDone })
	switch {
	case c.seen.step.step == leaseHold:
		return "13: the program ends, and the mail still runs"
	case c.seen.step.step == leaseDrop && !isGone:
		return "13: the program ends, and what is owed is dropped, though nobody else has the role"
	}
	hasLetGo := c.seen.kind == leaseReleases || c.seen.kind == leaseHandsBack
	if !hasLetGo || !c.canCall() || c.isRefusedNow() || c.bound < 4*time.Second || c.seen.mail.owed || c.seen.mail.open {
		return ""
	}
	verb, epoch := native.RoleCallVerbRelease, c.epoch()
	if c.known.who == leaseUnknown || c.canStillWin() {
		verb, epoch = native.RoleCallVerbRead, 0
	} else if epoch == 0 {
		return ""
	}
	if c.comes(now, func(call leaseCall) bool { return call.verb == verb && call.epoch == epoch }) {
		return ""
	}
	return fmt.Sprintf("13: the program ends, the host has let the role go, and no %s has a time", verb)
}

func (c *leaseChecked) checksForgotten(now time.Time) string {
	was, is := c.lease.clone(), c.lease.clone()
	is.forgets(now)
	a, b := was.next(now, c.seen.mail), is.next(now, c.seen.mail)
	switch {
	case was.mail() != is.mail():
		return "9: what is forgotten changes the mail"
	case a.call != b.call || !a.at.Equal(b.at):
		return "9: what is forgotten changes the calls"
	case !slices.Equal(was.tells(now), is.tells(now)):
		return "9: what is forgotten changes the words"
	}
	return ""
}
