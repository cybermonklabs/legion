package nativeclient_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

var finalAnswerHeldCodes = []listenerwire.CatchupRefusalCode{
	listenerwire.CatchupRefusalNotNative,
	listenerwire.CatchupRefusalRestrictedLane,
	listenerwire.CatchupRefusalSubjectNotVisible,
	listenerwire.CatchupRefusalOtherProject,
}

var finalAnswerTerminalCodes = []listenerwire.CatchupRefusalCode{
	listenerwire.CatchupRefusalCopyNotFound,
	listenerwire.CatchupRefusalBadRequest,
}

const finalAnswerHeartbeat = 37 * time.Second

func finalAnswerPeriods(cfg *nativeclient.Config) {
	cfg.Periods.Heartbeat = finalAnswerHeartbeat
}

func finalAnswerHold(t *testing.T, r *rig, dl nativeclient.SendDeadLetter, code listenerwire.CatchupRefusalCode, first bool) nativeclient.SendDeadLetter {
	t.Helper()
	effects := r.deadLetterRefused(dl, code)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.SendInherited](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	if c := one[nativeclient.Count](t, effects); c.Reason != nativeclient.CountDeadLetterRefused || c.Detail != string(code) {
		t.Fatalf("refusal count %+v, want one count with code %s", c, code)
	}
	if first {
		if e := one[nativeclient.DeadLetterRefused](t, effects); !e.Retrying || e.MailboxSeq != dl.Request.MailboxSeq {
			t.Fatalf("unexpected-answer effect %+v, want held copy %d", e, dl.Request.MailboxSeq)
		}
	} else {
		none[nativeclient.DeadLetterRefused](t, effects)
	}
	at := r.armedAt(effects, nativeclient.TimerDeadLetter)
	if want := r.now.Add(finalAnswerHeartbeat); !at.Equal(want) {
		t.Fatalf("retry at %s, want configured heartbeat at %s", at, want)
	}
	none[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, at.Add(-time.Nanosecond)))
	again := one[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, at))
	want := dl.Request
	want.RequestID = again.Request.RequestID
	if again.Request != want || again.Request.RequestID == dl.Request.RequestID {
		t.Fatalf("retry %+v, want unchanged copy %+v under a new request id", again.Request, dl.Request)
	}
	return again
}

func finalAnswerProgress(effects []nativeclient.Effect) uint64 {
	var top uint64
	for _, e := range effects {
		var report native.ProgressReport
		switch e := e.(type) {
		case nativeclient.SendInherited:
			report = e.Request.Progress
		case nativeclient.SendTail:
			report = inheritedTailProgress(e.Request)
		}
		for _, p := range report {
			top = max(top, p.LastSeq)
		}
	}
	return top
}

func TestGoVFinalAnswerMachineClasses(t *testing.T) {
	t.Parallel()
	for _, code := range finalAnswerTerminalCodes {
		for _, own := range []bool{false, true} {
			t.Run(string(code)+map[bool]string{false: "/predecessor", true: "/own"}[own], func(t *testing.T) {
				r := newRig(t, activatedAt(10), finalAnswerPeriods)
				var dl nativeclient.SendDeadLetter
				if own {
					r.settle()
					dl = one[nativeclient.SendDeadLetter](t, r.live(republished(t, copyHeader(t, r.mailbox, streamA, 20), r.mailbox, 20, 10, []byte("not json"))))
				} else {
					_, dl = refusedInherited(r, inheritedOffer(r))
				}
				effects := r.deadLetterRefused(dl, code)
				if e := one[nativeclient.DeadLetterRefused](t, effects); e.Retrying || e.Code != code {
					t.Fatalf("terminal effect %+v", e)
				}
				if own {
					w := one[nativeclient.WritePosition](t, effects)
					if p := w.Position; p.MailboxSeq != 20 || p.ReadSeq != 20 || p.Outcome != native.OutcomeAccounted || p.SourceSeq != 10 || p.SourceStreamID != sourceStream || p.AccountedSeq != 10 || !p.AccountedAt.Equal(t0) {
						t.Fatalf("terminal position %+v, want immediate accounted write at 20 with source 10 and watermark 10@t0 kept", p)
					}
					none[nativeclient.Deliver](t, r.live(r.liveCopy(30, 20)))
					if d := one[nativeclient.Deliver](t, r.written(w.Write)); d.Copy.MailboxSeq != 30 {
						t.Fatalf("delivered %+v, want copy 30 after acknowledgement", d.Copy)
					}
				} else {
					none[nativeclient.WritePosition](t, effects)
					d := one[nativeclient.Deliver](t, effects)
					if d.Copy.MailboxSeq != 30 {
						t.Fatalf("delivered %+v, want predecessor copy 30", d.Copy)
					}
					if v := r.view(); v.MailboxSeq != 10 || v.ReadSeq != 10 || v.SourceSeq != 10 {
						t.Fatalf("predecessor exclusion moved own position: %+v", v)
					}
					next := one[nativeclient.SendInherited](t, r.host(d.Ticket, nativeclient.HostApplied))
					if !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
						t.Fatalf("completed prefix %+v, want 30", next.Request.Progress)
					}
				}
			})
		}
		t.Run(string(code)+"/sibling-preactivation", func(t *testing.T) {
			r := newRig(t, withPosition(10, 10), finalAnswerPeriods)
			id := r.connect(10).Request.RequestID
			dl := one[nativeclient.SendDeadLetter](t, r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamA, 20), r.siblingMailbox, 20, streamA, id, 10, []byte("not json"))))
			none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 30, 20)))
			effects := r.deadLetterRefused(dl, code)
			if e := one[nativeclient.DeadLetterRefused](t, effects); e.Retrying || e.Code != code {
				t.Fatalf("terminal sibling effect %+v", e)
			}
			w := one[nativeclient.WritePosition](t, effects)
			if p := w.Position; p.MailboxSeq != 10 || p.ReadSeq != 20 || p.Activated || p.Outcome != native.OutcomeAccounted || p.SourceSeq != 10 || p.SourceStreamID != sourceStream {
				t.Fatalf("terminal sibling position %+v, want own floor 10 and read_seq 20 accounted", p)
			}
			none[nativeclient.Deliver](t, effects)
			if d := one[nativeclient.Deliver](t, r.written(w.Write)); d.Copy.MailboxSeq != 30 {
				t.Fatalf("delivered %+v, want own copy 30 after acknowledgement", d.Copy)
			}
		})
	}
}

func TestGoVFinalAnswerMachineHeldHistories(t *testing.T) {
	t.Parallel()
	for _, code := range finalAnswerHeldCodes {
		for _, kind := range []string{"live", "merged", "predecessor"} {
			t.Run(string(code)+"/"+kind, func(t *testing.T) {
				configure := activatedAt(10)
				if kind == "merged" {
					configure = withPosition(10, 10)
				}
				r := newRig(t, configure, finalAnswerPeriods)
				var dl nativeclient.SendDeadLetter
				var read string
				switch kind {
				case "live":
					r.settle()
					dl = one[nativeclient.SendDeadLetter](t, r.live(republished(t, copyHeader(t, r.mailbox, streamA, 20), r.mailbox, 20, 10, []byte("not json"))))
					none[nativeclient.Deliver](t, r.live(r.liveCopy(30, 20)))
				case "merged":
					read = r.connect(10).Request.RequestID
					dl = one[nativeclient.SendDeadLetter](t, r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamA, 20), r.mailbox, 20, streamA, read, 10, []byte("not json"))))
					none[nativeclient.Deliver](t, r.live(r.catchCopy(read, r.mailbox, 30, 20)))
				case "predecessor":
					_, dl = refusedInherited(r, inheritedOffer(r))
				}
				for i := range 3 {
					dl = finalAnswerHold(t, r, dl, code, i == 0)
					if kind == "predecessor" {
						effects := r.fire(nativeclient.TimerHeartbeat, r.now)
						if p := finalAnswerProgress(effects); p != 0 {
							t.Fatalf("progress %d crossed unresolved copy 20", p)
						}
						r.tailOK(one[nativeclient.SendTail](t, effects).Request.RequestID, streamA, 10)
					}
					if v := r.view(); v.MailboxSeq != 10 || v.ReadSeq != 10 || v.SourceSeq != 10 {
						t.Fatalf("held copy moved position: %+v", v)
					}
				}
				effects := r.deadLettered(dl)
				none[nativeclient.DeadLetterRefused](t, effects)
				if kind != "predecessor" {
					w := one[nativeclient.WritePosition](t, effects)
					if p := w.Position; p.MailboxSeq != 20 || p.ReadSeq != 20 || p.Outcome != native.OutcomeRefused || p.SourceSeq != 10 {
						t.Fatalf("durable refusal wrote %+v", p)
					}
					effects = r.written(w.Write)
				} else {
					none[nativeclient.WritePosition](t, effects)
				}
				d := one[nativeclient.Deliver](t, effects)
				if d.Copy.MailboxSeq != 30 {
					t.Fatalf("delivered %+v, want copy 30 after durable success", d.Copy)
				}
				if kind == "predecessor" {
					if top := finalAnswerProgress(r.host(d.Ticket, nativeclient.HostApplied)); top != 30 {
						t.Fatalf("completed prefix %d, want 30", top)
					}
				} else {
					r.handled(effects)
				}
				if kind == "merged" {
					dl = one[nativeclient.SendDeadLetter](t, r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamA, 40), r.mailbox, 40, streamA, read, 30, []byte("not json"))))
					lost := r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbCatchup, RequestID: read})
					dl = finalAnswerHold(t, r, dl, code, true)
					w := one[nativeclient.WritePosition](t, r.deadLettered(dl))
					r.written(w.Write)
					at := r.armedAt(lost, nativeclient.TimerCatchup)
					if r.now.After(at) {
						at = r.now
					}
					next := one[nativeclient.SendCatchup](t, r.fire(nativeclient.TimerCatchup, at))
					if next.Request.ReadSeq == nil || *next.Request.ReadSeq != 40 {
						t.Fatalf("retry read %+v, want completed prefix at 40", next.Request)
					}
				}
			})
		}
	}
}

func TestGoVFinalAnswerMachineACopyMetAgainInOneRunAddsNoError(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10), finalAnswerPeriods)
	r.settle()
	header := copyHeader(t, r.mailbox, streamA, 20)
	dl := one[nativeclient.SendDeadLetter](t, r.live(republished(t, header, r.mailbox, 20, 10, []byte("not json"))))
	dl = finalAnswerHold(t, r, dl, listenerwire.CatchupRefusalNotNative, true)
	effects := r.deadLetterRefused(dl, listenerwire.CatchupRefusalUnknown)
	none[nativeclient.DeadLetterRefused](t, effects)
	none[nativeclient.WritePosition](t, effects)
	read := one[nativeclient.SendCatchup](t, r.tailOK(one[nativeclient.SendTail](t, effects).Request.RequestID, streamA, 20)).Request
	if from := cursorOf(read); from != 10 {
		t.Fatalf("the read after the recheck starts from %d, want 10, below the held copy", from)
	}
	dl = one[nativeclient.SendDeadLetter](t, r.live(serviceFrame(t, header, r.mailbox, 20, streamA, read.RequestID, 10, []byte("not json"))))
	dl = finalAnswerHold(t, r, dl, listenerwire.CatchupRefusalOtherProject, false)
	if w := one[nativeclient.WritePosition](t, r.deadLettered(dl)); w.Position.MailboxSeq != 20 || w.Position.Outcome != native.OutcomeRefused {
		t.Fatalf("durable refusal wrote %+v, want copy 20 refused", w.Position)
	}
}

func TestGoVFinalAnswerMachineAReturnToAContextLogsItsHeldCopyAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9), finalAnswerPeriods)
	r.settle()
	a, b := r.ctx, r.sibling
	header, body := copyHeader(t, r.mailbox, streamA, 10), []byte("not json")
	dl := one[nativeclient.SendDeadLetter](t, r.live(republished(t, header, r.mailbox, 10, 9, body)))
	finalAnswerHold(t, r, dl, listenerwire.CatchupRefusalNotNative, true)
	left := accessChange(r, a, accessPerson(b))
	none[nativeclient.ResumeContext](t, accessChange(r, b, accessPerson(a)))
	one[nativeclient.ResumeContext](t, r.fire(nativeclient.TimerHandover, r.armedAt(left, nativeclient.TimerHandover)))
	read := accessRead(r, accessResume(r, activatedPosition(a, 9), 30), a)
	dl = one[nativeclient.SendDeadLetter](t, r.live(serviceFrame(t, header, r.mailbox, 10, streamA, read, 0, body)))
	finalAnswerHold(t, r, dl, listenerwire.CatchupRefusalNotNative, true)
}

func TestGoVFinalAnswerMachineRoleIndependent(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10, finalAnswerPeriods)
	r.connect()
	refused := r.liveCopy(4, 3)
	refused.data = []byte("not json")
	dl := one[nativeclient.SendDeadLetter](t, r.run(r.live(refused)))
	finalAnswerHold(t, r.rig, dl, listenerwire.CatchupRefusalNotNative, true)
	seen := r.run(r.live(r.liveRole(roleCopy(11, 10))))
	if d := one[nativeclient.Deliver](t, seen); d.Copy.MailboxSeq != 11 {
		t.Fatalf("delivered %+v, want role copy 11 while own copy 4 is held", d.Copy)
	}
	one[nativeclient.SendReceipt](t, seen)
	if v := r.view(); v.MailboxSeq != 3 {
		t.Fatalf("session position %d crossed held copy 4, want 3", v.MailboxSeq)
	}
}
