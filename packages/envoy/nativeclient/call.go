package nativeclient

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// purpose is why a role asks who holds it, or claims.
type purpose int

const (
	routine purpose = iota
	// afterLoss: a call was answered superseded.
	afterLoss
	// beforeForce: the host asks for the role from anybody, and the claim names the epoch it saw.
	beforeForce
	// afterBlind: a claim from anybody that named no epoch has no answer.
	afterBlind
	// afterNoLease: the claim follows a word that the role has no lease, in its turn.
	afterNoLease
	// atHeartbeat: the session looks at a lease that it has no reason to doubt.
	atHeartbeat
)

// call is one call of a role, from its first try until an answer that decides something.
type call struct {
	verb string
	key  string // what a wait that the service names is for: the verb, and the copy of a receipt
	why  purpose
	// body is made anew for each try, so it names the present epoch.
	body  func() ([]byte, error)
	read  func(raw []byte) (verdict, error)
	react func(verdict)

	since  time.Time // when it first went, or when the pause began that it has to wait out
	sent   bool
	paused bool      // the last word of the service on it is a time to wait
	stale  bool      // a read whose page counts no more, though every other answer to it does
	blind  bool      // a claim from anybody that names no epoch
	tries  int       // since the last answer
	at     time.Time // when it goes next
	open   uint64    // the try that an answer counts for, or 0
	cancel context.CancelFunc
}

// pause is a time to wait that the service named: since when a call has waited, and until when.
type pause struct{ since, until time.Time }

func (c *call) stop() {
	if c.cancel != nil {
		c.cancel()
	}
	c.open, c.cancel = 0, nil
}

// again lets the call go once more at once, if the service has named no wait.
func (c *call) again(now time.Time) {
	c.stop()
	c.at = now
}

// due is when c goes next.
func (h *holder) due(c *call) time.Time {
	if p := h.pauses[c.key]; p.until.After(c.at) {
		return p.until
	}
	return c.at
}

// begin lets a new call take over the pause that the service named for the one before it.
func (h *holder) begin(c *call, now time.Time) *call {
	if p := h.pauses[c.key]; p.until.After(now) {
		c.since, c.paused = p.since, true
	}
	return c
}

func (h *holder) pause(c *call, until, now time.Time) {
	maps.DeleteFunc(h.pauses, func(_ string, p pause) bool { return !p.until.After(now) })
	h.pauses[c.key] = pause{since: c.since, until: until}
}

// send makes a try of c if it is due.
func (h *holder) send(c *call, now time.Time) {
	if c.open == 0 && h.needless(c) {
		h.forget(c)
		return
	}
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
	case c.blind && c.sent:
		h.forget(c)
		h.askBlindly()
		return
	}
	if c.since.IsZero() {
		c.since = now
	}
	c.sent = true
	if c == h.reading {
		h.pushedNow = false
	}
	c.tries++
	wait := h.s.spread(doubled(h.s.times.Repeat, c.tries-1, h.s.times.RepeatMost))
	c.at = now.Add(wait)
	body, err := c.body()
	if err != nil {
		h.log().Error("a role call cannot be written", "call", c.verb, "error", err)
		return
	}
	if c.verb == native.RoleCallVerbClaim {
		h.claimSent = now
		if c.why != afterNoLease && h.leaseGone && h.quiet(now) {
			h.agains = 0
		}
		if c.why == afterNoLease || h.leaseGone {
			h.lastAgain = now
		}
	}
	pending, err := h.link.call(c.verb, body)
	if err != nil {
		h.log().Warn("a role call cannot be sent", "call", c.verb, "error", err)
		return
	}
	ctx, cancel := h.s.clock.WithTimeout(h.s.ctx, wait)
	h.tries++
	c.open, c.cancel = h.tries, cancel
	mine := c.open
	h.s.work.Go(func() {
		defer cancel()
		raw, err := pending.Answer(ctx)
		h.post(func() { h.answered(c, mine, raw, err) })
	})
}

// needless reports whether nobody waits for c any more. A call that is out stays the one call of its kind
// until it has had its time for an answer.
func (h *holder) needless(c *call) bool {
	switch {
	case c.verb == native.RoleCallVerbCatchup:
		return c.stale
	case c.verb == native.RoleCallVerbClaim:
		return !h.wanted || h.forbidden || h.ending || h.asksAnew(c)
	case c.verb == native.RoleCallVerbRead:
		return (c.why == beforeForce) != h.force || c.why == afterLoss && h.lossBy.IsZero()
	}
	return false
}

// asksAnew reports whether the host has asked for the role from anybody once more since c, which does so.
func (h *holder) asksAnew(c *call) bool {
	return c.verb == native.RoleCallVerbClaim && c.why == beforeForce && h.force && !h.seenRead
}

func (h *holder) forget(c *call) {
	if c == h.reading {
		h.reading = nil
	} else {
		h.asking = nil
	}
	h.wake()
}

// askBlindly reads who holds the role after a claim from anybody that named no epoch and has no answer:
// sent again, it could take the role from a session that got it meanwhile.
func (h *holder) askBlindly() {
	if h.force && h.seenRead {
		h.force, h.seenRead, h.askBlind = false, false, true
	}
}

// answered takes the answer to one try. Only the open try of a call counts, so an answer for an older
// epoch, older rights or a call that was given up changes nothing.
func (h *holder) answered(c *call, mine uint64, raw []byte, err error) {
	if c.open != mine {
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
	if v.do == repeat {
		h.lastCall.answer = "unavailable"
		c.tries, c.paused = 0, true
		c.at = now.Add(max(h.s.times.PauseLeast, h.s.spread(v.wait)))
		h.pause(c, c.at, now)
		return
	}
	h.lastCall.answer = resultOf(raw)
	if h.lastCall.answer == native.RoleEndResultClaimAgain || h.lastCall.answer == string(native.LeaseResultNoLease) {
		h.leaseGone = true
	}
	c.stop()
	delete(h.pauses, c.key)
	h.movedAt = now
	c.react(v)
}

func resultOf(raw []byte) string {
	var answer struct {
		Result string `json:"result"`
	}
	_ = json.Unmarshal(raw, &answer)
	return answer.Result
}

// said takes note of an answer on who holds the role, which leaves no reason to look.
func (h *holder) said() {
	h.asking, h.saidAt, h.checkNow = nil, h.now(), false
}

// decided reacts to the answer of a call that asks or changes who holds the role.
func (h *holder) decided(c *call, v verdict) {
	h.said()
	if c.verb == native.RoleCallVerbClaim {
		h.leaseGone = false
	}
	// The host has asked for the role from anybody since, so the holder is read again for that claim.
	if h.force && (c.why != beforeForce || h.asksAnew(c)) && v.do != hold && v.do != forbid {
		return
	}
	if c.verb == native.RoleCallVerbClaim && v.do == lose {
		h.asked = false
	}
	h.react(v)
}

// doubled is least, twice as long for each of n, and at most most.
func doubled(least time.Duration, n int, most time.Duration) time.Duration {
	return min(least<<min(n, 16), most)
}

func (h *holder) named() native.HeldRole {
	return native.HeldRole{Role: h.role.Name, Project: h.role.Project, HolderEpoch: h.epoch}
}

func (h *holder) newClaim(why purpose) *call {
	mode, seen := native.RoleClaimModeSoft, h.seen
	if why == beforeForce {
		mode = native.RoleClaimModeHard
	} else {
		seen = nil
	}
	c := &call{
		verb: native.RoleCallVerbClaim, key: native.RoleCallVerbClaim, why: why, blind: why == beforeForce && seen == nil,
		body: func() ([]byte, error) {
			return native.EncodeRoleClaimRequest(native.RoleClaimRequest{
				Role: h.role.Name, Project: h.role.Project, ClientInstanceID: h.s.cfg.ClientInstanceID,
				Mode: mode, IfEpoch: seen, PreviousSessionID: h.previous,
			})
		},
		read: func(raw []byte) (verdict, error) { return afterClaim(raw, h.standing()) },
	}
	c.react = func(v verdict) { h.decided(c, v) }
	return c
}

func (h *holder) newAsk(why purpose) *call {
	c := &call{
		verb: native.RoleCallVerbRead, key: native.RoleCallVerbRead, why: why,
		body: func() ([]byte, error) {
			return native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: h.role.Name, Project: h.role.Project})
		},
		read: func(raw []byte) (verdict, error) { return afterRead(raw, h.standing()) },
	}
	c.react = func(v verdict) { h.decided(c, v) }
	if why == afterBlind {
		c.read = func(raw []byte) (verdict, error) { return afterBlindClaim(raw, h.standing()) }
	}
	if why == beforeForce {
		var seen *uint64
		c.read = func(raw []byte) (v verdict, err error) {
			v, seen, err = beforeHardClaim(raw, h.standing())
			return v, err
		}
		c.react = func(v verdict) {
			h.said()
			if v.do == nothing {
				switch {
				case !h.held:
				case seen != nil:
					h.superseded(h.saidAt)
				default:
					h.suspend()
				}
				h.seen, h.seenRead = seen, true
				return
			}
			h.force = false
			h.react(v)
		}
	}
	return c
}

func (h *holder) newRelease() *call {
	epoch, mode := h.releasing, h.releaseMode
	return &call{
		verb: native.RoleCallVerbRelease, key: native.RoleCallVerbRelease,
		body: func() ([]byte, error) {
			held := h.named()
			held.HolderEpoch = epoch
			return native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{HeldRole: held, Mode: mode})
		},
		read: afterRelease,
		react: func(verdict) {
			h.asking = nil
			h.releasing = 0
			if h.held && h.epoch == epoch {
				h.drop()
			}
		},
	}
}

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
		h.reading = nil
		switch {
		case v.do != take:
			h.react(v)
		case !c.stale:
			h.page(page, after, anew)
		}
	}
	return c
}

// newEnd is the receipt of e, or its refusal where reason is set.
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
			if h.reading != nil {
				h.doneSince[id] = true
			}
			return
		}
		h.react(v)
	}
	return c
}
