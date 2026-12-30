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

type newest struct {
	epoch uint64
	from  []try
}

type sighting struct {
	asked  time.Time
	holder *native.RoleLeaseHolder
}

func without(tries []try, number uint64) []try {
	return slices.DeleteFunc(slices.Clone(tries), func(t try) bool { return t.number == number })
}

func (h *holder) looked(asked time.Time, epoch uint64) {
	if epoch > max(h.found.epoch, h.answeredEpoch) {
		h.found = newest{epoch: epoch}
		if !asked.Before(h.lookedAt) && !slices.ContainsFunc(h.out, func(t try) bool { return !t.went.Before(asked) }) {
			h.found.from = h.out
		}
		h.settle()
	}
	if asked.After(h.lookedAt) {
		h.lookedAt = asked
	}
	h.out = slices.DeleteFunc(slices.Clone(h.out), func(t try) bool { return !asked.Before(t.went.Add(claimSettles)) })
}

func (h *holder) claimAnswered(number, epoch uint64) {
	h.answeredEpoch = max(h.answeredEpoch, epoch)
	h.out, h.found.from = without(h.out, number), without(h.found.from, number)
	if epoch == h.found.epoch {
		h.found.from = nil
	}
	h.settle()
}

func (h *holder) settle() {
	if len(h.found.from) == 1 {
		h.out = without(h.out, h.found.from[0].number)
	}
}

func (h *holder) sees(asked time.Time, holder *native.RoleLeaseHolder) {
	if !asked.Before(h.heard.asked) {
		h.heard = sighting{asked: asked, holder: holder}
	}
}

func (h *holder) refusedLate(c *call) {
	h.forget(c)
	if !h.answers(c) || !h.wanted || h.ending || h.hasLease() || h.claimIsDue() {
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
	owed := h.owes && (len(h.ends) > 0 || h.row.busy())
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
