package nativeclient_test

import (
	"fmt"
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
//     restore's restored_through, unless it is the start's own activation at 0;
//   - a known activation point, other than the start's own at 0 and one a later restore bound
//     leaves standing, is the one the markers of the context's own mailbox the checker has seen
//     decide (decided), on every step, so an activation fails as soon as a marker that arrives after
//     it decides another point; and a context whose read_seq reached the point those markers decide
//     knows a point (passed);
//   - a registered context holds no capture of another pair than its position's, so the
//     activation's capture lookup reads the same with or without its pair check;
//   - no rig input is one catch-up and fan-out cannot produce: inputs that name two captured
//     triples (mailbox_stream_id, seq, at) for one registration of a context (capture), or a
//     registration marker of a registration captured under a restored identity, stored at or below
//     that identity's restored_through (stored);
//   - no PositionFound is one the Session cannot send: the Session sends one only for a write of a
//     context whose start read no record, until a write of that context is confirmed or meets a
//     record (foundRecord).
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
	// results counts each context's registration results and registration_moved refusals, as the
	// machine's registrations does; moved says a context's registration was refused
	// registration_moved and no tail check sent after that refusal has named the registration in
	// force, which the machine takes as the registration's result.
	calls         []invariantCall
	writes        map[string]map[uint64]native.NativePosition
	held          map[string]map[uint64]native.NativePosition
	armed         map[nativeclient.Timer]time.Time
	unfollows     map[string]map[uint64]uint64
	changes       map[string]map[uint64]bool
	tails         map[string]tailCheck
	registrations map[string]registrationAttempt
	results       map[string]int
	moved         map[string]bool
	challenges    map[string]native.ContextBinding
	recoveries    map[string]string
	took          []string
	found         map[string]native.NativePosition
	subscribed    map[string]bool
	bounds        map[string]restoreBound
	floors        map[string]uint64
	exempt        map[string]bool
	// markers are the markers of each context's own mailbox, as the live messages carried them and
	// as a rig declared the stream it stored (stores).
	markers map[string][]native.Frame
	// missed, when set, is told of each activation that breaks the rule of decided, and of each
	// point passed with none known.
	missed func(activationMiss)
	// captures is the triple each registration of a context was captured under, as the first
	// registration or tail result that named it gave it; faults are the faults stored failed.
	captures map[string]map[native.ContextRetirementPair]listenerwire.CatchupHeadWatermark
	faults   map[any]bool
	// belowBound and retripled, when set, are told of each rig input that stored and capture fail.
	belowBound func(boundFault)
	retripled  func(tripleFault)
	// confirmed says why the Session sends no PositionFound for each context it names: the
	// context's start read a record, a write of it was confirmed, or one met a record already.
	// unsent, when set, is told of each PositionFound that foundRecord fails.
	confirmed map[string]string
	unsent    func(foundFault)
	ending    bool
	suspended bool
	closed    bool
}

// activationMiss is an activation point of context that differs from the one the markers the
// checker saw decide: took is the machine's known point, want the checker's, 0 while they decide
// none; waiting says the machine knows no point, though its read_seq reached want.
type activationMiss struct {
	context    string
	took, want uint64
	waiting    bool
}

// boundFault is a registration marker of pair, captured under identity, that a rig stored at marker
// under identity, at or below that identity's restored_through, through.
type boundFault struct {
	context, identity string
	pair              native.ContextRetirementPair
	marker, through   uint64
}

// tripleFault is a rig input of context that names other as the triple pair was captured under,
// where an earlier input named captured.
type tripleFault struct {
	context         string
	captured, other listenerwire.CatchupHeadWatermark
	pair            native.ContextRetirementPair
}

// foundFault is a PositionFound of write of context that the Session does not send, for why.
type foundFault struct {
	context, why string
	write        uint64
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

// newInvariants checks m, whose contexts are started, each with its ContextConfig.Activated;
// recorded says each that started from a record.
func newInvariants(t *testing.T, m *nativeclient.Machine, started, recorded map[string]bool) *invariants {
	v := &invariants{t: t, m: m, fail: t.Errorf, started: started, writes: map[string]map[uint64]native.NativePosition{},
		held: map[string]map[uint64]native.NativePosition{}, armed: map[nativeclient.Timer]time.Time{}, unfollows: map[string]map[uint64]uint64{},
		changes: map[string]map[uint64]bool{}, tails: map[string]tailCheck{}, registrations: map[string]registrationAttempt{}, results: map[string]int{}, moved: map[string]bool{},
		challenges: map[string]native.ContextBinding{}, recoveries: map[string]string{}, subscribed: map[string]bool{},
		bounds: map[string]restoreBound{}, floors: map[string]uint64{}, exempt: map[string]bool{}, markers: map[string][]native.Frame{},
		captures: map[string]map[native.ContextRetirementPair]listenerwire.CatchupHeadWatermark{}, faults: map[any]bool{}, confirmed: map[string]string{}}
	for id, activated := range started {
		if view, ok := m.View(id); ok {
			v.floors[id], v.exempt[id] = view.MailboxSeq, activated
		}
		if recorded[id] {
			v.confirmed[id] = startedFromARecord
		}
	}
	return v
}

const startedFromARecord = "its start read a record"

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
	v.t.Helper()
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
			delete(v.confirmed, in.To.ID)
			if in.To.Position != nil {
				v.confirmed[in.To.ID] = startedFromARecord
			}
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
		if _, named := v.confirmed[in.Context]; !named {
			v.confirmed[in.Context] = fmt.Sprintf("its write %d was confirmed", in.Write)
		}
	case nativeclient.PositionWriteFailed:
		v.hold(in.Context, in.Write)
	case nativeclient.PositionFound:
		v.foundRecord(in)
	case nativeclient.LiveMessage:
		v.marker(in)
	case nativeclient.TailAnswer:
		if r := in.Answer.Result; r != nil && in.Answer.Refusal == nil && in.Answer.Challenge == nil {
			v.capture(in.Context, r.Registration.ContextRetirementPair, r.Registration.Watermark)
		}
		v.tailAnswer(in, before[in.Context])
	case nativeclient.RegistrationAnswer:
		if r := in.Result; r != nil && in.Err == nil && in.Refusal == nil && in.Challenge == nil {
			v.capture(in.Context, native.ContextRetirementPair{Seq: r.Commit.RegistrationSeq, Stream: r.Commit.RegistrationStream},
				listenerwire.CatchupHeadWatermark{MailboxStreamID: r.MailboxStreamID, ContextWatermark: r.Commit.Watermark})
		}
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

// marker keeps the frame live message in carries where it is a marker of its context's own mailbox
// that native.DecodeFrame takes.
func (v *invariants) marker(in nativeclient.LiveMessage) {
	f, err := native.DecodeFrame(in.Header, in.Data)
	if err == nil && f.Mailbox == native.MailboxKindSession && f.MailboxContext == in.Context && f.Item.Type == native.ItemTypeMarker {
		v.markers[in.Context] = append(v.markers[in.Context], f)
	}
}

// stores keeps the marker of context cid's own mailbox that a rig stored, as a frame with header
// and data, whether or not the machine's reads ever reach it: the activation rule reads the stored
// stream, not what the machine read of it.
func (v *invariants) stores(cid string, header map[string][]string, data []byte) {
	v.marker(nativeclient.LiveMessage{Context: cid, Header: header, Data: data})
}

// capture takes triple as the one pair was captured under, as an input of context cid names it:
// a commit answer's mailbox_stream_id with its watermark, or a tail result registration's
// watermark. Catch-up fixes a registration's captured triple at its commit, and a retry, an equal
// registration and every tail answer return that same triple, so a second triple is a rig input the
// service cannot produce.
func (v *invariants) capture(cid string, pair native.ContextRetirementPair, triple listenerwire.CatchupHeadWatermark) {
	v.t.Helper()
	if pair.Seq == 0 || triple.MailboxStreamID == "" {
		return
	}
	if v.captures[cid] == nil {
		v.captures[cid] = map[native.ContextRetirementPair]listenerwire.CatchupHeadWatermark{}
	}
	was, named := v.captures[cid][pair]
	if !named {
		v.captures[cid][pair] = triple
		return
	}
	if was.MailboxStreamID == triple.MailboxStreamID && was.Seq == triple.Seq && was.At.Equal(triple.At) {
		return
	}
	v.fail("invariant: impossible rig input: context %s's inputs name %s and then %s as the triple registration %d/%s was captured under, which catch-up fixes at its commit", cid, tripleOf(was), tripleOf(triple), pair.Seq, pair.Stream)
	if v.retripled != nil {
		v.retripled(tripleFault{context: cid, captured: was, other: triple, pair: pair})
	}
}

// tripleOf writes a captured triple as (mailbox_stream_id, seq, at).
func tripleOf(w listenerwire.CatchupHeadWatermark) string {
	return fmt.Sprintf("(%s, %d, %s)", w.MailboxStreamID, w.Seq, w.At.Format(time.RFC3339Nano))
}

// foundRecord takes PositionFound in, and fails it where the Session cannot send it (unconfirmed in
// Session.writePosition).
func (v *invariants) foundRecord(in nativeclient.PositionFound) {
	v.t.Helper()
	if why, named := v.confirmed[in.Context]; named {
		v.fail("invariant: impossible rig input: context %s takes the PositionFound of write %d, but %s, and the Session sends one only for a write of a context whose start read no record, until a write of that context is confirmed or meets a record", in.Context, in.Write, why)
		if v.unsent != nil {
			v.unsent(foundFault{context: in.Context, why: why, write: in.Write})
		}
	} else {
		v.confirmed[in.Context] = fmt.Sprintf("its write %d met a record", in.Write)
	}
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
	r := in.Answer.Result
	if r == nil || in.Answer.Refusal != nil {
		return
	}
	if v.moved[in.Context] && sent.results == v.results[in.Context] && !v.ending {
		v.registered(in.Context)
	}
	if in.RestoredThrough != nil {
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
	case in.Refusal != nil && in.Refusal.Refused == native.ContextRefusalRegistrationMoved:
		v.results[in.Context]++
		v.moved[in.Context] = true
	case in.Refusal == nil && in.Result != nil:
		v.registered(in.Context)
	}
}

// registered takes the registration in force of context cid, which ends the challenge it was in.
func (v *invariants) registered(cid string) {
	v.results[cid]++
	delete(v.challenges, cid)
	delete(v.recoveries, cid)
	delete(v.moved, cid)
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
	delete(v.moved, cid)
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
		v.stored(id)
		view, ok := v.m.View(id)
		if !ok {
			continue
		}
		if captured, of := nativeclient.ActivationCapture(v.m, id); view.Registered && captured != "" && of != (native.ContextRetirementPair{Seq: view.RegistrationSeq, Stream: view.RegistrationStream}) {
			v.fail("invariant: registered context %s holds the capture %s of pair %d/%s, not of its position's pair %d/%s", id, captured, of.Seq, of.Stream, view.RegistrationSeq, view.RegistrationStream)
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
		if !known {
			v.passed(id, view)
			continue
		}
		if point == 0 && v.exempt[id] {
			continue
		}
		if point <= v.floors[id] {
			v.fail("invariant: context %s activated at %d, at or below the floor %d, the mailbox_seq its start, its found record or its last change of identity or pair kept", id, point, v.floors[id])
		}
		if r, bounded := v.bounds[id]; bounded && !r.kept && r.stream == view.MailboxStreamID && point <= r.through {
			v.fail("invariant: context %s activated at %d, at or below restored_through %d of %s", id, point, r.through, r.stream)
		}
		v.activation(id, view, point)
	}
}

// activation fails context id's known activation point where the markers the checker has seen
// decide another (decided). A bound the checker treats as kept came after the point was known, so
// it decides nothing of that point.
func (v *invariants) activation(id string, view nativeclient.ContextView, point uint64) {
	v.t.Helper()
	if r, bounded := v.bounds[id]; bounded && r.kept {
		return
	}
	want, why := v.decided(id, view, v.throughOf(id, view))
	if want == point {
		return
	}
	v.fail("invariant: context %s activated at %d, but the markers seen under %s decide %s", id, point, view.MailboxStreamID, why)
	if v.missed != nil {
		v.missed(activationMiss{context: id, took: point, want: want})
	}
}

// passed fails context id, which knows no activation point, where its read_seq has reached the
// point the markers the checker has seen decide (decided): its read passed that marker and did not
// take it.
func (v *invariants) passed(id string, view nativeclient.ContextView) {
	v.t.Helper()
	want, why := v.decided(id, view, v.throughOf(id, view))
	if want == 0 || view.ReadSeq < want {
		return
	}
	v.fail("invariant: context %s knows no activation point at read_seq %d, but the markers seen under %s decide %s", id, view.ReadSeq, view.MailboxStreamID, why)
	if v.missed != nil {
		v.missed(activationMiss{context: id, want: want, waiting: true})
	}
}

// throughOf is the restored_through that bounds the identity of context id's view, nil for none.
func (v *invariants) throughOf(id string, view nativeclient.ContextView) *uint64 {
	if r, bounded := v.bounds[id]; bounded && r.stream == view.MailboxStreamID {
		return &r.through
	}
	return nil
}

// decided is the activation point that the markers of context id's own mailbox the checker has
// seen under the view's identity decide, and why; 0 while they decide none. With no restore bound
// (through is nil) it is the first registration marker of the view's pair stored above the floor.
// Under a bound it is the first marker stored above the floor and through that is that
// registration marker or a rebuild_complete that counts. A rebuild_complete counts where the
// registration was captured under an earlier identity than the bound's, as the inputs name its
// triple, and the rig stored a marker of the pair at or below through under the bound's identity,
// at or below the floor too: a marker the restore kept, whatever the machine's read met of it.
func (v *invariants) decided(id string, view nativeclient.ContextView, through *uint64) (uint64, string) {
	pair := native.ContextRetirementPair{Seq: view.RegistrationSeq, Stream: view.RegistrationStream}
	named := fmt.Sprintf("registration marker of pair %d/%s", pair.Seq, pair.Stream)
	if through == nil {
		var marker uint64
		for _, f := range v.markers[id] {
			if f.MailboxStreamID == view.MailboxStreamID && f.Sequence > v.floors[id] && markerOf(f, pair) && (marker == 0 || f.Sequence < marker) {
				marker = f.Sequence
			}
		}
		if marker != 0 {
			return marker, fmt.Sprintf("%d, the first %s above the floor %d", marker, named, v.floors[id])
		}
		return 0, fmt.Sprintf("no point yet: no %s is seen above the floor %d, and no restore bound applies", named, v.floors[id])
	}
	above, boundary := max(v.floors[id], *through), fmt.Sprintf("restored_through %d and the floor %d", *through, v.floors[id])
	captured := v.captures[id][pair].MailboxStreamID
	var kept bool
	var marker, done uint64
	for _, f := range v.markers[id] {
		switch {
		case f.MailboxStreamID != view.MailboxStreamID:
		case f.Sequence <= *through && markerOf(f, pair):
			kept = true
		case f.Sequence <= above:
		case markerOf(f, pair):
			if marker == 0 || f.Sequence < marker {
				marker = f.Sequence
			}
		case f.Item.Marker == native.MarkerRebuildComplete && (done == 0 || f.Sequence < done):
			done = f.Sequence
		}
	}
	counts := kept && captured != view.MailboxStreamID
	switch {
	case marker != 0 && (!counts || done == 0 || marker < done):
		return marker, fmt.Sprintf("%d, the first %s above %s", marker, named, boundary)
	case counts && done != 0:
		return done, fmt.Sprintf("%d, the first rebuild_complete above %s, before any %s there: the rig stored that pair's marker at or below restored_through, and its registration was captured under %q, before the restore", done, boundary, named, captured)
	case done != 0 && captured == view.MailboxStreamID:
		return 0, fmt.Sprintf("no point yet: no %s is seen above %s, and the rebuild_complete at %d does not count, since its registration was captured under %s, the restored identity", named, boundary, done, captured)
	case done != 0:
		return 0, fmt.Sprintf("no point yet: no %s is seen above %s, and the rebuild_complete at %d does not count, since the rig stored no marker of that pair at or below restored_through", named, boundary, done)
	}
	return 0, fmt.Sprintf("no point yet: neither a %s nor a rebuild_complete is seen above %s", named, boundary)
}

// markerOf says f is the registration marker of pair.
func markerOf(f native.Frame, pair native.ContextRetirementPair) bool {
	p, ok := markerPair(f)
	return ok && p == pair
}

// markerPair is the pair registration marker f names: its Envoy-Source-Seq, and its source
// stream's native.RegistrationStream.
func markerPair(f native.Frame) (native.ContextRetirementPair, bool) {
	src := f.Item.MarkerSource
	if f.Item.Marker != native.MarkerRegistration || src == nil {
		return native.ContextRetirementPair{}, false
	}
	stream, err := native.RegistrationStream(src.StreamID)
	return native.ContextRetirementPair{Seq: src.Seq, Stream: stream}, err == nil
}

// stored fails each registration marker that a rig stored under a restored identity of context id
// at or below that identity's restored_through, of a registration the inputs say was captured
// under that identity: such a registration committed after the restore, so fan-out stores its
// marker above restored_through. A registration captured under an earlier identity can have its
// marker on either side of the identity's rebuild_complete: kept by the restore, stored again by
// the rebuild, or stored after it where the registration landed again at a new pair.
func (v *invariants) stored(id string) {
	v.t.Helper()
	r, bounded := v.bounds[id]
	if !bounded {
		return
	}
	for _, f := range v.markers[id] {
		pair, ok := markerPair(f)
		triple, known := v.captures[id][pair]
		if !ok || !known || f.MailboxStreamID != r.stream || triple.MailboxStreamID != r.stream || f.Sequence > r.through {
			continue
		}
		if fault := (boundFault{context: id, identity: r.stream, pair: pair, marker: f.Sequence, through: r.through}); v.first(fault) {
			v.fail("invariant: impossible rig input: context %s's registration marker of pair %d/%s, captured under %s, is stored at %d, at or below its restored_through %d, where fan-out stores the marker of a registration committed after the restore",
				id, pair.Seq, pair.Stream, r.stream, f.Sequence, r.through)
			if v.belowBound != nil {
				v.belowBound(fault)
			}
		}
	}
}

// first says fault is one the checker has not failed yet, and records it.
func (v *invariants) first(fault any) bool {
	if v.faults[fault] {
		return false
	}
	v.faults[fault] = true
	return true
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
		case l.Claimed && l.Leaving:
			v.fail("invariant: %s keeps a receipt answered input_claimed in a context a scope change stops, which counts it as refused, so the context never hands the mailbox over", lane)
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
