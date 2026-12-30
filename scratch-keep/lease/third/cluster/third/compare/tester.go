// Written by refresh.py from captures/tester.newest.txt. Each declaration below is that file's own text, with
// time.Now() replaced by answerClock.
package main

import (
	"strings"
	"testing"
	"time"

	native "thirdcomparison/compare/wire"
)

const (
	mySession   = "self"
	myProcess   = "process"
	nobodyKnown = "nobody"
	mineKnown   = mySession
	againKnown  = "nobody, and the library may claim again"
	twinKnown   = "another process of the session"
	unseenKnown = "a session that this one may not see"
)

type request struct {
	Verb  string
	At    time.Time
	Epoch uint64
}

// lateCall has the fields that known.takes reads.
type lateCall struct {
	q       request
	knew    uint64
	holder  string
	raw     []byte
	wasOver bool
}

var answerClock time.Time

type known struct {
	top     uint64
	over    bool
	holder  string
	asked   time.Time
	asks    time.Time
	within  time.Duration
	either  bool
	by      string
	since   time.Time
	refusal time.Time
	// released says that the epoch ended because a read showed it as released: nobody else has had the role since.
	released bool
	// superseded says that a service has ended the epoch for a newer one: the host has to hear of the loss (rule 8).
	superseded bool
	// at is the epoch under which the holder was named, or 0 where an answer named the holder alone.
	at uint64
	// goneAt is the epoch that a read has shown as released, and goneSince when that was heard last: a read from before that
	// names a holder under it may count or not.
	goneAt    uint64
	goneSince time.Time
	// both says that two reads under one epoch crossed: a library may leave out the answer to the older question.
	both bool
	// refusedAt is when the last refusal in the name of another session, or of another process of this one, came.
	refusedAt time.Time
}

func lateHolder(h *native.RoleLeaseHolder) string {
	switch {
	case h == nil || h.HandedBack && h.Session == mySession:
		return nobodyKnown
	case h.Session == mySession && h.ClientInstanceID != myProcess:
		return twinKnown
	}
	return h.Session
}

func refusedFor(h *native.RoleLeaseHolder) string {
	if h == nil {
		return unseenKnown
	}
	return lateHolder(h)
}

func (k *known) takes(t *testing.T, c *lateCall, isLast bool) {
	switch c.q.Verb {
	case native.RoleCallVerbClaim:
		a, err := native.DecodeRoleClaimAnswer(c.raw)
		switch {
		case err != nil:
			t.Fatal(err)
		case a.Result == native.RoleClaimResultHeld:
			if a.HolderEpoch < k.top && c.knew == k.top && k.isMine() {
				k.over, k.holder, k.by = true, againKnown, c.q.Verb
			}
			k.names(c, a.HolderEpoch, mineKnown)
		case a.Result == native.RoleClaimResultRefused && lateHolder(a.Holder) == mineKnown:
		case a.Result == native.RoleClaimResultRefused && isLast:
			mine := c.knew == k.top && k.holder == mineKnown && !k.over
			if c.knew == k.top && refusedFor(a.Holder) != nobodyKnown {
				k.refusedAt = answerClock
			}
			if holder := refusedFor(a.Holder); c.knew == k.top && holder != c.holder && holder != nobodyKnown && !c.q.At.Before(k.refusal) {
				k.holder, k.at, k.over, k.by, k.asked, k.refusal = holder, 0, true, c.q.Verb, answerClock, c.q.At
			} else {
				k.names(c, 0, holder)
			}
			k.asks = time.Time{}
			if mine && k.holder == mineKnown && lateHolder(a.Holder) != mineKnown {
				k.over, k.holder, k.by = true, "", c.q.Verb
			}
		case a.Result == native.RoleClaimResultRefused && (!k.over || k.holder != ""):
			k.asks, k.within = answerClock, 0
			if c.knew == k.top && k.holder == mineKnown && !k.over {
				k.over, k.holder, k.by, k.within, k.superseded = true, "", "an earlier try of a "+c.q.Verb, 5*time.Second, true
			}
		}
	case native.RoleCallVerbRead:
		before := *k
		defer func() {
			changed := k.top != before.top || k.holder != before.holder || k.over != before.over
			a, _ := native.DecodeRoleLeaseRead(c.raw)
			k.either = !isLast && (before.either || changed) || isLast && before.either && !changed && a.HolderEpoch != k.top || k.both
		}()
		a, err := native.DecodeRoleLeaseRead(c.raw)
		switch {
		case err != nil:
			t.Fatal(err)
		case a.Result == native.LeaseResultUnavailable:
			return
		default:
			k.names(c, a.HolderEpoch, lateHolder(a.Holder))
		}
		if !c.q.At.Before(k.asks) {
			k.asks = time.Time{}
		}
	case native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRelease:
		switch text := string(c.raw); {
		case strings.Contains(text, `"`+native.RoleEndResultSuperseded+`"`):
			k.ends(c, "")
		case strings.Contains(text, `"`+native.RoleEndResultClaimAgain+`"`):
			k.ends(c, againKnown)
		case c.q.Verb == native.RoleCallVerbRelease && strings.Contains(text, `"`+native.RoleEndResultDone+`"`):
			if k.ends(c, nobodyKnown); c.wasOver && c.knew == k.top && k.over && c.q.Epoch <= k.top && k.holder != mineKnown {
				k.holder, k.by = nobodyKnown, c.q.Verb
			}
		}
	}
}

func (k known) isMine() bool { return k.holder == mineKnown && !k.over }

func (k *known) names(c *lateCall, epoch uint64, holder string) {
	switch {
	case k.lowers(c, epoch):
		if !k.isMine() && holder != mineKnown && !c.q.At.Before(k.asked) && !c.q.At.Before(k.refusedAt) && (holder == nobodyKnown || epoch != k.goneAt || !c.q.At.Before(k.goneSince)) {
			k.holder, k.at, k.asked, k.by, k.released = holder, epoch, c.q.At, c.q.Verb, false
			if holder == nobodyKnown {
				k.goneAt, k.goneSince = epoch, answerClock
			}
		}
	case epoch > k.top:
		*k = known{top: epoch, at: epoch, holder: holder, asked: c.q.At, over: holder != mineKnown, by: c.q.Verb}
	case epoch != 0 && epoch == k.top && holder == nobodyKnown:
		k.goneAt, k.goneSince = epoch, answerClock
		if k.over && k.at != epoch && c.q.At.Before(k.asked) {
			return
		}
		k.both = k.over && k.holder != nobodyKnown && c.q.At.Before(k.asked)
		k.over, k.holder, k.by, k.released, k.at = true, nobodyKnown, c.q.Verb, !k.over || k.released, epoch
		if c.q.At.After(k.asked) {
			k.asked = c.q.At
		}
	case epoch != 0 && epoch == k.goneAt && c.q.At.Before(k.goneSince):
		k.both = k.both || !c.q.At.Before(k.asked)
	case epoch == 0 && c.knew == k.top && holder == nobodyKnown && k.holder == mineKnown && !k.over:
		k.over, k.holder, k.by = true, nobodyKnown, c.q.Verb
	case epoch == 0 && c.knew != k.top, epoch != 0 && epoch < k.top, c.q.At.Before(k.asked), holder == mineKnown && k.over:
	default:
		k.both = false
		k.holder, k.at, k.asked, k.over, k.by = holder, epoch, c.q.At, k.over || holder != mineKnown, c.q.Verb
	}
}

func (k *known) ends(c *lateCall, holder string) {
	if c.q.Epoch == k.top && !k.over {
		k.superseded = holder == ""
		k.over, k.holder, k.by = true, holder, c.q.Verb
	}
}

func (k known) lowers(c *lateCall, epoch uint64) bool {
	return c.q.Verb == native.RoleCallVerbRead && epoch != 0 && epoch < k.top && c.knew == k.top
}
