package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const claimSettles = 10 * time.Second

type try struct {
	number uint64
	went   time.Time
}

type find struct {
	epoch uint64
	could []try
}

type sighting struct {
	asked  time.Time
	epoch  uint64
	holder *native.RoleLeaseHolder
}

func (s sighting) overtakes(asked time.Time, epoch uint64) bool {
	return asked.Before(s.asked) && (epoch == 0 || s.epoch == 0 || epoch <= s.epoch)
}

func without(tries []try, number uint64) []try {
	return slices.DeleteFunc(slices.Clone(tries), func(t try) bool { return t.number == number })
}

func (h *holder) goesOut(c *call) {
	switch c.verb {
	case native.RoleCallVerbClaim:
		h.lastClaim = try{number: c.open, went: c.went}
		h.out = append(slices.DeleteFunc(slices.Clone(h.out), func(t try) bool { return !c.went.Before(t.went.Add(h.s.times.ClaimLate)) }), h.lastClaim)
		for _, other := range h.calls() {
			other.could = nil
		}
	case native.RoleCallVerbRead:
		c.could = nil
		if !slices.ContainsFunc(h.out, func(t try) bool { return !t.went.Before(c.went) }) {
			c.could = slices.Clone(h.out)
		}
	}
}

func (h *holder) looked(asked time.Time, could []try, epoch uint64) {
	if epoch > h.namedEpoch {
		h.namedEpoch = epoch
		if !asked.Before(h.lookedAt) {
			h.unowned = append(h.unowned, find{epoch: epoch, could: could})
		}
	}
	if asked.After(h.lookedAt) {
		h.lookedAt = asked
	}
	h.out = slices.DeleteFunc(slices.Clone(h.out), func(t try) bool { return !asked.Before(t.went.Add(claimSettles)) })
	h.settle()
}

func (h *holder) claimAnswered(number, epoch uint64) {
	h.namedEpoch = max(h.namedEpoch, epoch)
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

func (h *holder) sees(asked time.Time, epoch uint64, holder *native.RoleLeaseHolder) (counts bool) {
	if h.heard.overtakes(asked, epoch) {
		return false
	}
	if asked.Before(h.heard.asked) {
		asked = h.heard.asked
	}
	h.heard = sighting{asked: asked, epoch: epoch, holder: holder}
	return true
}

func (h *holder) refusedLate(c *call) {
	h.forget(c)
	if !h.answers(c) || !h.wanted || h.ending || h.hasLease() {
		return
	}
	if o := h.heard.holder; o != nil && o.Session != h.s.cfg.Session {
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
