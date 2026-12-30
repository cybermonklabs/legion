package nativeclient

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type purpose int

const (
	routine purpose = iota
	afterLoss
	beforeForce
	afterBlind
	afterNoLease
	atHeartbeat
	atEnd
	beside
	renewal
)

type call struct {
	verb  string
	key   string
	why   purpose
	wish  int
	epoch uint64
	knew  uint64
	body  func() ([]byte, error)
	read  func(raw []byte) (verdict, error)
	react func(verdict)

	since  time.Time
	went   time.Time
	paused bool
	stale  bool
	over   bool
	blind  bool
	once   bool
	tries  int
	at     time.Time
	open   uint64
	could  []try

	overtaken bool
	cancel    context.CancelFunc
}

type pause struct{ since, until time.Time }

func (c *call) stop() {
	if c.cancel != nil {
		c.cancel()
	}
	c.open, c.cancel = 0, nil
}

func (c *call) looks() bool {
	return c.verb == native.RoleCallVerbRead && (c.why == routine || c.why == atHeartbeat)
}

func (c *call) again(now time.Time) {
	c.stop()
	c.at = now
}

func (h *holder) due(c *call) time.Time {
	if c.why == atEnd && c.open != 0 {
		return h.endUntil
	}
	if c.why == afterLoss && h.outlived(c) && c.once {
		return c.at
	}
	if h.needless(c) {
		if c.open == 0 {
			return time.Time{}
		}
		return c.went.Add(h.s.times.Repeat)
	}
	if p := h.pauses[c.key]; p.until.After(c.at) {
		return p.until
	}
	return c.at
}

func (h *holder) begin(c *call, now time.Time) *call {
	c.since = h.silent[c.key]
	if p := h.pauses[c.key]; p.until.After(now) {
		c.since, c.paused = p.since, true
	}
	return c
}

func (h *holder) pause(c *call, until, now time.Time) {
	maps.DeleteFunc(h.pauses, func(_ string, p pause) bool { return !p.until.After(now) })
	if !h.pauses[c.key].until.After(until) {
		h.pauses[c.key] = pause{since: c.since, until: until}
	}
}

func (h *holder) send(c *call, now time.Time) {
	if h.due(c).After(now) {
		return
	}
	if c.open != 0 {
		h.lastCall = lastCall{verb: c.verb, answer: "none", at: now}
		c.paused = false
	}
	c.stop()
	switch {
	case h.needless(c):
		h.forget(c)
		return
	case c.blind && !c.went.IsZero():
		h.forget(c)
		h.askBlindly()
		return
	case c.once && !c.went.IsZero():
		h.forget(c)
		return
	}
	if c.since.IsZero() {
		c.since = now
	}
	c.went, c.knew = now, h.epoch
	if c.key == c.verb {
		h.silent[c.key] = c.since
	}
	if h.unheard[c.key].IsZero() {
		h.unheard[c.key] = now
	}
	if c == h.reading {
		h.pushedNow = false
	}
	c.tries++
	wait := h.s.spread(doubled(h.s.times.Repeat, c.tries-1, h.s.times.RepeatMost*4/5))
	c.at = now.Add(wait)
	body, err := c.body()
	if err != nil {
		h.log().Error("a role call cannot be written", "call", c.verb, "error", err)
		return
	}
	if c.verb == native.RoleCallVerbClaim {
		if c.why != afterNoLease && h.leaseGone && h.quiet(now) {
			h.agains = 0
		}
		if c.why == afterNoLease || h.leaseGone && !h.wish.open {
			h.lastAgain = now
		}
	}
	pending, err := h.link.call(c.verb, body)
	if errors.Is(err, errOver) {
		return
	}
	if err != nil {
		h.log().Warn("a role call cannot be sent", "call", c.verb, "error", err)
		return
	}
	h.tries++
	c.open = h.tries
	h.goesOut(c)
	lasts := wait
	if c.verb == native.RoleCallVerbClaim {
		lasts = h.s.times.ClaimLate
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if c.why == atEnd || c.why == afterLoss {
		ctx, cancel = context.WithCancel(h.s.ctx)
	} else {
		ctx, cancel = h.s.clock.WithTimeout(h.s.ctx, lasts)
	}
	if c.verb != native.RoleCallVerbClaim {
		c.cancel = cancel
	}
	if c.verb == native.RoleCallVerbRelease {
		h.releasesOut++
	}
	sent, over := try{number: c.open, went: now}, h.link
	h.s.work.Go(func() {
		defer cancel()
		raw, err := pending.Answer(ctx)
		h.post(func() {
			if c.verb == native.RoleCallVerbClaim && c.open != sent.number {
				h.answeredLate(c, sent, over, raw, err)
				return
			}
			h.answered(c, sent.number, raw, err)
		})
	})
}

func (h *holder) answeredLate(c *call, sent try, over *link, raw []byte, err error) {
	if err != nil || over.replaced() {
		return
	}
	a, err := native.DecodeRoleClaimAnswer(raw)
	if err != nil {
		return
	}
	isLast, waits := sent.number == h.lastClaim.number, a.Result == native.RoleClaimResultUnavailable
	switch {
	case waits && !isLast:
	case waits, a.HolderEpoch > h.dead, isLast && slices.Contains(h.calls(), c):
		c.open, c.went = sent.number, sent.went
		h.answered(c, sent.number, raw, nil)
	default:
		h.claimAnswered(sent.number, a.HolderEpoch)
	}
}

func (h *holder) needless(c *call) bool {
	switch c.verb {
	case native.RoleCallVerbCatchup:
		return c.stale
	case native.RoleCallVerbClaim:
		return !h.wanted || h.forbidden || c.wish != h.wish.number && c.why != renewal
	case native.RoleCallVerbRead:
		if c.why == atEnd {
			return !h.searches()
		}
		if c.why == beside {
			return c.went.IsZero() && h.asking != nil && h.asking.verb == native.RoleCallVerbRead
		}
		if c.why == beforeForce {
			return h.releasing || !h.wish.force || c.wish != h.wish.number
		}
		return h.releasing || h.outlived(c) || h.wish.force || c.why != afterLoss && h.claimIsDue()
	case native.RoleCallVerbRelease:
		return !h.releases(c) || h.wanted && !h.forbidden && (h.ending || h.releasesOut == 0)
	}
	return false
}

func (h *holder) hears(key string) {
	delete(h.silent, key)
	delete(h.unheard, key)
}

func (h *holder) claimIsDue() bool {
	return h.wanted && h.claimDue && !h.now().Before(h.claimAt)
}

func (h *holder) outlived(c *call) bool {
	return c.verb == native.RoleCallVerbRead && c.why == afterLoss && h.lossBy.IsZero()
}

func (h *holder) forget(c *call) {
	if c.verb == native.RoleCallVerbRead && !h.claimIsDue() {
		h.hears(c.key)
	}
	switch c {
	case h.reading:
		h.reading = nil
	case h.oldRead:
		h.oldRead = nil
	case h.losing:
		h.losing = nil
	case h.arriving:
		h.arriving = nil
	case h.asking:
		h.asking = nil
		if c.verb == native.RoleCallVerbRelease && h.releases(c) {
			h.keep()
		}
	default:
		h.looks = slices.DeleteFunc(h.looks, func(l *call) bool { return l == c })
	}
	h.wake()
}

func (h *holder) askBlindly() {
	if h.wish.force && h.wish.seenRead {
		h.wish.force, h.wish.seenRead, h.wish.blind = false, false, true
	}
}

func (h *holder) answered(c *call, mine uint64, raw []byte, err error) {
	if c.open != mine {
		return
	}
	if h.link != nil && h.link.replaced() {
		if err != nil || c.verb != native.RoleCallVerbCatchup || c.knew != h.epoch {
			return
		}
		if v, err := c.read(raw); err == nil && (v.do == askHolder || v.do == claimAgain) {
			c.stop()
			c.react(v)
		}
		return
	}
	c.open = 0
	h.lastCall = lastCall{verb: c.verb, at: h.now()}
	c.paused = false
	if err != nil {
		h.lastCall.answer = "none"
		return
	}
	v, err := c.read(raw)
	if err != nil {
		h.lastCall.answer = "unreadable"
		return
	}
	now := h.now()
	delete(h.unheard, c.key)
	if v.do == repeat {
		h.lastCall.answer = "unavailable"
		if c.verb == native.RoleCallVerbRelease && h.releases(c) {
			h.releasesOut--
		}
		if c.over {
			c.stop()
			h.forget(c)
			return
		}
		c.tries, c.paused = 0, true
		c.at = now.Add(max(h.s.times.PauseLeast, namedWait(v.wait, h.s.spread)))
		h.pause(c, c.at, now)
		return
	}
	h.lastCall.answer = resultOf(raw)
	if h.lastCall.answer == native.RoleEndResultClaimAgain || h.lastCall.answer == string(native.LeaseResultNoLease) {
		h.leaseGone = true
	}
	c.stop()
	c.tries, c.since = 0, time.Time{}
	delete(h.silent, c.key)
	h.movedAt = now
	switch c.verb {
	case native.RoleCallVerbRead:
		h.looked(c.went, c.could, v.epoch)
		if a, err := native.DecodeRoleLeaseRead(raw); err == nil && a.Result != native.LeaseResultNotAllowed {
			c.overtaken = !h.sees(c.went, a.HolderEpoch, a.Holder)
			h.dead = max(h.dead, max(a.HolderEpoch, 1)-1)
		}
	case native.RoleCallVerbClaim:
		if c.went.After(h.renewed) {
			h.renewed = c.went
		}
		h.claimAnswered(mine, v.epoch)
	}
	c.react(v)
	if c.verb == native.RoleCallVerbRead && v.do == forbid {
		h.checkOwn = false
	}
}

func resultOf(raw []byte) string {
	var answer struct {
		Result string `json:"result"`
	}
	_ = json.Unmarshal(raw, &answer)
	return answer.Result
}

func (h *holder) said(c *call) {
	h.forget(c)
	h.saidAt, h.checkNow = h.now(), false
}

func (h *holder) decided(c *call, v verdict) {
	names := v.do == lose || v.do == pend
	switch {
	case names && c.verb == native.RoleCallVerbClaim && h.heard.overtakes(c.went, 0):
		h.refusedLate(c)
		return
	case names && c.overtaken:
		h.forget(c)
		return
	}
	h.said(c)
	if c.verb == native.RoleCallVerbClaim {
		h.leaseGone = false
		if names {
			h.sees(c.went, 0, v.holder)
		}
	}
	if v.do == holdAndClaim && v.epoch <= h.dead {
		v.do = claimSoftly
	}
	if v.do == claimSoftly && v.epoch != 0 && v.epoch <= h.dead && !h.lossBy.IsZero() {
		h.askLoss = c.why != afterLoss && h.losing == nil
		return
	}
	h.react(c, v)
}

func doubled(least time.Duration, n int, most time.Duration) time.Duration {
	return min(least<<min(n, 16), most)
}

func (h *holder) named() native.HeldRole {
	return native.HeldRole{Role: h.role.Name, Project: h.role.Project, HolderEpoch: h.epoch}
}

func (h *holder) newClaim(why purpose) *call {
	mode, seen := native.RoleClaimModeSoft, h.wish.seen
	if why == beforeForce {
		mode = native.RoleClaimModeHard
	} else {
		seen = nil
	}
	c := &call{
		verb: native.RoleCallVerbClaim, key: native.RoleCallVerbClaim, why: why, wish: h.wish.number, blind: why == beforeForce && seen == nil,
		body: func() ([]byte, error) {
			return native.EncodeRoleClaimRequest(native.RoleClaimRequest{
				Role: h.role.Name, Project: h.role.Project, ClientInstanceID: h.s.cfg.ClientInstanceID,
				Mode: mode, IfEpoch: seen, PreviousSessionID: h.previous,
			})
		},
		read: func(raw []byte) (verdict, error) { return afterClaim(raw, h.standing()) },
	}
	if why == renewal {
		c.wish, c.once = 0, true
	}
	c.react = func(v verdict) { h.decided(c, v) }
	return c
}

func (h *holder) newAsk(why purpose) *call {
	c := &call{
		verb: native.RoleCallVerbRead, key: native.RoleCallVerbRead, why: why, wish: h.wish.number, once: why == atEnd || why == beside,
		body: func() ([]byte, error) {
			return native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: h.role.Name, Project: h.role.Project})
		},
	}
	standing := func() standing {
		s := h.standing()
		s.newer = c.knew != h.epoch
		return s
	}
	c.read = func(raw []byte) (verdict, error) { return afterRead(raw, standing()) }
	c.react = func(v verdict) { h.decided(c, v) }
	if why == afterBlind {
		c.read = func(raw []byte) (verdict, error) { return afterBlindClaim(raw, standing()) }
	}
	if why == beforeForce {
		var seen *uint64
		c.read = func(raw []byte) (v verdict, err error) {
			v, seen, err = beforeHardClaim(raw, standing())
			return v, err
		}
		c.react = func(v verdict) {
			h.said(c)
			if v.do == nothing {
				switch {
				case !h.held || seen == nil && c.knew != h.epoch || seen != nil && *seen < h.epoch:
				case seen != nil:
					h.superseded(h.saidAt)
				default:
					h.endEpoch(claimedAgain)
				}
				if h.answers(c) {
					h.wish.seen, h.wish.seenRead = seen, true
				}
				return
			}
			if h.answers(c) {
				h.wish.force = false
			}
			h.react(c, v)
		}
	}
	return c
}

func (h *holder) newRelease() *call {
	c := &call{
		verb: native.RoleCallVerbRelease, key: native.RoleCallVerbRelease, epoch: h.epoch,
		body: func() ([]byte, error) {
			return native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{HeldRole: h.named(), Mode: h.releaseMode})
		},
		read: afterRelease,
	}
	c.react = func(v verdict) {
		h.asking = nil
		if !h.releases(c) {
			return
		}
		if h.wanted {
			h.releaseMode = native.RoleReleaseModeRelease
		}
		how := goneToAnother
		if v.do == claimAgain {
			how = givenUp
		}
		h.endEpoch(how)
	}
	return c
}

func (h *holder) releases(c *call) bool { return h.releasing && c.epoch == h.epoch }

func (h *holder) newRead(now time.Time) *call {
	after, anew := h.next, false
	if h.fromStart {
		after, anew = 0, h.anewAsked
		h.startedAt = now
	}
	h.readWanted, h.fromStart = false, false
	clear(h.doneSince)
	var page native.RoleCatchupAnswer
	c := &call{
		verb: native.RoleCallVerbCatchup, key: native.RoleCallVerbCatchup,
		body: func() ([]byte, error) {
			return native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: h.named(), After: after})
		},
		read: func(raw []byte) (v verdict, err error) {
			v, page, err = afterCatchup(raw, after)
			return v, err
		},
	}
	c.react = func(v verdict) {
		h.forget(c)
		if v.do != take {
			h.react(c, v)
			return
		}
		if at := time.UnixMilli(int64(page.GapAt)); page.GapAt != 0 && at.After(h.savedGap) && !c.over {
			h.row.owes(Item{Role: h.role, Gap: at}, after)
		}
		if !c.stale {
			h.page(page, after, anew)
		}
	}
	return c
}

func (h *holder) newEnd(id string, seq uint64, reason *native.DeadLetterReason) *call {
	receipt := func() native.RoleReceiptRequest {
		return native.RoleReceiptRequest{HeldRole: h.named(), Copy: id, Seq: seq}
	}
	c := &call{
		verb: native.RoleCallVerbReceipt,
		body: func() ([]byte, error) { return native.EncodeRoleReceiptRequest(receipt()) },
		read: afterEnd,
	}
	if reason != nil {
		c.verb = native.RoleCallVerbRefuse
		c.body = func() ([]byte, error) {
			return native.EncodeRoleRefuseRequest(native.RoleRefuseRequest{RoleReceiptRequest: receipt(), Reason: *reason})
		}
	}
	c.key = c.verb + id
	c.react = func(v verdict) {
		if v.do == settled {
			delete(h.ends, id)
			delete(h.unreadable, id)
			if h.reading != nil {
				h.doneSince[id] = true
			}
			return
		}
		h.react(c, v)
	}
	return c
}
