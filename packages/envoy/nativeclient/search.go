package nativeclient

import (
	"cmp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const claimSettles = 10 * time.Second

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

type record struct {
	epoch  uint64
	over   bool
	holder *native.RoleLeaseHolder
	asked  time.Time
}

type bearing int

const (
	saysNothing bearing = iota
	counts
	doubted
	overtaken
)

func (r record) ended(epoch uint64) bool {
	return epoch == 0 || epoch < r.epoch || epoch == r.epoch && r.over
}

func (r *record) end(epoch uint64) {
	if epoch == r.epoch {
		r.over = true
	}
}

func (r *record) takes(sent try, v verdict) bearing {
	epoch, found := cmp.Or(v.epoch, sent.knew), counts
	switch {
	case !v.named:
		return saysNothing
	case epoch < r.epoch:
		return overtaken
	case epoch > r.epoch:
		if v.own && r.holder != nil && sent.went.Before(r.asked) {
			found = doubted
		}
		*r = record{epoch: epoch}
	}
	r.over = r.over || !v.own
	if sent.went.Before(r.asked) || v.own && r.over {
		return overtaken
	}
	r.holder, r.asked = v.holder, sent.went
	return found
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

func (h *holder) learns(c *call, sent try, v verdict, isLast bool) bearing {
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
		return saysNothing
	}
	return h.known.takes(sent, v)
}

func (h *holder) checkLease() {
	if h.hasLease() && h.known.ended(h.epoch) {
		h.superseded(h.now())
	}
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
