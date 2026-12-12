package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"
	"time"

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

// wantDeadLetter requires effects to hold one dead letter of the copy at seq, for reason and
// detail, and no position write, and returns it.
func wantDeadLetter(t *testing.T, effects []nativeclient.Effect, seq uint64, reason, detail string) nativeclient.SendDeadLetter {
	t.Helper()
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	dl := one[nativeclient.SendDeadLetter](t, effects)
	if want := (listenerwire.CatchupDeadLetterRequest{RequestID: dl.Request.RequestID, MailboxSeq: seq, Reason: reason, Detail: detail}); dl.Request != want {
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
		if seen[dl.Request.RequestID] || dl.Request.MailboxSeq != 4 || dl.Request.Reason != first.Request.Reason {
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
	want := *positionAt(r.ctx, 4, 4)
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

// libs-v-protocol-go, agent input: a family copy planted in the mailbox of a role the context
// holds never reaches the host, even one for this session at its own project: it is a permanent
// refusal with the reason agent_input_refused and the case role_mailbox, dead-lettered before the
// mailbox passes it, so its receipt, and the copy after it, wait for the dead letter. The bug it
// catches is a client that accepts a family copy from a role mailbox, which every holder of the
// role reads and the daemon never addresses.
func TestAFamilyCopyInARoleMailboxIsRefusedAndDeadLetteredBeforeItsReceipt(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	h, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   familySubject(t, session, native.AgentInputInstruction),
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID("role-family-11"),
		OriginProject:   roleProject,
		MailboxSubject:  r.subject,
		MailboxStreamID: r.stream,
		Predecessor:     10,
	})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:             native.FrameKindRole,
		Stored:           native.StoredCopy{Subject: r.subject, Sequence: 11, StoredAt: storedAt(11), Headers: h.Map()},
		ReadStreamID:     r.stream,
		Holder:           session,
		HolderGeneration: r.generation,
		HolderEpoch:      r.epoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	effects := r.run(r.live(message{header: frame.Map(), data: envelopeBody(t, 11)}))
	dl := wantDeadLetter(t, effects, 11, native.AgentInputRefused, native.AgentInputRefusalRoleMailbox)
	none[nativeclient.SendReceipt](t, effects)
	effects = r.push(roleCopy(12, 11))
	if got := r.deliveredSeqs(effects); len(got) != 0 {
		t.Fatalf("delivered %v, want nothing past the refused copy 11", got)
	}
	if v := r.roleView(); v.Passed != 10 || v.Pending != 0 {
		t.Fatalf("role view %+v, want the mailbox passed to 10 with no receipt until the dead letter is durable", v)
	}

	effects = r.run(r.deadLettered(dl))
	r.wantReceipt(effects, 11)
	if got := r.deliveredSeqs(effects); len(got) != 1 || got[0] != 12 {
		t.Fatalf("delivered %v, want copy 12 once 11's refusal is durable", got)
	}
	r.wantShown("copy 12")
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
// must not see is dropped with its refusal's count and no second dead letter. The bug it catches
// is a client that takes a replay for new mail and moves its position by it, or that drops a copy
// the operator asked to show again as a duplicate.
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
