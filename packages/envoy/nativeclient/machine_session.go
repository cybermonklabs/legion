package nativeclient

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// The session's operations on its contexts as a whole: a change of scope, the session's end and a
// suspension.
//
// A scope change from context O to a new context N takes four steps. (1) N registers, and the
// marker of its registration in force is its activation point. (2) O's handler stops: O takes no
// new item, and finishes the one it holds until its last position write is durable; of each role
// mailbox it gives the host nothing new and reads nothing, but sends the receipts it owes, and it
// hands a mailbox that N holds over once no copy of it is with the host and each receipt it owes is
// durable or refused; N works such a mailbox only after that. (3) N reads its merged view until
// read_seq reaches its activation point, a live copy only waking a merged read; it reads only after
// step 2, so the merged view reads O's mailbox above every copy O handled. (4) O retires on its own
// connection, and that connection closes once the retirement has its final answer. Step 4 waits for
// steps 1 and 2 and for O's handover of each role mailbox N holds, so no mail reaches neither
// context and no receipt O owes is lost, and step 3 waits for nothing of step 4, so a failed
// retirement leaves O registered and blocks nothing. The session's end retires O with every other
// context, handed over or not.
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

// changeScope begins a scope change from context in.From to the new context in.To, which the
// machine holds from now on and which registers once its live subscription is confirmed.
func (m *Machine) changeScope(in ChangeScope) {
	o, ok := m.contexts[in.From]
	var why string
	switch {
	case !ok:
		why = "no context " + in.From
	case o.leaving():
		why = "context " + in.From + " is already leaving"
	case m.ending:
		why = "the session is ending"
	case in.To.Activated || len(in.To.Roles) > 0:
		why = "a scope change names no activation or role"
	case m.contexts[in.To.ID] != nil:
		why = "context " + in.To.ID + " is held already"
	}
	if why == "" {
		n, err := newContextState(m.session, in.To)
		if err != nil {
			why = err.Error()
		} else {
			m.endAttempt(o)
			n.registered = false
			m.contexts[n.id] = n
			o.successor, n.predecessor = n, o
			m.leaveClaimed(o)
			m.moves = append(m.moves, o)
			m.endChanges(o, ErrContextLeaving)
			return
		}
	}
	m.emit(Count{Context: in.From, Reason: CountInvalidScopeChange, Detail: why})
}

// moveScopes takes the next steps of each scope change in progress: once the old context holds
// nothing and has no position write in flight, the new one may read (step 3), and once the new
// one's registration is in force and the old one has handed over each role mailbox the new one
// holds, the old one retires (step 4). The new context's role mailboxes go on at each step, so one
// moves as soon as the old context hands it over. The old context closes once its retirement has
// its final answer, it is idle again, its host calls returned and a write its recovery made
// durable, and its role work has ended in every mailbox it holds, held by another context yet or
// not.
func (m *Machine) moveScopes(now time.Time) {
	if m.ending {
		return
	}
	for i := 0; i < len(m.moves); {
		o := m.moves[i]
		i++
		if o.retiring != nil && o.retiring.done && o.idle() && m.handedOver(o, true) {
			m.emit(Close{Context: o.id})
			m.drop(o)
			if n := o.successor; !n.leaving() {
				m.pumpRoles(n, now)
			}
			i--
			continue
		}
		n := o.successor
		if !n.leaving() {
			m.pumpRoles(n, now)
		}
		if !o.idle() {
			continue
		}
		if n.predecessor == o {
			n.predecessor = nil
			m.pump(n, now)
		}
		if o.retiring == nil && n.registered && m.handedOver(o, false) {
			o.retiring = &retirement{}
			m.retire(o, now)
		}
	}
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
	case ref != nil && gone(ref.Code) && !m.ending:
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
	var timers []Timer
	for t := range m.armed {
		if t.Context == c.id {
			timers = append(timers, t)
		}
	}
	slices.SortFunc(timers, func(a, b Timer) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Mailbox, b.Mailbox))
	})
	for _, t := range timers {
		m.disarmTimer(t)
	}
	m.moves = slices.DeleteFunc(m.moves, func(o *contextState) bool { return o == c })
	delete(m.contexts, c.id)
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
