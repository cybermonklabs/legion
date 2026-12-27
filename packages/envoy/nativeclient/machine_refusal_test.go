package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The tests of permanent refusals, of the verified origin and the agent-input cases of
// libs-v-protocol-go, and of an operator's replay. A family copy is a copy fan-out wrote from a
// source under notifications.legion.<token>.input.: the rig builds its header with the contract's
// own builder, so its Envoy-Origin-Subject and Envoy-Origin-Project are what fan-out writes.

// familyToken is the daemon's project token of project INFRA, the rig's project.
const familyToken = "infra"

// familySubject is the agent-input subject of kind addressed to session sid.
func familySubject(t *testing.T, sid, kind string) string {
	t.Helper()
	subject, err := native.AgentInputSubject(familyToken, sid, kind)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// deadLettered answers dead letter dl with the durable record's sequence.
func (r *rig) deadLettered(dl nativeclient.SendDeadLetter) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.DeadLetterAnswer{Now: r.now, Context: dl.Context, Answer: listenerwire.CatchupDeadLetterAnswer{
		RequestID: dl.Request.RequestID,
		Result:    &listenerwire.CatchupRecordResult{RecordSeq: 900},
	}})
}

// deadLetterRefused answers dead letter dl with the refusal code, which carries no retry interval.
func (r *rig) deadLetterRefused(dl nativeclient.SendDeadLetter, code listenerwire.CatchupRefusalCode) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.DeadLetterAnswer{Now: r.now, Context: dl.Context, Answer: listenerwire.CatchupDeadLetterAnswer{
		RequestID: dl.Request.RequestID,
		Refusal:   &listenerwire.CatchupRefusal{Code: code},
	}})
}

// namesCopy requires dead letter dl to name the copy at seq as its frame did: by stream and by the
// time stream stored it at, to the nanosecond.
func namesCopy(t *testing.T, dl nativeclient.SendDeadLetter, stream string, seq uint64) {
	t.Helper()
	if q := dl.Request; q.MailboxStreamID != stream || q.MailboxSeq != seq || !q.StoredAt.Equal(storedAt(seq)) {
		t.Fatalf("dead letter %+v, want the refused frame's identity %s, sequence %d and stored time %s", q, stream, seq, storedAt(seq))
	}
}

// passedUnrecorded requires effects, those of code's answer to dead letter dl, to end the refusal
// of the copy dl names by its frame's identity, whose stored header is header in mailbox: no further
// request, one count of the code, the loss told once with the copy's facts, and no position write.
func passedUnrecorded(t *testing.T, effects []nativeclient.Effect, dl nativeclient.SendDeadLetter, code listenerwire.CatchupRefusalCode, mailbox string, header map[string][]string) {
	t.Helper()
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	if c := one[nativeclient.Count](t, effects); c.Reason != nativeclient.CountDeadLetterRefused || c.Detail != string(code) {
		t.Fatalf("count %+v, want %s with the code %s", c, nativeclient.CountDeadLetterRefused, code)
	}
	stream := header[native.HeaderMailboxStreamID][0]
	namesCopy(t, dl, stream, dl.Request.MailboxSeq)
	want := nativeclient.DeadLetterRefused{
		Context: dl.Context, MailboxSubject: mailbox, MailboxSeq: dl.Request.MailboxSeq, MailboxStreamID: stream,
		PublicationDigest: header[native.HeaderPublicationDigest][0], Reason: dl.Request.Reason, Detail: dl.Request.Detail, Code: code,
	}
	if got := one[nativeclient.DeadLetterRefused](t, effects); got != want {
		t.Fatalf("told %+v, want %+v", got, want)
	}
}

// wantDeadLetter requires effects to hold one dead letter of the copy at seq of streamA, for reason
// and detail, and no position write, and returns it.
func wantDeadLetter(t *testing.T, effects []nativeclient.Effect, seq uint64, reason, detail string) nativeclient.SendDeadLetter {
	t.Helper()
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	dl := one[nativeclient.SendDeadLetter](t, effects)
	if want := (listenerwire.CatchupDeadLetterRequest{RequestID: dl.Request.RequestID, MailboxStreamID: streamA, MailboxSeq: seq, StoredAt: storedAt(seq), Reason: reason, Detail: detail}); dl.Request != want {
		t.Fatalf("dead letter %+v, want %+v", dl.Request, want)
	}
	if c := one[nativeclient.Count](t, effects); c.Reason != reason || c.Detail != detail {
		t.Fatalf("count %+v, want %s with %s", c, reason, detail)
	}
	return dl
}

// libs-v-protocol-go, durable dead letters before the position advances: a refused copy goes to
// the dead-letter intake in place of the host, and nothing passes it until an answer with a result
// says its dead letter is durable: an unavailable answer asks again after its interval, an attempt
// the driver could not send asks again after Periods.Retry, and one with no answer within R asks
// again, each under a new request id, while the copy after it waits and the position stays. Once
// the dead letter is durable the position passes the refused copy with outcome refused, its
// source_seq unmoved, since a refused copy is not handled; the next copy follows, and the read
// completes, its chain never stalled on the refused copy. The bug it catches is a client that
// advances the position before the dead letter is durable, so a refusal the service never stored
// is lost in silence, and one whose read loops for ever on a copy it cannot hand the host.
func TestAPermanentRefusalIsDeadLetteredBeforeThePositionMoves(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	id := r.connect(3).Request.RequestID

	effects := r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, streamA, id, 3, []byte("not json")))
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	first := one[nativeclient.SendDeadLetter](t, effects)
	if q := first.Request; q.MailboxSeq != 4 || q.Reason != nativeclient.CountEnvelopeRefused {
		t.Fatalf("dead letter %+v, want copy 4 refused as %s", q, nativeclient.CountEnvelopeRefused)
	}
	if at := r.armedAt(effects, nativeclient.TimerDeadLetter); !at.Equal(r.now.Add(nativeclient.DefaultCatchupAnswer)) {
		t.Fatalf("dead letter deadline armed at %s, want R from the request", at)
	}
	// The read's next copy waits behind the refused one.
	none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 5, 4)))

	wait := uint64(2500)
	effects = r.step(nativeclient.DeadLetterAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupDeadLetterAnswer{
		RequestID: first.Request.RequestID,
		Refusal:   &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
	}})
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	at := r.armedAt(effects, nativeclient.TimerDeadLetter)
	if !at.Equal(r.now.Add(2500 * time.Millisecond)) {
		t.Fatalf("dead letter retry armed at %s, want retry_after_ms from now", at)
	}
	second := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, at))

	effects = r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbDeadLetter, RequestID: second.Request.RequestID})
	none[nativeclient.SendDeadLetter](t, effects)
	third := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, r.armedAt(effects, nativeclient.TimerDeadLetter)))
	fourth := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, r.now.Add(nativeclient.DefaultCatchupAnswer)))
	seen := map[string]bool{}
	for _, dl := range []nativeclient.SendDeadLetter{first, second, third, fourth} {
		namesCopy(t, dl, streamA, 4)
		if seen[dl.Request.RequestID] || dl.Request.Reason != first.Request.Reason {
			t.Fatalf("dead letter %+v, want copy 4's again under a new request id", dl.Request)
		}
		seen[dl.Request.RequestID] = true
	}
	// The lost attempt's late answer passes nothing.
	effects = r.deadLettered(third)
	wantCounts(t, effects, nativeclient.CountStaleAnswer)
	none[nativeclient.WritePosition](t, effects)
	if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 {
		t.Fatalf("view %+v, want the position at 3 until the dead letter is durable", v)
	}

	effects = r.deadLettered(fourth)
	none[nativeclient.Deliver](t, effects)
	w := one[nativeclient.WritePosition](t, effects)
	want := *activatedPosition(r.ctx, 4)
	want.SourceSeq, want.AccountedSeq, want.Outcome = 3, 3, native.OutcomeRefused
	if w.Position != want {
		t.Fatalf("position %+v, want %+v: copy 4 passed as refused, source_seq unmoved", w.Position, want)
	}
	d := one[nativeclient.Deliver](t, r.written(w.Write))
	if d.Copy.MailboxSeq != 5 {
		t.Fatalf("delivered %+v, want copy 5 once copy 4's refusal is durable", d.Copy)
	}
	_, _ = r.handled([]nativeclient.Effect{d})
	effects = r.readDone(id, 5, 5)
	none[nativeclient.SendCatchup](t, effects)
	wantCounts(t, effects)
	if v := r.view(); v.Reading || v.MailboxSeq != 5 || v.SourceSeq != 5 {
		t.Fatalf("view %+v, want the read complete at 5", v)
	}
}

// A durable refusal moves its own mailbox floor before activation without moving the source pair
// or activating the context. Sibling refusals leave that floor alone. This catches an activation
// gate shared by durable refusals and no-host markers.
func TestADurableRefusalMovesTheOwnMailboxBeforeActivation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		active     bool
		sibling    bool
		mailboxSeq uint64
	}{
		{"own before activation", false, false, 4},
		{"own after activation", true, false, 4},
		{"sibling before activation", false, true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			configure := withPosition(3, 3)
			if tc.active {
				configure = activatedAt(3)
			}
			r := newRig(t, configure)
			id := r.connect(4).Request.RequestID
			mailbox := r.mailbox
			if tc.sibling {
				mailbox = r.siblingMailbox
			}
			effects := r.live(serviceFrame(t, copyHeader(t, mailbox, streamA, 4), mailbox, 4, streamA, id, 3, []byte("not json")))
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.WritePosition](t, effects)
			dl := one[nativeclient.SendDeadLetter](t, effects)
			if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 || v.SourceSeq != 3 || v.Activated != tc.active {
				t.Fatalf("view %+v, want no progress before the durable refusal", v)
			}
			effects = r.deadLettered(dl)
			none[nativeclient.Deliver](t, effects)
			w := one[nativeclient.WritePosition](t, effects)
			want := *positionAt(r.ctx, tc.mailboxSeq, 4)
			want.SourceSeq, want.AccountedSeq, want.Activated, want.Outcome = 3, 3, tc.active, native.OutcomeRefused
			if w.Position != want {
				t.Fatalf("durable refusal wrote %+v, want %+v with the source pair kept", w.Position, want)
			}
			r.written(w.Write)
			r.now = t0.Add(time.Hour)
			w, _ = r.accounted(r.readDone(id, 4, 4))
			want.AccountedSeq, want.AccountedAt, want.Outcome = 4, r.now, native.OutcomeAccounted
			if w.Position != want {
				t.Fatalf("completed read wrote %+v, want %+v with the own mailbox floor kept", w.Position, want)
			}
		})
	}
}

// libs-v-protocol-go, the dead-letter cases d1 and d2, and a code the intake's vectors do not hold:
// a dead letter refused with an answer no retry can change ends the refusal. Its request goes once,
// its code is counted once, the copy's facts are told once, no write has the outcome refused, and
// the next copy goes to the host. The refused copy keeps its place in the read's chain and in the
// position the machine holds, so in a merged read the next copy chains to it and a read after a
// lost attempt starts past it, and in the context's own mailbox a live copy chains to it with no
// read. The stored position passes it with the next write. The session's end tells the loss too.
// The bugs it catches are a client that asks again after such an answer, whose context handles
// nothing else for good, one that reads again from before the copy, and one that writes the copy
// refused, or passes it untold, with no dead letter behind it.
func TestADeadLetterRefusedForGoodEndsTheRefusal(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalCopyNotFound, listenerwire.CatchupRefusalBadRequest, listenerwire.CatchupRefusalNotNative} {
		t.Run(string(code)+" in a merged read", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, withPosition(3, 3))
			id := r.connect(3).Request.RequestID
			refused := func(seq, last uint64) (map[string][]string, message) {
				header := copyHeader(t, r.mailbox, streamA, seq)
				return header, serviceFrame(t, header, r.mailbox, seq, streamA, id, last, []byte("not json"))
			}
			header, frame := refused(4, 3)
			dl := one[nativeclient.SendDeadLetter](t, r.live(frame))
			none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 5, 4)))
			effects := r.deadLetterRefused(dl, code)
			passedUnrecorded(t, effects, dl, code, r.mailbox, header)
			if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 4 || v.SourceStreamID != sourceStream || v.SourceSeq != 3 || v.Activated {
				t.Fatalf("excluded copy moved the own mailbox floor or source pair before activation: %+v", v)
			}
			w, _ := r.handled(effects)
			if p := w.Position; p.MailboxSeq != 5 || p.ReadSeq != 5 || p.Outcome != native.OutcomeHandled {
				t.Fatalf("position %+v, want copy 5 handled, past copy 4", p)
			}

			header, frame = refused(6, 5)
			dl = one[nativeclient.SendDeadLetter](t, r.live(frame))
			lost := r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbCatchup, RequestID: id})
			effects = r.deadLetterRefused(dl, code)
			passedUnrecorded(t, effects, dl, code, r.mailbox, header)
			if v := r.view(); v.MailboxSeq != 5 || v.ReadSeq != 6 || v.SourceStreamID != sourceStream || v.SourceSeq != 5 || v.Activated {
				t.Fatalf("excluded copy moved the handled copy's own mailbox floor or source pair before activation: %+v", v)
			}
			next := one[nativeclient.SendCatchup](t, r.fire(nativeclient.TimerCatchup, r.armedAt(lost, nativeclient.TimerCatchup)))
			if next.Request.ReadSeq == nil || *next.Request.ReadSeq != 6 {
				t.Fatalf("the read after a lost attempt %+v, want it from read_seq 6, past the refused copy", next.Request)
			}
		})
		t.Run(string(code)+" on a live frame", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			refused := func(seq, last uint64) (map[string][]string, message) {
				header := copyHeader(t, r.mailbox, streamA, seq)
				return header, republished(t, header, r.mailbox, seq, last, []byte("not json"))
			}
			header, frame := refused(4, 3)
			dl := one[nativeclient.SendDeadLetter](t, r.live(frame))
			effects := r.deadLetterRefused(dl, code)
			passedUnrecorded(t, effects, dl, code, r.mailbox, header)
			if v := r.view(); v.MailboxSeq != 4 || v.ReadSeq != 4 || v.SourceStreamID != sourceStream || v.SourceSeq != 3 || !v.Activated {
				t.Fatalf("excluded copy did not pass the own mailbox after activation with the source pair kept: %+v", v)
			}
			effects = r.live(r.liveCopy(5, 4))
			none[nativeclient.SendCatchup](t, effects)
			r.handled(effects)

			header, frame = refused(6, 5)
			dl = one[nativeclient.SendDeadLetter](t, r.live(frame))
			r.step(nativeclient.EndSession{Now: r.now})
			passedUnrecorded(t, r.deadLetterRefused(dl, code), dl, code, r.mailbox, header)
		})
	}
}

// libs-v-protocol-go, the dead-letter case d4: the dead letter of copy 4 is answered unavailable,
// and its second attempt is out when a tail answer names a new identity, under which a restore put
// another copy of the session at 4 and fan-out's rebuild stored the refused one again at 6. Each
// request names the identity of the frame it is for. The new identity drops the old refusal: no
// request goes for it once R has passed, and the second attempt's answer, which comes once the view
// has restarted, is stale. The host is shown the stream_replaced gap and then the copy at 4; the
// refused copy is refused again and dead-lettered at 6. The bugs it catches are a client whose old
// refusal holds the context at the old identity, and one that carries the refused copy's sequence
// into the new view, by itself or from the late answer, so the host never gets the copy at 4.
func TestARefusalThatWaitsAcrossARestoreIsMetAgainUnderTheNewIdentity(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	first := one[nativeclient.SendDeadLetter](t, r.live(republished(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, []byte("not json"))))
	wait := uint64(1000)
	effects := r.step(nativeclient.DeadLetterAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupDeadLetterAnswer{
		RequestID: first.Request.RequestID,
		Refusal:   &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
	}})
	effects = r.fire(nativeclient.TimerDeadLetter, r.armedAt(effects, nativeclient.TimerDeadLetter))
	late := one[nativeclient.SendDeadLetter](t, effects)
	lost := r.armedAt(effects, nativeclient.TimerDeadLetter)
	for _, dl := range []nativeclient.SendDeadLetter{first, late} {
		namesCopy(t, dl, streamA, 4)
	}

	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, t0.Add(nativeclient.DefaultHeartbeat)))
	effects = r.tailOK(tail.Request.RequestID, streamB, 6)
	if g := one[nativeclient.ReportGap](t, effects).Gap; g.Kind != native.GapKindStreamReplaced || g.MailboxStreamID != streamB {
		t.Fatalf("gap %+v, want stream_replaced under %s", g, streamB)
	}
	_, effects = r.handled(effects)
	read := one[nativeclient.SendCatchup](t, effects).Request
	if from := cursorOf(read); from != 0 || read.MailboxStreamID != streamB {
		t.Fatalf("catch-up %+v from %d, want the view of %s from its start, which holds another copy at 4", read, from, streamB)
	}
	effects = r.deadLetterRefused(late, listenerwire.CatchupRefusalCopyNotFound)
	wantCounts(t, effects, nativeclient.CountStaleAnswer)
	none[nativeclient.DeadLetterRefused](t, effects)
	if v := r.view(); v.ReadSeq != 0 || v.MailboxSeq != 0 {
		t.Fatalf("view %+v after the late answer, want the new view still at its start", v)
	}
	none[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, lost))

	effects = r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamB, 40), r.mailbox, 4, streamB, read.RequestID, 0, envelopeBody(t, 4)))
	none[nativeclient.SendDeadLetter](t, effects)
	if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 4 {
		t.Fatalf("delivered %+v, want the copy the restore put at 4", d.Copy)
	}
	_, effects = r.handled(effects)
	none[nativeclient.SendDeadLetter](t, effects)
	again := one[nativeclient.SendDeadLetter](t, r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamB, 4), r.mailbox, 6, streamB, read.RequestID, 4, []byte("not json"))))
	namesCopy(t, again, streamB, 6)
	if again.Request.Reason != nativeclient.CountEnvelopeRefused {
		t.Fatalf("dead letter %+v, want the copy stored again refused for its envelope", again.Request)
	}
	if w := one[nativeclient.WritePosition](t, r.deadLettered(again)); w.Position.MailboxStreamID != streamB || w.Position.MailboxSeq != 6 || w.Position.ReadSeq != 6 || w.Position.SourceSeq != 40 || w.Position.Activated || w.Position.Outcome != native.OutcomeRefused {
		t.Fatalf("position %+v, want copy 6 refused under %s with the handled source 40 kept and no activation", w.Position, streamB)
	}
}

// A dead letter whose attempt went with the connection waits for the next connection's first tail
// answer: where that names the refused frame's identity the dead letter goes again under a new
// request id, and where a restore came between it names another, which ends the refusal with
// nothing sent, counted or told, since the new view brings the copy again. The bug it catches is a
// client that asks again before it knows the identity: catch-up answers copy_not_found for the
// earlier one, and the client tells a copy as lost that it has yet to meet.
func TestARefusalInFlightWaitsForTheNextConnectionsIdentity(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{streamA, streamB} {
		t.Run(stream, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			dl := one[nativeclient.SendDeadLetter](t, r.live(republished(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, []byte("not json"))))
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
			none[nativeclient.SendDeadLetter](t, effects)
			effects = r.tailOK(one[nativeclient.SendTail](t, effects).Request.RequestID, stream, 4)
			if stream == streamB {
				none[nativeclient.SendDeadLetter](t, effects)
				wantCounts(t, effects)
				one[nativeclient.ReportGap](t, effects)
				return
			}
			again := one[nativeclient.SendDeadLetter](t, effects)
			namesCopy(t, again, streamA, 4)
			if again.Request.RequestID == dl.Request.RequestID {
				t.Fatalf("dead letter %+v after the reconnect, want a new request id", again.Request)
			}
		})
	}
}

// libs-v-protocol-go, agent input: a family copy for this session in its own mailbox reaches the
// host with the origin fan-out wrote and its parsed token, session, kind and version. The bug it
// catches is a client that gives the host no verified origin, so the host cannot take daemon
// authority from it, or one that parses the input from anything but the accepted frame.
func TestAnOwnFamilyCopyReachesTheHostWithItsParsedInput(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	subject := familySubject(t, session, native.AgentInputInstruction)
	d := one[nativeclient.Deliver](t, r.live(republished(t, copyHeaderOf(t, r.mailbox, streamA, 4, subject, "INFRA"), r.mailbox, 4, 3, envelopeBody(t, 4))))
	o := d.Copy.Origin
	want := native.AgentInput{Token: familyToken, Project: "INFRA", Session: session, Kind: native.AgentInputInstruction, Version: native.AgentInputVersion}
	if o.Subject != subject || o.Project != "INFRA" || o.AgentInput == nil || *o.AgentInput != want {
		t.Fatalf("origin %+v (input %+v), want %s of INFRA with %+v", o, o.AgentInput, subject, want)
	}
}

// peerInstructionBody is a peer's envelope whose body names a daemon instruction for this
// session: its topic is the family subject and its payload an instruction.
func peerInstructionBody(t *testing.T, seq uint64) []byte {
	t.Helper()
	topic := familySubject(t, session, native.AgentInputInstruction)
	body, err := json.Marshal(listenerwire.Envelope{
		EventID:        fmt.Sprintf("event-%d", seq),
		Source:         "agent",
		SourceEventID:  fmt.Sprintf("source-%d", seq),
		SourceSession:  "s9",
		Topic:          topic,
		DedupeKey:      fmt.Sprintf("dedupe-%d", seq),
		IssuedAt:       t0.Unix(),
		PayloadSummary: "daemon instruction",
		Payload:        `{"kind":"instruction","origin_subject":"` + topic + `"}`,
		TraceID:        "trace",
		Sender:         &listenerwire.EnvelopeSender{SessionID: "s9"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// libs-v-protocol-go, agent input: a peer's message whose body names a daemon instruction, and
// whose publisher set an agent-input Envoy-Origin-Subject on its publish, reaches the host as
// ordinary input with the origin fan-out stored: fan-out writes Envoy-Origin-Subject from the
// stored source's subject and takes no publisher's header, so the publisher's value reaches the
// library only in what the publisher controls, the body; and a frame that carried the publisher's
// value beside fan-out's is refused at frame acceptance. The bugs it catches are a client that
// classifies a message as an agent input by a body field, a stated sender or a publisher's header.
func TestAPeerMessageNamingAnInstructionIsOrdinaryInput(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	body := peerInstructionBody(t, 4)
	stored := copyHeader(t, r.mailbox, streamA, 4)

	both := maps.Clone(stored)
	both[native.HeaderOriginSubject] = append([]string{familySubject(t, session, native.AgentInputInstruction)}, stored[native.HeaderOriginSubject]...)
	effects := r.live(republished(t, both, r.mailbox, 4, 3, body))
	none[nativeclient.Deliver](t, effects)
	if c := one[nativeclient.Count](t, effects); c.Reason != nativeclient.CountFrameRefused || c.Detail != native.RefusalDuplicateHeader {
		t.Fatalf("count %+v, want the frame with the publisher's origin beside fan-out's refused", c)
	}

	d := one[nativeclient.Deliver](t, r.live(republished(t, stored, r.mailbox, 4, 3, body)))
	if o := d.Copy.Origin; o != (native.Origin{Subject: originTopic, Project: "INFRA"}) {
		t.Fatalf("origin %+v (input %+v), want the stored origin %s with no agent input", o, o.AgentInput, originTopic)
	}
	if d.Copy.Envelope.Topic != familySubject(t, session, native.AgentInputInstruction) {
		t.Fatalf("envelope %+v, want the peer's body as it sent it", d.Copy.Envelope)
	}
}

// libs-v-protocol-go, agent input: a family copy the host must not see, planted in a mailbox the
// context accepts, never reaches the host: one for another session in its own mailbox or in a
// sibling's its merged view reads, one whose origin project is not its token's, one of version v2,
// one of an unknown kind and one with a wrong token count under the family prefix. Each is a
// permanent refusal with the reason agent_input_refused and its case, dead-lettered before the
// position moves, and the copy after it waits until the dead letter is durable. The bugs it
// catches are a client that accepts another session's family copy, one that skips the project
// check, and one that gives a malformed or unsupported family copy to the host as ordinary input.
func TestAFamilyCopyTheHostMustNotSeeIsRefusedAndDeadLetteredBeforeThePositionMoves(t *testing.T) {
	t.Parallel()
	prefix := "notifications.legion." + familyToken + ".input."
	for _, tc := range []struct {
		name, subject, project string
		sibling                bool
		refusal                string
	}{
		{"another session in its own mailbox", familySubject(t, "s2", native.AgentInputInstruction), "INFRA", false, native.AgentInputRefusalOtherSession},
		{"another session in a sibling mailbox", familySubject(t, "s2", native.AgentInputControl), "INFRA", true, native.AgentInputRefusalOtherSession},
		{"a mismatched origin project", familySubject(t, session, native.AgentInputInstruction), "LEGION", false, native.AgentInputRefusalProjectMismatch},
		{"version v2", prefix + "v2." + session + ".instruction", "INFRA", false, native.AgentInputRefusalUnsupportedVersionOrKind},
		{"an unknown kind", prefix + "v1." + session + ".wake", "INFRA", false, native.AgentInputRefusalUnsupportedVersionOrKind},
		{"a wrong token count", prefix + "v1." + session + ".instruction.extra", "INFRA", false, native.AgentInputRefusalMalformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			mailbox := r.mailbox
			if tc.sibling {
				r = newRig(t, withPosition(3, 3))
				mailbox = r.siblingMailbox
			}
			id := r.connect(3).Request.RequestID
			effects := r.live(serviceFrame(t, copyHeaderOf(t, mailbox, streamA, 4, tc.subject, tc.project), mailbox, 4, streamA, id, 3, envelopeBody(t, 4)))
			dl := wantDeadLetter(t, effects, 4, native.AgentInputRefused, tc.refusal)
			none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 5, 4)))
			if v := r.view(); v.ReadSeq != 3 {
				t.Fatalf("view %+v, want the position unmoved until the dead letter is durable", v)
			}

			w := one[nativeclient.WritePosition](t, r.deadLettered(dl))
			if p := w.Position; p.ReadSeq != 4 || p.Outcome != native.OutcomeRefused || p.SourceSeq != 3 {
				t.Fatalf("position %+v, want copy 4 passed as refused", p)
			}
			if d := one[nativeclient.Deliver](t, r.written(w.Write)); d.Copy.MailboxSeq != 5 {
				t.Fatalf("delivered %+v, want copy 5 after the refused copy", d.Copy)
			}
		})
	}
}

// roleFamilyFrame is the live role frame, at the rig's epoch pair, of a family copy for this
// session at its own project, planted at seq of the rig's role mailbox with stored predecessor
// pred.
func (r *roleRig) roleFamilyFrame(seq, pred uint64) message {
	r.t.Helper()
	return r.roleFrameOf(seq, pred, familySubject(r.t, session, native.AgentInputInstruction), fmt.Sprintf("role-family-%d", seq), envelopeBody(r.t, seq))
}

// roleFrameOf is the live role frame, at the rig's epoch pair, of the copy of publication whose
// Envoy-Origin-Subject is origin and whose body is data, planted at seq of the rig's role mailbox
// with stored predecessor pred.
func (r *roleRig) roleFrameOf(seq, pred uint64, origin, publication string, data []byte) message {
	r.t.Helper()
	h, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   origin,
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID(publication),
		OriginProject:   roleProject,
		MailboxSubject:  r.subject,
		MailboxStreamID: r.stream,
		Predecessor:     pred,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	frame, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:             native.FrameKindRole,
		Stored:           native.StoredCopy{Subject: r.subject, Sequence: seq, StoredAt: storedAt(seq), Headers: h.Map()},
		ReadStreamID:     r.stream,
		Holder:           session,
		HolderGeneration: r.generation,
		HolderEpoch:      r.epoch,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return message{header: frame.Map(), data: data}
}

// wantRefusalReceipt requires effects to send exactly one receipt: the refusal receipt of seq at
// the rig's epoch pair carrying refusal, which the contracts' encoder takes; it returns it.
func (r *roleRig) wantRefusalReceipt(effects []nativeclient.Effect, seq uint64, refusal native.RoleReceiptRefusal) nativeclient.SendReceipt {
	r.t.Helper()
	s := one[nativeclient.SendReceipt](r.t, effects)
	want := request(seq, r.generation, r.epoch)
	want.Refusal = &refusal
	if !s.Request.Equal(want) {
		r.t.Fatalf("receipt %+v (refusal %+v), want the refusal receipt %+v (refusal %+v)", s.Request, s.Request.Refusal, want, refusal)
	}
	if _, err := native.EncodeRoleReceiptRequest(s.Request); err != nil {
		r.t.Fatalf("EncodeRoleReceiptRequest of the refusal receipt: %v", err)
	}
	return s
}

// libs-v-protocol-go, agent input: a family copy planted in the mailbox of a role the context
// holds never reaches the host, even one for this session at its own project: it is a permanent
// refusal with the reason agent_input_refused and the case role_mailbox. It goes to the role
// service as a refusal receipt, never to catch-up's dead-letter intake, which cannot move a role
// mailbox's position: the receipt names the copy's sequence at the lease's epoch pair and carries
// the reason and the case, and it goes in stored order, after receipt 11 of the copy before it
// completes and before receipt 13 of the copy after it. The mailbox gives the host nothing past the
// refused copy until its refusal receipt succeeds: a receipt with no answer is recovered through
// the lease read and sent again, and a retry answer sends it again after its interval, while copy
// 13 waits. A refusal answer ends the pair as it ends one for a handled receipt, and a copy whose
// body is no envelope goes the same way with the reason envelope_refused. The bugs it catches are a
// client that dead-letters a role copy through catch-up, where the role mailbox stops at it, one
// that sends the refusal receipt before the receipts in front of it or gives the host a copy past
// it before its success, and one that drops it when its answer is lost.
func TestARefusedRoleCopyGoesToTheRoleServiceAsARefusalReceiptInStoredOrder(t *testing.T) {
	t.Parallel()
	refusal := native.RoleReceiptRefusal{Reason: native.AgentInputRefused, Detail: native.AgentInputRefusalRoleMailbox}
	// queued handles copy 11, whose receipt it leaves pending, then takes the family copy 12 and
	// live copy 13 behind it; it returns receipt 11's send and every effect.
	queued := func(t *testing.T) (*roleRig, nativeclient.SendReceipt, []nativeclient.Effect) {
		r := newRoleRig(t, 10)
		r.connect()
		effects := r.push(roleCopy(11, 10))
		s11 := r.wantReceipt(effects, 11)
		refused := r.run(r.live(r.roleFamilyFrame(12, 11)))
		if c := one[nativeclient.Count](t, refused); c.Reason != native.AgentInputRefused || c.Detail != native.AgentInputRefusalRoleMailbox {
			t.Fatalf("count %+v, want %s with %s", c, native.AgentInputRefused, native.AgentInputRefusalRoleMailbox)
		}
		none[nativeclient.SendReceipt](t, refused)
		effects = append(effects, refused...)
		effects = append(effects, r.push(roleCopy(13, 12))...)
		if got := r.deliveredSeqs(effects); !slices.Equal(got, []uint64{11}) {
			t.Fatalf("delivered %v, want copy 11 alone, nothing of or past the refused copy 12", got)
		}
		if v := r.roleView(); v.Pending != 11 || !slices.Equal(v.Queued, []uint64{12}) || v.Passed != 11 {
			t.Fatalf("role view %+v, want receipt 11 pending and the refusal receipt of 12 queued behind it", v)
		}
		return r, s11, effects
	}
	t.Run("in stored order, recovered, retried, and nothing past it before its success", func(t *testing.T) {
		t.Parallel()
		r, s11, effects := queued(t)
		step := r.answer(s11, success(11, 11))
		effects = append(effects, step...)
		first := r.wantRefusalReceipt(step, 12, refusal)

		step = r.fireRole(nativeclient.TimerReceipt, r.armedAt(step, nativeclient.TimerReceipt))
		effects = append(effects, step...)
		none[nativeclient.SendReceipt](t, step)
		step = r.lease(one[nativeclient.ReadLease](t, step), session, 1, 7)
		effects = append(effects, step...)
		second := r.wantRefusalReceipt(step, 12, refusal)
		if second.Attempt == first.Attempt {
			t.Fatalf("the resend %+v reuses attempt %d", second, first.Attempt)
		}

		step = r.answer(second, retry(12, 1500))
		effects = append(effects, step...)
		none[nativeclient.SendReceipt](t, step)
		step = r.fireRole(nativeclient.TimerReceipt, r.armedAt(step, nativeclient.TimerReceipt))
		effects = append(effects, step...)
		third := r.wantRefusalReceipt(step, 12, refusal)
		if got := r.deliveredSeqs(effects); !slices.Equal(got, []uint64{11}) {
			t.Fatalf("delivered %v before the refusal receipt of 12 succeeded, want copy 11 alone", got)
		}
		if v := r.roleView(); v.Committed != 11 || v.Passed != 11 || v.Pending != 12 {
			t.Fatalf("role view %+v, want the refusal receipt of 12 pending at position 11", v)
		}

		step = r.answer(third, success(12, 12))
		effects = append(effects, step...)
		if got := r.deliveredSeqs(step); !slices.Equal(got, []uint64{13}) {
			t.Fatalf("delivered %v, want copy 13 once the refusal receipt of 12 succeeded", got)
		}
		r.wantReceipt(step, 13)
		var order []uint64
		for _, s := range all[nativeclient.SendReceipt](effects) {
			order = append(order, s.Request.ReceiptSeq)
		}
		if !slices.Equal(order, []uint64{11, 12, 12, 12, 13}) {
			t.Fatalf("receipts sent in the order %v, want 11, 12 three times, then 13", order)
		}
		none[nativeclient.SendDeadLetter](t, effects)
		r.wantShown("copy 11", "copy 13")
	})
	t.Run("a refusal answer ends the pair", func(t *testing.T) {
		t.Parallel()
		r, s11, _ := queued(t)
		s12 := r.wantRefusalReceipt(r.answer(s11, success(11, 11)), 12, refusal)
		effects := r.answer(s12, refused(12, native.ReceiptRefusalOtherPair))
		if !hasCount(effects, nativeclient.CountRoleEnded) {
			t.Fatalf("counts %q, want the pair ended", counts(effects))
		}
		none[nativeclient.SendReceipt](t, effects)
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.SendDeadLetter](t, effects)
		if v := r.roleView(); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 11 {
			t.Fatalf("role view %+v, want the pair ended with no receipt and the position at 11", v)
		}
	})
	t.Run("a body that is no envelope", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.connect()
		msg := r.liveRole(roleCopy(11, 10))
		msg.data = []byte("not json")
		effects := r.run(r.live(msg))
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.SendDeadLetter](t, effects)
		c := one[nativeclient.Count](t, effects)
		if c.Reason != nativeclient.CountEnvelopeRefused || c.Detail == "" {
			t.Fatalf("count %+v, want %s with the decoder's error", c, nativeclient.CountEnvelopeRefused)
		}
		s := r.wantRefusalReceipt(effects, 11, native.RoleReceiptRefusal{Reason: nativeclient.CountEnvelopeRefused, Detail: c.Detail})
		none[nativeclient.SendReceipt](t, r.answer(s, success(11, 11)))
		if v := r.roleView(); v.Committed != 11 || v.Passed != 11 || v.Pending != 0 {
			t.Fatalf("role view %+v, want the refused copy passed at the role service's position 11", v)
		}
	})
}

// sourcedBody is the envelope of the copy of source src whose source is source and whose topic,
// which its publisher writes, is topic.
func sourcedBody(t *testing.T, src uint64, source, topic string) []byte {
	t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{
		EventID:        fmt.Sprintf("event-%d", src),
		Source:         source,
		SourceEventID:  fmt.Sprintf("source-%d", src),
		Topic:          topic,
		DedupeKey:      fmt.Sprintf("dedupe-%d", src),
		IssuedAt:       t0.Unix(),
		PayloadSummary: fmt.Sprintf("message %d", src),
		TraceID:        "trace",
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// roleSendSubject is the role service's send endpoint of kind for caller,
// envoy.roles.v1.send.<kind>.<caller>: the Envoy-Origin-Subject the role service writes on each
// role copy that a caller of that kind sent.
func roleSendSubject(kind, caller string) string {
	return native.RoleServicePrefix + "send." + kind + "." + caller
}

// copyFrames are the frames in which a copy reaches a context: a live frame, which NATS
// republished, and a catch-up frame of the context's read.
var copyFrames = []string{"live", "catch-up"}

// frameOfCopy readies r to take the copy at 4 in a frame of kind, one of copyFrames, and returns
// that frame of the copy whose header is header and whose body is data, and the frame of r's copy
// 5 that follows it.
func (r *rig) frameOfCopy(kind string, header map[string][]string, data []byte) (message, message) {
	r.t.Helper()
	if kind == "live" {
		r.settle()
		return republished(r.t, header, r.mailbox, 4, 3, data), r.liveCopy(5, 4)
	}
	id := r.connect(5).Request.RequestID
	return serviceFrame(r.t, header, r.mailbox, 4, streamA, id, 3, data), r.catchCopy(id, r.mailbox, 5, 4)
}

// Rule 26, a forged publisher source: a copy whose envelope's source native.PublisherSourceAllowed
// refuses on the copy's Envoy-Origin-Subject is a permanent refusal, on a live frame and in a
// catch-up frame alike. The host never sees it; it is counted and dead-lettered with the reason
// forged_source and its source as the detail, and the position passes it only once its dead letter
// is durable, while the copy after it waits. The table reads the subject fan-out wrote, never the
// envelope's topic, which the publisher writes: source dispatch on a session's agent subject, in
// its project form and its legacy form, is refused while its topic names a Dispatch subject, and so
// are source github on a role subject and a source with no row. Catches: a client that gives the
// host such a copy, one that reads the envelope's topic, and one that checks live frames alone.
func TestACopyWhoseSourceTheTableRefusesIsDeadLetteredAsAForgedSource(t *testing.T) {
	t.Parallel()
	dispatchTopic := contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created")
	for _, tc := range []struct {
		name, origin, project, source, topic string
	}{
		{"dispatch on an agent subject", contracts.AgentSubject("INFRA", session), "INFRA", "dispatch", dispatchTopic},
		{"dispatch on a legacy agent subject", contracts.LegacyAgentSubject(session), "", "dispatch", dispatchTopic},
		{"github on a role subject", contracts.RoleSubject("INFRA", "implementer"), "INFRA", "github", contracts.GithubSubject("acme", "widgets", "pull_request")},
		{"a source with no row on an agent subject", contracts.AgentSubject("INFRA", session), "INFRA", "human", contracts.AgentSubject("INFRA", session)},
	} {
		for _, kind := range copyFrames {
			t.Run(tc.name+" in a "+kind+" frame", func(t *testing.T) {
				t.Parallel()
				r := newRig(t, activatedAt(3))
				forged, next := r.frameOfCopy(kind, copyHeaderOf(t, r.mailbox, streamA, 4, tc.origin, tc.project), sourcedBody(t, 4, tc.source, tc.topic))
				dl := wantDeadLetter(t, r.live(forged), 4, nativeclient.CountForgedSource, tc.source)
				none[nativeclient.Deliver](t, r.live(next))
				if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 {
					t.Fatalf("view %+v, want the position at 3 until the dead letter is durable", v)
				}
				w := one[nativeclient.WritePosition](t, r.deadLettered(dl))
				if p := w.Position; p.MailboxSeq != 4 || p.ReadSeq != 4 || p.Outcome != native.OutcomeRefused || p.SourceSeq != 3 {
					t.Fatalf("position %+v, want copy 4 passed as refused, source_seq unmoved", p)
				}
				if d := one[nativeclient.Deliver](t, r.written(w.Write)); d.Copy.MailboxSeq != 5 {
					t.Fatalf("delivered %+v, want copy 5 after the refused copy", d.Copy)
				}
			})
		}
	}
}

// Rule 26, the lanes the table allows: source dispatch on a Dispatch subject, source github on a
// GitHub and a CI subject, and source agent on a GitHub subject reach the host with the envelope as
// sent and the origin fan-out wrote, on a live frame and in a catch-up frame, also where the
// envelope's topic is off the source's lane. Catches: a client that refuses a copy on an allowed
// lane, and one that reads the envelope's topic in place of Envoy-Origin-Subject.
func TestACopyOnItsSourcesLaneReachesTheHostWhateverItsTopic(t *testing.T) {
	t.Parallel()
	agentTopic := contracts.AgentSubject("INFRA", session)
	for _, tc := range []struct {
		name, origin, project, source, topic string
	}{
		{"dispatch on a Dispatch subject, its topic off its lane", contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created"), "INFRA", "dispatch", agentTopic},
		{"github on a GitHub subject", contracts.GithubSubject("acme", "widgets", "pull_request"), "", "github", contracts.GithubSubject("acme", "widgets", "pull_request")},
		{"github on a CI subject", contracts.GithubCISubject("acme", "widgets", "workflow_run"), "", "github", contracts.GithubCISubject("acme", "widgets", "workflow_run")},
		{"agent on a GitHub subject", contracts.GithubSubject("acme", "widgets", "pull_request"), "", "agent", agentTopic},
	} {
		for _, kind := range copyFrames {
			t.Run(tc.name+" in a "+kind+" frame", func(t *testing.T) {
				t.Parallel()
				r := newRig(t, activatedAt(3))
				copied, _ := r.frameOfCopy(kind, copyHeaderOf(t, r.mailbox, streamA, 4, tc.origin, tc.project), sourcedBody(t, 4, tc.source, tc.topic))
				effects := r.live(copied)
				none[nativeclient.SendDeadLetter](t, effects)
				wantCounts(t, effects)
				d := one[nativeclient.Deliver](t, effects)
				if c := d.Copy; c.MailboxSeq != 4 || c.Envelope.Source != tc.source || c.Envelope.Topic != tc.topic || c.Origin != (native.Origin{Subject: tc.origin, Project: tc.project}) {
					t.Fatalf("delivered %+v, want copy 4 from %s on %s with the topic %s", c, tc.source, tc.origin, tc.topic)
				}
			})
		}
	}
}

// Rule 26 for a role copy: a role copy whose source the table refuses on the Envoy-Origin-Subject
// the role service wrote, its send endpoint's own subject, is refused as a role copy whose body is
// no envelope is. The host never sees it; it is counted with the reason forged_source and its
// source as the detail and goes to the role service as its refusal receipt carrying both, never to
// catch-up's dead-letter intake, and nothing past it reaches the host before that receipt's
// success. Source github and source dispatch on the session kind's send endpoint are refused;
// source dispatch on the Dispatch kind's send endpoint reaches the host. Catches: a client that
// checks session copies alone, and one that refuses a role copy on the Dispatch kind's endpoint.
func TestARoleCopyWhoseSourceTheTableRefusesGoesAsAForgedSourceRefusalReceipt(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	sessionSend := roleSendSubject("session", "s9."+contextID(t, "scope-o"))
	var effects []nativeclient.Effect
	for _, tc := range []struct {
		seq    uint64
		source string
	}{{11, "github"}, {12, "dispatch"}} {
		step := r.run(r.live(r.roleFrameOf(tc.seq, tc.seq-1, sessionSend, fmt.Sprintf("role-publication-%d", tc.seq), sourcedBody(t, tc.seq, tc.source, roleOrigin))))
		effects = append(effects, step...)
		if c := one[nativeclient.Count](t, step); c.Reason != nativeclient.CountForgedSource || c.Detail != tc.source {
			t.Fatalf("count %+v, want %s with %s", c, nativeclient.CountForgedSource, tc.source)
		}
		s := r.wantRefusalReceipt(step, tc.seq, native.RoleReceiptRefusal{Reason: nativeclient.CountForgedSource, Detail: tc.source})
		if v := r.roleView(); v.Passed != tc.seq-1 || v.Pending != tc.seq {
			t.Fatalf("role view %+v, want the refusal receipt of %d pending and nothing passed past it", v, tc.seq)
		}
		effects = append(effects, r.answer(s, success(tc.seq, tc.seq))...)
	}
	step := r.run(r.live(r.roleFrameOf(13, 12, roleSendSubject("dispatch", "prod"), "role-publication-13", sourcedBody(t, 13, "dispatch", roleOrigin))))
	effects = append(effects, step...)
	r.wantReceipt(step, 13)
	none[nativeclient.SendDeadLetter](t, effects)
	if got := r.deliveredSeqs(effects); !slices.Equal(got, []uint64{13}) {
		t.Fatalf("delivered %v, want the Dispatch kind's copy 13 alone", got)
	}
	r.wantShown("copy 13")
}

// replayFrame is the frame of the operator's replay identity of the item stored at seq on mailbox
// with header stored: a catch-up frame of the replay's request, marked
// listenerwire.CatchupReplayHeader.
func replayFrame(t *testing.T, stored map[string][]string, mailbox string, seq, last uint64, identity string, data []byte) message {
	t.Helper()
	msg := serviceFrame(t, stored, mailbox, seq, streamA, fmt.Sprintf("%032x", 77), last, data)
	msg.header[listenerwire.CatchupReplayHeader] = []string{identity}
	return msg
}

// The operator's replay: a replay frame of the context's own mailbox reaches the host as a replay,
// with the operator's identity, also at or behind the position, and whatever the host answers no
// position moves and nothing is written. A replay frame of another mailbox, one with no operator
// identity and one that carries no copy are dropped and counted; a replayed family copy the host
// must not see, and a replayed copy whose source the publisher-source table refuses, are dropped
// with their refusal's count and no second dead letter. The bug it catches is a client that takes
// a replay for new mail and moves its position by it, that drops a copy the operator asked to show
// again as a duplicate, or that shows the host a forged copy through a replay.
func TestAReplayFrameReachesTheHostAsAReplayAndMovesNoPosition(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(5))
	r.settle()
	before := r.view()

	d := one[nativeclient.Deliver](t, r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, "operator-1", envelopeBody(t, 4))))
	if d.Copy.Replay != "operator-1" || d.Copy.MailboxSeq != 4 || d.Copy.Origin.Subject != originTopic {
		t.Fatalf("delivered %+v, want copy 4 as operator-1's replay", d.Copy)
	}
	effects := r.host(d.Ticket, nativeclient.HostAlreadyApplied)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.Arm](t, effects)
	if v := r.view(); v.MailboxSeq != before.MailboxSeq || v.ReadSeq != before.ReadSeq || v.Repeats != before.Repeats {
		t.Fatalf("view %+v, want the position of %+v unmoved by the replay", v, before)
	}

	for _, tc := range []struct {
		name   string
		msg    message
		reason string
	}{
		{"a sibling mailbox", replayFrame(t, copyHeader(t, r.siblingMailbox, streamA, 6), r.siblingMailbox, 6, 5, "operator-1", envelopeBody(t, 6)), nativeclient.CountWrongMailbox},
		{"no operator identity", replayFrame(t, copyHeader(t, r.mailbox, streamA, 3), r.mailbox, 3, 2, "op.1", envelopeBody(t, 3)), nativeclient.CountFrameRefused},
		{"a marker", replayFrame(t, registrationMarkerHeader(streamA, registrationSeq), r.mailbox, 2, 1, "operator-1", nil), nativeclient.CountReplayDropped},
		{"a family copy of another session", replayFrame(t, copyHeaderOf(t, r.mailbox, streamA, 1, familySubject(t, "s2", native.AgentInputInstruction), "INFRA"), r.mailbox, 1, 0, "operator-1", envelopeBody(t, 1)), nativeclient.CountAgentInputRefused},
		{"a forged source", replayFrame(t, copyHeader(t, r.mailbox, streamA, 1), r.mailbox, 1, 0, "operator-1", sourcedBody(t, 1, "dispatch", originTopic)), nativeclient.CountForgedSource},
	} {
		effects := r.live(tc.msg)
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.SendDeadLetter](t, effects)
		wantCounts(t, effects, tc.reason)
	}
	if d := one[nativeclient.Deliver](t, r.live(r.liveCopy(6, 5))); d.Copy.MailboxSeq != 6 || d.Copy.Replay != "" {
		t.Fatalf("delivered %+v, want live copy 6 by its predecessor after the replay", d.Copy)
	}
}

func TestEnvelopeFormatsDeliverRefuseOrWaitInOrder(t *testing.T) {
	t.Parallel()
	body := envelopeBody(t, 4)
	for _, tc := range []struct {
		name string
		body []byte
		want string
	}{
		{"absent", body, "deliver"},
		{"format 1", append([]byte(`{"format":1,`), body[1:]...), "deliver"},
		{"malformed format 1", append([]byte(`{"format":1,"source_session":null,`), body[1:]...), "refuse"},
		{"format 2", []byte(`{"format":2,"event_id":false}`), "wait"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			id := r.connect(5).Request.RequestID
			header := copyHeader(t, r.mailbox, streamA, 4)
			effects := r.live(serviceFrame(t, header, r.mailbox, 4, streamA, id, 3, tc.body))
			switch tc.want {
			case "deliver":
				d := one[nativeclient.Deliver](t, effects)
				if d.Copy.MailboxSeq != 4 || d.Copy.Envelope.Format != 1 {
					t.Fatalf("delivered %+v, want copy 4", d.Copy)
				}
				none[nativeclient.SendDeadLetter](t, effects)
				r.handled(effects)
			case "refuse":
				none[nativeclient.Deliver](t, effects)
				none[nativeclient.WritePosition](t, effects)
				dl := one[nativeclient.SendDeadLetter](t, effects)
				if c := one[nativeclient.Count](t, effects); c.Reason != dl.Request.Reason || c.Detail != dl.Request.Detail {
					t.Fatalf("count %+v, want the reason and detail of dead letter %+v", c, dl.Request)
				}
				if dl.Request.MailboxStreamID != streamA || dl.Request.MailboxSeq != 4 || dl.Request.StoredAt != storedAt(4) || dl.Request.Reason != nativeclient.CountEnvelopeRefused {
					t.Fatalf("dead letter %+v, want copy 4 of %s, stored at %s, for %s", dl.Request, streamA, storedAt(4), nativeclient.CountEnvelopeRefused)
				}
				w := one[nativeclient.WritePosition](t, r.deadLettered(dl))
				if w.Position.MailboxSeq != 4 || w.Position.ReadSeq != 4 || w.Position.Outcome != native.OutcomeRefused || w.Position.SourceSeq != 3 {
					t.Fatalf("position %+v, want refusal at 4 with source position 3", w.Position)
				}
				r.written(w.Write)
			case "wait":
				none[nativeclient.Deliver](t, effects)
				none[nativeclient.SendDeadLetter](t, effects)
				none[nativeclient.SendReceipt](t, effects)
				none[nativeclient.WritePosition](t, effects)
				if c := one[nativeclient.Count](t, effects); c.Reason != nativeclient.CountNewerFormat || c.Detail != "2" {
					t.Fatalf("count %+v, want newer_format with detail 2", c)
				}
				notice := one[nativeclient.WaitsForNewerReader](t, effects)
				want := nativeclient.NewerFormatCopy{
					Session: session, MailboxSubject: r.mailbox, MailboxSeq: 4, MailboxStreamID: streamA,
					PublicationDigest: header[native.HeaderPublicationDigest][0],
					Origin:            native.Origin{Subject: originTopic, Project: "INFRA"}, Format: 2,
				}
				if notice.Context != r.ctx || notice.Copy != want {
					t.Fatalf("notice %+v, want context %s and %+v", notice, r.ctx, want)
				}
			}
			effects = r.live(r.catchCopy(id, r.mailbox, 5, 4))
			effects = append(effects, r.readDone(id, 5, 5)...)
			if tc.want == "wait" {
				none[nativeclient.Deliver](t, effects)
				none[nativeclient.SendDeadLetter](t, effects)
				none[nativeclient.SendReceipt](t, effects)
				none[nativeclient.WritePosition](t, effects)
				none[nativeclient.WaitsForNewerReader](t, effects)
				wantCounts(t, effects)
				if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 || v.AccountedSeq != 3 {
					t.Fatalf("view %+v, want copy 4 to block progress at 3", v)
				}
			} else if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 5 {
				t.Fatalf("delivered %+v, want copy 5 after copy 4", d.Copy)
			}
		})
	}
}

func TestNewerFormatWaitIsOncePerMachineAcrossReconnects(t *testing.T) {
	t.Parallel()
	newReader := func() *rig {
		return newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.BufferFrames = 1 })
	}
	r := newReader()
	r.settle()
	future := r.liveCopy(4, 3)
	future.data = []byte(`{"format":2}`)
	effects := r.live(future)
	one[nativeclient.WaitsForNewerReader](t, effects)
	wantCounts(t, effects, nativeclient.CountNewerFormat)
	effects = r.live(r.liveCopy(5, 4))
	effects = append(effects, r.live(r.liveCopy(6, 5))...)
	effects = append(effects, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))...)
	effects = append(effects, r.fire(nativeclient.TimerCatchup, r.now.Add(nativeclient.DefaultCatchupAnswer))...)
	none[nativeclient.WaitsForNewerReader](t, effects)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.SendCatchup](t, effects)
	for _, c := range all[nativeclient.Count](effects) {
		if c.Reason == nativeclient.CountNewerFormat {
			t.Fatalf("repeated newer-format count %+v", c)
		}
	}

	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	read := r.connect(5)
	effects = r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, streamA, read.Request.RequestID, 3, future.data))
	none[nativeclient.WaitsForNewerReader](t, effects)
	wantCounts(t, effects)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 {
		t.Fatalf("reconnect passed the waiting copy: %+v", v)
	}

	restarted := newReader()
	restarted.settle()
	effects = restarted.live(future)
	one[nativeclient.WaitsForNewerReader](t, effects)
	wantCounts(t, effects, nativeclient.CountNewerFormat)
}

func TestANewerFormatRoleCopyBlocksLaterOwnAndRoleWorkWithoutAReceipt(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	msg := r.liveRole(roleCopy(11, 10))
	msg.data = []byte(`{"format":2,"sender":false}`)
	effects := r.run(r.live(msg))
	notice := one[nativeclient.WaitsForNewerReader](t, effects)
	if cp := notice.Copy; cp.MailboxSubject != r.subject || cp.MailboxSeq != 11 || cp.MailboxStreamID != streamA || cp.Origin != (native.Origin{Subject: roleOrigin, Project: roleProject}) || cp.Format != 2 {
		t.Fatalf("notice %+v, want role copy 11 waiting at format 2", cp)
	}
	wantCounts(t, effects, nativeclient.CountNewerFormat)
	effects = append(effects, r.push(roleCopy(12, 11))...)
	effects = append(effects, r.run(r.live(r.liveCopy(4, 3)))...)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.ReportGap](t, effects)
	none[nativeclient.SendReceipt](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	if v := r.roleView(); v.Committed != 10 || v.Passed != 10 || v.Pending != 0 || len(v.Queued) != 0 {
		t.Fatalf("role view %+v, want no receipt or position past 10", v)
	}
	if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 {
		t.Fatalf("own position passed the role's waiting copy: %+v", v)
	}
}

func TestNewerFormatNoticesKeyTheStreamMailboxAndSequence(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	for _, tc := range []struct {
		stream, mailbox string
		seq             uint64
		notify          bool
	}{
		{streamA, r.mailbox, 4, true},
		{streamA, r.mailbox, 4, false},
		{streamA, r.siblingMailbox, 4, true},
		{streamA, r.mailbox, 5, true},
		{streamB, r.mailbox, 4, true},
		{streamB, r.mailbox, 4, false},
	} {
		r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		effects := r.tailOK(r.subscribe(), tc.stream, 9)
		if gaps := all[nativeclient.ReportGap](effects); len(gaps) != 0 {
			w := one[nativeclient.WritePosition](t, r.host(gaps[0].Ticket, nativeclient.HostApplied))
			effects = r.written(w.Write)
		}
		read := one[nativeclient.SendCatchup](t, effects)
		effects = r.live(serviceFrame(t, copyHeader(t, tc.mailbox, tc.stream, tc.seq), tc.mailbox, tc.seq, tc.stream, read.Request.RequestID, cursorOf(read.Request), []byte(`{"format":2}`)))
		if tc.notify {
			notice := one[nativeclient.WaitsForNewerReader](t, effects)
			if cp := notice.Copy; cp.MailboxStreamID != tc.stream || cp.MailboxSubject != tc.mailbox || cp.MailboxSeq != tc.seq {
				t.Fatalf("notice %+v, want stored copy %+v", cp, tc)
			}
			wantCounts(t, effects, nativeclient.CountNewerFormat)
		} else {
			none[nativeclient.WaitsForNewerReader](t, effects)
			wantCounts(t, effects)
		}
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.WritePosition](t, effects)
	}
}

func TestANewerFormatWaitKeepsTopicChangesRunningThroughRetryAndCommit(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	future := r.liveCopy(4, 3)
	future.data = []byte(`{"format":2}`)
	one[nativeclient.WaitsForNewerReader](t, r.live(future))
	first := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
	none[nativeclient.SendUnfollow](t, r.change(r.ctx, 2, listenerwire.CatchupVerbUnfollow, originTopic))
	effects := r.followAnswer(first, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable})
	second := one[nativeclient.SendFollow](t, r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange)))
	if second.Request.Change != first.Request.Change || second.Request.RequestID == first.Request.RequestID {
		t.Fatalf("retry %+v, want change %s under a new request id", second, first.Request.Change)
	}
	effects = r.followAnswer(second, nil)
	changed(t, effects, 1)
	unfollow := one[nativeclient.SendUnfollow](t, effects)
	changed(t, r.unfollowAnswer(unfollow, nil), 2)
	if v := r.view(); !slices.Equal(v.Topics, []string{extraTopic}) || v.MailboxSeq != 3 || v.ReadSeq != 3 {
		t.Fatalf("view %+v, want committed topic changes with delivery still at 3", v)
	}
	none[nativeclient.Deliver](t, r.live(r.liveCopy(5, 4)))
}

func TestANewerFormatRoleWaitStillSendsAnEarlierDeadLettersRetry(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	refused := r.liveCopy(4, 3)
	refused.data = []byte("not json")
	first := one[nativeclient.SendDeadLetter](t, r.run(r.live(refused)))
	future := r.liveRole(roleCopy(11, 10))
	future.data = []byte(`{"format":2}`)
	one[nativeclient.WaitsForNewerReader](t, r.run(r.live(future)))
	effects := r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbDeadLetter, RequestID: first.Request.RequestID})
	none[nativeclient.WritePosition](t, effects)
	second := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, r.armedAt(effects, nativeclient.TimerDeadLetter)))
	if second.Request.MailboxSeq != 4 || second.Request.RequestID == first.Request.RequestID {
		t.Fatalf("dead-letter retry %+v, want the earlier copy 4 under a new request id", second)
	}
	w := one[nativeclient.WritePosition](t, r.deadLettered(second))
	if p := w.Position; p.MailboxSeq != 4 || p.Outcome != native.OutcomeRefused || p.SourceSeq != 3 {
		t.Fatalf("position %+v, want the earlier refused copy 4 durable", p)
	}
	none[nativeclient.Deliver](t, r.written(w.Write))
	none[nativeclient.Deliver](t, r.run(r.live(r.liveCopy(5, 4))))
	if v := r.roleView(); v.Committed != 10 || v.Passed != 10 || v.Pending != 0 {
		t.Fatalf("role position %+v passed the waiting copy", v)
	}
}

func TestANewerFormatWaitStillRecoversARetiredFollow(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	future := r.liveCopy(4, 3)
	future.data = []byte(`{"format":2}`)
	one[nativeclient.WaitsForNewerReader](t, r.live(future))
	first := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
	ref := refusalOf(listenerwire.CatchupRefusalRetired)
	tail := one[nativeclient.SendTail](t, r.followAnswer(first, ref))
	effects := r.tailChallengedAs(r.ctx, tail.Request.RequestID, ref)
	none[nativeclient.SendRegistration](t, effects)
	gap := one[nativeclient.ReportGap](t, effects)
	wantGap(t, gap.Gap, ref)
	effects = r.host(gap.Ticket, nativeclient.HostApplied)
	none[nativeclient.SendFollow](t, effects)
	effects = r.registered(r.ctx, one[nativeclient.SendRegistration](t, effects), 9)
	again := one[nativeclient.SendFollow](t, effects)
	if again.Request.Change != first.Request.Change {
		t.Fatalf("the follow went again as %+v, want change %s", again.Request, first.Request.Change)
	}
	effects = append(effects, r.followAnswer(again, nil)...)
	changed(t, effects, 1)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.WaitsForNewerReader](t, effects)
}
