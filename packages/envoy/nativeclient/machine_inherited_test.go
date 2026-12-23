package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func inheritedOffer(r *rig) nativeclient.SendInherited {
	r.t.Helper()
	id := r.subscribe()
	return one[nativeclient.SendInherited](r.t, r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: id, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: r.view().ReadSeq, TailAt: r.now, PredecessorMail: true, Registration: tailRegistration(streamA, r.now)},
	}}))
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
			req := inheritedOffer(r)
			p := inheritedMailbox(t, r, "predecessor")
			p0 := inheritedMailbox(t, r, "predecessor0")
			for _, frame := range []message{r.catchCopy(req.Request.Request, p, 20, 0), r.catchCopy(req.Request.Request, p, 30, 20)} {
				none[nativeclient.Deliver](t, r.live(frame))
			}
			effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, "predecessor0")
			for _, seq := range []uint64{20, 30} {
				d := one[nativeclient.Deliver](t, effects)
				if d.Copy.MailboxSeq != seq {
					t.Fatalf("inherited host order: got %d, want %d", d.Copy.MailboxSeq, seq)
				}
				effects = r.host(d.Ticket, nativeclient.HostApplied)
				none[nativeclient.WritePosition](t, effects)
				if v := r.view(); v.ReadSeq != 10 || v.MailboxSeq != 10 {
					t.Fatalf("predecessor entered native positions: %+v", v)
				}
			}
			next := one[nativeclient.SendInherited](t, effects)
			if next.Request.From != "predecessor0" || !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
				t.Fatalf("inherited continuation/progress: %+v", next.Request)
			}
			r.live(r.catchCopy(next.Request.Request, p0, 40, 0))
			d := one[nativeclient.Deliver](t, inheritedResult(r, next.Request.Request, []native.PredecessorSeq{{Session: "predecessor0", LastSeq: 40}}, ""))
			effects = r.host(d.Ticket, nativeclient.HostAlreadyApplied)
			none[nativeclient.WritePosition](t, effects)
			own := one[nativeclient.SendCatchup](t, effects)
			r.readDone(own.Request.RequestID, 10, 10)
			tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
			if !slices.Equal(inheritedTailProgress(tail.Request), native.ProgressReport{{Session: "predecessor0", LastSeq: 40}}) {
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

func TestMachineInheritedRefusalWaitsForAcknowledgementWithoutPositionWrite(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r)
	p := inheritedMailbox(t, r, "predecessor")
	origin := familySubject(t, "predecessor", native.AgentInputInstruction)
	r.live(serviceFrame(t, copyHeaderOf(t, p, streamA, 20, origin, "INFRA"), p, 20, streamA, req.Request.Request, 0, envelopeBody(t, 20)))
	effects := inheritedResult(r, req.Request.Request, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "predecessor0")
	d := one[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendInherited](t, effects)
	if d.Request.Reason != nativeclient.CountAgentInputRefused || d.Request.MailboxSeq != 20 {
		t.Fatalf("inherited family refusal: %+v", d.Request)
	}
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	if len(inheritedTailProgress(tail.Request)) != 0 {
		t.Fatalf("progress passed refusal before acknowledgement: %+v", tail.Request.Progress)
	}
	r.tailOK(tail.Request.RequestID, streamA, 10)
	effects = r.step(nativeclient.DeadLetterAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupDeadLetterAnswer{RequestID: d.Request.RequestID, Result: &listenerwire.CatchupRecordResult{RecordSeq: 50}}})
	none[nativeclient.WritePosition](t, effects)
	next := one[nativeclient.SendInherited](t, effects)
	if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) || r.view().ReadSeq != 10 || r.view().MailboxSeq != 10 {
		t.Fatalf("acknowledged refusal changed positions or lost progress: %+v; %+v", next.Request, r.view())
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
