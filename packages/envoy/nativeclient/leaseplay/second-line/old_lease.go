package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type old_leaseLimits struct {
	repeat, repeatMost, claimMost, quiet, late, loss time.Duration
}

func old_leaseDefaults() old_leaseLimits {
	return old_leaseLimits{
		repeat: 5 * time.Second, repeatMost: 30 * time.Second, claimMost: time.Minute,
		quiet: time.Minute, late: 12 * time.Minute, loss: 5 * time.Second,
	}
}

const (
	old_leaseMargin    = 10 * time.Second
	old_leaseEndRepeat = time.Second
	old_leaseWhole     = 1_000_000
)

type old_leaseWho int

const (
	old_leaseNobody old_leaseWho = iota
	old_leaseOurs
	old_leaseTwin
	old_leaseOther
	old_leaseHidden
	old_leaseUnknown
	old_leaseAgain
)

func (w old_leaseWho) isTaken() bool { return w == old_leaseTwin || w == old_leaseOther || w == old_leaseHidden }

type old_leaseHolder struct {
	session, process string
}

type old_leaseAnswer struct {
	result     string
	reason     string
	epoch      uint64
	holder     old_leaseHolder
	handedBack bool
	wait       time.Duration
}

func old_holderOf(h *native.RoleLeaseHolder) old_leaseHolder {
	if h == nil {
		return old_leaseHolder{}
	}
	return old_leaseHolder{session: h.Session, process: h.ClientInstanceID}
}

func old_claimAnswerOf(a native.RoleClaimAnswer) old_leaseAnswer {
	return old_leaseAnswer{result: a.Result, reason: a.Reason, epoch: a.HolderEpoch, holder: old_holderOf(a.Holder), wait: waitOf(a.RetryAfterMs).wait}
}

func old_readAnswerOf(a native.RoleLeaseRead) old_leaseAnswer {
	return old_leaseAnswer{
		result: string(a.Result), epoch: a.HolderEpoch, holder: old_holderOf(a.Holder),
		handedBack: a.Holder != nil && a.Holder.HandedBack, wait: waitOf(a.RetryAfterMs).wait,
	}
}

func old_endAnswerOf(a native.RoleEndAnswer) old_leaseAnswer {
	return old_leaseAnswer{result: a.Result, wait: waitOf(a.RetryAfterMs).wait}
}

func (a old_leaseAnswer) isDefinite() bool {
	return a.result != "" && a.result != native.RoleClaimResultUnavailable
}

func (a old_leaseAnswer) isRefusal() bool { return a.reason == native.RoleClaimRefusalHeldByOther }

func (a old_leaseAnswer) isBarred() bool {
	return a.reason == native.RoleClaimRefusalNotAllowed || a.result == string(native.LeaseResultNotAllowed)
}

type old_moment struct {
	order uint64
	at    time.Time
}

func (m old_moment) newest(n old_moment) old_moment {
	if n.order > m.order {
		return n
	}
	return m
}

type old_leaseWordKind int

const (
	old_leaseSaidNothing old_leaseWordKind = iota
	old_leaseClaims
	old_leaseForces
	old_leaseReleases
	old_leaseHandsBack
)

type old_leaseWord struct {
	old_moment
	number uint64
	kind   old_leaseWordKind
	held   bool
	served old_moment
	found  old_leaseFound
	over   old_moment
	isLost bool
}

type old_leaseFound struct {
	old_moment
	link  uint64
	epoch uint64
}

type old_leaseHeard int

const (
	old_heardNothing old_leaseHeard = iota
	old_heardHeld
	old_heardPending
	old_heardLost
	old_heardNotAllowed
)

type old_leaseNotice struct {
	old_moment
	kind   old_leaseHeard
	holder old_leaseHolder
	word   uint64
}

type old_leaseKnown struct {
	old_moment
	epoch      uint64
	isFreed    bool
	who        old_leaseWho
	holder     old_leaseHolder
	named      uint64
	call       uint64
	refusal    uint64
	isNewcomer bool
	against    uint64
}

type old_leaseEnd struct {
	epoch, order uint64
}

type old_leaseCall struct {
	verb, mode, previous string
	epoch, seen          uint64
	word                 uint64
	cause                uint64
}

type old_leaseTry struct {
	old_moment
	number, link, rights uint64
	call                 old_leaseCall
	part                 uint32
	run                  int
	first, silent        time.Time
	knew                 uint64
	who                  old_leaseWho
	holder               old_leaseHolder
	could                []uint64
	answer               old_leaseAnswer
	answered             old_moment
	isFirst              bool
}

func (t *old_leaseTry) isOpen() bool { return t.answered.order == 0 }

func (t *old_leaseTry) isBlind() bool {
	return t.call.mode == native.RoleClaimModeHard && t.call.seen == 0
}

func (t *old_leaseTry) held() uint64 {
	if t.who == old_leaseOurs {
		return t.knew
	}
	return 0
}

type old_leaseFollowed struct {
	reason, went time.Time
	part         uint32
}

type old_leaseAsked struct{ went, cause, news uint64 }

type old_leaseFind struct {
	epoch uint64
	could []uint64
}

type old_leaseWait struct {
	at   time.Time
	wait time.Duration
	part uint32
}

type old_leaseUnsent struct {
	old_moment
	since time.Time
	link  uint64
	run   int
	part  uint32
}

type old_leaseMail struct {
	owed, open bool
	by         time.Time
}

type old_leaseMailEnd struct {
	epoch, rights uint64
	result        string
	isPage        bool
}

type old_leaseStep int

const (
	old_leaseNoStep old_leaseStep = iota
	old_leaseHold
	old_leaseSuspend
	old_leaseLeave
	old_leaseDrop
)

type old_leaseStance struct {
	step        old_leaseStep
	epoch, link uint64
}

type old_leaseOut struct {
	mail  old_leaseStep
	epoch uint64
	words []old_leaseNotice
}

type old_leaseDue struct {
	call  old_leaseCall
	at    time.Time
	await []uint64
}

type old_lease struct {
	limits   old_leaseLimits
	me       old_leaseHolder
	previous string
	wasHeld  bool

	word          old_leaseWord
	heard, denied old_leaseNotice
	known         old_leaseKnown
	ends          []old_leaseEnd
	restored      old_leaseRestored
	news          old_moment

	tries   []old_leaseTry
	numbers uint64
	orders  uint64
	finds   []old_leaseFind
	waits   [3]old_leaseWait
	unsents [3]old_leaseUnsent

	gone     old_moment
	followed []old_leaseFollowed
	pending  old_moment
	refused  []old_moment
	asked    []old_leaseAsked

	said                              time.Time
	claimed                           old_moment
	looked, renewed, adopted, lowered old_moment
	lost                              old_moment
	beat, link, rights, ending        old_moment
	links, changes, linkRights        uint64
	isOnline                          bool
	barred                            old_leaseBarred
}

type old_leaseRestored struct {
	old_moment
	epoch, highest uint64
}

type old_leaseBarred struct {
	old_moment
	rights uint64
	byRead bool
}

func old_newLease(session, process, previous string, limits old_leaseLimits) old_lease {
	return old_lease{limits: limits, me: old_leaseHolder{session: session, process: process}, previous: previous, changes: 1}
}

func (l *old_lease) clone() old_lease {
	c := *l
	c.ends = slices.Clone(l.ends)
	c.tries = slices.Clone(l.tries)
	for i := range c.tries {
		c.tries[i].could = slices.Clone(c.tries[i].could)
	}
	c.finds = slices.Clone(l.finds)
	for i := range c.finds {
		c.finds[i].could = slices.Clone(c.finds[i].could)
	}
	c.followed, c.refused, c.asked = slices.Clone(l.followed), slices.Clone(l.refused), slices.Clone(l.asked)
	return c
}

func (l *old_lease) now(at time.Time) old_moment { return old_moment{order: l.orders, at: at} }

func (l *old_lease) latest(verb string) *old_leaseTry {
	for i := len(l.tries) - 1; i >= 0; i-- {
		if l.tries[i].call.verb == verb {
			return &l.tries[i]
		}
	}
	return nil
}

func (l *old_lease) tried(number uint64) *old_leaseTry {
	if i := slices.IndexFunc(l.tries, func(t old_leaseTry) bool { return t.number == number }); i >= 0 {
		return &l.tries[i]
	}
	return nil
}

func (l *old_lease) isMe(h old_leaseHolder) bool {
	return h.session == l.me.session && h.process == l.me.process
}

func (l *old_lease) whoIs(h old_leaseHolder) old_leaseWho {
	switch {
	case h.session == "":
		return old_leaseNobody
	case l.isMe(h):
		return old_leaseOurs
	case h.session == l.me.session:
		return old_leaseTwin
	}
	return old_leaseOther
}

func (l *old_lease) epoch() uint64 {
	if l.known.who == old_leaseOurs {
		return l.known.epoch
	}
	return 0
}

func (l *old_lease) isEnded(epoch uint64) bool {
	return epoch < l.known.epoch || epoch == l.known.epoch && l.known.who != old_leaseOurs
}

func (l *old_lease) endedBefore(epoch uint64, t *old_leaseTry) bool {
	return epoch < t.knew || slices.ContainsFunc(l.ends, func(e old_leaseEnd) bool { return e.epoch == epoch && e.order < t.order })
}

func (l *old_lease) claims() bool { return l.word.kind == old_leaseClaims || l.word.kind == old_leaseForces }

func (l *old_lease) isWishOpen() bool { return l.claims() && l.word.over.order == 0 }

func (l *old_lease) isForcing() bool {
	return l.isWishOpen() && l.word.kind == old_leaseForces && l.word.served.order == 0
}

func (l *old_lease) hasLost() bool {
	return l.heard.kind == old_heardLost && l.heard.word == l.word.number && (l.word.isLost || l.word.over.order <= l.heard.order)
}

func (l *old_lease) isWanted() bool { return l.claims() && (l.isWishOpen() || !l.hasLost()) }

func (l *old_lease) isUnknownTooLong(now time.Time) bool {
	return l.known.who == old_leaseUnknown && !now.Before(l.known.at.Add(l.limits.loss))
}

func (l *old_lease) isBarred() bool { return l.barred.rights == l.changes }

func (l *old_lease) isReleaseOut(epoch uint64) bool {
	return slices.ContainsFunc(l.tries, func(t old_leaseTry) bool {
		return t.call.verb == native.RoleCallVerbRelease && t.call.epoch == epoch && t.isOpen()
	})
}

func (l *old_lease) isAdrift() bool { return l.epoch() != 0 && l.isReleaseOut(l.epoch()) }

func (l *old_lease) isRestoredHeld() bool {
	r := l.restored
	if r.epoch == 0 || r.highest != l.known.epoch || l.looked.order > r.order || l.epoch() != 0 {
		return false
	}
	return !slices.ContainsFunc(l.tries, func(t old_leaseTry) bool {
		return t.call.verb == native.RoleCallVerbRelease && t.call.epoch == r.epoch && t.answered.order > r.order && t.answer.isDefinite()
	})
}

func (l *old_lease) isGivingUp(now time.Time) bool {
	return l.isAdrift() || l.isRestoredHeld() && l.restored.epoch == l.known.epoch &&
		(l.isReleaseOut(l.restored.epoch) || !l.waitUntil(native.RoleCallVerbRelease).After(now))
}

func (l *old_lease) canWin(t *old_leaseTry) bool {
	if t.call.verb != native.RoleCallVerbClaim || t.answer.isDefinite() || !l.looked.at.Before(t.at.Add(old_leaseMargin)) {
		return false
	}
	return !slices.ContainsFunc(l.finds, func(f old_leaseFind) bool {
		return slices.Contains(f.could, t.number) && !slices.ContainsFunc(f.could, func(number uint64) bool {
			other := l.tried(number)
			return number != t.number && (other == nil || !other.answer.isDefinite() || other.answer.epoch == f.epoch)
		})
	})
}

func (l *old_lease) canStillWin() bool {
	return slices.ContainsFunc(l.tries, func(t old_leaseTry) bool { return l.canWin(&t) })
}

func (l *old_lease) forgets(now time.Time) {
	named := map[uint64]bool{}
	l.finds = slices.DeleteFunc(l.finds, func(f old_leaseFind) bool {
		return !slices.ContainsFunc(f.could, func(number uint64) bool {
			t := l.tried(number)
			return t != nil && !t.answer.isDefinite() && l.looked.at.Before(t.at.Add(old_leaseMargin))
		})
	})
	for _, f := range l.finds {
		for _, number := range f.could {
			named[number] = true
		}
	}
	last := map[string]uint64{}
	var ofWord, old uint64
	isOld := func(t *old_leaseTry) bool { return now.Sub(t.at) >= l.limits.late }
	for i := range l.tries {
		t := &l.tries[i]
		last[t.call.verb] = t.number
		switch {
		case t.call.verb == native.RoleCallVerbRead && t.isOpen():
			for _, number := range t.could {
				named[number] = true
			}
		case t.call.verb == native.RoleCallVerbClaim:
			if t.call.word == l.word.number {
				ofWord = t.number
			}
			if isOld(t) && l.canWin(t) {
				old = t.number
			}
		}
	}
	l.tries = slices.DeleteFunc(l.tries, func(t old_leaseTry) bool {
		switch {
		case last[t.call.verb] == t.number, t.number == ofWord, t.number == old:
			return false
		case named[t.number]:
			return isOld(&t) && !t.answer.isDefinite()
		case t.call.verb == native.RoleCallVerbClaim:
			return isOld(&t) || t.answer.isDefinite() || !t.isOpen() && !l.canWin(&t)
		case t.call.verb == native.RoleCallVerbRelease:
			return t.call.epoch != l.epoch() && t.call.epoch != l.restored.epoch
		}
		return !t.isOpen() || t.link != l.links || isOld(&t)
	})
	l.ends = slices.DeleteFunc(l.ends, func(e old_leaseEnd) bool {
		return e.epoch < l.known.epoch && !slices.ContainsFunc(l.tries, func(t old_leaseTry) bool { return t.isOpen() && t.knew == e.epoch })
	})
}
