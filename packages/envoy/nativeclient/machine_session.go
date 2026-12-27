package nativeclient

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The session's operations on its contexts as a whole: a change of scope, the session's end and a
// suspension.
//
// The session's end stops every context's registration, its registration after a challenge's
// report, its reconnect recovery and every other request and host delivery, so its connections
// carry the retirements alone; the position writes in flight still finish, and every pending follow
// or unfollow ends. It sends every context's retirement at once, reports every answer with its send
// and answer time, an unavailable answer and its retry's answer included, and closes the session's
// connection once every retirement has its final answer: a result, or a refusal no retry can
// change. A retirement refused retired or unknown there sends no registration and no retirement
// again: fan-out's absence retirement ends that context. A suspension is no end: it retires
// nothing. A running session's retirement refused retired or unknown checks the tail; on
// its challenge the host reports the gap and the context registers again, acknowledging it, and
// then the same retirement goes again, so the context ends retired.

// retirement is a context's retirement and its attempt in progress. The retirement is one change:
// its first attempt draws its change id, and every retry, after a lost answer, an unavailable
// answer, a failed send, a reconnect or the session's end, carries the same one, each attempt under
// a request id of its own.
type retirement struct {
	// change is the change id, "" until the first attempt draws it; id is the request id of the
	// attempt in flight, "" while none is, and sentAt when it went; hold says the next attempt
	// waits for its timer, recovering that it waits for a retired or unknown refusal's recheck or
	// registration, and done that an answer was final.
	change     string
	id         string
	sentAt     time.Time
	hold       bool
	recovering bool
	done       bool
}

// wake lets the next attempt go: the one in flight is lost, or the wait for a retry is over.
func (rt *retirement) wake() {
	rt.id, rt.hold = "", false
}

func (m *Machine) changeScope(in ChangeScope) {
	o, ok := m.contexts[in.From]
	to := m.contexts[in.To.ID]
	var pending *contextState
	if ok {
		pending = o.returning
	}
	var why string
	switch {
	case !ok:
		why = "no context " + in.From
	case o.leaving() && pending == nil:
		why = "context " + in.From + " is already leaving"
	case m.ending:
		why = "the session is ending"
	case len(in.To.Roles) > 0:
		why = "a scope change names no role"
	case to != nil && (!to.leaving() || to.returning != nil):
		why = "context " + in.To.ID + " is held already"
	}
	if to != nil {
		in.To.Position = nil
	}
	var n *contextState
	var err error
	if why != "" {
		err = errors.New(why)
	} else {
		n, err = newContextState(m.session, in.To)
	}
	m.emit(ScopeChanged{Context: in.To.ID, Err: err})
	if err != nil {
		m.emit(Count{Context: in.From, Reason: CountInvalidScopeChange, Detail: err.Error()})
		return
	}
	n.registered = false
	prev := o
	if pending != nil {
		prev, o.returning = pending.predecessor, nil
		n.kept = pending.kept
		m.endChanges(pending, ErrContextLeaving)
	}
	prev.successor, n.predecessor = n, prev
	if pending == nil {
		m.leave(o, in.Now)
	} else {
		m.stopRoles(o, in.Now)
	}
	if to == nil {
		m.contexts[n.id] = n
	} else {
		to.returning = n
		if rt := to.retiring; rt != nil {
			switch {
			case rt.sentAt.IsZero():
				to.retiring = nil
				m.disarm(to, TimerRetirement)
			case rt.recovering:
				rt.recovering, rt.done = false, true
			}
		}
	}
	m.pump(o, in.Now)
}

func (m *Machine) leave(o *contextState, now time.Time) {
	m.endAttempt(o)
	m.endChanges(o, ErrContextLeaving)
	o.pairMarker = nil
	m.moves = append(m.moves, o)
	m.arm(o, TimerHandover, now.Add(2*m.periods.Heartbeat))
	n := m.latest(o)
	m.releaseWaiting(o)
	for _, e := range o.kept.buf {
		m.handOver(n, e)
	}
	o.kept = frameBuffer{}
	for _, e := range o.buf {
		if m.accepted(o, e) {
			m.handOver(n, e)
		}
	}
	m.endInherited(o)
	o.frameBuffer = frameBuffer{}
	o.gapQueued, o.markerCheck = false, false
	m.stopRoles(o, now)
	if !o.subscribed {
		m.expireStorage(o)
	}
}

func (m *Machine) handOver(n *contextState, e *entry) {
	e.handed = true
	m.keep(n, e)
}

func (m *Machine) releaseWaiting(o *contextState) {
	it := o.item
	if it == nil || !o.hostWaiting || !repeatable(it) {
		return
	}
	if it.copy != nil && it.copy.Replay == "" {
		m.handOver(m.latest(o), &entry{frame: *it.frame, copy: it.copy, size: it.size})
	}
	o.item, o.hostWaiting = nil, false
	m.disarm(o, TimerHost)
}

func repeatable(it *item) bool {
	return it.gap == nil || it.frame != nil || it.gap.Kind != native.GapKindStreamReplaced && it.gap.RecordKey == ""
}

func (m *Machine) expireStorage(o *contextState) {
	o.storageExpired = true
	m.disarm(o, TimerHandover)
	m.abandonStorage(o)
}

func (m *Machine) abandonStorage(o *contextState) {
	if o.writing != nil {
		m.emit(StopPositionWrites{Context: o.id})
	}
	o.writing, o.writeQueued, o.writeHold = nil, false, false
	m.disarm(o, TimerWrite)
	m.disarm(o, TimerRepeats)
	if it := o.item; it != nil && it.refusal != nil {
		o.item = nil
		m.disarm(o, TimerDeadLetter)
	}
}

func (m *Machine) admits(c *contextState, e *entry) bool {
	origin := &e.copy.Origin
	if strings.HasPrefix(origin.Subject, contracts.GithubTopicPrefix) ||
		!native.ScopePermits(c.scope, c.readOnly, false, c.projects, origin.Project, origin.Subject, "") {
		return false
	}
	if origin.AgentInput != nil || slices.Contains(contracts.TopicForms(origin.Subject), contracts.LegacyAgentSubject(e.frame.MailboxSession)) {
		return true
	}
	if _, sid, ok := native.ParseNoticeSubject(origin.Subject); ok {
		return sid == e.frame.MailboxSession
	}
	if sid, ok := native.ParseBrokerWakeSubject(origin.Subject); ok {
		return sid == e.frame.MailboxSession
	}
	if slices.Contains(e.frame.Item.Copy.SessionContexts, c.id) {
		return true
	}
	return slices.ContainsFunc(c.requested, func(topic string) bool {
		return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, origin.Subject) })
	})
}

func (m *Machine) latest(c *contextState) *contextState {
	for c.successor != nil {
		c = c.successor
	}
	return c
}

func (c *contextState) owesSessionWork() bool {
	return !c.idle() || c.replaceQueued
}

func (c *contextState) earlierOwes() bool {
	for o := c.predecessor; o != nil; o = o.predecessor {
		if o.owesSessionWork() {
			return true
		}
	}
	return false
}

func (m *Machine) moveScopes(now time.Time) {
	if m.ending {
		return
	}
	for i := 0; i < len(m.moves); {
		o := m.moves[i]
		if o.storageExpired {
			m.abandonStorage(o)
		}
		m.pumpRoles(o, now)
		n, owes := m.latest(o), o.owesSessionWork()
		retired := o.retiring != nil && o.retiring.done
		switch {
		case owes:
		case o.returning != nil && (o.retiring == nil || retired):
			m.resume(o)
			m.pumpLatest(n, now)
			continue
		case o.returning == nil && retired && m.handedOver(o, true):
			m.emit(Close{Context: o.id})
			m.drop(o)
			m.pumpLatest(n, now)
			continue
		}
		i++
		m.pumpLatest(n, now)
		if !owes && o.returning == nil && o.retiring == nil && n.registered && m.handedOver(o, false) {
			o.retiring = &retirement{}
			m.retire(o, now)
		}
	}
}

func (m *Machine) pumpLatest(n *contextState, now time.Time) {
	if c := m.contexts[n.id]; c == n {
		m.pump(n, now)
	} else {
		m.pumpRoles(c, now)
	}
}

func (m *Machine) resume(o *contextState) {
	n := o.returning
	m.disarmContext(o, false)
	m.forget(o)
	n.roles, n.released, n.arrivals = o.roles, o.released, o.arrivals
	m.settleRoles(n)
	m.contexts[n.id] = n
	m.emit(ResumeContext{Context: n.id})
}

func (m *Machine) resumed(c *contextState, p *native.NativePosition) {
	if p == nil || c.subscribed || c.hasRecord() {
		return
	}
	if err := c.startAt(*p); err != nil {
		m.count(c, CountInvalidScopeChange, err.Error())
	}
}

// changeReturningTopics takes a topic change of a context whose next run waits for run o. One that
// o's open Handle makes ends at once, since that run waits for the Handle.
func (m *Machine) changeReturningTopics(o *contextState, in ChangeTopics) {
	n, open := o.returning, o.handling(in.HandleTicket)
	if err := topicChangeError(in); err != nil || open && len(n.changes) == 0 {
		if err == nil {
			n.topics = appliedTopics(n.topics, &topicChange{verb: in.Verb, topics: in.Topics})
		}
		m.emit(TopicsChanged{Context: in.Context, Ticket: in.Ticket, Err: err})
		return
	}
	ch := &topicChange{ticket: in.Ticket, verb: in.Verb, topics: slices.Clone(in.Topics)}
	if open {
		m.emit(TopicsChanged{Context: in.Context, Ticket: in.Ticket})
		ch.ticket = 0
	}
	n.changes = append(n.changes, ch)
}

// retire sends the next attempt of the context's retirement, on its own connection once it is up.
func (m *Machine) retire(c *contextState, now time.Time) {
	rt := c.retiring
	if rt == nil || rt.done || rt.id != "" || rt.hold || rt.recovering || !c.subscribed {
		return
	}
	change, ok := m.changeID(c, rt.change)
	if !ok {
		rt.hold = true
		m.arm(c, TimerRetirement, now.Add(m.periods.Retry))
		return
	}
	rt.change, rt.id, rt.sentAt = change, m.newRequestID(), now
	m.emit(SendRetirement{Context: c.id, Request: listenerwire.CatchupRetireRequest{RequestID: rt.id, Change: rt.change}})
	m.arm(c, TimerRetirement, now.Add(m.periods.CatchupAnswer))
}

// retirementAnswer takes the answer of the context's retirement in flight, which the session's
// end reports. A result retires the context; a retry refusal asks again after its interval; a
// retired or unknown refusal of a running session's retirement checks the tail first; any other
// refusal, and every refusal at the session's end, is final, and leaves the context registered.
func (m *Machine) retirementAnswer(c *contextState, now time.Time, ans RetirementAnswer) {
	rt := c.retiring
	if rt == nil || rt.id == "" || ans.RequestID != rt.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbRetire))
		return
	}
	rt.id = ""
	m.disarm(c, TimerRetirement)
	if m.ending {
		m.report = append(m.report, RetirementReport{Context: c.id, SentAt: rt.sentAt, AnsweredAt: now, Result: ans.Result, Refusal: ans.Refusal, Err: ans.Err})
	}
	ref, r := contextRefusal(ans.Refusal), ans.Result
	switch {
	case ans.Err != nil:
		m.count(c, CountRefusal, refusedWord(ans.Err))
	case ref == nil && r != nil:
		c.registered = false
	case ref != nil && retryable(ref.Code):
		rt.hold = true
		m.arm(c, TimerRetirement, now.Add(m.retryAfter(ref)))
		return
	case ref != nil && gone(ref.Code) && !m.ending && c.returning == nil:
		rt.recovering = true
		m.recheck(c, now)
		return
	default:
		m.count(c, CountRefusal, refusalCode(ref))
	}
	rt.done = true
}

// drop takes a context out of the machine, with its timers.
func (m *Machine) drop(c *contextState) {
	m.disarmContext(c, true)
	m.forget(c)
	delete(m.contexts, c.id)
}

func (m *Machine) disarmContext(c *contextState, roles bool) {
	var timers []Timer
	for t := range m.armed {
		if t.Context == c.id && (roles || t.Mailbox == "") {
			timers = append(timers, t)
		}
	}
	slices.SortFunc(timers, func(a, b Timer) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Mailbox, b.Mailbox))
	})
	for _, t := range timers {
		m.disarmTimer(t)
	}
}

func (m *Machine) forget(o *contextState) {
	m.moves = slices.DeleteFunc(m.moves, func(c *contextState) bool { return c == o })
	if p := o.predecessor; p != nil {
		p.successor = o.successor
	}
	if n := o.successor; n != nil {
		n.predecessor = o.predecessor
	}
}

// endSession ends the session: it sends the retirement of every context in this one step, each
// whose connection is up, in context order, and every later step sends no other request
// (endEffect). A scope change's retirement under way is the same change, whose change id the end's
// attempts keep. Each catch-up attempt, registration and change in progress ends here.
func (m *Machine) endSession(now time.Time) {
	if m.ending {
		return
	}
	m.ending = true
	for _, id := range slices.Sorted(maps.Keys(m.contexts)) {
		c := m.contexts[id]
		m.halt(c)
		var change string
		if rt := c.retiring; rt != nil {
			if rt.done {
				// A retired old context stays open only to hand over role work, which the end
				// does not wait for: it retires nothing again.
				continue
			}
			if rt.id != "" {
				// A scope change's retirement in flight: the end's attempt takes its place.
				m.disarm(c, TimerRetirement)
			}
			change = rt.change
		}
		c.retiring = &retirement{change: change}
		m.retire(c, now)
	}
	m.finishEnd()
}

func (m *Machine) halt(c *contextState) {
	m.endAttempt(c)
	m.endRegistration(c)
	m.endChanges(c, ErrEnding)
	if c.returning != nil {
		m.endChanges(c.returning, ErrEnding)
	}
	c.recheckOwed = false
}

// finishEnd closes the session's connection once no host call of any context or role mailbox is
// outstanding (hostBusy) and every position write the end let finish is durable: none is in
// flight, held for its retry or queued behind another. At the session's end it waits too for
// every context's retirement's final answer and reports the end first; a suspension retires
// nothing and reports nothing.
func (m *Machine) finishEnd() {
	if !m.ending || m.closed {
		return
	}
	for _, c := range m.contexts {
		if !m.suspended && !c.retiring.done || c.hostBusy(nil) || c.rolesBusy() || c.writing != nil || c.writeQueued || m.isArmed(c, TimerRepeats) {
			return
		}
	}
	if !m.suspended {
		m.emit(EndReport{Retirements: m.report})
	}
	m.emit(Close{})
	m.report = nil
	m.closed = true
}

// suspend stops the session with every context still registered: it ends each catch-up attempt,
// starts no other work, as the end does (ending), and closes the session's connection once
// finishEnd finds no host call running and no permitted position write outstanding.
func (m *Machine) suspend() {
	if m.ending {
		return
	}
	m.ending, m.suspended = true, true
	for _, id := range slices.Sorted(maps.Keys(m.contexts)) {
		m.halt(m.contexts[id])
	}
	m.finishEnd()
}
