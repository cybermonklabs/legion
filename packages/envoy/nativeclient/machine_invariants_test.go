package nativeclient_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// invariants checks, after every step of a Machine rig, the rules the effect stream keeps whatever
// a case drives:
//
//   - no Deliver or ReportGap goes while a host call of the same context, or of the same role
//     mailbox whichever context holds it, is outstanding, except the report a refused change's
//     recovery owes while the Handle whose unfollow waits for that recovery runs: a report of the
//     context keyed by a challenge the context took;
//   - after EndSession or Suspend only the end's own effects go: retirements, position writes and
//     their timers, disarmed timers, ended waits and changes, withheld counts, counts, the report
//     and the close;
//   - no Close goes while a position write it closes over is in flight, or a host call it closes
//     over is outstanding;
//   - a withheld count the host has not been told belongs to an attempt still in progress;
//   - an activation point that becomes known under an identity a restore bounds is above that
//     restore's restored_through, unless it is the start's own activation at 0.
//
// A host call is outstanding from its effect to the HostAnswer or ContextIsNewAnswer that names its
// context and ticket: the host has returned once the input comes.
type invariants struct {
	t    *testing.T
	m    *nativeclient.Machine
	fail func(format string, args ...any)
	// started says each context's ContextConfig.Activated.
	started  map[string]bool
	replaced map[string]bool
	// calls are the host calls outstanding, writes the position writes in flight by context.
	calls         []invariantCall
	writes        map[string]map[uint64]bool
	armed         map[nativeclient.Timer]time.Time
	unfollows     map[string]map[uint64]uint64
	changes       map[string]map[uint64]bool
	recoveries    map[string]recovery
	registrations map[string]bool
	subscribed    map[string]bool
	bounds        map[string]restoreBound
	floors        map[string]uint64
	ending        bool
	suspended     bool
	closed        bool
}

type invariantCall struct {
	lane, context string
	ticket        uint64
	kind          string
	key           string
}

type recovery struct {
	binding native.ContextBinding
	key     string
}

type restoreBound struct {
	stream  string
	through uint64
}

// contextSnapshot is what the checker reads of a context before a step.
type contextSnapshot struct {
	known     bool
	activated bool
	stream    string
	floor     uint64
	request   string
	withheld  uint64
}

func newInvariants(t *testing.T, m *nativeclient.Machine, started map[string]bool) *invariants {
	return &invariants{t: t, m: m, fail: t.Errorf, started: started, replaced: map[string]bool{}, writes: map[string]map[uint64]bool{},
		armed: map[nativeclient.Timer]time.Time{}, unfollows: map[string]map[uint64]uint64{}, changes: map[string]map[uint64]bool{},
		recoveries: map[string]recovery{}, registrations: map[string]bool{}, subscribed: map[string]bool{},
		bounds: map[string]restoreBound{}, floors: map[string]uint64{}}
}

// contexts is every context the checker has seen named.
func (v *invariants) contexts() []string {
	var ids []string
	for id := range v.started {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (v *invariants) snapshot() map[string]contextSnapshot {
	s := map[string]contextSnapshot{}
	for _, id := range v.contexts() {
		view, ok := v.m.View(id)
		if !ok {
			continue
		}
		_, known := nativeclient.ActivationPoint(v.m, id)
		request, count, _ := nativeclient.PendingWithheld(v.m, id)
		s[id] = contextSnapshot{known: known, activated: view.Activated, stream: view.MailboxStreamID,
			floor: nativeclient.ActivationFloor(v.m, id), request: request, withheld: count}
	}
	return s
}

// observe checks the effects of one step of input in, taken with the machine as before shows it.
func (v *invariants) observe(in nativeclient.Input, effects []nativeclient.Effect, before map[string]contextSnapshot) {
	v.t.Helper()
	v.take(in, before)
	told := map[string]uint64{}
	for _, e := range effects {
		v.effect(e)
		if w, ok := e.(nativeclient.WithheldCopies); ok {
			told[w.Context] = max(told[w.Context], w.Count)
		}
	}
	v.after(before, told)
	v.live()
}

func (v *invariants) take(in nativeclient.Input, before map[string]contextSnapshot) {
	switch in := in.(type) {
	case nativeclient.EndSession:
		v.ending = true
	case nativeclient.Suspend:
		if !v.ending {
			v.ending, v.suspended = true, true
		}
	case nativeclient.ChangeScope:
		if _, ok := v.started[in.To.ID]; !ok {
			v.started[in.To.ID] = false
		}
	case nativeclient.ChangeTopics:
		if v.changes[in.Context] == nil {
			v.changes[in.Context] = map[uint64]bool{}
		}
		v.changes[in.Context][in.Ticket] = true
		if in.HandleTicket != 0 {
			if v.unfollows[in.Context] == nil {
				v.unfollows[in.Context] = map[uint64]uint64{}
			}
			v.unfollows[in.Context][in.Ticket] = in.HandleTicket
		}
	case nativeclient.Subscribed:
		v.subscribed[in.Context] = true
	case nativeclient.Disconnected:
		v.subscribed[in.Context] = false
	case nativeclient.TimerFired:
		if at, ok := v.armed[in.Timer]; ok && !in.Now.Before(at) {
			delete(v.armed, in.Timer)
		}
	case nativeclient.HostAnswer:
		v.end(in.Context, in.Ticket, false, in.Outcome == nativeclient.HostApplied || in.Outcome == nativeclient.HostAlreadyApplied)
	case nativeclient.ContextIsNewAnswer:
		v.end(in.Context, in.Ticket, true, in.Err == nil && in.New)
	case nativeclient.PositionWritten:
		delete(v.writes[in.Context], in.Write)
	case nativeclient.PositionFound:
		delete(v.writes[in.Context], in.Write)
	case nativeclient.TailAnswer:
		if ch := in.Answer.Challenge; ch != nil {
			v.challenge(in.Context, ch.Challenge, false)
		}
		if r := in.Answer.Result; r != nil && in.RestoredThrough != nil {
			if b := before[in.Context]; !b.activated || b.stream != r.MailboxStreamID {
				v.bounds[in.Context] = restoreBound{stream: r.MailboxStreamID, through: *in.RestoredThrough}
			}
		}
	case nativeclient.RegistrationAnswer:
		acknowledges, sent := v.registrations[in.RequestID]
		if !sent {
			break
		}
		delete(v.registrations, in.RequestID)
		switch {
		case in.Challenge != nil:
			v.challenge(in.Context, in.Challenge.Challenge, acknowledges)
		case in.Result != nil && in.Refusal == nil && in.Err == nil:
			delete(v.recoveries, in.Context)
		}
	}
}

func (v *invariants) challenge(cid string, b native.ContextBinding, acknowledged bool) {
	key, err := native.GapChallengeRecordKey(b)
	if err != nil {
		return
	}
	if old, ok := v.recoveries[cid]; ok && !acknowledged && sameBindingState(old.binding, b) {
		return
	}
	v.recoveries[cid] = recovery{binding: b, key: key}
}

func sameBindingState(a, b native.ContextBinding) bool {
	ra, rb := a.Retirement, b.Retirement
	a.At, b.At, a.Retirement, b.Retirement = time.Time{}, time.Time{}, nil, nil
	return a == b && (ra == nil) == (rb == nil) && (ra == nil || *ra == *rb)
}

// end ends the host call of context cid and ticket, a question's or a Handle's or ReportGap's.
func (v *invariants) end(cid string, ticket uint64, question, succeeded bool) {
	v.calls = slices.DeleteFunc(v.calls, func(c invariantCall) bool {
		if c.context != cid || c.ticket != ticket || question != (c.kind == "question") {
			return false
		}
		if r, ok := v.recoveries[cid]; ok && succeeded && c.key != "" && c.key == r.key {
			delete(v.recoveries, cid)
		}
		return true
	})
}

func (v *invariants) effect(e nativeclient.Effect) {
	v.t.Helper()
	if v.ending && !endInvariantEffect(e) {
		v.fail("invariant: the session's end emitted %T %+v, which is no retirement or position write", e, e)
	}
	switch e := e.(type) {
	case nativeclient.Deliver:
		v.call(invariantCall{lane: laneOf(e.Context, e.Copy.MailboxSubject), context: e.Context, ticket: e.Ticket, kind: "deliver"}, nil)
	case nativeclient.ReportGap:
		v.call(invariantCall{lane: laneOf(e.Context, e.Gap.MailboxSubject), context: e.Context, ticket: e.Ticket, kind: "report", key: e.Gap.RecordKey}, &e.Gap)
	case nativeclient.AskContextIsNew:
		v.calls = append(v.calls, invariantCall{lane: laneOf(e.Context, ""), context: e.Context, ticket: e.Ticket, kind: "question", key: v.recoveries[e.Context].key})
	case nativeclient.SendRegistration:
		v.registrations[e.Request.RequestID] = e.Request.Acknowledges != nil
	case nativeclient.TopicsChanged:
		delete(v.unfollows[e.Context], e.Ticket)
		delete(v.changes[e.Context], e.Ticket)
	case nativeclient.Arm:
		v.armed[e.Timer] = e.At
	case nativeclient.Disarm:
		delete(v.armed, e.Timer)
	case nativeclient.WritePosition:
		if v.writes[e.Context] == nil {
			v.writes[e.Context] = map[uint64]bool{}
		}
		v.writes[e.Context][e.Write] = true
	case nativeclient.Close:
		v.closes(e.Context)
	}
}

// call checks that host call c of a Deliver or a ReportGap (of gap) starts on a free lane.
func (v *invariants) call(c invariantCall, gap *nativeclient.Gap) {
	v.t.Helper()
	for _, o := range v.calls {
		if o.lane != c.lane {
			continue
		}
		if gap != nil && o.kind == "deliver" && v.recoveryReport(c.context, o.ticket, gap) {
			continue
		}
		v.fail("invariant: %s of ticket %d on %s while %s of ticket %d is outstanding there", c.kind, c.ticket, c.lane, o.kind, o.ticket)
	}
	v.calls = append(v.calls, c)
}

// recoveryReport says gap is the report a recovery owes during the Handle of ticket handle, whose
// unfollow waits for it: the challenge report of the context, keyed by a challenge it took.
func (v *invariants) recoveryReport(cid string, handle uint64, gap *nativeclient.Gap) bool {
	if gap.Context != cid || gap.RecordKey == "" {
		return false
	}
	waits := false
	for _, h := range v.unfollows[cid] {
		waits = waits || h == handle
	}
	r, ok := v.recoveries[cid]
	return waits && ok && r.key == gap.RecordKey
}

func (v *invariants) closes(cid string) {
	v.t.Helper()
	for ctx, writes := range v.writes {
		if len(writes) > 0 && (cid == "" && v.ending || ctx == cid) {
			v.fail("invariant: Close of %q while context %s has position writes %v in flight", cid, ctx, writes)
		}
	}
	for _, c := range v.calls {
		if cid == "" && v.ending || c.context == cid {
			v.fail("invariant: Close of %q while %s of ticket %d on %s is outstanding", cid, c.kind, c.ticket, c.lane)
		}
	}
	if cid == "" {
		v.closed = true
	}
}

func (v *invariants) after(before map[string]contextSnapshot, told map[string]uint64) {
	v.t.Helper()
	for _, id := range v.contexts() {
		b := before[id]
		request, count, live := nativeclient.PendingWithheld(v.m, id)
		if b.withheld > 0 && (request != b.request || count < b.withheld) && told[id] < b.withheld {
			v.fail("invariant: context %s ended its untold count of %d withheld items of request %s, and told the host %d", id, b.withheld, b.request, told[id])
		}
		if count > 0 && !slices.Contains(live, request) {
			v.fail("invariant: context %s holds %d withheld items of request %s untold, and its attempts in progress are %v", id, count, request, live)
		}
		view, ok := v.m.View(id)
		if !ok {
			continue
		}
		if b.stream != "" && view.MailboxStreamID != b.stream {
			v.replaced[id] = true
		}
		point, known := nativeclient.ActivationPoint(v.m, id)
		if !known {
			delete(v.floors, id)
			continue
		}
		if !b.known {
			v.floors[id] = 0
			if b.stream == view.MailboxStreamID {
				v.floors[id] = b.floor
			}
		}
		if point == 0 && v.started[id] && !v.replaced[id] {
			continue
		}
		if floor, set := v.floors[id]; set && point <= floor {
			v.fail("invariant: context %s activated at %d, at or below the floor %d in force when its point became known", id, point, floor)
		}
		if r, bounded := v.bounds[id]; bounded && r.stream == view.MailboxStreamID && point <= r.through {
			v.fail("invariant: context %s activated at %d, at or below restored_through %d of %s", id, point, r.through, r.stream)
		}
	}
}

func (v *invariants) live() {
	v.t.Helper()
	if v.closed {
		return
	}
	contexts := map[string]bool{}
	for _, l := range nativeclient.HostLanes(v.m) {
		contexts[l.Context] = true
		lane := laneOf(l.Context, l.Mailbox)
		for _, held := range []struct {
			what   string
			ticket uint64
		}{{"item", l.Item}, {"question", l.Question}, {"overlap report", l.Overlap}} {
			if held.ticket == 0 || held.what == "item" && l.Waiting {
				continue
			}
			if !slices.ContainsFunc(v.calls, func(c invariantCall) bool { return c.context == l.Context && c.ticket == held.ticket }) {
				v.fail("invariant: %s holds its %s of ticket %d with the host, but no host call of that ticket went or it was answered", lane, held.what, held.ticket)
			}
		}
		if v.ending {
			continue
		}
		timer := func(kind nativeclient.TimerKind) bool {
			_, armed := v.armed[nativeclient.Timer{Kind: kind, Context: l.Context, Mailbox: l.Mailbox}]
			return armed
		}
		switch {
		case l.Item != 0 && l.Waiting && !timer(nativeclient.TimerHost) && !slices.ContainsFunc(v.calls, func(c invariantCall) bool { return c.lane == lane }):
			v.fail("invariant: %s holds the item of ticket %d, which the host answered wait or error for, with no retry armed and no host call outstanding on its lane", lane, l.Item)
		case l.Refused && l.Mailbox == "" && l.Sendable && !timer(nativeclient.TimerDeadLetter):
			v.fail("invariant: %s holds a refused copy whose dead letter can go, with no dead letter timer armed", lane)
		case l.Receipt && !l.Ended && v.subscribed[l.Context] && !timer(nativeclient.TimerReceipt) && !timer(nativeclient.TimerLease):
			v.fail("invariant: %s holds a pending receipt with no receipt or lease timer armed", lane)
		}
	}
	if !v.ending {
		return
	}
	for cid, tickets := range v.changes {
		if len(tickets) > 0 {
			v.fail("invariant: the session's end left changes %v of context %s in progress, which no timer moves once the end began", tickets, cid)
		}
	}
	if len(v.calls) > 0 {
		return
	}
	for _, writes := range v.writes {
		if len(writes) > 0 {
			return
		}
	}
	for t := range v.armed {
		if t.Kind == nativeclient.TimerRetirement || t.Kind == nativeclient.TimerWrite || t.Kind == nativeclient.TimerRepeats {
			return
		}
	}
	for cid := range contexts {
		if !v.suspended && !v.subscribed[cid] {
			return
		}
	}
	v.fail("invariant: no host call is outstanding, no position write is in flight and no retirement or write timer is armed, but the session's end sent no Close")
}

// laneOf is the lane of a host call of context cid about mailbox: a role mailbox's own, which no
// two contexts work at once, or the context's.
func laneOf(cid, mailbox string) string {
	if strings.HasPrefix(mailbox, native.RoleMailboxPrefix) {
		return mailbox
	}
	return "context " + cid
}

// endInvariantEffect says e is one the session's end may emit.
func endInvariantEffect(e nativeclient.Effect) bool {
	switch e := e.(type) {
	case nativeclient.SendRetirement, nativeclient.WritePosition, nativeclient.Disarm, nativeclient.TopicsChanged,
		nativeclient.DropChange, nativeclient.WithheldCopies, nativeclient.Count, nativeclient.EndReport, nativeclient.Close:
		return true
	case nativeclient.Arm:
		return e.Timer.Kind == nativeclient.TimerRetirement || e.Timer.Kind == nativeclient.TimerWrite || e.Timer.Kind == nativeclient.TimerRepeats
	}
	return false
}
