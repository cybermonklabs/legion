package nativeclient_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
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
	started map[string]bool
	// calls are the host calls outstanding, writes the position writes in flight by context.
	calls         []invariantCall
	writes        map[string]map[uint64]native.NativePosition
	held          map[string]map[uint64]native.NativePosition
	armed         map[nativeclient.Timer]time.Time
	unfollows     map[string]map[uint64]uint64
	changes       map[string]map[uint64]bool
	tails         map[string]tailCheck
	registrations map[string]registrationAttempt
	results       map[string]int
	challenges    map[string]native.ContextBinding
	recoveries    map[string]string
	took          []string
	found         map[string]native.NativePosition
	subscribed    map[string]bool
	bounds        map[string]restoreBound
	floors        map[string]uint64
	exempt        map[string]bool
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

type tailCheck struct {
	id      string
	results int
}

type registrationAttempt struct {
	id           string
	acknowledges bool
}

type restoreBound struct {
	stream  string
	through uint64
	kept    bool
}

// contextSnapshot is what the checker reads of a context before a step.
type contextSnapshot struct {
	known      bool
	registered bool
	stream     string
	mailboxSeq uint64
	pair       native.ContextRetirementPair
	request    string
	withheld   uint64
}

func newInvariants(t *testing.T, m *nativeclient.Machine, started map[string]bool) *invariants {
	v := &invariants{t: t, m: m, fail: t.Errorf, started: started, writes: map[string]map[uint64]native.NativePosition{},
		held: map[string]map[uint64]native.NativePosition{}, armed: map[nativeclient.Timer]time.Time{}, unfollows: map[string]map[uint64]uint64{},
		changes: map[string]map[uint64]bool{}, tails: map[string]tailCheck{}, registrations: map[string]registrationAttempt{}, results: map[string]int{},
		challenges: map[string]native.ContextBinding{}, recoveries: map[string]string{}, subscribed: map[string]bool{},
		bounds: map[string]restoreBound{}, floors: map[string]uint64{}, exempt: map[string]bool{}}
	for id, activated := range started {
		if view, ok := m.View(id); ok {
			v.floors[id], v.exempt[id] = view.MailboxSeq, activated
		}
	}
	return v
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
		s[id] = contextSnapshot{known: known, registered: view.Registered, stream: view.MailboxStreamID, mailboxSeq: view.MailboxSeq,
			pair: native.ContextRetirementPair{Seq: view.RegistrationSeq, Stream: view.RegistrationStream}, request: request, withheld: count}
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
	v.took, v.found = nil, nil
	switch in := in.(type) {
	case nativeclient.EndSession:
		v.ending = true
	case nativeclient.Suspend:
		if !v.ending {
			v.ending, v.suspended = true, true
		}
	case nativeclient.ChangeScope:
		if _, held := before[in.To.ID]; !held {
			v.started[in.To.ID] = in.To.Activated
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
		delete(v.tails, in.Context)
		delete(v.registrations, in.Context)
	case nativeclient.Disconnected:
		v.subscribed[in.Context] = false
		delete(v.tails, in.Context)
		delete(v.registrations, in.Context)
	case nativeclient.RequestFailed:
		switch {
		case in.Verb == listenerwire.CatchupVerbTail && v.tails[in.Context].id == in.RequestID:
			delete(v.tails, in.Context)
		case in.Verb == listenerwire.CatchupVerbRegister && v.registrations[in.Context].id == in.RequestID:
			delete(v.registrations, in.Context)
		}
	case nativeclient.TimerFired:
		if at, ok := v.armed[in.Timer]; ok && !in.Now.Before(at) {
			delete(v.armed, in.Timer)
		}
	case nativeclient.HostAnswer:
		v.end(in.Context, in.Ticket, false, in.Outcome == nativeclient.HostApplied || in.Outcome == nativeclient.HostAlreadyApplied)
	case nativeclient.ContextIsNewAnswer:
		v.end(in.Context, in.Ticket, true, in.Err == nil && in.New)
	case nativeclient.PositionWritten:
		v.settle(in.Context, in.Write)
	case nativeclient.PositionWriteFailed:
		v.hold(in.Context, in.Write)
	case nativeclient.PositionFound:
		v.foundRecord(in)
	case nativeclient.TailAnswer:
		v.tailAnswer(in, before[in.Context])
	case nativeclient.RegistrationAnswer:
		v.registrationAnswer(in)
	}
}

func (v *invariants) settle(cid string, write uint64) {
	delete(v.writes[cid], write)
	delete(v.held[cid], write)
}

func (v *invariants) hold(cid string, write uint64) {
	rec, ok := v.writes[cid][write]
	if !ok {
		return
	}
	delete(v.writes[cid], write)
	if v.held[cid] == nil {
		v.held[cid] = map[uint64]native.NativePosition{}
	}
	v.held[cid][write] = rec
}

func (v *invariants) foundRecord(in nativeclient.PositionFound) {
	rec, ok := v.writes[in.Context][in.Write]
	if !ok {
		rec, ok = v.held[in.Context][in.Write]
	}
	if !ok {
		return
	}
	if in.Position.MailboxSubject != rec.MailboxSubject || !native.ValidStreamID(in.Position.MailboxStreamID) {
		v.hold(in.Context, in.Write)
		return
	}
	v.settle(in.Context, in.Write)
	v.found = map[string]native.NativePosition{in.Context: in.Position}
}

func (v *invariants) tailAnswer(in nativeclient.TailAnswer, b contextSnapshot) {
	sent, ok := v.tails[in.Context]
	if !ok || sent.id != in.Answer.RequestID {
		return
	}
	delete(v.tails, in.Context)
	if ch := in.Answer.Challenge; ch != nil {
		if sent.results == v.results[in.Context] || v.ending {
			v.challenge(in.Context, ch.Challenge, false)
		}
		return
	}
	if r := in.Answer.Result; r != nil && in.Answer.Refusal == nil && in.RestoredThrough != nil {
		kept := b.known && (b.stream == "" || b.stream == r.MailboxStreamID)
		v.bounds[in.Context] = restoreBound{stream: r.MailboxStreamID, through: *in.RestoredThrough, kept: kept}
	}
}

func (v *invariants) registrationAnswer(in nativeclient.RegistrationAnswer) {
	sent, ok := v.registrations[in.Context]
	if !ok || sent.id != in.RequestID {
		return
	}
	delete(v.registrations, in.Context)
	if in.Err != nil {
		return
	}
	switch {
	case in.Challenge != nil:
		v.challenge(in.Context, in.Challenge.Challenge, sent.acknowledges)
	case in.Refusal == nil && in.Result != nil:
		v.results[in.Context]++
		delete(v.challenges, in.Context)
		delete(v.recoveries, in.Context)
	}
}

func (v *invariants) challenge(cid string, b native.ContextBinding, acknowledged bool) {
	key, err := native.GapChallengeRecordKey(b)
	if err != nil {
		return
	}
	if old, ok := v.challenges[cid]; ok && !acknowledged && sameBindingState(old, b) {
		return
	}
	v.challenges[cid], v.recoveries[cid] = b, key
	v.took = append(v.took, cid)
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
		if key, ok := v.recoveries[cid]; ok && succeeded && c.key != "" && c.key == key {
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
		v.calls = append(v.calls, invariantCall{lane: laneOf(e.Context, ""), context: e.Context, ticket: e.Ticket, kind: "question", key: v.recoveries[e.Context]})
	case nativeclient.SendTail:
		v.tails[e.Context] = tailCheck{id: e.Request.RequestID, results: v.results[e.Context]}
	case nativeclient.SendRegistration:
		v.registrations[e.Context] = registrationAttempt{id: e.Request.RequestID, acknowledges: e.Request.Acknowledges != nil}
	case nativeclient.DropChange:
		if e.Verb == listenerwire.CatchupVerbRegister && v.registrations[e.Context].id == e.RequestID {
			delete(v.registrations, e.Context)
		}
	case nativeclient.TopicsChanged:
		delete(v.unfollows[e.Context], e.Ticket)
		delete(v.changes[e.Context], e.Ticket)
	case nativeclient.Arm:
		v.armed[e.Timer] = e.At
	case nativeclient.Disarm:
		delete(v.armed, e.Timer)
	case nativeclient.WritePosition:
		delete(v.held[e.Context], e.Write)
		if v.writes[e.Context] == nil {
			v.writes[e.Context] = map[uint64]native.NativePosition{}
		}
		v.writes[e.Context][e.Write] = e.Position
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
	key, ok := v.recoveries[cid]
	return waits && ok && key == gap.RecordKey
}

func (v *invariants) closes(cid string) {
	v.t.Helper()
	for _, pending := range []map[string]map[uint64]native.NativePosition{v.writes, v.held} {
		for ctx, writes := range pending {
			if len(writes) > 0 && (cid == "" && v.ending || ctx == cid) {
				v.fail("invariant: Close of %q while context %s has position writes %v in flight or held for their retry", cid, ctx, slices.Sorted(maps.Keys(writes)))
			}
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
		b, existed := before[id]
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
		found, took := v.found[id]
		reset := true
		switch pair := (native.ContextRetirementPair{Seq: view.RegistrationSeq, Stream: view.RegistrationStream}); {
		case !existed:
			v.floors[id], v.exempt[id] = view.MailboxSeq, v.started[id]
		case took:
			v.floors[id] = found.MailboxSeq
			v.exempt[id] = v.started[id] && found.MailboxStreamID == b.stream &&
				(!b.registered || found.RegistrationSeq == b.pair.Seq && found.RegistrationStream == b.pair.Stream)
		case view.MailboxStreamID != b.stream:
			v.floors[id], v.exempt[id] = 0, false
		case pair != b.pair:
			v.floors[id], v.exempt[id] = b.mailboxSeq, false
		default:
			reset = false
		}
		point, known := nativeclient.ActivationPoint(v.m, id)
		if r, bounded := v.bounds[id]; bounded && r.kept && (reset || !known) {
			r.kept = false
			v.bounds[id] = r
		}
		if !known || point == 0 && v.exempt[id] {
			continue
		}
		if point <= v.floors[id] {
			v.fail("invariant: context %s activated at %d, at or below the floor %d, the mailbox_seq its start, its found record or its last change of identity or pair kept", id, point, v.floors[id])
		}
		if r, bounded := v.bounds[id]; bounded && !r.kept && r.stream == view.MailboxStreamID && point <= r.through {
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
			v.fail("invariant: %s owes a role receipt with no receipt or lease timer armed", lane)
		case l.Refused && l.Mailbox != "" && !l.Receipt && !l.Ended:
			v.fail("invariant: %s holds a refused copy whose refusal receipt is neither pending nor queued", lane)
		case l.ReadHold && !timer(nativeclient.TimerRoleRead):
			v.fail("invariant: %s holds its role read for its retry with no role read timer armed", lane)
		}
	}
	for cid, writes := range v.held {
		if _, armed := v.armed[nativeclient.Timer{Kind: nativeclient.TimerWrite, Context: cid}]; len(writes) > 0 && !armed {
			v.fail("invariant: context %s holds position writes %v for their retry with no write timer armed", cid, slices.Sorted(maps.Keys(writes)))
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
