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
//     their timers, disarmed timers, ended waits and changes, withheld counts, counts, dead letters
//     refused for good, the report and the close;
//   - no Close goes while a position write it closes over is in flight, or a host call it closes
//     over is outstanding;
//   - a withheld count the host has not been told belongs to an attempt still in progress;
//   - a context activates above the floor and above the restored_through of a restore that bounds
//     its identity, at the marker that the markers of its own mailbox the checker has seen decide
//     (decided), on every step, so an activation fails as soon as a marker that arrives after it
//     decides another point, unless its start's record or the record its first write found brought
//     the activation, or a restore bound came after it; and a context whose read_seq reached the
//     point those markers decide is activated (passed);
//   - an activated context passes no marker of its own pair, and a start whose tail answer names
//     another pair than its record goes on at that pair from read_seq 0 (view);
//   - each position write holds activated where the pair, the identity and the read_seq it names
//     have reached the point, and nowhere else, and lowers no mailbox_seq under one
//     mailbox_stream_id (wrote);
//   - no rig input is one catch-up and fan-out cannot produce: inputs that name two captured
//     triples (mailbox_stream_id, seq, at) for one registration of a context (capture), a
//     registration marker of a registration captured under a restored identity stored at or below
//     that identity's restored_through, or a rebuild_complete stored above a restore's
//     restored_through with no registration marker of the context stored above restored_through
//     before it, where fan-out's rebuild stores the marker of the registration in force at the
//     restore boundary, unless that registration never resolved (stored);
//   - no PositionFound is one the Session cannot send: the Session sends one only for a write of a
//     context whose start read no record, until a write of that context is confirmed or meets a
//     record (foundRecord).
//   - a context that starts again under its id (ContextResumed) is checked from the position it
//     starts from, as a new one is, and a write the machine stopped waiting for
//     (StopPositionWrites) is owed no more.
//
// A host call is outstanding from its effect to the HostAnswer or ContextIsNewAnswer that names its
// context and ticket: the host has returned once the input comes.
type invariants struct {
	t    testing.TB
	m    *nativeclient.Machine
	fail func(format string, args ...any)
	// seen is each context the checker has seen named.
	seen map[string]bool
	// calls are the host calls outstanding, writes the position writes in flight by context.
	// results counts each context's registration results and registration_moved refusals, as the
	// machine's registrations does; moved says a context's registration was refused
	// registration_moved and no tail check sent after that refusal has named the registration in
	// force, which the machine takes as the registration's result.
	calls  []invariantCall
	writes map[string]map[uint64]native.NativePosition
	held   map[string]map[uint64]native.NativePosition
	// retried is each write of this step that went before and failed.
	retried       map[uint64]bool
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
	// exempt says a context's activation is its start's record's, or the record's its first write
	// found, and points is the marker each other activated context activated at.
	exempt map[string]bool
	// earned is where the activation that exempt is about stands.
	earned map[string]earnedActivation
	points map[string]uint64
	// unmatched says no registered answer has come since a context started from a record, and
	// answered is the pair that first answer named in this step, where the record names another.
	unmatched map[string]bool
	answered  map[string]native.ContextRetirementPair
	// written is the record each context's key holds: the last write's, or the one it found.
	written map[string]native.NativePosition
	// markers are the markers of each context's own mailbox, as the live messages carried them
	// (given) and as a rig declared the stream it stored (stores).
	markers, given map[string][]native.Frame
	// missed, when set, is told of each activation that breaks the rule of decided, and of each
	// point passed with none known.
	missed func(activationMiss)
	// captures is the triple each registration of a context was captured under, as the first
	// registration or tail result that named it gave it; faults are the faults stored failed.
	// unresolved says the registration in force at a context's restore boundary never resolved, as
	// a rig declares it, so fan-out stores its rebuild_complete with no marker.
	captures   map[string]map[native.ContextRetirementPair]listenerwire.CatchupHeadWatermark
	faults     map[any]bool
	unresolved map[string]bool
	belowBound func(boundFault)
	unmarked   func(rebuildFault)
	retripled  func(tripleFault)
	// confirmed says why the Session sends no PositionFound for each context it names: the
	// context's start read a record, a write of it was confirmed, or one met a record already.
	// unsent, when set, is told of each PositionFound that foundRecord fails.
	confirmed map[string]string
	unsent    func(foundFault)
	// toTail says a role mailbox owes a read that goes on to its tail, and pages is each role
	// mailbox's page in flight (roleReads).
	toTail    map[roleLane]bool
	pages     map[roleLane]rolePage
	ending    bool
	suspended bool
	closed    bool
}

// activationMiss is an activation of context at another point than the one the markers the checker
// saw decide: took is the machine's point, want the checker's, 0 while they decide none; waiting
// says the context is not activated, though its read_seq reached want.
type activationMiss struct {
	context    string
	took, want uint64
	waiting    bool
}

type boundFault struct {
	context, identity string
	pair              native.ContextRetirementPair
	marker, through   uint64
}

// rebuildFault is a rebuild_complete that a rig stored at rebuild under identity, which a restore
// made for context with restored_through through, with no registration marker of the context
// stored above through before it.
type rebuildFault struct {
	context, identity string
	rebuild, through  uint64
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

// roleLane is role mailbox mailbox of context, and rolePage a page of its ordered read in flight:
// its request id and the position it was asked from.
type roleLane struct {
	context, mailbox string
}

type rolePage struct {
	id   string
	from uint64
}

// contextSnapshot is what the checker reads of a context before a step.
type contextSnapshot struct {
	// told says the run the step began with had told the host its saved source place.
	told       bool
	activated  bool
	registered bool
	stream     string
	mailboxSeq uint64
	readSeq    uint64
	pair       native.ContextRetirementPair
	request    string
	withheld   uint64
}

// newInvariants checks m, whose contexts are the keys of recorded, which says each that started from
// a record.
func newInvariants(t testing.TB, m *nativeclient.Machine, recorded map[string]bool) *invariants {
	v := &invariants{t: t, m: m, fail: t.Errorf, seen: map[string]bool{}, writes: map[string]map[uint64]native.NativePosition{},
		held: map[string]map[uint64]native.NativePosition{}, armed: map[nativeclient.Timer]time.Time{}, unfollows: map[string]map[uint64]uint64{},
		changes: map[string]map[uint64]bool{}, tails: map[string]tailCheck{}, registrations: map[string]registrationAttempt{}, results: map[string]int{}, moved: map[string]bool{},
		challenges: map[string]native.ContextBinding{}, recoveries: map[string]string{}, subscribed: map[string]bool{},
		bounds: map[string]restoreBound{}, floors: map[string]uint64{}, exempt: map[string]bool{}, earned: map[string]earnedActivation{}, points: map[string]uint64{},
		unmatched: map[string]bool{}, answered: map[string]native.ContextRetirementPair{}, written: map[string]native.NativePosition{},
		markers: map[string][]native.Frame{}, given: map[string][]native.Frame{},
		captures: map[string]map[native.ContextRetirementPair]listenerwire.CatchupHeadWatermark{}, faults: map[any]bool{}, unresolved: map[string]bool{}, confirmed: map[string]string{},
		toTail: map[roleLane]bool{}, pages: map[roleLane]rolePage{}}
	for id, record := range recorded {
		v.seen[id] = true
		if view, ok := m.View(id); ok {
			v.begin(id, view)
		}
		if record {
			v.confirmed[id], v.unmatched[id] = startedFromARecord, true
		}
	}
	return v
}

// begin takes view as the position context id starts from.
func (v *invariants) begin(id string, view nativeclient.ContextView) {
	v.floors[id], v.exempt[id], v.earned[id] = view.MailboxSeq, view.Activated, earnedActivation{pairIn(view), view.MailboxStreamID, view.ReadSeq}
	v.written[id] = native.NativePosition{MailboxStreamID: view.MailboxStreamID, MailboxSeq: view.MailboxSeq}
}

const startedFromARecord = "its start read a record"

// contexts is every context the checker has seen named.
func (v *invariants) contexts() []string {
	var ids []string
	for id := range v.seen {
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
		request, count, _ := nativeclient.PendingWithheld(v.m, id)
		s[id] = contextSnapshot{told: nativeclient.SourceTold(v.m, id), activated: view.Activated, registered: view.Registered, stream: view.MailboxStreamID, mailboxSeq: view.MailboxSeq, readSeq: view.ReadSeq,
			pair: native.ContextRetirementPair{Seq: view.RegistrationSeq, Stream: view.RegistrationStream}, request: request, withheld: count}
	}
	return s
}

// observe checks the effects of one step of input in, taken with the machine as before shows it.
func (v *invariants) observe(in nativeclient.Input, effects []nativeclient.Effect, before map[string]contextSnapshot) {
	v.t.Helper()
	v.take(in, before)
	told := map[string]uint64{}
	for i, e := range effects {
		if d, ok := e.(nativeclient.Deliver); ok && !v.sourceTold(d.Context, effects[i:], before) {
			v.fail("invariant: context %s gave its host %s %d before the host had taken the start's saved source place", d.Context, d.Copy.MailboxSubject, d.Copy.MailboxSeq)
		}
		v.effect(e)
		if w, ok := e.(nativeclient.WithheldCopies); ok {
			told[w.Context] = max(told[w.Context], w.Count)
		}
	}
	for i, e := range effects {
		if w, ok := e.(nativeclient.WritePosition); ok && runEnds(w.Context, effects[i:]) {
			v.viewRestarts(w.Context, before[w.Context], w.Position.MailboxStreamID, native.ContextRetirementPair{Seq: w.Position.RegistrationSeq, Stream: w.Position.RegistrationStream}, w.Position.ReadSeq)
			v.wrote(w)
		}
	}
	v.after(before, told)
	for i, e := range effects {
		if w, ok := e.(nativeclient.WritePosition); ok && !runEnds(w.Context, effects[i:]) {
			v.wrote(w)
		}
	}
	v.roleReads(in, effects)
	v.live()
}

func (v *invariants) take(in nativeclient.Input, before map[string]contextSnapshot) {
	v.t.Helper()
	v.took, v.found, v.retried = nil, nil, map[uint64]bool{}
	clear(v.answered)
	switch in := in.(type) {
	case nativeclient.EndSession:
		v.ending = true
	case nativeclient.Suspend:
		if !v.ending {
			v.ending, v.suspended = true, true
		}
	case nativeclient.ChangeScope:
		if _, held := before[in.To.ID]; !held {
			v.seen[in.To.ID] = true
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
	case nativeclient.ContextResumed:
		delete(before, in.Context)
		delete(v.confirmed, in.Context)
		if in.Position != nil {
			v.confirmed[in.Context] = startedFromARecord
		}
	case nativeclient.LiveMessage:
		if f, ok := markerIn(in); ok {
			v.markers[in.Context], v.given[in.Context] = append(v.markers[in.Context], f), append(v.given[in.Context], f)
		}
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

// markerIn is the frame live message in carries where it is a marker of its context's own mailbox
// that native.DecodeFrame takes.
func markerIn(in nativeclient.LiveMessage) (native.Frame, bool) {
	f, err := native.DecodeFrame(in.Header, in.Data)
	return f, err == nil && f.Mailbox == native.MailboxKindSession && f.MailboxContext == in.Context && f.Item.Type == native.ItemTypeMarker
}

// stores keeps the marker of context cid's own mailbox that a rig stored, as a frame with header
// and data, whether or not the machine's reads ever reach it: the activation rule reads the stored
// stream, not what the machine read of it.
func (v *invariants) stores(cid string, header map[string][]string, data []byte) {
	if f, ok := markerIn(nativeclient.LiveMessage{Context: cid, Header: header, Data: data}); ok {
		v.markers[cid] = append(v.markers[cid], f)
	}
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
	if in.Position.MailboxStreamID != rec.MailboxStreamID {
		v.unmatched[in.Context] = true
	}
	v.settle(in.Context, in.Write)
	v.found = map[string]native.NativePosition{in.Context: in.Position}
	v.written[in.Context] = in.Position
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
	if v.unmatched[in.Context] && b.registered {
		delete(v.unmatched, in.Context)
		if pair := r.Registration.ContextRetirementPair; pair != b.pair {
			v.answered[in.Context] = pair
		}
	}
	if in.RestoredThrough != nil {
		kept := b.activated && (b.stream == "" || b.stream == r.MailboxStreamID)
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
	delete(v.unmatched, cid)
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

// sourceTold says the run of context cid that gave a message had told the host its saved source
// place. The machine no longer holds a run that ends later in the step.
func (v *invariants) sourceTold(cid string, later []nativeclient.Effect, before map[string]contextSnapshot) bool {
	if runEnds(cid, later) {
		return before[cid].told
	}
	return nativeclient.SourceTold(v.m, cid)
}

// runEnds says one of the step's later effects ends the run of context cid: it closes the context or
// starts it again.
func runEnds(cid string, later []nativeclient.Effect) bool {
	return slices.ContainsFunc(later, func(e nativeclient.Effect) bool {
		switch e := e.(type) {
		case nativeclient.ResumeContext:
			return e.Context == cid
		case nativeclient.Close:
			return e.Context == cid
		}
		return false
	})
}

func (v *invariants) effect(e nativeclient.Effect) {
	v.t.Helper()
	if v.ending && !endInvariantEffect(e) {
		v.fail("invariant: the session's end emitted %T %+v, which is no retirement or position write", e, e)
	}
	switch e := e.(type) {
	case nativeclient.ResumeContext:
		v.subscribed[e.Context] = false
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
		if first, again := v.held[e.Context][e.Write]; again {
			v.retried[e.Write] = true
			if e.Position != first {
				v.fail("invariant: context %s sent write %d again with another record: %+v, and first %+v", e.Context, e.Write, e.Position, first)
			}
		}
		delete(v.held[e.Context], e.Write)
		if v.writes[e.Context] == nil {
			v.writes[e.Context] = map[uint64]native.NativePosition{}
		}
		v.writes[e.Context][e.Write] = e.Position
	case nativeclient.StopPositionWrites:
		delete(v.writes, e.Context)
		delete(v.held, e.Context)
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
		v.view(id, b, existed, view)
	}
}

// viewRestarts says a step that found context id as b left its view started again: at another identity or
// pair, or from read_seq 0 at the same one. Such a view takes its floor from the mailbox_seq before
// the step and holds no activation from before it.
func (v *invariants) viewRestarts(id string, b contextSnapshot, stream string, pair native.ContextRetirementPair, readSeq uint64) bool {
	switch {
	case stream != b.stream:
		v.floors[id], v.exempt[id] = 0, false
	case pair != b.pair || readSeq < b.readSeq:
		v.floors[id], v.exempt[id] = b.mailboxSeq, false
	default:
		return false
	}
	return true
}

// view checks context id's activation in view, after a step that found the context as b.
func (v *invariants) view(id string, b contextSnapshot, existed bool, view nativeclient.ContextView) {
	v.t.Helper()
	pair := pairIn(view)
	found, took := v.found[id]
	reset := true
	switch {
	case !existed:
		v.begin(id, view)
	case took:
		v.floors[id], v.earned[id] = found.MailboxSeq, earnedActivation{pair, found.MailboxStreamID, found.ReadSeq}
		v.exempt[id] = found.Activated && pair == native.ContextRetirementPair{Seq: found.RegistrationSeq, Stream: found.RegistrationStream}
	default:
		reset = v.viewRestarts(id, b, view.MailboxStreamID, pair, view.ReadSeq)
	}
	if reset {
		delete(v.points, id)
	}
	if want, ok := v.answered[id]; ok && (pair != want || view.ReadSeq != 0) {
		v.fail("invariant: context %s started from a record at pair %d/%s and its start's tail answer named %d/%s, but it goes on at pair %d/%s from read_seq %d", id, b.pair.Seq, b.pair.Stream, want.Seq, want.Stream, pair.Seq, pair.Stream, view.ReadSeq)
	}
	if r, bounded := v.bounds[id]; bounded && r.kept && (reset || !view.Activated) {
		r.kept = false
		v.bounds[id] = r
	}
	if !view.Activated {
		v.passed(id, view)
		return
	}
	if !reset && b.activated {
		for _, f := range v.given[id] {
			if f.MailboxStreamID == view.MailboxStreamID && f.Sequence > b.readSeq && f.Sequence <= view.ReadSeq && markerOf(f, pair) {
				v.fail("invariant: context %s is activated and passed the marker of its own pair %d/%s at %d, and did not read its view again from 0", id, pair.Seq, pair.Stream, f.Sequence)
			}
		}
	}
	if v.exempt[id] {
		return
	}
	if reset || !b.activated {
		v.points[id] = view.MailboxSeq
	}
	point := v.points[id]
	if point <= v.floors[id] {
		v.fail("invariant: context %s activated at %d, at or below the floor %d, the mailbox_seq its start, its found record or the last start of its view kept", id, point, v.floors[id])
	}
	if r, bounded := v.bounds[id]; bounded && !r.kept && r.stream == view.MailboxStreamID && point <= r.through {
		v.fail("invariant: context %s activated at %d, at or below restored_through %d of %s", id, point, r.through, r.stream)
	}
	v.activation(id, view, point)
}

// activation fails context id's activation at point where the markers the checker has seen decide
// another (decided). A bound the checker treats as kept came after the activation, so it decides
// nothing of that point.
func (v *invariants) activation(id string, view nativeclient.ContextView, point uint64) {
	v.t.Helper()
	if r, bounded := v.bounds[id]; bounded && r.kept {
		return
	}
	want, why := v.decided(id, view.MailboxStreamID, pairIn(view), v.throughOf(id, view.MailboxStreamID))
	if want == point {
		return
	}
	v.fail("invariant: context %s activated at %d, but the markers seen under %s decide %s", id, point, view.MailboxStreamID, why)
	if v.missed != nil {
		v.missed(activationMiss{context: id, took: point, want: want})
	}
}

// earnedActivation is the pair, the identity and the read_seq of a record that holds activated. A
// record of another pair or identity, or from below that read_seq, does not hold it by that.
type earnedActivation struct {
	pair    native.ContextRetirementPair
	stream  string
	readSeq uint64
}

func (e earnedActivation) holds(rec native.NativePosition) bool {
	return e.pair == native.ContextRetirementPair{Seq: rec.RegistrationSeq, Stream: rec.RegistrationStream} && e.stream == rec.MailboxStreamID && rec.ReadSeq >= e.readSeq
}

// pairIn is the pair of the registration in force that view holds.
func pairIn(view nativeclient.ContextView) native.ContextRetirementPair {
	return native.ContextRetirementPair{Seq: view.RegistrationSeq, Stream: view.RegistrationStream}
}

// wrote checks the record of position write w against the record its context's key held before it,
// and against the point that the markers the checker has seen decide for the pair and the identity
// the record names. A write sent again carries the record it was checked with when it first went,
// from which the context's view can have moved on.
func (v *invariants) wrote(w nativeclient.WritePosition) {
	v.t.Helper()
	if v.retried[w.Write] {
		return
	}
	id, rec, last := w.Context, w.Position, v.written[w.Context]
	v.written[id] = rec
	if rec.MailboxStreamID == last.MailboxStreamID && rec.MailboxSeq < last.MailboxSeq {
		v.fail("invariant: context %s's write %d lowers mailbox_seq from %d to %d under %s", id, w.Write, last.MailboxSeq, rec.MailboxSeq, rec.MailboxStreamID)
	}
	live, why := v.exempt[id] && v.earned[id].holds(rec), "its start's record or its found one brought no activation that still stands"
	if r, bounded := v.bounds[id]; !live && bounded && r.kept {
		live, why = true, "a restore bound came after its activation"
	} else if !live {
		var point uint64
		point, why = v.decided(id, rec.MailboxStreamID, native.ContextRetirementPair{Seq: rec.RegistrationSeq, Stream: rec.RegistrationStream}, v.throughOf(id, rec.MailboxStreamID))
		live = point != 0 && rec.ReadSeq >= point
	}
	if rec.Activated != live {
		v.fail("invariant: context %s's write %d holds activated %t at read_seq %d of pair %d/%s under %s, want %t: the markers seen decide %s", id, w.Write, rec.Activated, rec.ReadSeq, rec.RegistrationSeq, rec.RegistrationStream, rec.MailboxStreamID, live, why)
	}
}

// passed fails context id, which is not activated, where its read_seq has reached the point the
// markers the checker has seen decide (decided): its read passed that marker and did not take it.
func (v *invariants) passed(id string, view nativeclient.ContextView) {
	v.t.Helper()
	want, why := v.decided(id, view.MailboxStreamID, pairIn(view), v.throughOf(id, view.MailboxStreamID))
	if want == 0 || view.ReadSeq < want {
		return
	}
	v.fail("invariant: context %s is not activated at read_seq %d, but the markers seen under %s decide %s", id, view.ReadSeq, view.MailboxStreamID, why)
	if v.missed != nil {
		v.missed(activationMiss{context: id, want: want, waiting: true})
	}
}

// throughOf is the restored_through that bounds context id under identity stream, nil for none.
func (v *invariants) throughOf(id, stream string) *uint64 {
	if r, bounded := v.bounds[id]; bounded && r.stream == stream {
		return &r.through
	}
	return nil
}

// decided is the activation point that the markers of context id's own mailbox the checker has
// seen under identity stream decide for pair, and why; 0 while they decide none: the first
// registration marker of pair stored above the floor and, where a restore bound applies (through is
// not nil), above through. No rebuild_complete is a point.
func (v *invariants) decided(id, stream string, pair native.ContextRetirementPair, through *uint64) (uint64, string) {
	above, boundary := v.floors[id], fmt.Sprintf("the floor %d", v.floors[id])
	if through != nil {
		above, boundary = max(above, *through), fmt.Sprintf("restored_through %d and the floor %d", *through, v.floors[id])
	}
	var marker uint64
	for _, f := range v.markers[id] {
		if f.MailboxStreamID == stream && f.Sequence > above && markerOf(f, pair) && (marker == 0 || f.Sequence < marker) {
			marker = f.Sequence
		}
	}
	named := fmt.Sprintf("registration marker of pair %d/%s", pair.Seq, pair.Stream)
	if marker == 0 {
		return 0, fmt.Sprintf("no point yet: no %s is seen above %s", named, boundary)
	}
	return marker, fmt.Sprintf("%d, the first %s above %s", marker, named, boundary)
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

// A registration captured under a restored identity committed after the restore, so fan-out must
// store its marker above restored_through. A registration captured before the restore can have a
// kept marker below that bound. Fan-out's rebuild must store a registration marker above the bound
// before rebuild_complete, unless the registration at the restore boundary never resolved.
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
	if v.unresolved[id] {
		return
	}
	for _, f := range v.markers[id] {
		if f.Item.Marker != native.MarkerRebuildComplete || f.MailboxStreamID != r.stream || f.Sequence <= r.through {
			continue
		}
		marked := slices.ContainsFunc(v.markers[id], func(m native.Frame) bool {
			_, registration := markerPair(m)
			return registration && m.MailboxStreamID == r.stream && m.Sequence > r.through && m.Sequence < f.Sequence
		})
		if fault := (rebuildFault{context: id, identity: r.stream, rebuild: f.Sequence, through: r.through}); !marked && v.first(fault) {
			v.fail("invariant: impossible rig input: context %s's rebuild_complete is stored at %d under %s with no registration marker of the context above its restored_through %d before it, where fan-out's rebuild stores the marker of the registration in force at the restore boundary",
				id, f.Sequence, r.stream, r.through)
			if v.unmarked != nil {
				v.unmarked(fault)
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
	lanes := nativeclient.HostLanes(v.m)
	for i, l := range lanes {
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
		case l.Item != 0 && l.Waiting && (!l.Untold || l.Leaving || !l.Message) && !l.Checking && !timer(nativeclient.TimerHost) && !slices.ContainsFunc(v.calls, func(c invariantCall) bool { return c.lane == lane }):
			v.fail("invariant: %s holds the item of ticket %d, which the host answered wait or error for, with no retry armed and no host call outstanding on its lane", lane, l.Item)
		case l.Refused && l.Mailbox == "" && l.Sendable && !timer(nativeclient.TimerDeadLetter):
			v.fail("invariant: %s holds a refused copy whose dead letter can go, with no dead letter timer armed", lane)
		case l.Receipt && !l.Ended && v.subscribed[l.Context] && !timer(nativeclient.TimerReceipt) && !timer(nativeclient.TimerLease):
			v.fail("invariant: %s owes a role receipt with no receipt or lease timer armed", lane)
		case l.Refused && l.Mailbox != "" && !l.Receipt && !l.Ended:
			v.fail("invariant: %s holds a refused copy whose refusal receipt is neither pending nor queued", lane)
		case l.Mailbox == "" && l.Untold && !l.Telling && !l.Leaving && !v.sourceComing(l):
			v.fail("invariant: context %s started, and nothing brings the saved source place its messages wait for: no registration, no tail check and no position write is in flight or waits for its retry", l.Context)
		case l.Mailbox == "" && l.Checking && !v.checkEnds(l):
			v.fail("invariant: context %s holds its messages for the check after its own loss, and nothing ends that check: no tail check is in flight or waits for its retry, and no registration follows a challenge", l.Context)
		case l.ReadHold && !timer(nativeclient.TimerRoleRead):
			v.fail("invariant: %s holds its role read for its retry with no role read timer armed", lane)
		case l.Page && !timer(nativeclient.TimerRoleRead):
			v.fail("invariant: %s has a page of its role read in flight with no role read timer armed", lane)
		case (l.ReadOwed || v.toTail[roleLane{l.Context, l.Mailbox}]) && !timer(nativeclient.TimerRoleRead) && !v.roleReadHeld(lanes, i):
			v.fail("invariant: %s of context %s owes a role read that nothing starts: no page of it is in flight, no role read timer is armed, and it waits for no subscription, identity, tail check, host answer or handover", lane, l.Context)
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

// roleReads follows, from the inputs and the effects of one step alone, the reads that go on to the
// mailbox's tail (toTail) and each role mailbox's page in flight: a confirmed subscription and a
// new identity's owed report each owe the mailbox such a read, and only the answer of a page that
// ends where it was asked from pays it. A read that a live frame starts is none, and neither is a
// hold's, which the machine's own state names (HostLane.ReadOwed).
func (v *invariants) roleReads(in nativeclient.Input, effects []nativeclient.Effect) {
	v.t.Helper()
	subscribed := ""
	switch in := in.(type) {
	case nativeclient.Subscribed:
		subscribed = in.Context
	case nativeclient.TimerFired:
		if in.Timer.Kind == nativeclient.TimerRoleRead {
			delete(v.pages, roleLane{in.Timer.Context, in.Timer.Mailbox})
		}
	case nativeclient.RoleCatchupAnswer:
		for lane, p := range v.pages {
			if lane.context == in.Context && p.id == in.Answer.Request {
				delete(v.pages, lane)
				if in.Answer.Outcome == "" && in.Answer.LastSeq == p.from {
					delete(v.toTail, lane)
				}
			}
		}
	}
	for _, l := range nativeclient.HostLanes(v.m) {
		if lane := (roleLane{l.Context, l.Mailbox}); l.Mailbox != "" && (l.Context == subscribed || l.Replacing) {
			v.toTail[lane] = true
			delete(v.pages, lane)
		}
	}
	for _, e := range effects {
		if e, ok := e.(nativeclient.SendRoleCatchup); ok {
			mailbox, err := native.RoleMailboxSubject(e.Request.Project, e.Request.Role)
			if err != nil {
				v.t.Fatal(err)
			}
			v.pages[roleLane{e.Context, mailbox}] = rolePage{id: e.Request.Request, from: e.Request.Position}
		}
	}
}

// sourceComing says the context of own lane l can still learn the saved source place it starts
// from: its registration still comes, or its first position write is in flight or waits for its
// retry.
func (v *invariants) sourceComing(l nativeclient.HostLane) bool {
	view, _ := v.m.View(l.Context)
	if !view.Registered {
		return v.registrationComing(l)
	}
	return !v.subscribed[l.Context] || len(v.writes[l.Context]) > 0 || v.waits(l.Context, nativeclient.TimerWrite)
}

// registrationComing says something still brings the registration of own lane l's context: a new
// connection, a registration or a tail check in flight or waiting for its retry, a host call of the
// lane, open or put off, or an answer that waits to be taken.
func (v *invariants) registrationComing(l nativeclient.HostLane) bool {
	return !v.subscribed[l.Context] || v.waits(l.Context, nativeclient.TimerRegistration, nativeclient.TimerTail, nativeclient.TimerQuestion) ||
		l.Item != 0 || l.Refused || l.Question != 0 || l.Overlap != 0 || l.Admitting
}

// checkEnds says something still ends the own-loss check of own lane l's context: the answer to a
// tail check, or the registration that follows a challenge.
func (v *invariants) checkEnds(l nativeclient.HostLane) bool {
	view, _ := v.m.View(l.Context)
	return !v.subscribed[l.Context] || v.waits(l.Context, nativeclient.TimerTail) || !view.Registered && v.registrationComing(l)
}

func (v *invariants) waits(cid string, kinds ...nativeclient.TimerKind) bool {
	return slices.ContainsFunc(kinds, func(kind nativeclient.TimerKind) bool {
		_, armed := v.armed[nativeclient.Timer{Kind: kind, Context: cid}]
		return armed
	})
}

// roleReadHeld says a role read that lane i of lanes owes waits for something the context still
// expects: its subscription, its identity, the answer or the retry of a tail check, the host's
// answer for the lane's own item, the saved source place (which live holds to sourceComing), or the
// handover of the mailbox by another lane that still works it; or that nothing may start it, in a context a scope change stops, at an ended pair or behind a
// newer-format copy. The report a new identity owes holds the read only while it is the lane's
// item, so a report that never went to the host is a stall too.
func (v *invariants) roleReadHeld(lanes []nativeclient.HostLane, i int) bool {
	l := lanes[i]
	view, _ := v.m.View(l.Context)
	_, tail := v.armed[nativeclient.Timer{Kind: nativeclient.TimerTail, Context: l.Context}]
	if !v.subscribed[l.Context] || view.Held == "" || tail || l.Item != 0 || l.Refused || l.Leaving || l.Ended || l.FormatWaiting || l.Untold {
		return true
	}
	for j, o := range lanes {
		if j != i && o.Mailbox == l.Mailbox && (o.Item != 0 || o.Refused || o.Receipt) {
			return true
		}
	}
	return false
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
		nativeclient.DropChange, nativeclient.WithheldCopies, nativeclient.Count, nativeclient.DeadLetterRefused, nativeclient.EndReport, nativeclient.Close:
		return true
	case nativeclient.Arm:
		return e.Timer.Kind == nativeclient.TimerRetirement || e.Timer.Kind == nativeclient.TimerWrite || e.Timer.Kind == nativeclient.TimerRepeats
	}
	return false
}
