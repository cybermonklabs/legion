package nativeclient_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The rig drives one Machine of session s1, whose context under test (ctx) has a sibling context
// (sibling) of the same session, which a merged view reads. A copy frame is built from the
// contract's own header builders: a stored copy's header from native.BuildFanoutCopyHeader, a
// republished frame from it with the headers NATS adds on a republish, and a catch-up frame from
// native.BuildServiceFrame. A marker's stored header is a hand-written map of the headers a marker
// frame carries, without the writer's own lines native.BuildFanoutMarkerHeader adds.

const (
	session      = "s1"
	streamA      = "mbx-a"
	streamB      = "mbx-b"
	sourceStream = "src-1"
	originTopic  = "notifications.agent.INFRA.s1"
	// contextCap is the deployment's context cap, under which fan-out writes a copy's
	// Envoy-Session-Contexts; the session's two contexts keep it.
	contextCap = 4
	// registrationSeq is the record sequence of positionAt's registration in force.
	registrationSeq = 5
)

// Each registration stream is derived from the source identity its markers actually name.
var (
	registrationStream = registrationStreamOf(sourceStream)
	restoredStream     = registrationStreamOf("src-restored")
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func registrationStreamOf(identity string) string {
	stream, err := native.RegistrationStream(identity)
	if err != nil {
		panic(err)
	}
	return stream
}

// tailRegistration is positionAt's registration as a tail result names it, with the triple it
// captured under stream at at. A tail result names the triple fixed when the registration
// committed, so stream is the identity the registration was captured under, whatever identity the
// tail reads; positionAt's was captured under streamA.
func tailRegistration(stream string, at time.Time) listenerwire.CatchupTailRegistration {
	return tailRegistrationOf(native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, stream, at)
}

// tailRegistrationOf is the registration in force at pair a tail result names, with the triple it
// captured under stream at at.
func tailRegistrationOf(pair native.ContextRetirementPair, stream string, at time.Time) listenerwire.CatchupTailRegistration {
	return listenerwire.CatchupTailRegistration{
		Change:                "0f0e0d0c0b0a09080706050403020100",
		ContextRetirementPair: pair,
		Watermark:             listenerwire.CatchupHeadWatermark{MailboxStreamID: stream, ContextWatermark: native.ContextWatermark{At: at}},
	}
}

// The states a challenge's binding names: a head that carries lost, a key with no value, and a
// creation record alone, as the contracts encode it.
var (
	lostState     = digestOf([]byte(`{"lost":"loss-1"}`))
	emptyState    = digestOf(nil)
	creationState = digestOf(func() []byte {
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
		if err != nil {
			panic(err)
		}
		return body
	}())
)

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// retiredAt is the retirement record's pair a retired challenge binds.
var retiredAt = native.ContextRetirementPair{Seq: 7, Stream: registrationStream}

// bindingOf is the binding of a challenge of context ctx for reason, over a head whose value hashes
// to state, read at at: a retired one names retiredAt.
func bindingOf(t *testing.T, ctx, reason, state string, at time.Time) native.ContextBinding {
	t.Helper()
	ckey, err := native.ContextCkey(session, ctx)
	if err != nil {
		t.Fatal(err)
	}
	history, err := native.ContextHistory("notifications-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	b := native.ContextBinding{Context: ckey, Generation: "generation-1", Revision: 3, State: state, History: history, Reason: reason, At: at.UTC()}
	if reason == native.ContextChallengeRetired {
		pair := retiredAt
		b.Retirement = &pair
	}
	return b
}

// recordKeyOf is the record key the contracts give binding b.
func recordKeyOf(t *testing.T, b native.ContextBinding) string {
	t.Helper()
	key, err := native.GapChallengeRecordKey(b)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// challengeTail answers tail request id of context ctx with the challenge of binding b.
func (r *rig) challengeTail(ctx, id string, b native.ContextBinding) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.TailAnswer{Now: r.now, Context: ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: id, Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: id, Challenge: b}},
	}})
}

// challengeRegistration answers registration req of context ctx with the challenge of binding b,
// whose generation_seen is seen (zero for none).
func (r *rig) challengeRegistration(ctx string, req listenerwire.CatchupRegisterRequest, b native.ContextBinding, seen time.Time) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: ctx, RequestID: req.RequestID,
		Challenge: &native.ContextChallenge{Change: req.Change, Challenge: b, GenerationSeen: seen}})
}

// movedRegistration answers registration req of context ctx as catch-up answers an acknowledged
// registration that meets a registered context: the refusal registration_moved, with a retry
// interval of 0. It fails unless the machine leaves that registration unsent and its retry
// unarmed, and returns the effects, which hold the tail check that decides the context instead.
func (r *rig) movedRegistration(ctx string, req listenerwire.CatchupRegisterRequest) []nativeclient.Effect {
	r.t.Helper()
	effects := r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: ctx, RequestID: req.RequestID,
		Refusal: &native.ContextRefusal{Change: req.Change, Refused: native.ContextRefusalRegistrationMoved}})
	none[nativeclient.SendRegistration](r.t, effects)
	for _, a := range all[nativeclient.Arm](effects) {
		if a.Timer == (nativeclient.Timer{Kind: nativeclient.TimerRegistration, Context: ctx}) {
			r.t.Fatalf("registration_moved of change %s armed the registration's retry at %s, want no retry: %s", req.Change, a.At, show(effects))
		}
	}
	return effects
}

// answerQuestion answers the one AskContextIsNew among effects: isNew, or err.
func (r *rig) answerQuestion(effects []nativeclient.Effect, isNew bool, err error) []nativeclient.Effect {
	r.t.Helper()
	q := one[nativeclient.AskContextIsNew](r.t, effects)
	return r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: q.Context, Ticket: q.Ticket, New: isNew, Err: err})
}

type rig struct {
	t                       *testing.T
	m                       *nativeclient.Machine
	now                     time.Time
	ctx, mailbox            string
	sibling, siblingMailbox string
	ids, changes            int
	// registrations is the registration in force catch-up holds for each context, which the rig's
	// tail answers name (registrationOf): for a context that starts from a position, that
	// position's pair captured under streamA, positionAt's identity, then each registration or
	// tail answer the rig steps. A test whose start position's registration was captured under
	// another identity declares it here.
	registrations map[string]listenerwire.CatchupTailRegistration
	// inv checks the effect stream after every step (invariants).
	inv *invariants
}

// newRig is a machine of one context, ctx, which configure shapes; opts shape the Config.
func newRig(t *testing.T, configure func(*nativeclient.ContextConfig), opts ...func(*nativeclient.Config)) *rig {
	t.Helper()
	r := &rig{t: t, now: t0, registrations: map[string]listenerwire.CatchupTailRegistration{}}
	r.ctx = contextID(t, "scope-o")
	r.sibling = contextID(t, "scope-n")
	r.mailbox = mailboxOf(t, r.ctx)
	r.siblingMailbox = mailboxOf(t, r.sibling)
	cc := nativeclient.ContextConfig{
		ID:       r.ctx,
		Scope:    "scope-o",
		Projects: []string{"INFRA"},
		Topics:   []string{originTopic},
	}
	if configure != nil {
		configure(&cc)
	}
	cfg := nativeclient.Config{
		Session:  session,
		Contexts: []nativeclient.ContextConfig{cc},
		NewRequestID: func() string {
			r.ids++
			return fmt.Sprintf("%032x", r.ids)
		},
		NewChangeID: func() (string, error) {
			r.changes++
			return drawnChange(r.changes), nil
		},
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	m, err := nativeclient.NewMachine(cfg)
	if err != nil {
		t.Fatalf("NewMachine: %v", err)
	}
	r.m = m
	recorded := map[string]bool{}
	for _, c := range cfg.Contexts {
		recorded[c.ID] = c.Position != nil
		if p := c.Position; p != nil {
			r.registrations[c.ID] = tailRegistrationOf(native.ContextRetirementPair{Seq: p.RegistrationSeq, Stream: p.RegistrationStream}, streamA, t0)
		}
	}
	r.inv = newInvariants(t, m, recorded)
	return r
}

func contextID(t testing.TB, scope string) string {
	t.Helper()
	id, err := native.ContextID(session, scope, false, []string{"INFRA"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mailboxOf(t testing.TB, ctx string) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(session, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// drawnChange is the nth (from 1) change id the rig's NewChangeID draws: 32 lowercase hex
// characters, as the session's random source draws one.
func drawnChange(n int) string {
	return fmt.Sprintf("c%031x", n)
}

// positionAt is a position of context ctx in stream streamA: its own mailbox at mailboxSeq, its
// merged view at readSeq, under registration registrationSeq of registrationStream, with a
// watermark the service set at t0.
func positionAt(ctx string, mailboxSeq, readSeq uint64) *native.NativePosition {
	mailbox, err := native.SessionMailboxSubject(session, ctx)
	if err != nil {
		panic(err)
	}
	return &native.NativePosition{
		MailboxStreamID:    streamA,
		MailboxSubject:     mailbox,
		MailboxSeq:         mailboxSeq,
		RegistrationSeq:    registrationSeq,
		RegistrationStream: registrationStream,
		ReadSeq:            readSeq,
		SourceStreamID:     sourceStream,
		SourceSeq:          mailboxSeq,
		AccountedSeq:       readSeq,
		AccountedAt:        t0,
		Outcome:            native.OutcomeHandled,
	}
}

// withPosition configures a context whose position is (mailboxSeq, readSeq), not activated.
func withPosition(mailboxSeq, readSeq uint64) func(*nativeclient.ContextConfig) {
	return func(cc *nativeclient.ContextConfig) {
		cc.Position = positionAt(cc.ID, mailboxSeq, readSeq)
	}
}

// activatedAt configures a context whose position is (seq, seq), activated.
func activatedAt(seq uint64) func(*nativeclient.ContextConfig) {
	return func(cc *nativeclient.ContextConfig) { cc.Position = activatedPosition(cc.ID, seq) }
}

// activatedPosition is positionAt's position at (seq, seq), activated.
func activatedPosition(ctx string, seq uint64) *native.NativePosition {
	p := positionAt(ctx, seq, seq)
	p.Activated = true
	return p
}

// activation is the marker the rig's context activated at, 0 where its start's record or the one its
// first write found brought the activation, and whether it is activated.
func (r *rig) activation() (uint64, bool) {
	r.t.Helper()
	if !r.view().Activated {
		return 0, false
	}
	return r.inv.points[r.ctx], true
}

// commitOf is the commit answer of registration req, whose record landed at seq under
// registrationStream, with the watermark the service captured before it: the mailbox tail and the
// service's time at.
func commitOf(req listenerwire.CatchupRegisterRequest, seq, tail uint64, at time.Time) native.ContextCommitAnswer {
	return native.ContextCommitAnswer{
		Change: req.Change, Seq: seq, RegistrationSeq: seq, RegistrationStream: registrationStream,
		Watermark: native.ContextWatermark{Seq: tail, At: at},
	}
}

// retiredBy is the commit answer of retirement req, whose record landed at sequence 500 under
// positionAt's registration in force.
func retiredBy(req listenerwire.CatchupRetireRequest) *native.ContextCommitAnswer {
	return &native.ContextCommitAnswer{
		Change: req.Change, Seq: 500, RegistrationSeq: registrationSeq, RegistrationStream: registrationStream,
		Watermark: native.ContextWatermark{Seq: 3, At: t0},
	}
}

func (r *rig) step(in nativeclient.Input) []nativeclient.Effect {
	r.t.Helper()
	r.record(in)
	before := r.inv.snapshot()
	effects := stepTold(r.m, in)
	r.inv.observe(in, effects, before)
	return effects
}

// untold steps the machine with in, and leaves the host's answer to a TellSavedSource to the test.
func (r *rig) untold(in nativeclient.Input) []nativeclient.Effect {
	r.t.Helper()
	before := r.inv.snapshot()
	effects := r.m.Step(in)
	r.inv.observe(in, effects, before)
	return effects
}

// stepTold steps m with in and answers each TellSavedSource it calls for at once. It returns every
// other effect, in order.
func stepTold(m *nativeclient.Machine, in nativeclient.Input) []nativeclient.Effect {
	var out []nativeclient.Effect
	for _, e := range m.Step(in) {
		if tell, ok := e.(nativeclient.TellSavedSource); ok {
			out = append(out, stepTold(m, nativeclient.SavedSourceTold{Now: nativeclient.InputTime(in), Context: tell.Context, Ticket: tell.Ticket})...)
			continue
		}
		out = append(out, e)
	}
	return out
}

// record keeps the registration in force that answer in names, as catch-up holds it: a commit
// answer's pair with the triple it captured under its mailbox_stream_id, or a tail result's
// registration.
func (r *rig) record(in nativeclient.Input) {
	switch in := in.(type) {
	case nativeclient.RegistrationAnswer:
		if res := in.Result; res != nil {
			r.registrations[in.Context] = listenerwire.CatchupTailRegistration{
				Change:                res.Commit.Change,
				ContextRetirementPair: native.ContextRetirementPair{Seq: res.Commit.RegistrationSeq, Stream: res.Commit.RegistrationStream},
				Watermark:             listenerwire.CatchupHeadWatermark{MailboxStreamID: res.MailboxStreamID, ContextWatermark: res.Commit.Watermark},
				AccountedSeq:          res.AccountedSeq,
				AccountedAt:           res.AccountedAt,
			}
		}
	case nativeclient.TailAnswer:
		if res := in.Answer.Result; res != nil {
			r.registrations[in.Context] = res.Registration
		}
	}
}

// registrationOf is the registration in force a tail result of context ctx names: the one the rig
// holds for it, and before any, an earlier registration of the context, at a pair no test commits.
func (r *rig) registrationOf(ctx string) listenerwire.CatchupTailRegistration {
	if reg, ok := r.registrations[ctx]; ok {
		return reg
	}
	return tailRegistrationOf(native.ContextRetirementPair{Seq: 1, Stream: registrationStream}, streamA, t0)
}

func (r *rig) view() nativeclient.ContextView {
	r.t.Helper()
	v, ok := r.m.View(r.ctx)
	if !ok {
		r.t.Fatalf("View(%s) holds no context", r.ctx)
	}
	return v
}

// message is one live message: its header and body.
type message struct {
	header map[string][]string
	data   []byte
}

func (r *rig) live(msg message) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.LiveMessage{Now: r.now, Context: r.ctx, Header: msg.header, Data: msg.data})
}

func envelopeBody(t testing.TB, seq uint64) []byte {
	t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{
		EventID:        fmt.Sprintf("event-%d", seq),
		Source:         "agent",
		SourceEventID:  fmt.Sprintf("source-%d", seq),
		Topic:          originTopic,
		DedupeKey:      fmt.Sprintf("dedupe-%d", seq),
		IssuedAt:       t0.Unix(),
		PayloadSummary: fmt.Sprintf("message %d", seq),
		TraceID:        "trace",
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// sessionContexts is the context ids of the rig's session, which fan-out names on each copy.
func sessionContexts(t testing.TB) []string {
	t.Helper()
	return []string{contextID(t, "scope-o"), contextID(t, "scope-n")}
}

// copyHeader is the header fan-out stores on the copy of source src in mailbox, under stream.
func copyHeader(t testing.TB, mailbox, stream string, src uint64) map[string][]string {
	t.Helper()
	return copyHeaderOf(t, mailbox, stream, src, originTopic, "INFRA")
}

// copyHeaderOf is the header fan-out stores on the copy of source src in mailbox, under stream,
// whose source subject is origin, of project.
func copyHeaderOf(t testing.TB, mailbox, stream string, src uint64, origin, project string) map[string][]string {
	t.Helper()
	h, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   origin,
		SourceStreamID:  sourceStream,
		SourceSeq:       src,
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID(fmt.Sprintf("publication-%d", src)),
		OriginProject:   project,
		MailboxSubject:  mailbox,
		MailboxStreamID: stream,
		SessionContexts: sessionContexts(t),
		ContextCap:      contextCap,
		FenceSeq:        1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h.Map()
}

// rebuildMarkerHeader is the header fan-out stores on a rebuild_complete marker, which names no
// source.
func rebuildMarkerHeader(stream string) map[string][]string {
	return map[string][]string{
		native.HeaderNatsTTL:         {native.FanoutCopyTTL},
		native.HeaderMarker:          {native.MarkerRebuildComplete},
		native.HeaderMailboxStreamID: {stream},
	}
}

// registrationMarkerHeader is the header fan-out stores on the registration marker of the
// registration whose record is at registration in ENVOY_NOTIFICATIONS (sourceStream): the record's
// position in Envoy-Source-Stream-Id and Envoy-Source-Seq.
func registrationMarkerHeader(stream string, registration uint64) map[string][]string {
	return map[string][]string{
		native.HeaderNatsTTL:         {native.FanoutCopyTTL},
		native.HeaderMarker:          {native.MarkerRegistration},
		native.HeaderMailboxStreamID: {stream},
		native.HeaderSourceStreamID:  {sourceStream},
		native.HeaderSourceSeq:       {native.FormatSequence(registration)},
	}
}

// gapHeader is the header fan-out stores on a session mailbox's gap marker of kind.
func gapHeader(stream, kind string) map[string][]string {
	return map[string][]string{
		native.HeaderNatsTTL:         {native.FanoutCopyTTL},
		native.HeaderMarker:          {native.MarkerGap},
		native.HeaderGapKind:         {kind},
		native.HeaderMailboxStreamID: {stream},
	}
}

// storedAt is when the rig's stream stored its message at seq: a time whose ninth fractional digit
// is not zero, which any rounding changes.
func storedAt(seq uint64) time.Time {
	return t0.Add(time.Duration(seq)*time.Second + 123456789*time.Nanosecond)
}

// republished is the frame NATS republishes of the copy stored at seq on mailbox: the stored
// header, with Nats-Stream, Nats-Subject, Nats-Sequence, Nats-Time-Stamp and the subject's
// predecessor in Nats-Last-Sequence.
func republished(t testing.TB, stored map[string][]string, mailbox string, seq, last uint64, data []byte) message {
	t.Helper()
	stamp, err := native.FormatNatsTimeStamp(storedAt(seq))
	if err != nil {
		t.Fatal(err)
	}
	h := maps.Clone(stored)
	h[native.HeaderNatsStream] = []string{native.MailboxStream}
	h[native.HeaderNatsSubject] = []string{mailbox}
	h[native.HeaderNatsSequence] = []string{native.FormatSequence(seq)}
	h[native.HeaderNatsTimeStamp] = []string{stamp}
	h[native.HeaderNatsLastSequence] = []string{native.FormatSequence(last)}
	return message{header: h, data: data}
}

// serviceFrame is the catch-up frame of request id of the copy stored at seq on mailbox, last its
// chain predecessor, read from stream.
func serviceFrame(t testing.TB, stored map[string][]string, mailbox string, seq uint64, stream, id string, last uint64, data []byte) message {
	t.Helper()
	h, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: mailbox, Sequence: seq, StoredAt: storedAt(seq), Headers: stored},
		ReadStreamID: stream,
		RequestID:    id,
		LastSequence: last,
	})
	if err != nil {
		t.Fatal(err)
	}
	return message{header: h.Map(), data: data}
}

// liveCopy is the republished copy at seq of the context's own mailbox in stream streamA.
func (r *rig) liveCopy(seq, last uint64) message {
	return r.liveCopyOf(streamA, seq, last)
}

func (r *rig) liveCopyOf(stream string, seq, last uint64) message {
	r.t.Helper()
	return republished(r.t, copyHeader(r.t, r.mailbox, stream, seq), r.mailbox, seq, last, envelopeBody(r.t, seq))
}

// catchCopy is the catch-up frame of request id of the copy at seq of mailbox in stream streamA.
func (r *rig) catchCopy(id, mailbox string, seq, last uint64) message {
	r.t.Helper()
	return serviceFrame(r.t, copyHeader(r.t, mailbox, streamA, seq), mailbox, seq, streamA, id, last, envelopeBody(r.t, seq))
}

// catchRegistration is the catch-up frame of request id of the marker at seq of mailbox in stream
// streamA of the registration whose record is at registration.
func (r *rig) catchRegistration(id, mailbox string, seq, last, registration uint64) message {
	r.t.Helper()
	return serviceFrame(r.t, registrationMarkerHeader(streamA, registration), mailbox, seq, streamA, id, last, nil)
}

// subscribe confirms the live subscription, which sends a tail request it leaves unanswered, and
// returns that request's id.
func (r *rig) subscribe() string {
	r.t.Helper()
	return one[nativeclient.SendTail](r.t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request.RequestID
}

// tailOK answers tail request id: stream at tail, at the rig's now.
func (r *rig) tailOK(id, stream string, tail uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.tailRestored(id, stream, tail, nil)
}

// tailRestored answers tail request id: stream at tail, at the rig's now, naming through as the
// restored_through of a new mailbox identity (nil for none).
func (r *rig) tailRestored(id, stream string, tail uint64, through *uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: id,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: stream, TailSeq: tail, TailAt: r.now, Registration: r.registrationOf(r.ctx)},
	}, RestoredThrough: through})
}

// inForce answers the one tail check among effects, which a registration marker naming another
// pair than the position started, under the identity the context holds, with the registration in
// force at pair, its triple the one the rig recorded for pair or else captured on streamA, and
// first watermark (accountedSeq, accountedAt); it requires that the marker moved no position before
// that answer, and returns the effects of the answer.
func (r *rig) inForce(effects []nativeclient.Effect, pair native.ContextRetirementPair, accountedSeq uint64, accountedAt time.Time) []nativeclient.Effect {
	r.t.Helper()
	none[nativeclient.WritePosition](r.t, effects)
	tail := one[nativeclient.SendTail](r.t, effects).Request.RequestID
	reg := tailRegistrationOf(pair, streamA, r.now)
	if recorded := r.registrationOf(r.ctx); recorded.ContextRetirementPair == pair {
		reg = recorded
	}
	reg.AccountedSeq, reg.AccountedAt = accountedSeq, accountedAt
	v := r.view()
	return r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: v.Held, TailSeq: v.ReadSeq, TailAt: r.now, Registration: reg},
	}})
}

// connect subscribes and answers the tail request with streamA at tail; it returns the catch-up
// read that follows.
func (r *rig) connect(tail uint64) nativeclient.SendCatchup {
	r.t.Helper()
	return one[nativeclient.SendCatchup](r.t, r.tailOK(r.subscribe(), streamA, tail))
}

// readDone answers catch-up request id as a complete read: tail captured, last its last frame.
func (r *rig) readDone(id string, tail, last uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: id,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: tail, TailAt: r.now, LastFrameSeq: last},
	}})
}

// settle connects and completes the connect read with no frame, so the context is idle at its
// position with nothing in progress.
func (r *rig) settle() {
	r.t.Helper()
	v := r.view()
	read := r.connect(v.ReadSeq)
	none[nativeclient.WritePosition](r.t, r.readDone(read.Request.RequestID, v.ReadSeq, cursorOf(read.Request)))
	if r.view().Reading {
		r.t.Fatalf("the context still reads after its connect read: %+v", r.view())
	}
}

func cursorOf(req listenerwire.CatchupCatchupRequest) uint64 {
	if req.MailboxSeq != nil {
		return *req.MailboxSeq
	}
	return *req.ReadSeq
}

func (r *rig) host(ticket uint64, outcome nativeclient.HostOutcome) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.HostAnswer{Now: r.now, Context: r.ctx, Ticket: ticket, Outcome: outcome})
}

func (r *rig) written(write uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.PositionWritten{Now: r.now, Context: r.ctx, Write: write})
}

// handled answers the one Deliver or ReportGap of effects applied and confirms the position write
// that follows; it returns that write and the effects of its confirmation.
func (r *rig) handled(effects []nativeclient.Effect) (nativeclient.WritePosition, []nativeclient.Effect) {
	r.t.Helper()
	var ticket uint64
	switch {
	case len(all[nativeclient.Deliver](effects)) > 0:
		ticket = one[nativeclient.Deliver](r.t, effects).Ticket
	default:
		ticket = one[nativeclient.ReportGap](r.t, effects).Ticket
	}
	w := one[nativeclient.WritePosition](r.t, r.host(ticket, nativeclient.HostApplied))
	return w, r.written(w.Write)
}

// accounted requires one position write among effects, with outcome accounted, and confirms it;
// it returns that write and the effects of its confirmation.
func (r *rig) accounted(effects []nativeclient.Effect) (nativeclient.WritePosition, []nativeclient.Effect) {
	r.t.Helper()
	w := one[nativeclient.WritePosition](r.t, effects)
	if w.Position.Outcome != native.OutcomeAccounted {
		r.t.Fatalf("write %+v, want outcome accounted", w.Position)
	}
	return w, r.written(w.Write)
}

func (r *rig) fire(kind nativeclient.TimerKind, at time.Time) []nativeclient.Effect {
	r.t.Helper()
	r.now = at
	return r.step(nativeclient.TimerFired{Now: at, Timer: nativeclient.Timer{Kind: kind, Context: r.ctx}})
}

// armedAt is the time effects arm a timer of kind for.
func (r *rig) armedAt(effects []nativeclient.Effect, kind nativeclient.TimerKind) time.Time {
	r.t.Helper()
	for _, a := range all[nativeclient.Arm](effects) {
		if a.Timer.Kind == kind {
			return a.At
		}
	}
	r.t.Fatalf("no %s timer armed among %s", kind, show(effects))
	return time.Time{}
}

func all[T nativeclient.Effect](effects []nativeclient.Effect) []T {
	var out []T
	for _, e := range effects {
		if v, ok := e.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

func one[T nativeclient.Effect](t *testing.T, effects []nativeclient.Effect) T {
	t.Helper()
	found := all[T](effects)
	if len(found) != 1 {
		var zero T
		t.Fatalf("want one %T, got %d among %s", zero, len(found), show(effects))
	}
	return found[0]
}

func none[T nativeclient.Effect](t *testing.T, effects []nativeclient.Effect) {
	t.Helper()
	if found := all[T](effects); len(found) != 0 {
		var zero T
		t.Fatalf("want no %T, got %d among %s", zero, len(found), show(effects))
	}
}

// counts is the reason of each Count among effects, in order.
func counts(effects []nativeclient.Effect) []string {
	var out []string
	for _, c := range all[nativeclient.Count](effects) {
		out = append(out, c.Reason)
	}
	return out
}

func wantCounts(t *testing.T, effects []nativeclient.Effect, want ...string) {
	t.Helper()
	if got := counts(effects); !slices.Equal(got, want) {
		t.Fatalf("counts %q, want %q, among %s", got, want, show(effects))
	}
}

func show(effects []nativeclient.Effect) string {
	out := ""
	for _, e := range effects {
		out += fmt.Sprintf("\n  %T %+v", e, e)
	}
	return out
}
