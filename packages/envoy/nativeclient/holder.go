package nativeclient

import (
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	unreadableBody = "unreadable"
	hostRefused    = "host_refused"
)

type wish struct {
	number   int
	open     bool
	force    bool
	seen     *uint64
	seenRead bool
	blind    bool
	answered bool
}

type holder struct {
	s    *Session
	role Role
	row  *row

	mu     sync.Mutex
	inbox  []func()
	awake  chan struct{}
	status RoleStatus

	wanted   bool
	wantedAt time.Time
	wish     wish
	previous string
	letGo    bool

	link     *link
	rightsAt time.Time

	held      bool
	epoch     uint64
	heldSince time.Time
	leaseless bool
	owes      bool
	forbidden bool

	askLoss  bool
	lossBy   time.Time
	checkOwn bool
	checkNow bool
	saidAt   time.Time
	movedAt  time.Time

	claimDue  bool
	claimAt   time.Time
	claimWhy  purpose
	lastClaim try
	unowned   []find
	known     record
	lookedAt  time.Time
	renewed   time.Time
	out       []try
	leaseGone bool
	lastAgain time.Time
	agains    int
	pends     int
	pending   bool

	releasing   bool
	releasesOut int
	releaseMode string
	releaseBy   time.Time

	tries   uint64
	asking  *call
	losing  *call
	reading *call
	oldRead *call
	ends    map[string]*call
	pauses  map[string]pause
	silent  map[string]time.Time
	unheard map[string]time.Time

	readWanted bool
	fromStart  bool
	more       bool
	pushedOn   bool
	pushedNow  bool
	anewAsked  bool
	next       uint64
	startedAt  time.Time
	doneSince  map[string]bool
	newer      map[string]bool
	unreadable map[string]bool
	savedGap   time.Time

	told      WordKind
	loser     native.RoleLeaseHolder
	owed      bool
	ending    bool
	endSince  time.Time
	endUntil  time.Time
	arriving  *call
	looks     []*call
	lastLook  time.Time
	lookPause time.Duration
	lastCall  lastCall
	still     stillness
	offline   time.Time
}

type lastCall struct {
	verb, answer string
	at           time.Time
}

func newHolder(s *Session, role Role) *holder {
	h := &holder{
		s: s, role: role, awake: make(chan struct{}, 1), ends: map[string]*call{}, pauses: map[string]pause{}, silent: map[string]time.Time{}, unheard: map[string]time.Time{},
		releaseMode: native.RoleReleaseModeRelease,
		doneSince:   map[string]bool{}, newer: map[string]bool{}, unreadable: map[string]bool{}, previous: s.cfg.PreviousSession,
	}
	h.row = newRow(s.cfg.Host, s.clock, s.times.PutOff, h.wake, func(gap time.Time) {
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

func (h *holder) step() (next time.Time) {
	now := h.now()
	h.takeAnswers(now)
	h.waited(now)
	if !h.lossBy.IsZero() && !now.Before(h.lossBy) {
		h.lost(nil)
	}
	if c := h.losing; c != nil && c.open != 0 && h.outlived(c) && !now.Before(c.went.Add(h.s.times.Repeat)) {
		c.once, c.at = true, c.went.Add(h.s.times.RepeatMost)
		h.looks, h.losing = append(h.looks, c), nil
	}
	if h.link != nil {
		if h.askLoss && !h.wish.force && h.losing == nil && !now.Before(h.freeAt()) {
			if c := h.asking; c != nil && c.looks() {
				c.stop()
				h.asking = nil
			}
			h.stopLooks()
			h.askLoss, h.losing = false, h.begin(h.newAsk(afterLoss), now)
		}
		if h.mayAsk() {
			h.serveWish(now)
			if c := h.nextAsk(now); c != nil {
				h.asking = h.begin(c, now)
			}
		}
		if h.hasRoomForALook(now) {
			h.checkNow, h.checkOwn, h.looks = false, false, append(h.looks, h.begin(h.newAsk(beside), now))
		}
		if h.searches() && !now.Before(h.nextLook()) {
			h.looks, h.lastLook = append(h.looks, h.begin(h.newAsk(atEnd), now)), now
		}
		if h.reading == nil && h.mayRead() {
			h.stopOldRead()
			h.reading = h.begin(h.newRead(now), now)
		}
		for _, c := range h.sendable() {
			h.send(c, now)
		}
	}
	h.watch(now)
	if h.ending && !h.row.busy() && (len(h.ends) == 0 || !h.hasLease()) && !h.searches() && !h.releasing {
		h.s.roleEnded(h)
	}

	sooner := func(at time.Time) {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	sooner(h.lossBy)
	sooner(h.still.next)
	for _, c := range h.claimsOut() {
		sooner(c.at)
	}
	if h.link != nil {
		for _, c := range h.sendable() {
			sooner(h.due(c))
		}
		if h.askLoss && !h.wish.force && h.losing == nil {
			sooner(h.freeAt())
		}
		if h.claimDue && h.wanted && !h.ending && (h.mayAsk() && !h.releasing || now.Before(h.claimAt)) {
			sooner(h.claimAt)
		}
		if h.mayAsk() && h.releasing {
			sooner(h.releaseBy)
		}
		if at := h.besideUntil(); now.Before(at) {
			sooner(at)
		}
		if h.checkNow && h.asking != nil {
			if at := h.placeUntil(h.asking); now.Before(at) {
				sooner(at)
			}
		}
		if h.searches() {
			sooner(h.nextLook())
		}
	}
	return next
}

func (h *holder) calls() (all []*call) {
	for _, c := range append([]*call{h.asking, h.losing, h.arriving, h.reading, h.oldRead}, h.looks...) {
		if c != nil {
			all = append(all, c)
		}
	}
	if h.hasLease() {
		for _, id := range slices.Sorted(maps.Keys(h.ends)) {
			all = append(all, h.ends[id])
		}
	}
	return all
}

func (h *holder) mayAsk() bool {
	return h.asking == nil && h.losing == nil && (h.ending || !h.now().Before(h.besideUntil()))
}

func (h *holder) hasRoomForALook(now time.Time) bool {
	c := h.asking
	if c == nil || h.losing != nil || slices.ContainsFunc(h.looks, func(c *call) bool { return c.why == beside }) {
		return false
	}
	waits := h.due(c).After(now) && (c.paused || h.keptItsPlace(c, now))
	switch c.verb {
	case native.RoleCallVerbRelease:
		return h.checkOwn && h.forbidden || (h.checkOwn || h.checkNow) && waits
	case native.RoleCallVerbClaim:
		return h.checkNow && !h.needless(c) && waits
	}
	return false
}

func (h *holder) placeUntil(c *call) time.Time {
	since := h.unheard[c.key]
	if since.IsZero() && c.open != 0 {
		since = c.since
	}
	if since.IsZero() {
		return since
	}
	return since.Add(h.s.times.Repeat)
}

func (h *holder) keptItsPlace(c *call, now time.Time) bool {
	until := h.placeUntil(c)
	return !until.IsZero() && !now.Before(until)
}

func (h *holder) besideUntil() (at time.Time) {
	for _, c := range h.looks {
		if c.why == beside && c.open != 0 {
			at = c.went.Add(h.s.times.Repeat)
		}
	}
	return at
}

func (h *holder) freeAt() time.Time {
	if h.asking == nil || h.asking.open == 0 || h.asking.verb == native.RoleCallVerbClaim && h.asking.why != beforeForce {
		return time.Time{}
	}
	return h.asking.went.Add(h.s.times.Repeat)
}

func (h *holder) sendable() []*call {
	return slices.DeleteFunc(h.calls(), func(c *call) bool {
		return c == h.asking && (h.losing != nil || !h.ending && h.now().Before(h.besideUntil()))
	})
}

func (h *holder) nextAsk(now time.Time) *call {
	switch {
	case h.releasing:
		if now.Before(h.releaseBy) && (h.row.busy() || len(h.ends) > 0) {
			return nil
		}
		return h.newRelease()
	case h.ending:
		return nil
	case h.checkOwn:
		h.checkOwn = false
		return h.newAsk(routine)
	case h.wish.blind:
		h.wish.blind = false
		return h.newAsk(afterBlind)
	case h.wanted && h.wish.force:
		if !h.wish.seenRead {
			return h.newAsk(beforeForce)
		}
		return h.newClaim(beforeForce)
	case h.claimIsDue():
		h.claimDue = false
		return h.newClaim(h.claimWhy)
	case h.checkNow:
		return h.newAsk(atHeartbeat)
	}
	return nil
}

func (h *holder) hasLease() bool { return h.held && !h.leaseless }

func (h *holder) claimsOut() []*call {
	return slices.DeleteFunc(h.calls(), func(c *call) bool { return c.verb != native.RoleCallVerbClaim || c.open == 0 })
}

func (h *holder) waited(now time.Time) {
	for _, c := range h.claimsOut() {
		if !now.Before(c.at) {
			h.noAnswer(c, now)
		}
	}
}

func (h *holder) mayRead() bool {
	return h.hasLease() && !h.ending && !h.releasing && h.readWanted && !h.row.holds()
}

func (h *holder) standing() standing {
	return standing{
		session: h.s.cfg.Session, instance: h.s.cfg.ClientInstanceID, wanted: h.wanted, held: h.held, epoch: h.epoch,
		lost: !h.lossBy.IsZero(), forbidden: h.forbidden, wishes: h.wish.open, ending: h.ending,
	}
}

func (h *holder) react(c *call, v verdict) {
	now, claims := h.now(), !h.wish.open || h.answers(c)
	if h.ending && v.do == hold {
		h.finds(v.epoch, now)
		return
	}
	letsGo := h.releasing && v.epoch == h.epoch
	switch v.do {
	case hold:
		switch {
		case letsGo:
		case !h.known.ended(v.epoch):
			h.hold(v.epoch, now)
			if claims {
				h.endWish(c)
				h.claimDue = false
			}
		case claims:
			h.heldTooLate(c, now)
		}
	case pend:
		h.endEpoch(goneToAnother)
		h.knowsHolder()
		h.pending = true
		h.endWish(c)
		if claims {
			h.claimSoon(now.Add(h.s.spread(doubled(h.s.times.Repeat, h.pends, h.s.times.ClaimMost))), routine)
			h.pends++
		}
		h.tell(Word{Kind: WordPending})
	case lose:
		h.endWish(c)
		h.lose(v.holder)
	case forbid:
		h.forbid(now)
	case holdAndClaim:
		if !letsGo {
			h.hold(v.epoch, now)
		}
		if claims {
			h.claimSoon(now, routine)
		}
	case claimSoftly:
		h.endEpoch(claimedAgain)
		h.askLoss, h.lossBy = false, time.Time{}
		if claims {
			h.claimSoon(now, routine)
		}
	case claimInTurn:
		h.suspend()
		h.askLoss = false
		if claims {
			h.claimInTurn(now)
		}
	case giveUp:
		if !h.known.ended(v.epoch) {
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

func (h *holder) heldTooLate(c *call, now time.Time) {
	lost := !h.lossBy.IsZero()
	h.askLoss = h.askLoss || lost
	h.wish.answered = h.wish.open && (lost || c.went.Before(h.known.asked))
	if h.wish.open || !lost {
		h.claimInTurn(now)
	}
}

func (h *holder) knowsHolder() {
	h.askLoss, h.lossBy, h.pending = false, time.Time{}, false
	h.hears(native.RoleCallVerbClaim)
}

func (h *holder) newWish(w wish) {
	w.number = h.wish.number + 1
	h.wish, h.claimDue = w, false
}

func (h *holder) answers(c *call) bool {
	return c.wish == h.wish.number && (c.verb == native.RoleCallVerbClaim || c.why == beforeForce || c.why == afterBlind)
}

func (h *holder) endWish(c *call) {
	if h.answers(c) {
		h.wish = wish{number: h.wish.number}
	}
}

func (h *holder) serveWish(now time.Time) {
	o := h.known.holder
	switch {
	case !h.wish.open || h.releasing:
	case h.wish.answered && h.hasLease():
		h.wish, h.claimDue = wish{number: h.wish.number}, false
	case h.wish.answered && o != nil && o.Session != h.s.cfg.Session:
		h.wish, h.claimDue = wish{number: h.wish.number}, false
		h.lose(o)
	case !h.wish.force && !h.wish.blind && !h.claimDue:
		h.claimSoon(now, routine)
	}
}

func (h *holder) hold(epoch uint64, now time.Time) {
	h.knowsHolder()
	h.previous, h.pends, h.forbidden = "", 0, false
	h.hears(native.RoleCallVerbRead)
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

func (h *holder) leased(epoch uint64, now time.Time) {
	h.stopReading()
	h.newEpoch(epoch)
	h.leaseless, h.owes = false, true
	for _, c := range h.ends {
		c.again(now)
		if !h.pauses[c.key].until.After(now) {
			c.since = time.Time{}
		}
	}
}

func (h *holder) finds(epoch uint64, now time.Time) {
	switch {
	case h.known.ended(epoch):
	case h.wanted:
		h.adopt(epoch, now)
	default:
		h.giveUp(epoch, now)
	}
}

func (h *holder) giveUp(epoch uint64, now time.Time) {
	by := h.releaseBy
	if !h.releasing || epoch != h.epoch {
		by = now.Add(h.s.times.End)
	}
	if h.forbidden {
		h.newEpoch(epoch)
		by = now
	} else {
		h.adopt(epoch, now)
	}
	h.release(by)
}

func (h *holder) adopt(epoch uint64, now time.Time) {
	if !h.held {
		h.held, h.heldSince = true, now
	}
	if h.leaseless || h.epoch != epoch {
		h.leased(epoch, now)
	}
}

func (h *holder) flow() {
	h.next, h.anewAsked = 0, false
	h.readWanted, h.fromStart, h.more, h.pushedOn = true, true, false, false
	h.row.flow()
}

func (h *holder) suspend() {
	if h.held {
		h.leaseless = true
	}
	h.row.stop()
	h.stopReading()
}

func (h *holder) ignorePage() {
	if h.reading != nil {
		h.reading.stale = true
	}
}

func (h *holder) stopOldRead() {
	if h.oldRead != nil {
		h.oldRead.stop()
		h.oldRead = nil
	}
}

func (h *holder) stopReading() {
	h.stopOldRead()
	if h.reading != nil {
		h.reading.stop()
		h.reading = nil
	}
	h.readWanted, h.fromStart, h.more, h.pushedOn = false, false, false, false
}

type epochEnd int

const (
	claimedAgain epochEnd = iota
	givenUp
	goneToAnother
)

func (h *holder) newEpoch(epoch uint64) {
	if epoch == h.epoch {
		return
	}
	if c := h.asking; c != nil && c.verb == native.RoleCallVerbRelease {
		c.stop()
		h.asking = nil
	}
	h.releaseEnds()
	h.epoch = epoch
}

func (h *holder) endEpoch(how epochEnd) {
	if how == claimedAgain && (!h.wanted || h.ending) {
		how = givenUp
	}
	h.known.end(h.epoch)
	h.releaseEnds()
	switch how {
	case claimedAgain:
		h.suspend()
	case givenUp:
		h.leave()
	case goneToAnother:
		h.drop()
	}
}

func (h *holder) drop() {
	h.leave()
	h.owes = false
	for _, c := range h.ends {
		delete(h.unheard, c.key)
	}
	clear(h.ends)
}

func (h *holder) leave() {
	h.suspend()
	h.row.giveUp()
	h.held, h.leaseless = false, false
	h.hears(native.RoleCallVerbCatchup)
	clear(h.newer)
	for _, c := range h.ends {
		c.stop()
	}
}

func (h *holder) lose(holder *native.RoleLeaseHolder) {
	how := goneToAnother
	if holder == nil {
		how = givenUp
	}
	h.endEpoch(how)
	h.lost(holder)
}

func (h *holder) lost(holder *native.RoleLeaseHolder) {
	h.askLoss, h.lossBy, h.pending = false, time.Time{}, false
	if !h.wanted {
		if holder != nil && holder.Session != h.s.cfg.Session && h.told == WordLost && h.loser != (native.RoleLeaseHolder{}) {
			h.tell(Word{Kind: WordLost, Holder: holder})
		}
		return
	}
	h.wanted = h.wish.open || h.ending
	if !h.wanted {
		h.claimDue, h.checkOwn = false, h.checkOwn || h.claimDue
		clear(h.silent)
		clear(h.unheard)
	}
	h.tell(Word{Kind: WordLost, Holder: holder})
}

func (h *holder) forbid(now time.Time) {
	h.leave()
	h.knowsHolder()
	h.newWish(wish{})
	h.forbidden, h.checkOwn = true, true
	if !h.known.ended(h.epoch) {
		h.release(now)
	}
	if h.wanted {
		h.tell(Word{Kind: WordNotAllowed, Reason: "the session's rights do not reach the role's project"})
	}
}

func (h *holder) release(by time.Time) {
	h.releasing, h.releaseBy = true, h.within(by)
}

func (h *holder) within(by time.Time) time.Time {
	if !h.ending {
		return by
	}
	now := h.now()
	last := h.endUntil.Add(-h.endUntil.Sub(h.endSince) / 5)
	if half := now.Add(h.endUntil.Sub(now) / 2); half.After(last) {
		last = half
	}
	if by.Before(last) {
		return by
	}
	return last
}

func (h *holder) releaseEnds() {
	h.releasing, h.releasesOut = false, 0
	h.hears(native.RoleCallVerbRelease)
}

func (h *holder) keep() {
	h.releaseEnds()
	h.releaseMode = native.RoleReleaseModeRelease
	if h.hasLease() && !h.ending {
		h.tell(Word{Kind: WordHeld})
		h.flow()
	}
}

func (h *holder) superseded(now time.Time) {
	h.endEpoch(givenUp)
	if !h.wanted || h.ending {
		return
	}
	h.stopLosing()
	h.askLoss, h.lossBy = true, now.Add(h.s.times.LossWithin)
}

func (h *holder) stopLosing() (stopped bool) {
	if h.losing == nil {
		return false
	}
	h.losing.stop()
	h.losing = nil
	return true
}

func (h *holder) claimAgain(now time.Time) {
	if !h.held {
		return
	}
	h.endEpoch(claimedAgain)
	if !h.wanted || h.ending || h.claimDue || h.claims() {
		return
	}
	h.claimInTurn(now)
}

func (h *holder) quiet(now time.Time) bool {
	return h.lastAgain.IsZero() || now.Sub(h.lastAgain) >= h.s.times.ClaimQuiet
}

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
		case !h.owes:
		case a.answer.handled:
			h.end(a.entry.id, a.entry.place.seq, nil, now)
		default:
			h.end(a.entry.id, a.entry.place.seq, &a.answer.reason, now)
		}
	}
	if anew && !h.anewAsked && h.hasLease() {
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
			if !h.unreadable[c.Copy] {
				h.unreadable[c.Copy] = true
				h.row.say(Word{Kind: WordUnreadable, Role: h.role})
			}
			h.end(c.Copy, c.Seq, &native.DeadLetterReason{Kind: unreadableBody}, now)
			continue
		}
		copies = append(copies, &entry{id: c.Copy, place: place{seq: c.Seq}, item: Item{Role: h.role, Copy: &Copy{
			ID: c.Copy, StoredAt: time.UnixMilli(int64(c.FirstAt)), Repeat: c.Repeat, Digest: c.PublicationDigest,
			OriginSubject: c.OriginSubject, OriginProject: c.OriginProject, Body: c.Body, Envelope: envelope,
		}}})
	}
	reached := h.next
	if !a.More {
		reached = math.MaxUint64
	}
	h.row.add(copies, reached, anew)
	if !a.More {
		h.row.readToTheEnd()
	}
}

func (h *holder) tell(w Word) {
	var loser native.RoleLeaseHolder
	if w.Holder != nil {
		loser = native.RoleLeaseHolder{Session: w.Holder.Session, ClientInstanceID: w.Holder.ClientInstanceID}
	}
	switch {
	case h.told == w.Kind && (w.Holder == nil || loser == h.loser) && (!h.owed || h.wish.open):
		return
	case h.letGo && h.wish.open && (w.Kind == WordLost || w.Kind == WordPending):
		return
	}
	h.told, h.loser, h.owed = w.Kind, loser, false
	w.Role = h.role
	h.letGo = false
	h.row.say(w)
}

func (h *holder) claimed(byForce bool) {
	now := h.now()
	if !h.wanted {
		h.wantedAt = now
	}
	h.wanted, h.pends = true, 0
	h.owed, h.forbidden = h.told != WordHeld, false
	if h.releasing && h.releasesOut == 0 && (h.asking == nil || h.asking.verb != native.RoleCallVerbRelease) {
		h.keep()
	}
	if !h.releasing {
		h.releaseMode = native.RoleReleaseModeRelease
	}
	h.newWish(wish{open: true, force: byForce})
	if byForce {
		return
	}
	if h.hasLease() && !h.releasing {
		h.tell(Word{Kind: WordHeld})
	}
	h.claimSoon(now, routine)
}

func (h *holder) claims() bool {
	return h.asking != nil && h.asking.verb == native.RoleCallVerbClaim && !h.needless(h.asking)
}

func (h *holder) released(mode string) {
	h.newWish(wish{})
	h.wanted, h.told, h.checkOwn, h.releaseMode = false, "", len(h.out) > 0, mode
	h.letGo = true
	h.knowsHolder()
	switch {
	case h.known.ended(h.epoch):
		h.leave()
	case !h.held:
		h.release(h.now())
	default:
		h.row.stop()
		h.row.giveUp()
		h.ignorePage()
		if h.reading != nil {
			h.reading.over = true
			h.oldRead, h.reading = h.reading, nil
		}
		h.readWanted, h.fromStart = false, false
		h.release(h.now().Add(h.s.times.End))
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

func (h *holder) readOn(now time.Time, isNew bool) {
	h.fromStart = h.fromStart || now.Sub(h.startedAt) >= h.s.times.ReadAnew
	h.readWanted = h.readWanted || h.fromStart || isNew
}

func (h *holder) beat() {
	now := h.now()
	switch {
	case h.link == nil:
	case h.losing != nil:
	case h.asking != nil && h.asking.looks() && !h.needless(h.asking):
	case h.renews() && h.asking != nil && h.asking.why == beforeForce && h.asking.verb == native.RoleCallVerbRead:
		if h.arriving == nil && h.keptItsPlace(h.asking, now) {
			h.arriving = h.begin(h.newClaim(renewal), now)
			h.arriving.at = now
		}
	case !h.saidAt.IsZero() && now.Sub(h.saidAt) < h.s.times.Repeat:
	case h.renews() && !h.claims():
		h.claimSoon(now, atHeartbeat)
	case h.held || h.mayArrive():
		h.checkNow = true
	}
}

func (h *holder) renews() bool {
	return h.hasLease() && h.wanted && !h.rightsAt.IsZero() && h.renewed.Before(h.rightsAt.Add(h.s.times.ClaimLate))
}

func (h *holder) mayArrive() bool {
	return !h.lastClaim.went.IsZero() && h.lookedAt.Before(h.lastClaim.went.Add(h.s.times.ClaimLate))
}

func (h *holder) given(rights bool) {
	if !rights {
		h.offline = time.Time{}
	} else if h.offline.IsZero() {
		h.offline = h.now()
	}
}

func (h *holder) disconnected(lasted bool) {
	h.link = nil
	if lasted || h.movedAt.After(h.offline) {
		h.offline = h.now()
	}
	for _, c := range h.calls() {
		c.stop()
	}
	h.arriving = nil
	h.stopLooks()
	for _, c := range h.ends {
		c.stop()
	}
	h.row.stop()
	h.stopReading()
}

func (h *holder) connected(l *link, changed bool) {
	now := h.now()
	h.link = l
	if changed {
		h.rightsAt, h.forbidden = now, false
	}
	h.takeAnswers(now)
	if c := h.asking; c != nil {
		switch {
		case c.blind && !c.went.IsZero():
			h.asking = nil
			h.askBlindly()
		case changed:
			h.asking = nil
			h.wish.blind = c.why == afterBlind && h.answers(c)
			if c.looks() {
				h.hears(c.key)
			}
		case c.verb == native.RoleCallVerbRelease && len(h.ends) > 0:
			h.asking = nil
		default:
			c.again(now)
		}
	}
	h.askLoss = h.stopLosing() || h.askLoss
	for _, c := range h.ends {
		c.again(now)
		if by := h.within(now.Add(h.s.times.Repeat)); !h.due(c).After(now) && by.After(h.releaseBy) {
			h.releaseBy = by
		}
	}
	switch {
	case h.ending || h.wish.force || h.wish.blind || h.claims():
	case !h.wanted || h.forbidden:
		h.checkNow = h.checkNow || h.mayArrive()
	case !h.lossBy.IsZero() && !h.wish.open:
	case !h.claimDue || h.claimWhy != afterNoLease:
		h.claimSoon(now, routine)
	}
	if h.hasLease() && !h.releasing && !h.ending {
		h.flow()
	}
}

func (h *holder) endsLater(until time.Time) {
	now := h.now()
	h.endSince, h.endUntil = now, until
	h.releaseBy = h.within(now.Add(h.s.times.End))
}

func (h *holder) finish(until time.Time, bound time.Duration) {
	h.ending, h.endSince, h.endUntil = true, h.now(), until
	h.lookPause = min(h.s.times.PauseLeast, bound/4)
	h.releaseBy = h.within(h.releaseBy)
	h.newWish(wish{})
	if c := h.asking; c != nil && c.verb != native.RoleCallVerbRelease {
		c.stop()
		h.asking = nil
	}
	h.stopLosing()
	h.askLoss, h.lossBy = false, time.Time{}
	h.row.stop()
	h.stopReading()
}
