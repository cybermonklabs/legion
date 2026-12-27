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
				retry := r.armedAt(effects, nativeclient.TimerInherited)
				own := one[nativeclient.SendCatchup](t, effects)
				none[nativeclient.SendInherited](t, r.readDone(own.Request.RequestID, 10, 10))
				effects = r.fire(nativeclient.TimerInherited, retry)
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
	namesCopy(t, d, streamA, 20)
	if d.Request.Reason != nativeclient.CountAgentInputRefused {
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

// libs-v-protocol-go, the dead-letter case d5: a terminal refusal excludes the predecessor's copy
// from delivery and reports progress through it, without a native receipt. While the host holds
// the next copy a tail check reports only the excluded prefix. Catches: retrying a terminal
// refusal, stopping predecessor progress at it, or taking a predecessor's sequence as native.
func TestMachineInheritedRefusalRefusedForGoodReportsExcludedProgress(t *testing.T) {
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
	if progress := inheritedTailProgress(tail.Request); !slices.Equal(progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
		t.Fatalf("a tail check reported %+v, want only the terminally excluded copy 20", progress)
	}
	r.tailOK(tail.Request.RequestID, streamA, 10)
	effects = r.host(d.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	next := one[nativeclient.SendInherited](t, effects)
	if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) || r.view().ReadSeq != 10 || r.view().MailboxSeq != 10 {
		t.Fatalf("after copy 30 the read reports %+v at %+v, want copy 30 and the context's own position at 10", next.Request, r.view())
	}
}

// With capacity one, the completed terminal exclusion of A must let the next inherited page reach
// good copy B without waiting for expiry. Lost and unavailable answers leave A as a barrier, and
// pending host work prevents a later refusal from being processed. Catches: the old no-progress
// rule, advancing to an unprocessed covered tail, and reporting progress through unfinished work.
func TestMachineInheritedTerminalExclusionPassesOnlyTheCompletedPrefix(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalBadRequest, listenerwire.CatchupRefusalCopyNotFound} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10), func(cfg *nativeclient.Config) { cfg.BufferFrames = 1 })
			started := r.now
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			header := copyHeaderOf(t, p, streamA, 20, familySubject(t, "predecessor", native.AgentInputInstruction), "INFRA")
			none[nativeclient.Deliver](t, r.live(serviceFrame(t, header, p, 20, streamA, req.Request.Request, 0, envelopeBody(t, 20))))
			wantCounts(t, r.live(r.catchCopy(req.Request.Request, p, 30, 20)), nativeclient.CountBufferOverflow)
			dl := one[nativeclient.SendDeadLetter](t, inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, ""))
			effects := r.deadLetterRefused(dl, code)
			passedUnrecorded(t, effects, dl, code, p, header)
			next := one[nativeclient.SendInherited](t, effects)
			if next.Request.From != "" || !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
				t.Fatalf("after excluding A the next page is %+v, want progress through 20 alone, not the unprocessed covered tail 30", next.Request)
			}
			none[nativeclient.SendReceipt](t, effects)
			r.live(r.catchCopy(next.Request.Request, p, 30, 0))
			effects = inheritedResult(r, next.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, "")
			d := one[nativeclient.Deliver](t, effects)
			if d.Copy.MailboxSeq != 30 || d.Copy.MailboxSubject != p || !r.now.Equal(started) {
				t.Fatalf("delivered %+v at %s, want good B at 30 immediately after the terminal exclusion", d.Copy, r.now)
			}
			none[nativeclient.WritePosition](t, effects)
			if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 || v.SourceSeq != 10 {
				t.Fatalf("terminal predecessor exclusion changed the native position: %+v", v)
			}
		})
	}
	t.Run("unavailable then lost then bad_request", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10), func(cfg *nativeclient.Config) {
			cfg.BufferFrames = 1
			cfg.Periods.Heartbeat = time.Minute
			cfg.Periods.CatchupAnswer = 10 * time.Minute
		})
		started := r.now
		req := inheritedOffer(r)
		p := inheritedMailbox(t, r, "predecessor")
		header := copyHeaderOf(t, p, streamA, 20, familySubject(t, "predecessor", native.AgentInputInstruction), "INFRA")
		r.live(serviceFrame(t, header, p, 20, streamA, req.Request.Request, 0, envelopeBody(t, 20)))
		wantCounts(t, r.live(r.catchCopy(req.Request.Request, p, 30, 20)), nativeclient.CountBufferOverflow)
		dl := one[nativeclient.SendDeadLetter](t, inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, ""))
		wait := uint64(90000)
		effects := r.step(nativeclient.DeadLetterAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupDeadLetterAnswer{
			RequestID: dl.Request.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
		}})
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.SendInherited](t, effects)
		none[nativeclient.WritePosition](t, effects)
		tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, started.Add(time.Minute)))
		if progress := inheritedTailProgress(tail.Request); len(progress) != 0 {
			t.Fatalf("unavailable A reported progress %+v", progress)
		}
		r.tailOK(tail.Request.RequestID, streamA, 10)
		second := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, started.Add(90*time.Second)))
		tail = one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, started.Add(2*time.Minute)))
		if progress := inheritedTailProgress(tail.Request); len(progress) != 0 {
			t.Fatalf("unanswered A reported progress %+v", progress)
		}
		r.tailOK(tail.Request.RequestID, streamA, 10)
		effects = r.fire(nativeclient.TimerDeadLetter, started.Add(90*time.Second+10*time.Minute))
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.SendInherited](t, effects)
		none[nativeclient.WritePosition](t, effects)
		third := one[nativeclient.SendDeadLetter](t, effects)
		if second.Request.RequestID == dl.Request.RequestID || third.Request.RequestID == second.Request.RequestID {
			t.Fatal("an unavailable or lost dead-letter attempt reused its request id")
		}
		tail = one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now))
		if progress := inheritedTailProgress(tail.Request); len(progress) != 0 {
			t.Fatalf("lost A reported progress %+v before its terminal answer", progress)
		}
		r.tailOK(tail.Request.RequestID, streamA, 10)
		effects = r.deadLetterRefused(third, listenerwire.CatchupRefusalBadRequest)
		passedUnrecorded(t, effects, third, listenerwire.CatchupRefusalBadRequest, p, header)
		next := one[nativeclient.SendInherited](t, effects)
		if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
			t.Fatalf("terminal answer reported %+v, want excluded A alone", next.Request.Progress)
		}
		r.live(r.catchCopy(next.Request.Request, p, 30, 0))
		d := one[nativeclient.Deliver](t, inheritedResult(r, next.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, ""))
		if d.Copy.MailboxSeq != 30 {
			t.Fatalf("delivered %+v, want B at 30 after the terminal answer", d.Copy)
		}
	})
	t.Run("earlier host call", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10), func(cfg *nativeclient.Config) { cfg.BufferFrames = 3 })
		req := inheritedOffer(r)
		p := inheritedMailbox(t, r, "predecessor")
		r.live(r.catchCopy(req.Request.Request, p, 20, 0))
		header := copyHeaderOf(t, p, streamA, 30, familySubject(t, "predecessor", native.AgentInputInstruction), "INFRA")
		r.live(serviceFrame(t, header, p, 30, streamA, req.Request.Request, 20, envelopeBody(t, 30)))
		r.live(r.catchCopy(req.Request.Request, p, 40, 30))
		effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 40}}, "")
		d := one[nativeclient.Deliver](t, effects)
		none[nativeclient.SendDeadLetter](t, effects)
		tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
		if progress := inheritedTailProgress(tail.Request); len(progress) != 0 {
			t.Fatalf("pending earlier host call was passed by progress %+v", progress)
		}
		none[nativeclient.SendDeadLetter](t, r.tailOK(tail.Request.RequestID, streamA, 10))
		dl := one[nativeclient.SendDeadLetter](t, r.host(d.Ticket, nativeclient.HostApplied))
		effects = r.deadLetterRefused(dl, listenerwire.CatchupRefusalBadRequest)
		none[nativeclient.WritePosition](t, effects)
		b := one[nativeclient.Deliver](t, effects)
		if b.Copy.MailboxSeq != 40 {
			t.Fatalf("delivered %+v after A0 and excluded A, want B at 40", b.Copy)
		}
		tail = one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
		if progress := inheritedTailProgress(tail.Request); !slices.Equal(progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
			t.Fatalf("completed prefix reported %+v, want applied 20 and excluded 30 while B is pending", progress)
		}
	})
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

// An unavailable inherited read leaves its frames unprocessed and retries after its interval.
// Across five refusals, a buffered own copy reaches the host during the retry wait; neither read
// starts beside the other, and a due inherited retry waits for the own read to finish. A completed
// prefix whose progress a tail check already reported continues at once even if an unexpected
// endpoint code excludes no further copy. Catches: immediate retries, starving buffered own mail,
// overlapping reads, and mistaking reported progress for none.
func TestMachineInheritedPageWithNoProgressWaitsBeforeItIsAskedAgain(t *testing.T) {
	t.Parallel()
	refusedAt := func(r *rig, id string, seq, last uint64) message {
		p := inheritedMailbox(t, r, "predecessor")
		return serviceFrame(t, copyHeaderOf(t, p, streamA, seq, familySubject(t, "predecessor", native.AgentInputInstruction), "INFRA"), p, seq, streamA, id, last, envelopeBody(t, seq))
	}
	t.Run("none moved", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10), func(cfg *nativeclient.Config) { cfg.BufferFrames = 2 })
		req := inheritedOffer(r).Request
		for round := range 5 {
			effects := r.live(refusedAt(r, req.Request, 20, 0))
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.SendDeadLetter](t, effects)
			none[nativeclient.SendCatchup](t, effects)
			if round == 0 {
				effects = r.live(r.liveCopy(11, 10))
				none[nativeclient.Deliver](t, effects)
				none[nativeclient.SendCatchup](t, effects)
				if !slices.Contains(r.view().Live, uint64(11)) {
					t.Fatalf("own copy 11 is not buffered while the inherited read waits: %+v", r.view())
				}
			}
			wait := uint64(nativeclient.DefaultRetry / time.Millisecond)
			effects = r.step(nativeclient.InheritedAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupInheritedAnswer{
				RequestID: req.Request,
				Refusal:   &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
			}})
			none[nativeclient.SendDeadLetter](t, effects)
			none[nativeclient.SendInherited](t, effects)
			at := r.armedAt(effects, nativeclient.TimerInherited)
			if want := r.now.Add(nativeclient.DefaultRetry); !at.Equal(want) {
				t.Fatalf("round %d: the page goes again at %s, want Periods.Retry from its end, %s", round, at, want)
			}
			if round == 0 {
				own := one[nativeclient.SendCatchup](t, effects)
				none[nativeclient.Deliver](t, effects)
				effects = r.readDone(own.Request.RequestID, 10, 10)
				d := one[nativeclient.Deliver](t, effects)
				if d.Copy.MailboxSubject != r.mailbox || d.Copy.MailboxSeq != 11 || !r.now.Before(at) {
					t.Fatalf("delivered %+v at %s, want buffered own copy 11 before the inherited retry at %s", d.Copy, r.now, at)
				}
				none[nativeclient.SendInherited](t, effects)
				effects = r.host(d.Ticket, nativeclient.HostApplied)
				none[nativeclient.SendInherited](t, effects)
				w := one[nativeclient.WritePosition](t, effects)
				none[nativeclient.SendInherited](t, r.written(w.Write))
				none[nativeclient.SendInherited](t, r.fire(nativeclient.TimerInherited, at.Add(-time.Nanosecond)))
				effects = r.fire(nativeclient.TimerInherited, at)
			} else if round == 1 {
				none[nativeclient.SendCatchup](t, effects)
				own := one[nativeclient.SendCatchup](t, r.live(r.liveCopy(13, 12)))
				none[nativeclient.SendInherited](t, r.fire(nativeclient.TimerInherited, at.Add(-time.Nanosecond)))
				none[nativeclient.SendInherited](t, r.fire(nativeclient.TimerInherited, at))
				d12 := one[nativeclient.Deliver](t, r.live(r.catchCopy(own.Request.RequestID, r.mailbox, 12, 11)))
				w12 := one[nativeclient.WritePosition](t, r.host(d12.Ticket, nativeclient.HostApplied))
				none[nativeclient.SendInherited](t, r.written(w12.Write))
				d13 := one[nativeclient.Deliver](t, r.readDone(own.Request.RequestID, 12, 12))
				if d13.Copy.MailboxSubject != r.mailbox || d13.Copy.MailboxSeq != 13 {
					t.Fatalf("delivered %+v, want buffered own copy 13 after own read 12", d13.Copy)
				}
				w13 := one[nativeclient.WritePosition](t, r.host(d13.Ticket, nativeclient.HostApplied))
				effects = r.written(w13.Write)
			} else {
				none[nativeclient.SendCatchup](t, effects)
				none[nativeclient.SendInherited](t, r.fire(nativeclient.TimerInherited, at.Add(-time.Nanosecond)))
				effects = r.fire(nativeclient.TimerInherited, at)
			}
			none[nativeclient.SendCatchup](t, effects)
			again := one[nativeclient.SendInherited](t, effects).Request
			if again.Request == req.Request || again.From != req.From || len(again.Progress) != 0 {
				t.Fatalf("round %d: the page asked again %+v, want it from the same start with no progress", round, again)
			}
			req = again
		}
	})
	t.Run("truncated held then durable", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10), func(cfg *nativeclient.Config) { cfg.BufferFrames = 1 })
		req := inheritedOffer(r).Request
		r.live(refusedAt(r, req.Request, 20, 0))
		wantCounts(t, r.live(refusedAt(r, req.Request, 30, 20)), nativeclient.CountBufferOverflow)
		dl := one[nativeclient.SendDeadLetter](t, inheritedResult(r, req.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, ""))
		effects := r.deadLetterRefused(dl, listenerwire.CatchupRefusalNotNative)
		none[nativeclient.SendInherited](t, effects)
		at := r.armedAt(effects, nativeclient.TimerDeadLetter)
		if want := r.now.Add(nativeclient.DefaultHeartbeat); !at.Equal(want) {
			t.Fatalf("the held refusal retries at %s, want Periods.Heartbeat %s", at, want)
		}
		retry := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, at))
		again := one[nativeclient.SendInherited](t, r.deadLettered(retry)).Request
		if again.Request == req.Request || again.From != req.From || !slices.Equal(again.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
			t.Fatalf("the truncated page asked again %+v, want progress 20 from the same start", again)
		}
	})
	t.Run("moved and reported", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10), func(cfg *nativeclient.Config) { cfg.BufferFrames = 2 })
		req := inheritedOffer(r).Request
		r.live(r.catchCopy(req.Request, inheritedMailbox(t, r, "predecessor"), 20, 0))
		r.live(refusedAt(r, req.Request, 30, 20))
		wantCounts(t, r.live(refusedAt(r, req.Request, 40, 30)), nativeclient.CountBufferOverflow)
		d := one[nativeclient.Deliver](t, inheritedResult(r, req.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 40}}, ""))
		dl := one[nativeclient.SendDeadLetter](t, r.host(d.Ticket, nativeclient.HostApplied))
		tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
		if progress := inheritedTailProgress(tail.Request); !slices.Equal(progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
			t.Fatalf("the tail check reported %+v, want copy 20", progress)
		}
		r.tailOK(tail.Request.RequestID, streamA, 10)
		effects := r.deadLetterRefused(dl, listenerwire.CatchupRefusalNotNative)
		none[nativeclient.SendInherited](t, effects)
		retry := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, r.armedAt(effects, nativeclient.TimerDeadLetter)))
		next := one[nativeclient.SendInherited](t, r.deadLetterRefused(retry, listenerwire.CatchupRefusalCopyNotFound))
		if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
			t.Fatalf("the next inherited read reported %+v, want progress 30", next.Request.Progress)
		}
	})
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

func inheritedAfterGap(r *rig, id, mailbox string, seq, last uint64, stored map[string][]string, data []byte) message {
	r.t.Helper()
	h, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: mailbox, Sequence: seq, StoredAt: storedAt(seq), Headers: stored},
		ReadStreamID: streamA,
		RequestID:    id,
		LastSequence: last,
		RetentionGap: true,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return message{header: h.Map(), data: data}
}

func inheritedGapAt(mailbox string, seq uint64) nativeclient.Gap {
	return nativeclient.Gap{Kind: native.GapKindRetention, MailboxStreamID: streamA, MailboxSubject: mailbox, MailboxSeq: seq}
}

// Each retention gap before a predecessor's copy reaches the host as its own report before that
// copy, several in one page, and the predecessor's progress passes the copy only once the host
// answered both. After wait the same report goes again, with the copy still behind it. Catches: a
// library that gives the copy alone, one that tells one gap for a page, and one that passes the
// copy on the gap's answer.
func TestMachineInheritedGapBeforeACopyIsToldBeforeIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	for _, at := range [][2]uint64{{20, 0}, {30, 20}} {
		r.live(inheritedAfterGap(r, req.Request.Request, p, at[0], at[1], copyHeader(t, p, streamA, at[0]), envelopeBody(t, at[0])))
	}
	effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, "predecessor0")
	heartbeat := r.now.Add(nativeclient.DefaultHeartbeat)
	progress := func(want native.ProgressReport) {
		t.Helper()
		effects := r.fire(nativeclient.TimerHeartbeat, heartbeat)
		heartbeat = r.armedAt(effects, nativeclient.TimerHeartbeat)
		tail := one[nativeclient.SendTail](t, effects)
		if got := inheritedTailProgress(tail.Request); !slices.Equal(got, want) {
			t.Fatalf("the tail check carries progress %+v, want %+v", got, want)
		}
		r.tailOK(tail.Request.RequestID, streamA, 10)
	}
	var passed native.ProgressReport
	for _, seq := range []uint64{20, 30} {
		none[nativeclient.Deliver](t, effects)
		report := one[nativeclient.ReportGap](t, effects)
		if want := inheritedGapAt(p, seq); !reflect.DeepEqual(report.Gap, want) {
			t.Fatalf("the gap before the predecessor's copy %d was reported as %+v, want %+v", seq, report.Gap, want)
		}
		effects = r.host(report.Ticket, nativeclient.HostWait)
		none[nativeclient.Deliver](t, effects)
		again := one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
		if !reflect.DeepEqual(again.Gap, report.Gap) {
			t.Fatalf("the report given again after wait is %+v, want %+v", again.Gap, report.Gap)
		}
		effects = r.host(again.Ticket, nativeclient.HostApplied)
		none[nativeclient.ReportGap](t, effects)
		none[nativeclient.WritePosition](t, effects)
		d := one[nativeclient.Deliver](t, effects)
		if d.Copy.MailboxSeq != seq {
			t.Fatalf("the host was given copy %d after the gap before copy %d", d.Copy.MailboxSeq, seq)
		}
		progress(passed)
		effects = r.host(d.Ticket, nativeclient.HostApplied)
		none[nativeclient.WritePosition](t, effects)
		passed = native.ProgressReport{{Session: "predecessor", LastSeq: seq}}
	}
	next := one[nativeclient.SendInherited](t, effects)
	if next.Request.From != "predecessor0" || !slices.Equal(next.Request.Progress, passed) {
		t.Fatalf("after both copies the next inherited read is %+v, want progress %+v and predecessor0 to go on from", next.Request, passed)
	}
	if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 || v.SourceSeq != 10 {
		t.Fatalf("the predecessor's gaps moved the context's own position: %+v", v)
	}
}

// The gap before a predecessor's copy that the host never gets is told all the same, before the
// copy's dead letter and before the wait for a newer reader. Catches: a library that tells the gap
// only with a copy it can give the host.
func TestMachineInheritedGapBeforeACopyTheHostNeverGetsIsTold(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"refused", "newer format"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10))
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			header, data := copyHeader(t, p, streamA, 20), []byte(`{"format":2}`)
			if name == "refused" {
				header, data = copyHeaderOf(t, p, streamA, 20, familySubject(t, "predecessor", native.AgentInputInstruction), "INFRA"), envelopeBody(t, 20)
			}
			r.live(inheritedAfterGap(r, req.Request.Request, p, 20, 0, header, data))
			effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "")
			none[nativeclient.SendDeadLetter](t, effects)
			none[nativeclient.WaitsForNewerReader](t, effects)
			report := one[nativeclient.ReportGap](t, effects)
			if want := inheritedGapAt(p, 20); !reflect.DeepEqual(report.Gap, want) {
				t.Fatalf("the gap was reported as %+v, want %+v", report.Gap, want)
			}
			effects = r.host(report.Ticket, nativeclient.HostApplied)
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.Deliver](t, effects)
			if name == "refused" {
				namesCopy(t, one[nativeclient.SendDeadLetter](t, effects), streamA, 20)
				return
			}
			one[nativeclient.WaitsForNewerReader](t, effects)
		})
	}
}

// A connection lost while the host has the gap takes the copy behind it. The next connection's read
// sends both again, and the host gets the copy alone: within a run it is told the gap once. Catches:
// a library that tells a gap for each read that carries it.
func TestMachineInheritedGapBeforeACopyIsToldOnceAcrossAReconnect(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	serve := func(id string) []nativeclient.Effect {
		t.Helper()
		r.live(inheritedAfterGap(r, id, p, 20, 0, copyHeader(t, p, streamA, 20), envelopeBody(t, 20)))
		return inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "")
	}
	report := one[nativeclient.ReportGap](t, serve(req.Request.Request))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	none[nativeclient.Deliver](t, r.host(report.Ticket, nativeclient.HostApplied))
	again := inheritedOffer(r)
	if len(again.Request.Progress) != 0 {
		t.Fatalf("the read after the reconnect carries progress %+v past a copy the host never got", again.Request.Progress)
	}
	effects := serve(again.Request.Request)
	none[nativeclient.ReportGap](t, effects)
	if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 20 {
		t.Fatalf("the host was given copy %d, want 20", d.Copy.MailboxSeq)
	}
}

// One gap is told once in a run whichever way catch-up sends it. The host has the report of the gap
// before P's copy when the connection goes; P's project then turns private, so the next read sends a
// gap item in that copy's place. The host's answer to the first report settles the gap: the item is
// not reported, and P's progress passes it. Catches: a library that keeps what it told for one of
// the two forms alone, and one that never passes the item it does not report.
func TestMachineInheritedGapToldBeforeACopyIsNotToldAgainByAnItem(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostApplied, nativeclient.HostWait} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10))
			began := r.now
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			covered := []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}
			r.live(inheritedAfterGap(r, req.Request.Request, p, 30, 0, copyHeader(t, p, streamA, 30), envelopeBody(t, 30)))
			report := one[nativeclient.ReportGap](t, inheritedResult(r, req.Request.Request, covered, ""))
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			effects := r.host(report.Ticket, outcome)
			if outcome == nativeclient.HostWait {
				report = one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
				effects = r.host(report.Ticket, nativeclient.HostAlreadyApplied)
			}
			none[nativeclient.ReportGap](t, effects)
			again := one[nativeclient.SendInherited](t, r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
				RequestID: r.subscribe(), Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 10, TailAt: r.now, PredecessorMail: true, Registration: tailRegistration(streamA, began)},
			}}))
			r.live(inheritedGapItem(r, again.Request.Request, p, 30, 0))
			effects = inheritedResult(r, again.Request.Request, covered, "predecessor0")
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.Deliver](t, effects)
			next := one[nativeclient.SendInherited](t, effects)
			if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
				t.Fatalf("after the item in the place of a gap already told the read reports %+v, want P's progress through 30", next.Request.Progress)
			}
		})
	}
}

// A read asked again can bring gaps that were not due before, ahead of one the host was told. Each
// new one is told and the told one is not, whatever mailbox they are of. Catches: a library that
// remembers the last gap it told alone, or the last one of each mailbox.
func TestMachineInheritedGapToldStaysToldAfterOthers(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	p, q := inheritedMailbox(t, r, "predecessor"), inheritedMailbox(t, r, "predecessor0")
	after := func(id, mailbox string, seq, last uint64) {
		t.Helper()
		r.live(inheritedAfterGap(r, id, mailbox, seq, last, copyHeader(t, mailbox, streamA, seq), envelopeBody(t, seq)))
	}
	id := inheritedOffer(r).Request.Request
	after(id, p, 30, 0)
	report := one[nativeclient.ReportGap](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, ""))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	r.host(report.Ticket, nativeclient.HostApplied)
	id = inheritedOffer(r).Request.Request
	after(id, q, 24, 0)
	after(id, p, 26, 24)
	after(id, p, 30, 26)
	effects := inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}, {Session: "predecessor0", LastSeq: 24}}, "")
	for _, step := range []struct {
		mailbox string
		seq     uint64
		told    bool
	}{{q, 24, false}, {p, 26, false}, {p, 30, true}} {
		if !step.told {
			g := one[nativeclient.ReportGap](t, effects)
			if want := inheritedGapAt(step.mailbox, step.seq); !reflect.DeepEqual(g.Gap, want) {
				t.Fatalf("reported %+v, want %+v", g.Gap, want)
			}
			effects = r.host(g.Ticket, nativeclient.HostApplied)
		}
		none[nativeclient.ReportGap](t, effects)
		d := one[nativeclient.Deliver](t, effects)
		if d.Copy.MailboxSubject != step.mailbox || d.Copy.MailboxSeq != step.seq {
			t.Fatalf("the host was given copy %d of %s, want %d of %s", d.Copy.MailboxSeq, d.Copy.MailboxSubject, step.seq, step.mailbox)
		}
		effects = r.host(d.Ticket, nativeclient.HostApplied)
	}
}

// A scope change's new context reads the predecessors' mail from the start, since catch-up keeps
// their progress for each context, and meets the gap the host took from the old context. The run has
// told it, so the new context reports nothing and P's progress for it passes the item. Catches: a
// library that keeps what it told with the context that told it.
func TestMachineInheritedGapToldByTheOldContextIsNotToldByTheNew(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	o, n := r.ctx, r.sibling
	began := r.now
	p := inheritedMailbox(t, r, "predecessor")
	covered := []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}
	id := inheritedOffer(r).Request.Request
	r.live(inheritedGapItem(r, id, p, 30, 0))
	report := one[nativeclient.ReportGap](t, inheritedResult(r, id, covered, ""))
	own := one[nativeclient.SendCatchup](t, r.host(report.Ticket, nativeclient.HostApplied))
	r.readDone(own.Request.RequestID, 10, 10)

	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := one[nativeclient.SendRegistration](t, effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID, Result: &listenerwire.CatchupTailResult{
		MailboxStreamID: streamA, TailSeq: 10, TailAt: r.now, PredecessorMail: true, Registration: tailRegistration(streamA, began),
	}}})
	effects = r.registered(n, reg, 11)
	retire := one[nativeclient.SendRetirement](t, effects)
	write := one[nativeclient.WritePosition](t, effects)
	r.retirementAnswer(retire, nil)
	read := one[nativeclient.SendInherited](t, r.step(nativeclient.PositionWritten{Now: r.now, Context: n, Write: write.Write}))
	if read.Context != n || len(read.Request.Progress) != 0 {
		t.Fatalf("the read after the scope change is %+v, want the new context's from the start", read)
	}
	item := inheritedGapItem(r, read.Request.Request, p, 30, 0)
	r.step(nativeclient.LiveMessage{Now: r.now, Context: n, Header: item.header, Data: item.data})
	result := listenerwire.CatchupInheritedResult(native.InheritedReadAnswer{Request: read.Request.Request, Covered: covered, Next: "predecessor0"})
	effects = r.step(nativeclient.InheritedAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupInheritedAnswer{RequestID: read.Request.Request, Result: &result}})
	none[nativeclient.ReportGap](t, effects)
	if next := one[nativeclient.SendInherited](t, effects); !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
		t.Fatalf("the new context's next read reports %+v, want P's progress through 30", next.Request.Progress)
	}
}
