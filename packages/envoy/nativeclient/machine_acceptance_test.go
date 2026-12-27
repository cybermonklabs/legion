package nativeclient_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// Rule 1, frame acceptance: a live message the decoder refuses is dropped and counted with the
// FrameError's reason, and never reaches the host. The bug it catches is a client that takes any
// message on its live subject as a frame: an injected PubAck (a body with no header), a frame
// whose Nats-Stream is ENVOY_NOTIFICATIONS, a service frame that carries Nats-TTL, a frame that
// lacks Nats-Last-Sequence. Each case would be delivered without the rule, as its control shows,
// and a republished frame keeps the stored copy's Nats-TTL, which no service frame may carry.
func TestALiveMessageTheDecoderRefusesIsDroppedAndCountedWithItsReason(t *testing.T) {
	t.Parallel()
	alter := func(msg message, edit func(map[string][]string)) message {
		h := maps.Clone(msg.header)
		edit(h)
		return message{header: h, data: msg.data}
	}
	cases := []struct {
		name   string
		msg    func(r *rig, id string) message
		reason string
	}{
		{"an injected PubAck", func(*rig, string) message {
			return message{data: []byte(`{"stream":"ENVOY_MAILBOXES","seq":4}`)}
		}, native.RefusalMissingHeader},
		{"a frame naming ENVOY_NOTIFICATIONS", func(r *rig, _ string) message {
			return alter(r.liveCopy(4, 3), func(h map[string][]string) { h[native.HeaderNatsStream] = []string{"ENVOY_NOTIFICATIONS"} })
		}, native.RefusalInvalidHeader},
		{"a catch-up frame with Nats-TTL", func(r *rig, id string) message {
			return alter(r.catchCopy(id, r.mailbox, 4, 3), func(h map[string][]string) { h[native.HeaderNatsTTL] = []string{native.FanoutCopyTTL} })
		}, native.RefusalForbiddenHeader},
		{"a frame with no Nats-Last-Sequence", func(r *rig, _ string) message {
			return alter(r.liveCopy(4, 3), func(h map[string][]string) { delete(h, native.HeaderNatsLastSequence) })
		}, native.RefusalMissingHeader},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			read := r.connect(3)
			id := read.Request.RequestID
			effects := r.live(tc.msg(r, id))
			none[nativeclient.Deliver](t, effects)
			if c := one[nativeclient.Count](t, effects); c.Reason != nativeclient.CountFrameRefused || c.Detail != tc.reason {
				t.Fatalf("count %+v, want %s with %s", c, nativeclient.CountFrameRefused, tc.reason)
			}
			if v := r.view(); len(v.Live) != 0 || v.MailboxSeq != 3 {
				t.Fatalf("the refused frame changed the context: %+v", v)
			}
			// The control: the catch-up frame the cases alter is delivered as it is.
			one[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 4, 3)))
		})
	}
	t.Run("the control: a republished frame with Nats-TTL", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		msg := r.liveCopy(4, 3)
		if ttl := msg.header[native.HeaderNatsTTL]; len(ttl) != 1 || ttl[0] != native.FanoutCopyTTL {
			t.Fatalf("the republished frame carries Nats-TTL %q, want the copy's %s", ttl, native.FanoutCopyTTL)
		}
		one[nativeclient.Deliver](t, r.live(msg))
	})
}

// Rule 1, frame acceptance: a frame is taken only from a mailbox the context may read, its own or
// another of its session; any other is dropped and counted, is not dead-lettered and moves no
// position. The bug it catches is a client that hands the host a frame of another session's
// mailbox, or of a role mailbox the session does not hold, because its headers decode, or that
// takes it as a permanent refusal, whose dead letter and position write record mail the context
// may not read.
func TestAFrameOfAMailboxTheContextMayNotReadIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	read := r.connect(3)
	id := read.Request.RequestID

	otherSession, err := native.SessionMailboxSubject("s2", r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	effects := r.live(republished(t, copyHeader(t, otherSession, streamA, 4), otherSession, 4, 3, envelopeBody(t, 4)))
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	wantCounts(t, effects, nativeclient.CountWrongMailbox)

	role, err := native.RoleMailboxSubject("INFRA", "controller")
	if err != nil {
		t.Fatal(err)
	}
	roleCopy, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject: originTopic, Sender: "s9", PublicationID: native.MsgIDPublicationID("p"), OriginProject: "INFRA",
		MailboxSubject: role, MailboxStreamID: streamA, Predecessor: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	effects = r.live(serviceFrame(t, roleCopy.Map(), role, 4, streamA, id, 3, envelopeBody(t, 4)))
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	wantCounts(t, effects, nativeclient.CountWrongMailbox)

	// The control: a sibling context's mailbox of the same session is one the context may read.
	r2 := newRig(t, withPosition(3, 3))
	merged := r2.connect(3)
	if merged.Request.ReadSeq == nil {
		t.Fatalf("a context before its activation point reads its merged view, got %+v", merged.Request)
	}
	d := one[nativeclient.Deliver](t, r2.live(r2.catchCopy(merged.Request.RequestID, r2.siblingMailbox, 4, 3)))
	if d.Copy.MailboxSubject != r2.siblingMailbox {
		t.Fatalf("delivered %+v, want the sibling mailbox's copy", d.Copy)
	}
}

// Rule 1, frame acceptance: a copy whose body does not decode as an envelope never reaches the
// host and never counts as handled: it is a permanent refusal, counted and dead-lettered with the
// reason envelope_refused and its decoder's error, and the position waits for the dead letter. The
// bug it catches is a client that hands the host a copy whose body is not an envelope, which no
// host can show, or one that drops it in silence, so a catch-up read that meets it stalls for ever
// on a chain that never passes it.
func TestACopyWhoseBodyIsNoEnvelopeIsAPermanentRefusal(t *testing.T) {
	t.Parallel()
	for name, body := range map[string][]byte{
		"not JSON":             []byte("not json"),
		"an envelope invalid":  []byte(`{"event_id":"e"}`),
		"a body of no content": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			effects := r.live(republished(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, body))
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.WritePosition](t, effects)
			wantCounts(t, effects, nativeclient.CountEnvelopeRefused)
			dl := one[nativeclient.SendDeadLetter](t, effects).Request
			if dl.MailboxSeq != 4 || dl.Reason != nativeclient.CountEnvelopeRefused || dl.Detail == "" {
				t.Fatalf("dead letter %+v, want copy 4 refused as envelope_refused with its error", dl)
			}
		})
	}
}

// Rule 2, identity: until a tail answer to a request sent after the subscription holds the
// mailbox_stream_id, every frame waits in the live buffer: none is discarded by its sequence, none
// is taken by its predecessor, none reaches the host. The bug it catches is a client that trusts
// the stream identity its stored position names and drops frame 2 as a duplicate, or delivers
// frame 4, before it knows that identity is current.
func TestAFrameWaitsUntilATailAnswerAfterTheSubscriptionNamesItsIdentity(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	tail := r.subscribe()
	for _, msg := range []message{r.liveCopy(2, 1), r.liveCopy(4, 3)} {
		effects := r.live(msg)
		if len(effects) != 0 {
			t.Fatalf("a frame before the tail answer had effects: %s", show(effects))
		}
	}
	if v := r.view(); !slices.Equal(v.Live, []uint64{2, 4}) || v.Held != "" {
		t.Fatalf("view %+v, want both frames waiting and no identity held", v)
	}

	read := one[nativeclient.SendCatchup](t, r.tailOK(tail, streamA, 4))
	if got := read.Request.MailboxSeq; got == nil || *got != 3 {
		t.Fatalf("catch-up %+v, want its own mailbox from mailbox_seq 3", read.Request)
	}
	id := read.Request.RequestID
	_, effects := r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
	effects = append(effects, r.readDone(id, 4, 4)...)
	// The read handled 4; both live frames are now behind the position.
	wantCounts(t, effects, nativeclient.CountDuplicate, nativeclient.CountDuplicate)
	if v := r.view(); len(v.Live) != 0 || v.MailboxSeq != 4 || v.Repeats != 2 {
		t.Fatalf("view %+v, want both live frames dropped as duplicates at mailbox_seq 4", v)
	}
}

// Rule 2, identity: a frame that names an identity the context does not hold waits and starts at
// most one tail read; a frame that arrived before that request was sent is decided by its answer,
// and one that arrived after it waits for a tail read of its own. Each frame an answer decides is
// dropped and counted with no use of its sequence, and the frames behind it go on. The bug it
// catches is a client that drops a wrongly stamped frame by its sequence, sends a tail read for
// every such frame, or takes a later frame as decided by an answer sent before it arrived.
func TestAFrameOfAnotherIdentityStartsOneTailReadAndTheAnswerDecidesIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()

	first := one[nativeclient.SendTail](t, r.live(r.liveCopyOf("forged", 10, 9)))
	second := r.live(r.liveCopyOf("forged", 11, 10))
	none[nativeclient.SendTail](t, second)
	held := r.live(r.liveCopy(4, 3))
	if len(second) != 0 || len(held) != 0 {
		t.Fatalf("frames behind an undecided frame had effects: %s%s", show(second), show(held))
	}

	// The answer decides the frame that started it; the second arrived after the request was sent,
	// so it starts the one tail read of its own.
	effects := r.tailOK(first.Request.RequestID, streamA, 11)
	wantCounts(t, effects, nativeclient.CountWrongIdentity)
	next := one[nativeclient.SendTail](t, effects)
	none[nativeclient.Deliver](t, effects)

	effects = r.tailOK(next.Request.RequestID, streamA, 11)
	wantCounts(t, effects, nativeclient.CountWrongIdentity)
	d := one[nativeclient.Deliver](t, effects)
	if d.Copy.MailboxSeq != 4 {
		t.Fatalf("delivered %+v, want the held identity's frame 4", d.Copy)
	}
}

// Rule 2, identity: a tail answer naming a new identity takes the stream_replaced path before any
// frame's sequence is used: the host is shown a stream_replaced gap, the watermark and the source
// pair are void, and the view starts again from the new stream's first copy, mailbox_seq and
// read_seq 0 under the new identity. The bugs it catches are a client that applies the old
// stream's sequence space to the new one and drops the new stream's copy 3 as a duplicate of the
// old copy 3, and one that keeps the old stream's source pair, which skips the new stream's copies
// by an old sequence.
func TestANewIdentityTakesTheStreamReplacedPathBeforeAnySequenceIsUsed(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(7))
	tail := r.subscribe()
	if effects := r.live(r.liveCopyOf(streamB, 3, 2)); len(effects) != 0 {
		t.Fatalf("a frame before the tail answer had effects: %s", show(effects))
	}

	effects := r.tailOK(tail, streamB, 9)
	gap := one[nativeclient.ReportGap](t, effects)
	if gap.Gap.Kind != native.GapKindStreamReplaced || gap.Gap.MailboxStreamID != streamB {
		t.Fatalf("gap %+v, want stream_replaced under %s", gap.Gap, streamB)
	}
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.Deliver](t, effects)
	wantCounts(t, effects)

	w := one[nativeclient.WritePosition](t, r.host(gap.Ticket, nativeclient.HostApplied))
	p := w.Position
	if p.MailboxStreamID != streamB || p.MailboxSeq != 0 || p.ReadSeq != 0 || p.AccountedSeq != 0 || !p.AccountedAt.IsZero() || p.Outcome != native.OutcomeGap {
		t.Fatalf("position %+v, want the view restarted at 0 under %s with a void watermark", p, streamB)
	}
	if p.SourceStreamID != "" || p.SourceSeq != 0 {
		t.Fatalf("position %+v, want the old stream's source pair void under %s", p, streamB)
	}
	read := one[nativeclient.SendCatchup](t, r.written(w.Write))
	if read.Request.MailboxStreamID != streamB || read.Request.ReadSeq == nil || *read.Request.ReadSeq != 0 {
		t.Fatalf("catch-up %+v, want the merged view of %s from 0 until the rebuild_complete marker", read.Request, streamB)
	}
	if v := r.view(); !slices.Equal(v.Live, []uint64{3}) {
		t.Fatalf("view %+v, want frame 3 still waiting, never dropped by the old sequence", v)
	}
}

// reconnect drops the rig's connection, subscribes again and returns the new tail check's request id.
func (r *rig) reconnect() string {
	r.t.Helper()
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	return one[nativeclient.SendTail](r.t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request.RequestID
}

// The host's success for one identity's stream_replaced gap moves the context to that identity
// alone. The host holds the report of streamB, which the heartbeat's tail check named, when a later
// check names streamC, after a reconnect or after a live frame of streamC. Its success for streamB
// then moves no position and starts no read: the context reports streamC first, and is bound to
// streamC only once the host holds that report too. Where the tail names streamB again before the
// host answers, that answer binds the context to streamB with no second report.
// Catches: a machine that takes the host's answer as the answer for whichever identity is owed by
// then, so the position names a stream whose replacement the host never took and no report of it
// goes out, and one that drops the answer for an identity that is owed again.
func TestTheHostsAnswerForOneIdentityBindsNoLaneToALaterOne(t *testing.T) {
	t.Parallel()
	const streamC = "mbx-c"
	reconnected := func(r *rig, stream string) {
		r.t.Helper()
		none[nativeclient.ReportGap](r.t, r.tailOK(r.reconnect(), stream, 1))
	}
	for _, tc := range []struct {
		name  string
		later func(r *rig)
		owed  string
	}{
		{"a tail check after a reconnect names another", func(r *rig) { reconnected(r, streamC) }, streamC},
		{"a tail check after a live frame names another", func(r *rig) {
			tail := one[nativeclient.SendTail](r.t, r.live(r.liveCopyOf(streamC, 1, 0))).Request.RequestID
			none[nativeclient.ReportGap](r.t, r.tailOK(tail, streamC, 1))
		}, streamC},
		{"a later tail check names the first again", func(r *rig) { reconnected(r, streamC); reconnected(r, streamB) }, streamB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			beat := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))).Request.RequestID
			report := one[nativeclient.ReportGap](t, r.tailOK(beat, streamB, 1))
			if report.Gap.MailboxStreamID != streamB {
				t.Fatalf("precondition: report %+v, want streamB's", report.Gap)
			}
			tc.later(r)
			effects := r.host(report.Ticket, nativeclient.HostApplied)
			if tc.owed == streamC {
				if got := r.view().MailboxStreamID; got != streamA {
					t.Fatalf("the host's answer for %s bound the context to %q, want %s until the host holds the report of %s", streamB, got, streamA, streamC)
				}
				none[nativeclient.WritePosition](t, effects)
				none[nativeclient.SendCatchup](t, effects)
				if report = one[nativeclient.ReportGap](t, effects); report.Gap.MailboxStreamID != streamC {
					t.Fatalf("report %+v after the answer for %s, want the one of %s", report.Gap, streamB, streamC)
				}
				effects = r.host(report.Ticket, nativeclient.HostApplied)
			}
			none[nativeclient.ReportGap](t, effects)
			w := one[nativeclient.WritePosition](t, effects)
			if w.Position.MailboxStreamID != tc.owed || w.Position.MailboxSeq != 0 {
				t.Fatalf("position %+v, want the view restarted at 0 under %s", w.Position, tc.owed)
			}
			one[nativeclient.SendCatchup](t, r.written(w.Write))
		})
	}
}

// Rule 3, the live buffer: the buffer is bounded; the frame that would pass its bound discards
// every buffered frame, each counted, and the context reads again from its durable position. The
// bug it catches is a buffer with no bound, or one that drops the overflow in silence and never
// reads those copies back.
func TestAFullLiveBufferDiscardsItsFramesAndReadsAgainFromThePosition(t *testing.T) {
	t.Parallel()
	t.Run("frames", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.BufferFrames = 2 })
		r.settle()
		// The host holds copy 4, so the frames behind it wait in the buffer.
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		r.live(r.liveCopy(5, 4))
		r.live(r.liveCopy(6, 5))
		effects := r.live(r.liveCopy(7, 6))
		wantCounts(t, effects, nativeclient.CountBufferOverflow, nativeclient.CountBufferOverflow, nativeclient.CountBufferOverflow)
		if v := r.view(); len(v.Live) != 0 || !v.Reading {
			t.Fatalf("view %+v, want an empty buffer and a read wanted", v)
		}
		// The read starts from the position once the host's copy is durable.
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		read := one[nativeclient.SendCatchup](t, r.written(w.Write))
		if got := read.Request.MailboxSeq; got == nil || *got != 4 {
			t.Fatalf("catch-up %+v, want its own mailbox from the durable mailbox_seq 4", read.Request)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		big := r.liveCopy(4, 3)
		size := len(big.data)
		for name, values := range big.header {
			for _, v := range values {
				size += len(name) + len(v)
			}
		}
		r = newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.BufferBytes = size - 1 })
		r.subscribe()
		wantCounts(t, r.live(r.liveCopy(4, 3)), nativeclient.CountBufferOverflow)
		if v := r.view(); len(v.Live) != 0 || !v.Reading {
			t.Fatalf("view %+v, want an empty buffer and a read wanted", v)
		}
	})
}
