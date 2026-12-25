package nativeclient_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func inheritedOffer(r *rig) nativeclient.SendInherited {
	r.t.Helper()
	return one[nativeclient.SendInherited](r.t, inheritedTail(r, r.subscribe()))
}

// inheritedTail answers tail request id: registered, at the context's position, with predecessor
// mail.
func inheritedTail(r *rig, id string) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: id, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: r.view().ReadSeq, TailAt: r.now, PredecessorMail: true, Registration: tailRegistration(streamA, r.now)},
	}})
}

func inheritedResult(r *rig, id string, covered []native.PredecessorSeq, next string) []nativeclient.Effect {
	r.t.Helper()
	result := listenerwire.CatchupInheritedResult(native.InheritedReadAnswer{Request: id, Covered: covered, Next: next})
	return r.step(nativeclient.InheritedAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupInheritedAnswer{RequestID: id, Result: &result}})
}

func inheritedMailbox(t *testing.T, r *rig, sid string) string {
	t.Helper()
	mailbox, err := native.SessionMailboxSubject(sid, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return mailbox
}

// A context's inherited read hands its host two pages of predecessors' copies, all below the
// context's own accounted_seq, two hours after its watermark. The copies move the predecessors'
// progress alone, and only the context's own read then moves the watermark. Catches: a client that
// takes an inherited read for one of its own mailboxes, which says it accounted for mail it did not
// read.
func TestMachineInheritedPagesBeforeAndAfterActivationKeepNativePositions(t *testing.T) {
	t.Parallel()
	for _, active := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "after"}[active], func(t *testing.T) {
			t.Parallel()
			configure := withPosition(10, 10)
			if active {
				configure = activatedAt(10)
			}
			r := newRig(t, configure)
			r.now = t0.Add(2 * time.Hour)
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			p0 := inheritedMailbox(t, r, "predecessor0")
			for _, frame := range []message{r.catchCopy(req.Request.Request, p, 4, 0), r.catchCopy(req.Request.Request, p, 6, 4)} {
				none[nativeclient.Deliver](t, r.live(frame))
			}
			effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 6}}, "predecessor0")
			for _, seq := range []uint64{4, 6} {
				d := one[nativeclient.Deliver](t, effects)
				if d.Copy.MailboxSeq != seq {
					t.Fatalf("inherited host order: got %d, want %d", d.Copy.MailboxSeq, seq)
				}
				effects = r.host(d.Ticket, nativeclient.HostApplied)
				none[nativeclient.WritePosition](t, effects)
				if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 || v.AccountedSeq != 10 || !v.AccountedAt.Equal(t0) {
					t.Fatalf("predecessor entered native positions: %+v", v)
				}
			}
			next := one[nativeclient.SendInherited](t, effects)
			if next.Request.From != "predecessor0" || !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 6}}) {
				t.Fatalf("inherited continuation/progress: %+v", next.Request)
			}
			r.live(r.catchCopy(next.Request.Request, p0, 8, 0))
			d := one[nativeclient.Deliver](t, inheritedResult(r, next.Request.Request, []native.PredecessorSeq{{Session: "predecessor0", LastSeq: 8}}, ""))
			effects = r.host(d.Ticket, nativeclient.HostAlreadyApplied)
			none[nativeclient.WritePosition](t, effects)
			own := one[nativeclient.SendCatchup](t, effects)
			if w, _ := r.accounted(r.readDone(own.Request.RequestID, 10, 10)); w.Position.AccountedSeq != 10 || !w.Position.AccountedAt.Equal(r.now) {
				t.Fatalf("the context's own read wrote %+v, want its watermark at 10 at the read's time", w.Position)
			}
			tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
			if !slices.Equal(inheritedTailProgress(tail.Request), native.ProgressReport{{Session: "predecessor0", LastSeq: 8}}) {
				t.Fatalf("tail omitted durable predecessor progress: %+v", tail.Request)
			}
		})
	}
}

func TestMachineInheritedRejectsLiveUncoveredAndOutsidePendingFrames(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	wantCounts(t, r.live(republished(t, copyHeader(t, p, streamA, 20), p, 20, 0, envelopeBody(t, 20))), nativeclient.CountWrongMailbox)
	r.live(r.catchCopy(req.Request.Request, p, 20, 0))
	effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "different-predecessor", LastSeq: 0}}, "")
	none[nativeclient.Deliver](t, effects)
	if !slices.Contains(counts(effects), nativeclient.CountWrongMailbox) {
		t.Fatalf("uncovered predecessor was not counted: %s", show(effects))
	}
	wantCounts(t, r.live(r.catchCopy(req.Request.Request, p, 30, 20)), nativeclient.CountWrongMailbox)
}

func TestMachineInheritedRetriesLostUnavailableAndBrokenChains(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"lost", "unavailable", "chain", "missing-last"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10))
			req := inheritedOffer(r)
			var effects []nativeclient.Effect
			switch failure {
			case "lost":
				none[nativeclient.SendInherited](t, r.fire(nativeclient.TimerInherited, r.now.Add(nativeclient.DefaultCatchupAnswer-time.Nanosecond)))
				effects = r.fire(nativeclient.TimerInherited, r.now.Add(time.Nanosecond))
			case "unavailable":
				wait := uint64(1000)
				effects = r.step(nativeclient.InheritedAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupInheritedAnswer{RequestID: req.Request.Request, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait}}})
				effects = r.fire(nativeclient.TimerInherited, r.armedAt(effects, nativeclient.TimerInherited))
			case "chain", "missing-last":
				last := uint64(7)
				if failure == "missing-last" {
					last = 0
				}
				r.live(r.catchCopy(req.Request.Request, inheritedMailbox(t, r, "predecessor"), 20, last))
				seq := uint64(20)
				if failure == "missing-last" {
					seq = 30
				}
				effects = inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: seq}}, "")
			}
			next := one[nativeclient.SendInherited](t, effects)
			if next.Request.Request == req.Request.Request || next.Request.From != req.Request.From {
				t.Fatalf("retry reused attempt or lost durable start: %+v then %+v", req.Request, next.Request)
			}
			wantCounts(t, inheritedResult(r, req.Request.Request, nil, ""), nativeclient.CountStaleAnswer)
		})
	}
}

// libs-v-protocol-go, the dead-letter case d6: the frames of an inherited read wait for its answer,
// a refused copy's too (refusedInherited), and then the refused copy's dead letter goes. Until the
// intake stores it no report passes the copy and the copy after it waits; then a tail check reports
// the refused copy while the host holds the next, and the next inherited read reports that one. The
// context's own position stays. The bugs it catches are a client that hands on or refuses an
// inherited frame before the answer says whose mail the read covered, and one that reports progress
// past a refusal no intake has stored.
func TestMachineInheritedRefusalWaitsForAcknowledgementWithoutPositionWrite(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	_, d := refusedInherited(r, inheritedOffer(r))
	if d.Request.Reason != nativeclient.CountAgentInputRefused || d.Request.MailboxSeq != 20 {
		t.Fatalf("inherited family refusal: %+v", d.Request)
	}
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	if len(inheritedTailProgress(tail.Request)) != 0 {
		t.Fatalf("progress passed refusal before acknowledgement: %+v", tail.Request.Progress)
	}
	r.tailOK(tail.Request.RequestID, streamA, 10)
	effects := r.deadLettered(d)
	none[nativeclient.WritePosition](t, effects)
	further := one[nativeclient.Deliver](t, effects)
	tail = one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	if progress := inheritedTailProgress(tail.Request); !slices.Equal(progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
		t.Fatalf("a tail check reported %+v once the refusal was stored, want copy 20", progress)
	}
	r.tailOK(tail.Request.RequestID, streamA, 10)
	effects = r.host(further.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	next := one[nativeclient.SendInherited](t, effects)
	if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) || r.view().ReadSeq != 10 || r.view().MailboxSeq != 10 {
		t.Fatalf("acknowledged refusal changed positions or lost progress: %+v; %+v", next.Request, r.view())
	}
}

// refusedInherited serves inherited read req the predecessor's copy 20, a family copy the host must
// not see, and its copy 30, and then the answer that covers both and names a further predecessor. It
// requires neither frame to have a dead letter or a host call before the answer, and returns copy
// 20's stored header and its dead letter.
func refusedInherited(r *rig, req nativeclient.SendInherited) (map[string][]string, nativeclient.SendDeadLetter) {
	r.t.Helper()
	p := inheritedMailbox(r.t, r, "predecessor")
	header := copyHeaderOf(r.t, p, streamA, 20, familySubject(r.t, "predecessor", native.AgentInputInstruction), "INFRA")
	for _, frame := range []message{serviceFrame(r.t, header, p, 20, streamA, req.Request.Request, 0, envelopeBody(r.t, 20)), r.catchCopy(req.Request.Request, p, 30, 20)} {
		early := r.live(frame)
		none[nativeclient.SendDeadLetter](r.t, early)
		none[nativeclient.Deliver](r.t, early)
	}
	effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, "predecessor0")
	none[nativeclient.Deliver](r.t, effects)
	none[nativeclient.SendInherited](r.t, effects)
	return header, one[nativeclient.SendDeadLetter](r.t, effects)
}

// libs-v-protocol-go, the dead-letter case d5: catch-up refuses for good the dead letter of a
// predecessor's copy, as it does d1's. The refusal ends as d1's does, and the predecessor's next
// copy goes to the host. While the host holds that copy a tail check reports no progress of the
// predecessor, so none for the refused copy alone; the next inherited read reports the copy after
// it. The context's own position stays. The bugs it catches are a client that asks again for a
// predecessor's copy alone, one that reports a copy with no record as passed, and one that takes
// the predecessor's sequence as its own.
func TestMachineInheritedRefusalRefusedForGoodReportsNoProgressOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	header, dl := refusedInherited(r, inheritedOffer(r))
	effects := r.deadLetterRefused(dl, listenerwire.CatchupRefusalCopyNotFound)
	passedUnrecorded(t, effects, dl, listenerwire.CatchupRefusalCopyNotFound, inheritedMailbox(t, r, "predecessor"), header)
	d := one[nativeclient.Deliver](t, effects)
	if d.Copy.MailboxSeq != 30 {
		t.Fatalf("delivered %+v, want the predecessor's copy 30", d.Copy)
	}
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	if progress := inheritedTailProgress(tail.Request); len(progress) != 0 {
		t.Fatalf("a tail check reported %+v for a refused copy with no record", progress)
	}
	r.tailOK(tail.Request.RequestID, streamA, 10)
	effects = r.host(d.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	next := one[nativeclient.SendInherited](t, effects)
	if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) || r.view().ReadSeq != 10 || r.view().MailboxSeq != 10 {
		t.Fatalf("after copy 30 the read reports %+v at %+v, want copy 30 and the context's own position at 10", next.Request, r.view())
	}
}

// Catch-up reads the context's registration before it takes a predecessor's dead letter, so it can
// answer unknown or retired: a word on the context, which a later registration changes, not on the
// copy. The machine then does what it does when a read is refused so: it ends the inherited read,
// passes nothing and checks the tail. A registered answer brings the refused copy again, and its
// dead letter goes again; a challenge has its gap reported at once. The bugs it catches are a
// client whose refused copy keeps that report from the host, so the context never registers again,
// and one that goes on past a copy whose dead letter a registration would have let in.
func TestMachineInheritedRefusalOfAnUnknownContextWaitsForItsRegistration(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	_, dl := refusedInherited(r, inheritedOffer(r))
	recheck := func() string {
		t.Helper()
		effects := r.deadLetterRefused(dl, listenerwire.CatchupRefusalUnknown)
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.DeadLetterRefused](t, effects)
		return one[nativeclient.SendTail](t, effects).Request.RequestID
	}
	again := one[nativeclient.SendInherited](t, inheritedTail(r, recheck()))
	if len(again.Request.Progress) != 0 {
		t.Fatalf("the read after the recheck reports %+v, want nothing past the refused copy", again.Request.Progress)
	}
	_, dl = refusedInherited(r, again)
	if g := one[nativeclient.ReportGap](t, r.challengeTail(r.ctx, recheck(), bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now))).Gap; g.Kind != nativeclient.GapContextUnknown {
		t.Fatalf("gap %+v, want the challenge's %s", g, nativeclient.GapContextUnknown)
	}
}

func inheritedTailProgress(request listenerwire.CatchupTailRequest) native.ProgressReport {
	if request.Progress == nil {
		return nil
	}
	return native.ProgressReport(*request.Progress)
}

// frameBytes is the size the machine's live buffer counts for msg: its body and each header name
// and value.
func frameBytes(msg message) int {
	size := len(msg.data)
	for name, values := range msg.header {
		for _, v := range values {
			size += len(name) + len(v)
		}
	}
	return size
}

func TestMachineInheritedOversizedPageMakesBoundedDurableProgress(t *testing.T) {
	t.Parallel()
	for _, bound := range []string{"frames", "bytes"} {
		t.Run(bound, func(t *testing.T) {
			t.Parallel()
			probe := newRig(t, activatedAt(10))
			size := frameBytes(probe.catchCopy(fmt.Sprintf("%032x", 2), inheritedMailbox(t, probe, "predecessor"), 40, 30))
			r := newRig(t, activatedAt(10), func(cfg *nativeclient.Config) {
				if bound == "frames" {
					cfg.BufferFrames = 1
				} else {
					cfg.BufferBytes = size * 3 / 2
				}
			})
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			wantCounts(t, r.live(r.catchCopy(req.Request.Request, p, 20, 0)))
			wantCounts(t, r.live(r.catchCopy(req.Request.Request, p, 30, 20)), nativeclient.CountBufferOverflow)
			wantCounts(t, r.live(r.catchCopy(req.Request.Request, p, 40, 30)), nativeclient.CountBufferOverflow)
			effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 40}}, "predecessor0")
			d := one[nativeclient.Deliver](t, effects)
			if d.Copy.MailboxSeq != 20 {
				t.Fatalf("bounded page lost its prefix: %+v", d.Copy)
			}
			effects = r.host(d.Ticket, nativeclient.HostApplied)
			none[nativeclient.WritePosition](t, effects)
			retry := one[nativeclient.SendInherited](t, effects)
			if retry.Request.Request == req.Request.Request || retry.Request.From != "" || !slices.Equal(retry.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
				t.Fatalf("bounded prefix did not resume from durable progress: %+v", retry.Request)
			}
			r.live(r.catchCopy(retry.Request.Request, p, 30, 0))
			d = one[nativeclient.Deliver](t, inheritedResult(r, retry.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, "predecessor0"))
			next := one[nativeclient.SendInherited](t, r.host(d.Ticket, nativeclient.HostAlreadyApplied))
			if next.Request.From != "predecessor0" || !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
				t.Fatalf("complete prefix lost continuation or progress: %+v", next.Request)
			}
			if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 || v.SourceSeq != 10 {
				t.Fatalf("inherited prefix changed native/source cursors: %+v", v)
			}
		})
	}
}

func TestMachineInheritedHostAnswerOfReplacedIdentityReportsNoOldProgress(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	r.live(r.catchCopy(req.Request.Request, p, 20, 0))
	d := one[nativeclient.Deliver](t, inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, ""))
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	r.tailOK(tail.Request.RequestID, streamB, 0)
	effects := r.host(d.Ticket, nativeclient.HostApplied)
	g := one[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.SourceSeq != 10 || v.ReadSeq != 10 || v.MailboxSeq != 10 {
		t.Fatalf("the old identity's inherited copy moved the position before the replacement: %+v", v)
	}
	effects = r.host(g.Ticket, nativeclient.HostApplied)
	// The replacement voids the source pair (a context keeps its own values only while its
	// mailbox_stream_id is current); the old identity's inherited copy moves none of it.
	if w := one[nativeclient.WritePosition](t, effects); w.Position.ReadSeq != 0 || w.Position.MailboxSeq != 0 || w.Position.SourceStreamID != "" || w.Position.SourceSeq != 0 {
		t.Fatalf("old inherited copy changed replacement position: %+v", w.Position)
	}
	tail = one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	if len(inheritedTailProgress(tail.Request)) != 0 {
		t.Fatalf("old-identity host answer reported predecessor progress: %+v", tail.Request)
	}
}

func TestMachineInheritedReconnectKeepsHandledProgressUntilAnAnswerTakesIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	r.live(r.catchCopy(req.Request.Request, p, 20, 0))
	d := one[nativeclient.Deliver](t, inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, ""))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	r.host(d.Ticket, nativeclient.HostApplied)
	tailID := r.subscribe()
	r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbTail, RequestID: tailID})
	effects := r.fire(nativeclient.TimerTail, r.now.Add(nativeclient.DefaultRetry))
	tail := one[nativeclient.SendTail](t, effects)
	if !slices.Equal(inheritedTailProgress(tail.Request), native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
		t.Fatalf("reconnect lost unreported progress: %+v", tail.Request)
	}
	r.tailOK(tail.Request.RequestID, streamA, 10)
	if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 {
		t.Fatalf("reconnect borrowed a predecessor cursor: %+v", v)
	}
}

func TestMachineInheritedNewerFormatWaitsWithoutProgressOrDeadLetter(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	f := r.catchCopy(req.Request.Request, p, 20, 0)
	f.data = []byte(`{"format":2}`)
	r.live(f)
	effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "predecessor0")
	one[nativeclient.WaitsForNewerReader](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.Deliver](t, effects)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	if len(inheritedTailProgress(tail.Request)) != 0 || r.view().SourceSeq != 10 {
		t.Fatalf("newer inherited copy moved progress: %+v; %+v", tail.Request, r.view())
	}
}

// inheritedGapItem is the frame of inherited read id that catch-up sends in place of the copy at
// seq of predecessor mailbox mailbox, last its chain predecessor, where that copy is not for the
// successor and retention removed its stored predecessor: Envoy-Marker gap and Envoy-Gap-Kind
// retention, none of the copy's own headers and no body. native.BuildServiceFrame of a stored
// retention gap marker at seq writes those same headers.
func inheritedGapItem(r *rig, id, mailbox string, seq, last uint64) message {
	r.t.Helper()
	return serviceFrame(r.t, gapHeader(streamA, native.GapKindRetention), mailbox, seq, streamA, id, last, nil)
}

// A predecessor's retention gap item, the last frame of its page after a copy for the
// successor, reaches the host as one retention gap of the predecessor's mailbox at the item's
// sequence, never as a copy, and moves no position of the context's own. Catches: a library that
// drops the item, and one that reports it at another sequence or as a gap of another mailbox.
func TestMachineInheritedGapItemIsARetentionGapOfThePredecessorsMailbox(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	r.live(r.catchCopy(req.Request.Request, p, 20, 0))
	r.live(inheritedGapItem(r, req.Request.Request, p, 25, 20))
	d := one[nativeclient.Deliver](t, inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 25}}, ""))
	effects := r.host(d.Ticket, nativeclient.HostApplied)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	g := one[nativeclient.ReportGap](t, effects)
	want := nativeclient.Gap{Kind: native.GapKindRetention, MailboxStreamID: streamA, MailboxSubject: p, MailboxSeq: 25}
	if !reflect.DeepEqual(g.Gap, want) {
		t.Fatalf("the predecessor's gap item was reported as %+v, want %+v", g.Gap, want)
	}
	effects = r.host(g.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 || v.SourceSeq != 10 {
		t.Fatalf("the predecessor's gap item moved the context's own position: %+v", v)
	}
}

// The predecessor's progress passes its gap item only once the host answers
// the item's report applied. After wait or an error the same report goes again, and no tail check
// carries progress through the item meanwhile; after applied the next inherited read carries it.
// Catches: a library that passes the item's progress before the host's answer, or on wait or an
// error.
func TestMachineInheritedGapItemProgressWaitsForTheHostsSuccess(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostError} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10))
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			r.live(inheritedGapItem(r, req.Request.Request, p, 20, 0))
			report := one[nativeclient.ReportGap](t, inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "predecessor0"))
			heartbeat := r.now.Add(nativeclient.DefaultHeartbeat)
			unreported := func() {
				t.Helper()
				effects := r.fire(nativeclient.TimerHeartbeat, heartbeat)
				heartbeat = r.armedAt(effects, nativeclient.TimerHeartbeat)
				tail := one[nativeclient.SendTail](t, effects)
				if progress := inheritedTailProgress(tail.Request); len(progress) != 0 {
					t.Fatalf("the tail check carries progress %+v through the gap item at 20 before the host answered its report applied", progress)
				}
				r.tailOK(tail.Request.RequestID, streamA, 10)
			}
			unreported()
			effects := r.host(report.Ticket, outcome)
			none[nativeclient.SendInherited](t, effects)
			again := one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
			if !reflect.DeepEqual(again.Gap, report.Gap) {
				t.Fatalf("the report given again after %s is %+v, want %+v", outcome, again.Gap, report.Gap)
			}
			unreported()
			effects = r.host(again.Ticket, nativeclient.HostApplied)
			none[nativeclient.WritePosition](t, effects)
			next := one[nativeclient.SendInherited](t, effects)
			if next.Request.From != "predecessor0" || !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
				t.Fatalf("after the host answered applied the next inherited read is %+v, want progress through the gap item at 20 and predecessor0 to go on from", next.Request)
			}
			if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 {
				t.Fatalf("the predecessor's gap item moved the context's own position: %+v", v)
			}
		})
	}
}

// The gap item is reported once, by the attempt whose answer covers it. An attempt whose
// answer is lost, or whose answer names a last sequence that never came, ends with its frames, and
// the read asked again sends the item again. Catches: a library that reports the item when its frame
// arrives, before an answer covers it.
func TestMachineInheritedGapItemIsReportedOnceAcrossARetriedRead(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"lost", "missing-last"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10))
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			var reports []nativeclient.ReportGap
			step := func(effects []nativeclient.Effect) []nativeclient.Effect {
				reports = append(reports, all[nativeclient.ReportGap](effects)...)
				return effects
			}
			step(r.live(inheritedGapItem(r, req.Request.Request, p, 20, 0)))
			var effects []nativeclient.Effect
			switch failure {
			case "lost":
				effects = step(r.fire(nativeclient.TimerInherited, r.now.Add(nativeclient.DefaultCatchupAnswer)))
			case "missing-last":
				effects = step(inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, ""))
			}
			retry := one[nativeclient.SendInherited](t, effects)
			step(r.live(inheritedGapItem(r, retry.Request.Request, p, 20, 0)))
			step(inheritedResult(r, retry.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, ""))
			if len(reports) != 1 {
				t.Fatalf("the gap item at 20 was reported %d times across the retried read, want once: %+v", len(reports), reports)
			}
			if seq := reports[0].Gap.MailboxSeq; seq != 20 {
				t.Fatalf("the gap item at 20 was reported at %d", seq)
			}
			own := one[nativeclient.SendCatchup](t, step(r.host(reports[0].Ticket, nativeclient.HostApplied)))
			step(r.readDone(own.Request.RequestID, 10, 10))
			tail := one[nativeclient.SendTail](t, step(r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))))
			if len(reports) != 1 {
				t.Fatalf("the gap item at 20 was reported again after the host answered: %+v", reports)
			}
			if !slices.Equal(inheritedTailProgress(tail.Request), native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
				t.Fatalf("the tail check after the reported gap item carries progress %+v, want through 20", tail.Request.Progress)
			}
		})
	}
}
