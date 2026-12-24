package nativeclient_test

import (
	"slices"
	"strings"
	"testing"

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
	t *testing.T
	m *nativeclient.Machine
	// started says each context's ContextConfig.Activated.
	started map[string]bool
	// calls are the host calls outstanding, writes the position writes in flight by context.
	calls  []invariantCall
	writes map[string]map[uint64]bool
	// unfollows are the Handle ticket of each unfollow made during a Handle and not yet ended, by
	// context and change ticket, and keys each challenge's record key a context took.
	unfollows map[string]map[uint64]uint64
	keys      map[string][]string
	bounds    map[string]restoreBound
	ending    bool
}

type invariantCall struct {
	lane, context string
	ticket        uint64
	kind          string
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
}

func newInvariants(t *testing.T, m *nativeclient.Machine, started map[string]bool) *invariants {
	return &invariants{t: t, m: m, started: started, writes: map[string]map[uint64]bool{},
		unfollows: map[string]map[uint64]uint64{}, keys: map[string][]string{}, bounds: map[string]restoreBound{}}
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
		s[id] = contextSnapshot{known: known, activated: view.Activated, stream: view.MailboxStreamID}
	}
	return s
}

// observe checks the effects of one step of input in, taken with the machine as before shows it.
func (v *invariants) observe(in nativeclient.Input, effects []nativeclient.Effect, before map[string]contextSnapshot) {
	v.t.Helper()
	v.take(in, before)
	for _, e := range effects {
		v.effect(e)
	}
	v.after(before)
}

func (v *invariants) take(in nativeclient.Input, before map[string]contextSnapshot) {
	switch in := in.(type) {
	case nativeclient.EndSession, nativeclient.Suspend:
		v.ending = true
	case nativeclient.ChangeScope:
		if _, ok := v.started[in.To.ID]; !ok {
			v.started[in.To.ID] = false
		}
	case nativeclient.ChangeTopics:
		if in.HandleTicket != 0 {
			if v.unfollows[in.Context] == nil {
				v.unfollows[in.Context] = map[uint64]uint64{}
			}
			v.unfollows[in.Context][in.Ticket] = in.HandleTicket
		}
	case nativeclient.HostAnswer:
		v.end(in.Context, in.Ticket, false)
	case nativeclient.ContextIsNewAnswer:
		v.end(in.Context, in.Ticket, true)
	case nativeclient.PositionWritten:
		delete(v.writes[in.Context], in.Write)
	case nativeclient.PositionFound:
		delete(v.writes[in.Context], in.Write)
	case nativeclient.TailAnswer:
		if ch := in.Answer.Challenge; ch != nil {
			v.challenge(in.Context, ch.Challenge)
		}
		if r := in.Answer.Result; r != nil && in.RestoredThrough != nil {
			if b := before[in.Context]; !b.activated || b.stream != r.MailboxStreamID {
				v.bounds[in.Context] = restoreBound{stream: r.MailboxStreamID, through: *in.RestoredThrough}
			}
		}
	case nativeclient.RegistrationAnswer:
		if in.Challenge != nil {
			v.challenge(in.Context, in.Challenge.Challenge)
		}
	}
}

func (v *invariants) challenge(cid string, b native.ContextBinding) {
	if key, err := native.GapChallengeRecordKey(b); err == nil {
		v.keys[cid] = append(v.keys[cid], key)
	}
}

// end ends the host call of context cid and ticket, a question's or a Handle's or ReportGap's.
func (v *invariants) end(cid string, ticket uint64, question bool) {
	v.calls = slices.DeleteFunc(v.calls, func(c invariantCall) bool {
		return c.context == cid && c.ticket == ticket && question == (c.kind == "question")
	})
}

func (v *invariants) effect(e nativeclient.Effect) {
	v.t.Helper()
	if v.ending && !endInvariantEffect(e) {
		v.t.Errorf("invariant: the session's end emitted %T %+v, which is no retirement or position write", e, e)
	}
	switch e := e.(type) {
	case nativeclient.Deliver:
		v.call(invariantCall{lane: laneOf(e.Context, e.Copy.MailboxSubject), context: e.Context, ticket: e.Ticket, kind: "deliver"}, nil)
	case nativeclient.ReportGap:
		v.call(invariantCall{lane: laneOf(e.Context, e.Gap.MailboxSubject), context: e.Context, ticket: e.Ticket, kind: "report"}, &e.Gap)
	case nativeclient.AskContextIsNew:
		v.calls = append(v.calls, invariantCall{lane: laneOf(e.Context, ""), context: e.Context, ticket: e.Ticket, kind: "question"})
	case nativeclient.TopicsChanged:
		delete(v.unfollows[e.Context], e.Ticket)
	case nativeclient.WritePosition:
		if v.writes[e.Context] == nil {
			v.writes[e.Context] = map[uint64]bool{}
		}
		v.writes[e.Context][e.Write] = true
	case nativeclient.Close:
		v.closed(e.Context)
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
		v.t.Errorf("invariant: %s of ticket %d on %s while %s of ticket %d is outstanding there", c.kind, c.ticket, c.lane, o.kind, o.ticket)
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
	return waits && slices.Contains(v.keys[cid], gap.RecordKey)
}

func (v *invariants) closed(cid string) {
	v.t.Helper()
	for ctx, writes := range v.writes {
		if len(writes) > 0 && (cid == "" && v.ending || ctx == cid) {
			v.t.Errorf("invariant: Close of %q while context %s has position writes %v in flight", cid, ctx, writes)
		}
	}
	for _, c := range v.calls {
		if cid == "" && v.ending || c.context == cid {
			v.t.Errorf("invariant: Close of %q while %s of ticket %d on %s is outstanding", cid, c.kind, c.ticket, c.lane)
		}
	}
}

func (v *invariants) after(before map[string]contextSnapshot) {
	v.t.Helper()
	for _, id := range v.contexts() {
		request, count, live := nativeclient.PendingWithheld(v.m, id)
		if count > 0 && !slices.Contains(live, request) {
			v.t.Errorf("invariant: context %s holds %d withheld items of request %s untold, and its attempts in progress are %v", id, count, request, live)
		}
		point, known := nativeclient.ActivationPoint(v.m, id)
		view, ok := v.m.View(id)
		if !ok || !known || before[id].known {
			continue
		}
		if b, bounded := v.bounds[id]; bounded && b.stream == view.MailboxStreamID && point <= b.through && !(point == 0 && v.started[id]) {
			v.t.Errorf("invariant: context %s activated at %d, at or below restored_through %d of %s", id, point, b.through, b.stream)
		}
	}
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
