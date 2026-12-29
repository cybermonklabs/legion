package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type try struct {
	number uint64
	went   time.Time
}

type look struct {
	asked time.Time
	epoch uint64
}

type sighting struct {
	asked  time.Time
	holder *native.RoleLeaseHolder
}

func unsettled(out []try, asked time.Time, settles time.Duration, found look, answered uint64) []try {
	left := slices.DeleteFunc(slices.Clone(out), func(t try) bool { return !asked.Before(t.went.Add(settles)) })
	if len(left) == 1 && found.epoch > answered && found.asked.After(left[0].went) {
		return nil
	}
	return left
}

func (h *holder) settle() {
	h.out = unsettled(h.out, h.lookedAt, h.s.times.End, h.found, h.answeredEpoch)
}

func (h *holder) looked(asked time.Time, epoch uint64) {
	if asked.After(h.lookedAt) {
		h.lookedAt = asked
	}
	if epoch > h.found.epoch {
		h.found = look{asked: asked, epoch: epoch}
	}
	h.settle()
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
	return h.ending && len(h.out) > 0 && (owed || !h.wanted && !h.hasLease())
}

func (h *holder) nextLook() time.Time {
	at := h.endSince
	if !h.lastLook.IsZero() {
		at = h.lastLook.Add(min(h.s.times.PauseLeast, h.endUntil.Sub(h.endSince)/4))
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
