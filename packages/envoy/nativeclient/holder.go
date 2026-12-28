package nativeclient

import (
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// malformedEnvelope is the reason under which the library refuses a message whose text it cannot read.
const malformedEnvelope = "malformed_envelope"

// holder is one role of the session. One loop owns its state: it looks at what the host wants and at
// what it knows, starts each call that is due, and takes the answers. A start, a new connection and a
// lost lease all go one way: claim, then read from the first copy.
type holder struct {
	s    *Session
	role Role
	row  *row

	mu     sync.Mutex
	inbox  []func()
	awake  chan struct{}
	status RoleStatus // guarded by mu

	wanted   bool
	previous string // the session that this one replaces, until the role is held
	asked    bool   // the host's last Claim has no definite answer yet
	force    bool   // the host wants the role from anybody
	seen     *uint64
	seenRead bool // seen is what the holder's lease said since the host asked
	askBlind bool // a claim from anybody that named no epoch has no answer

	online   bool
	link     *link
	rightsAt time.Time // the last change of the rights

	held      bool
	epoch     uint64
	dead      uint64 // the last epoch that the service answered superseded
	heldSince time.Time
	leaseless bool // held, and the service says that the lease is gone: nothing goes out but a claim
	forbidden bool

	askLoss  bool
	lossBy   time.Time // when the host hears of a loss, whoever holds the role
	checkOwn bool      // a claim under wider rights may have won
	checkNow bool      // a heartbeat's read is due
	saidAt   time.Time // the last answer on who holds the role
	movedAt  time.Time // the last answer that decided something

	claimDue  bool
	claimAt   time.Time
	claimWhy  purpose
	claimSent time.Time
	leaseGone bool      // the service has said so since it last answered a claim
	lastAgain time.Time // the last claim that followed such a word
	agains    int
	pends     int
	pending   bool

	releasing   uint64 // the epoch that is given up, or 0
	releaseMode string
	releaseBy   time.Time

	tries   uint64
	asking  *call // the one call that asks or changes who holds the role
	reading *call
	ends    map[string]*call // receipts and refusals, by copy
	pauses  map[string]pause

	readWanted bool
	fromStart  bool
	more       bool // the last page says that another one follows
	pushedOn   bool // a push came before the read was through all its pages
	pushedNow  bool // and none of them was asked for since
	anewAsked  bool
	next       uint64
	startedAt  time.Time
	doneSince  map[string]bool // the copies that ended since the open read began
	newer      map[string]bool
	savedGap   time.Time

	told     WordKind // the last word on who holds the role, since the host last asked or let it go
	ending   bool
	lastCall lastCall
	still    stillness
	offline  time.Time // since when there is no connection, or zero where the session has no rights for one
}

type lastCall struct {
	verb, answer string
	at           time.Time
}

func newHolder(s *Session, role Role) *holder {
	h := &holder{
		s: s, role: role, awake: make(chan struct{}, 1), ends: map[string]*call{}, pauses: map[string]pause{},
		doneSince: map[string]bool{}, newer: map[string]bool{}, previous: s.cfg.PreviousSession,
	}
	h.row = newRow(s.cfg.Host, s.clock, h.wake, func(gap time.Time) {
		h.post(func() {
			h.log().Error("the host refuses a gap, which comes again and holds back the mail behind it until the host has saved it", "gap", gap)
		})
	})
	h.offline = h.now()
	h.status = RoleStatus{Role: role, Reason: ReasonNotHeld, Since: h.offline}
	return h
}

func (h *holder) now() time.Time { return h.s.clock.Now() }

func (h *holder) log() *slog.Logger {
	return h.s.log.With("role", h.role.String(), "epoch", h.epoch)
}

func (h *holder) wake() {
	select {
	case h.awake <- struct{}{}:
	default:
	}
}

// post gives the loop something to do. It never waits.
func (h *holder) post(do func()) {
	h.mu.Lock()
	h.inbox = append(h.inbox, do)
	h.mu.Unlock()
	h.wake()
}

func (h *holder) posted() []func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.inbox
	h.inbox = nil
	return all
}

func (h *holder) run() {
	var timer clock.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		for _, c := range h.calls() {
			c.stop()
		}
	}()
	for h.s.ctx.Err() == nil {
		for _, do := range h.posted() {
			do()
		}
		next := h.step()
		if timer != nil {
			timer.Stop()
		}
		var due <-chan time.Time
		if !next.IsZero() {
			timer = h.s.clock.NewTimerAt(next)
			due = timer.C()
		}
		select {
		case <-h.awake:
		case <-due:
		case <-h.s.ctx.Done():
		}
	}
}

// step starts what is due and returns when the next thing is, or the zero time.
func (h *holder) step() (next time.Time) {
	now := h.now()
	h.takeAnswers(now)
	if !h.lossBy.IsZero() && !now.Before(h.lossBy) {
		h.lost(nil)
	}
	if h.online {
		if h.asking == nil {
			if c := h.nextAsk(now); c != nil {
				h.asking = h.begin(c, now)
			}
		}
		if h.reading == nil && h.mayRead() {
			h.reading = h.begin(h.newRead(now), now)
		}
		for _, c := range h.calls() {
			h.send(c, now)
		}
	}
	h.watch(now)
	if h.ending && !h.row.busy() && (len(h.ends) == 0 || !h.held) && h.releasing == 0 {
		h.s.roleEnded(h)
	}

	sooner := func(at time.Time) {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	sooner(h.lossBy)
	sooner(h.still.next)
	if h.online {
		for _, c := range h.calls() {
			sooner(h.due(c))
		}
		if h.asking == nil && h.claimDue && h.wanted && !h.ending {
			sooner(h.claimAt)
		}
		if h.asking == nil && h.releasing != 0 {
			sooner(h.releaseBy)
		}
	}
	return next
}

// calls are the calls that go out now, each until its answer.
func (h *holder) calls() (all []*call) {
	if h.asking != nil {
		all = append(all, h.asking)
	}
	if h.reading != nil {
		all = append(all, h.reading)
	}
	if h.held && !h.leaseless {
		for _, id := range slices.Sorted(maps.Keys(h.ends)) {
			all = append(all, h.ends[id])
		}
	}
	return all
}

// nextAsk is the next call that asks or changes who holds the role, or nil.
func (h *holder) nextAsk(now time.Time) *call {
	switch {
	case h.askLoss && !h.force:
		h.askLoss = false
		return h.newAsk(afterLoss)
	case h.releasing != 0 && h.leaseless:
		h.letGo()
		return h.nextAsk(now)
	case h.releasing != 0:
		if now.Before(h.releaseBy) && (h.row.busy() || len(h.ends) > 0) {
			return nil
		}
		h.dropEnds()
		return h.newRelease()
	case h.ending:
		return nil
	case h.checkOwn:
		h.checkOwn = false
		return h.newAsk(routine)
	case h.askBlind:
		h.askBlind = false
		return h.newAsk(afterBlind)
	case h.wanted && h.force:
		if !h.seenRead {
			return h.newAsk(beforeForce)
		}
		return h.newClaim(beforeForce)
	case h.wanted && h.claimDue && !now.Before(h.claimAt):
		h.claimDue = false
		return h.newClaim(h.claimWhy)
	case h.checkNow:
		return h.newAsk(atHeartbeat)
	}
	return nil
}

func (h *holder) mayRead() bool {
	return h.held && !h.leaseless && !h.ending && h.releasing == 0 && h.readWanted && !h.row.holds()
}

func (h *holder) standing() standing {
	return standing{
		session: h.s.cfg.Session, instance: h.s.cfg.ClientInstanceID, wanted: h.wanted, held: h.held, epoch: h.epoch,
		lost: !h.lossBy.IsZero(), forbidden: h.forbidden,
	}
}

func (h *holder) react(v verdict) {
	now := h.now()
	switch v.do {
	case hold:
		if v.epoch <= h.dead {
			h.heldTooLate(now)
			return
		}
		h.hold(v.epoch, now)
	case pend:
		h.drop()
		h.knowsHolder()
		h.pending = true
		h.claimSoon(now.Add(h.s.spread(doubled(h.s.times.Repeat, h.pends, h.s.times.ClaimMost))), routine)
		h.pends++
		h.tell(Word{Kind: WordPending})
	case lose:
		h.lose(v.holder)
	case forbid:
		h.forbid(now)
	case claimSoftly:
		h.suspend()
		h.askLoss = false
		h.claimSoon(now, routine)
	case claimInTurn:
		h.suspend()
		h.askLoss = false
		h.claimInTurn(now)
	case giveUp:
		if v.epoch > h.dead {
			h.giveUp(v.epoch, now)
		}
	case claimAgain:
		h.claimAgain(now)
	case askHolder:
		h.superseded(now)
	}
}

func (h *holder) claimSoon(at time.Time, why purpose) {
	h.claimDue, h.claimAt, h.claimWhy = true, at, why
}

// heldTooLate takes the answer to a claim that was served before the role was lost. It does not say who has
// the role now. Of its own accord the library asks that first, and claims only what the host has asked for.
func (h *holder) heldTooLate(now time.Time) {
	lost := !h.lossBy.IsZero()
	h.askLoss = h.askLoss || lost
	if h.asked || !lost {
		h.claimInTurn(now)
	}
}

// knowsHolder ends the wait for a word on who holds the role.
func (h *holder) knowsHolder() {
	h.askLoss, h.lossBy = false, time.Time{}
	h.asked, h.force, h.seen, h.seenRead, h.askBlind = false, false, nil, false, false
	h.pending = false
}

func (h *holder) hold(epoch uint64, now time.Time) {
	h.knowsHolder()
	h.previous, h.pends, h.forbidden, h.claimDue = "", 0, false, false
	if h.held && h.epoch == epoch && !h.leaseless {
		h.tell(Word{Kind: WordHeld})
		return
	}
	if !h.held {
		h.heldSince = now
	}
	h.suspend()
	h.held = true
	h.leased(epoch, now)
	h.tell(Word{Kind: WordHeld})
	h.flow()
}

// leased puts the hold on the lease of epoch, under which every receipt that has no answer goes again. The
// answer to a read under the epoch before says nothing about this one.
func (h *holder) leased(epoch uint64, now time.Time) {
	h.stopReading()
	h.epoch, h.leaseless = epoch, false
	for _, c := range h.ends {
		c.again(now)
	}
}

// giveUp releases the lease of epoch, which came when the host no longer wanted the role. As at every
// release, what the host still has goes first, and its receipts name this lease.
func (h *holder) giveUp(epoch uint64, now time.Time) {
	if h.forbidden {
		h.release(epoch, native.RoleReleaseModeRelease, now)
		return
	}
	if h.releasing == 0 {
		h.release(epoch, native.RoleReleaseModeRelease, now.Add(h.s.times.End))
	}
	h.releasing = epoch
	if !h.held {
		h.held, h.heldSince = true, now
	}
	if h.leaseless || h.epoch != epoch {
		h.leased(epoch, now)
	}
}

// flow reads the mailbox from the start and lets its items go to the host.
func (h *holder) flow() {
	h.next, h.anewAsked = 0, false
	h.readWanted, h.fromStart, h.more, h.pushedOn = true, true, false, false
	h.row.flow()
}

// suspend stops what rests on the present lease, and keeps the hold: only a new read says what is
// unread.
func (h *holder) suspend() {
	if h.held {
		h.leaseless = true
	}
	h.row.stop()
	h.stopReading()
}

// ignorePage lets an open read bring no page any more.
func (h *holder) ignorePage() {
	if h.reading != nil {
		h.reading.stale = true
	}
}

func (h *holder) stopReading() {
	if h.reading != nil {
		h.reading.stop()
		h.reading = nil
	}
	h.readWanted, h.fromStart, h.more, h.pushedOn = false, false, false, false
}

// drop ends the hold, before the host or the service hears anything.
func (h *holder) drop() {
	h.suspend()
	h.held, h.leaseless = false, false
	h.dropEnds()
	clear(h.newer)
}

// letGo ends a hold whose lease is gone, so nothing is left to release. The receipts that are owed wait for
// the next hold: the host has handled those messages, and they need not come again.
func (h *holder) letGo() {
	h.suspend()
	h.held, h.leaseless, h.releasing = false, false, 0
}

func (h *holder) dropEnds() {
	for _, c := range h.ends {
		c.stop()
	}
	clear(h.ends)
}

// lose takes the answer that another session has the role. It ends a Claim of the host too, but not one that
// has still to go out.
func (h *holder) lose(holder *native.RoleLeaseHolder) {
	h.drop()
	if !h.asked || !h.claimDue {
		h.knowsHolder()
	}
	h.lost(holder)
}

// lost tells the host that the role is lost. From then on the host does not want it, until it asks again,
// and the lease that a late claim brings is released. A Claim of the host without a definite answer goes on:
// it can already have put the present holder out, and nobody would have the role.
func (h *holder) lost(holder *native.RoleLeaseHolder) {
	h.askLoss, h.lossBy, h.pending = false, time.Time{}, false
	h.wanted = h.wanted && h.asked
	h.claimDue = h.claimDue && h.wanted
	h.tell(Word{Kind: WordLost, Holder: holder})
}

func (h *holder) forbid(now time.Time) {
	held, epoch := h.held, h.epoch
	h.drop()
	h.knowsHolder()
	if h.asking != nil && h.asking.verb == native.RoleCallVerbClaim && h.asking.open == 0 {
		h.asking = nil
	}
	h.claimDue, h.forbidden, h.checkOwn = false, true, !held
	if held {
		h.release(epoch, native.RoleReleaseModeRelease, now)
	}
	h.tellForbidden()
}

func (h *holder) tellForbidden() {
	h.tell(Word{Kind: WordNotAllowed, Reason: "the session's rights do not reach the role's project"})
}

// release gives epoch up by the time by, or once nothing of it is open or can be confirmed.
func (h *holder) release(epoch uint64, mode string, by time.Time) {
	h.releasing, h.releaseMode, h.releaseBy = epoch, mode, by
}

func (h *holder) superseded(now time.Time) {
	h.dead = max(h.dead, h.epoch)
	h.drop()
	if !h.wanted {
		h.releasing = 0
		return
	}
	// The answer to a claim or a read of the holder that is open already says who has the role.
	h.askLoss = h.asking == nil || h.asking.verb == native.RoleCallVerbRelease
	h.lossBy = now.Add(h.s.times.LossWithin)
}

func (h *holder) claimAgain(now time.Time) {
	if !h.held {
		return
	}
	if !h.wanted || h.ending {
		h.letGo()
		return
	}
	h.suspend()
	if h.claimDue || h.asking != nil && h.asking.verb == native.RoleCallVerbClaim {
		return
	}
	h.claimInTurn(now)
}

// quiet reports whether the last claim that followed a word of no lease is so long ago that the pauses
// between such claims start anew.
func (h *holder) quiet(now time.Time) bool {
	return h.lastAgain.IsZero() || now.Sub(h.lastAgain) >= h.s.times.ClaimQuiet
}

// claimInTurn claims once more after an answer that can come again and again: at once where the last such
// claim is long ago, and else after a pause that grows.
func (h *holder) claimInTurn(now time.Time) {
	if h.quiet(now) {
		h.agains = 0
		h.claimSoon(now, afterNoLease)
		return
	}
	h.claimSoon(now.Add(h.s.spread(doubled(h.s.times.Repeat, h.agains, h.s.times.ClaimMost))), afterNoLease)
	h.agains++
}

func (h *holder) takeAnswers(now time.Time) {
	answers, anew := h.row.taken()
	for _, a := range answers {
		item := a.entry.item
		switch {
		case item.Copy == nil:
			if item.Gap.After(h.savedGap) {
				h.savedGap = item.Gap
			}
		case !h.held:
		case a.answer.handled:
			h.end(a.entry.id, a.entry.order/2, nil, now)
		default:
			h.end(a.entry.id, a.entry.order/2, &native.DeadLetterReason{Kind: a.answer.reason}, now)
		}
	}
	if anew && !h.anewAsked && h.held && !h.leaseless {
		h.anewAsked, h.readWanted, h.fromStart = true, true, true
		h.ignorePage()
	}
}

func (h *holder) end(id string, seq uint64, reason *native.DeadLetterReason, now time.Time) {
	if h.ends[id] == nil {
		h.ends[id] = h.begin(h.newEnd(id, seq, reason), now)
		h.ends[id].at = now
	}
}

func (h *holder) page(a native.RoleCatchupAnswer, after uint64, anew bool) {
	now := h.now()
	h.takeAnswers(now)
	if h.anewAsked && !anew {
		return
	}
	h.anewAsked = false
	h.next, h.more = max(a.Next, after), a.More
	h.readWanted = h.readWanted || a.More
	if h.pushedOn && !a.More {
		h.pushedOn = false
		h.readOn(now, h.pushedNow)
	}
	var gap *Item
	if at := time.UnixMilli(int64(a.GapAt)); a.GapAt != 0 && at.After(h.savedGap) {
		gap = &Item{Role: h.role, Gap: at}
	}
	var copies []*entry
	for _, c := range a.Copies {
		if h.ends[c.Copy] != nil || h.doneSince[c.Copy] || h.newer[c.Copy] {
			continue
		}
		mailbox, _ := native.RoleMailboxSubject(h.role.Project, h.role.Name)
		var refused *native.AgentInputRefusal
		if _, err := native.ReadOrigin(mailbox, c.OriginSubject, c.OriginProject, h.s.cfg.Session); errors.As(err, &refused) {
			h.end(c.Copy, c.Seq, &native.DeadLetterReason{Kind: native.AgentInputRefused, Case: refused.Case}, now)
			continue
		}
		envelope, err := listenerwire.DecodeEnvelope([]byte(c.Body))
		var newer *listenerwire.UnsupportedEnvelopeFormatError
		switch {
		case errors.As(err, &newer):
			h.newer[c.Copy] = true
			h.log().Warn("a message waits for a newer release", "copy", c.Copy, "format", newer.Format)
			h.row.say(Word{Kind: WordNewerFormat, Role: h.role})
			continue
		case err != nil:
			h.log().Error("a message cannot be read and is refused", "copy", c.Copy)
			h.end(c.Copy, c.Seq, &native.DeadLetterReason{Kind: malformedEnvelope}, now)
			continue
		}
		copies = append(copies, &entry{id: c.Copy, order: 2 * c.Seq, item: Item{Role: h.role, Copy: &Copy{
			ID: c.Copy, StoredAt: time.UnixMilli(int64(c.FirstAt)), Repeat: c.Repeat, Digest: c.PublicationDigest,
			OriginSubject: c.OriginSubject, OriginProject: c.OriginProject, Body: c.Body, Envelope: envelope,
		}}})
	}
	h.row.add(gap, copies, anew)
}

// tell gives the host a word once.
func (h *holder) tell(w Word) {
	if h.told == w.Kind {
		return
	}
	h.told = w.Kind
	w.Role = h.role
	h.row.say(w)
}

// The host asks for the role.
func (h *holder) claimed(byForce bool) {
	now := h.now()
	h.wanted, h.pends = true, 0
	if h.told != WordHeld {
		h.told = ""
	}
	if h.forbidden {
		h.tellForbidden()
		return
	}
	if h.releasing != 0 && (h.asking == nil || h.asking.verb != native.RoleCallVerbRelease) {
		h.releasing = 0
		if h.held && !h.leaseless {
			h.flow()
		}
	}
	h.asked = true
	if !byForce && h.held && !h.leaseless && h.releasing == 0 {
		h.asked = !h.online || h.asking != nil && h.asking.verb == native.RoleCallVerbClaim
		h.tell(Word{Kind: WordHeld})
		return
	}
	if byForce {
		h.force, h.seen, h.seenRead = true, nil, false
	} else if h.asking == nil || h.asking.verb != native.RoleCallVerbClaim {
		h.claimSoon(now, routine)
	}
}

// The host gives the role up.
func (h *holder) released(mode string) {
	h.wanted, h.told, h.claimDue, h.checkOwn = false, "", false, false
	h.knowsHolder()
	switch {
	case h.held && h.leaseless && (h.asking == nil || h.asking.verb != native.RoleCallVerbClaim || h.asking.open == 0):
		h.letGo()
	case h.held:
		h.row.stop()
		h.ignorePage()
		h.readWanted, h.fromStart = false, false
		h.release(h.epoch, mode, h.now().Add(h.s.times.End))
	}
}

func (h *holder) pushed(epoch uint64) {
	switch {
	case !h.held || h.leaseless || h.epoch != epoch:
	case h.reading != nil || h.more:
		h.pushedOn, h.pushedNow = true, true
	default:
		h.readOn(h.now(), true)
	}
}

// readOn reads what is new, and from the first copy where the last such read is long ago.
func (h *holder) readOn(now time.Time, isNew bool) {
	h.fromStart = h.fromStart || now.Sub(h.startedAt) >= h.s.times.ReadAnew
	h.readWanted = h.readWanted || h.fromStart || isNew
}

// beat is the session's regular heartbeat.
func (h *holder) beat() {
	now := h.now()
	switch {
	case !h.online:
	case h.asking != nil && h.asking.verb != native.RoleCallVerbRelease:
		// Its answer says the same.
	case !h.saidAt.IsZero() && now.Sub(h.saidAt) < h.s.times.Repeat:
		// A call that went again was answered just now.
	case h.held && !h.leaseless && h.wanted && !h.rightsAt.IsZero() && now.Before(h.rightsAt.Add(h.s.times.ClaimLate)):
		h.claimSoon(now, atHeartbeat)
	case h.held || h.mayArrive(now):
		h.checkNow = true
	}
}

// mayArrive reports whether a claim of the role can still be on its way.
func (h *holder) mayArrive(now time.Time) bool {
	return !h.claimSent.IsZero() && now.Before(h.claimSent.Add(h.s.times.ClaimLate))
}

// given says whether the session has rights to connect under. Without any, the role waits for no
// connection.
func (h *holder) given(rights bool) {
	if !rights {
		h.offline = time.Time{}
	} else if h.offline.IsZero() {
		h.offline = h.now()
	}
}

// disconnected says that there is no connection. One that did not last and brought the role nothing is none.
func (h *holder) disconnected(lasted bool) {
	h.online, h.link = false, nil
	if lasted || h.movedAt.After(h.offline) {
		h.offline = h.now()
	}
	for _, c := range h.calls() {
		c.stop()
	}
	for _, c := range h.ends {
		c.stop()
	}
	h.row.stop()
	h.stopReading()
}

// connected goes on over a new connection, under other rights where changed says so.
func (h *holder) connected(l *link, changed bool) {
	now := h.now()
	h.online, h.link = true, l
	if changed {
		h.rightsAt, h.forbidden = now, false
	}
	if c := h.asking; c != nil {
		switch {
		case c.blind && c.sent:
			h.asking = nil
			h.askBlindly()
		case changed:
			// A claim from anybody goes again as it was: it still names the epoch that it saw.
			h.asking = nil
			h.askLoss, h.askBlind = c.why == afterLoss, c.why == afterBlind
		default:
			c.again(now)
		}
	}
	for _, c := range h.ends {
		c.again(now)
	}
	switch claims := h.asking != nil && h.asking.verb == native.RoleCallVerbClaim; {
	case h.ending || h.force || h.askBlind || claims:
	case !h.wanted || h.forbidden:
		h.checkNow = h.checkNow || h.mayArrive(now)
	case !h.lossBy.IsZero() && !h.asked:
	case !h.claimDue || h.claimWhy != afterNoLease:
		h.claimSoon(now, routine)
	}
	if h.held && !h.leaseless && h.releasing == 0 && !h.ending {
		h.flow()
	}
}

// finish is the session's orderly end: what the host has is waited for, and nothing is released.
func (h *holder) finish() {
	h.ending = true
	if c := h.asking; c != nil && !h.held && c.verb != native.RoleCallVerbRelease {
		c.stop()
		h.asking = nil
	}
	h.row.stop()
	h.stopReading()
}
