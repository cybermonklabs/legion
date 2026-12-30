package nativeclient

import (
	"cmp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const claimSettles = 10 * time.Second

// try is one request that went out: when, over which connection, and the highest epoch that was known then.
type try struct {
	number uint64
	went   time.Time
	knew   uint64
	link   *link
}

type find struct {
	epoch uint64
	could []try
}

// record is what the answers have said of the lease: the highest epoch, whether it is over for this process, and
// the holder by the answer whose question, sent at asked, went out last.
type record struct {
	epoch  uint64
	over   bool
	holder *native.RoleLeaseHolder
	asked  time.Time
}

func (r record) ended(epoch uint64) bool {
	return epoch == 0 || epoch < r.epoch || epoch == r.epoch && r.over
}

func (r *record) end(epoch uint64) {
	if epoch >= r.epoch {
		r.epoch, r.over = epoch, true
	}
}

// takes takes in what an answer says of the lease, and says whether the holder goes by it. An answer without an
// epoch speaks of the highest one that was known when its question went. An epoch never comes back, so an answer
// that finds it gone is right however old its question is.
func (r *record) takes(sent try, v verdict) bool {
	epoch := cmp.Or(v.epoch, sent.knew)
	if !v.named || epoch < r.epoch {
		return false
	}
	if epoch > r.epoch {
		*r = record{epoch: epoch}
	}
	r.over = r.over || !v.own
	if sent.went.Before(r.asked) {
		return false
	}
	r.holder, r.asked = v.holder, sent.went
	return true
}

func without(tries []try, number uint64) []try {
	return slices.DeleteFunc(slices.Clone(tries), func(t try) bool { return t.number == number })
}

func (h *holder) goesOut(c *call) try {
	sent := try{number: c.open, went: c.went, knew: c.knew, link: h.link}
	switch c.verb {
	case native.RoleCallVerbClaim:
		h.lastClaim = sent
		h.out = append(slices.Clone(h.out), h.lastClaim)
		for _, other := range h.calls() {
			other.could = nil
		}
	case native.RoleCallVerbRead:
		c.could = nil
		if !slices.ContainsFunc(h.out, func(t try) bool { return !t.went.Before(c.went) }) {
			c.could = slices.Clone(h.out)
		}
	}
	return sent
}

func (h *holder) looked(asked time.Time, could []try, v verdict) {
	if v.own && v.epoch > h.known.epoch && !asked.Before(h.lookedAt) {
		h.unowned = append(h.unowned, find{epoch: v.epoch, could: could})
	}
	if asked.After(h.lookedAt) {
		h.lookedAt = asked
	}
	h.out = slices.DeleteFunc(slices.Clone(h.out), func(t try) bool { return !asked.Before(t.went.Add(claimSettles)) })
	h.settle()
}

func (h *holder) claimAnswered(number, epoch uint64) {
	h.out = without(h.out, number)
	for _, c := range h.calls() {
		c.could = without(c.could, number)
	}
	h.unowned = slices.DeleteFunc(h.unowned, func(f find) bool { return f.epoch == epoch })
	for i, f := range h.unowned {
		h.unowned[i].could = without(f.could, number)
	}
	h.settle()
}

func (h *holder) settle() {
	for _, f := range h.unowned {
		if len(f.could) == 1 {
			h.out = without(h.out, f.could[0].number)
		}
	}
	h.unowned = slices.DeleteFunc(h.unowned, func(f find) bool {
		return !slices.ContainsFunc(f.could, func(t try) bool { return slices.Contains(h.out, t) })
	})
}

// learns takes in what the answer to a request says. What it settles goes by what was known before it. The
// refusal of an earlier try names no holder, since a later one can still win: it says only that the epoch that
// was known when it went has gone to somebody else.
func (h *holder) learns(c *call, sent try, v verdict, isLast bool) verdict {
	switch c.verb {
	case native.RoleCallVerbRead:
		h.looked(sent.went, c.could, v)
	case native.RoleCallVerbClaim:
		if sent.went.After(h.renewed) {
			h.renewed = sent.went
		}
		h.claimAnswered(sent.number, v.epoch)
	}
	if !isLast && v.epoch == 0 {
		if v.named && !v.own {
			h.known.end(sent.knew)
		}
		return v
	}
	v.doubted = h.known.holder != nil && !h.standing().owns(h.known.holder) && sent.went.Before(h.known.asked)
	v.overtaken = !h.known.takes(sent, v)
	return v
}

func (h *holder) checkLease() {
	if h.hasLease() && h.known.ended(h.epoch) {
		h.superseded(h.now())
	}
}

func (h *holder) refusedLate(c *call) {
	h.forget(c)
	if !h.answers(c) || !h.wanted || h.ending || h.hasLease() {
		return
	}
	if o := h.known.holder; o != nil && o.Session != h.s.cfg.Session {
		h.endWish(c)
		h.lose(o)
		return
	}
	h.wish.blind = false
	h.claimSoon(h.now(), routine)
}

func (h *holder) searches() bool {
	owed := h.owes && len(h.ends) > 0
	return h.ending && len(h.out) > 0 && (owed || !h.wanted)
}

func (h *holder) nextLook() time.Time {
	at := h.endSince
	if !h.lastLook.IsZero() {
		at = h.lastLook.Add(h.lookPause)
	}
	if p := h.pauses[native.RoleCallVerbRead]; p.until.After(at) {
		return p.until
	}
	return at
}

func (h *holder) stopLooks() {
	for _, c := range h.looks {
		c.stop()
	}
	h.looks, h.lastLook = nil, time.Time{}
}
