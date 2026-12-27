package nativeclient_test

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type accessChain struct {
	*rig
	began   time.Time
	reports []string
	copies  []string
	reads   []nativeclient.SendInherited
	effects []nativeclient.Effect
}

func (z *accessChain) see(effects []nativeclient.Effect) []nativeclient.Effect {
	z.t.Helper()
	out := slices.Clone(effects)
	for i := 0; i < len(out); i++ {
		switch e := out[i].(type) {
		case nativeclient.ReportGap:
			z.reports = append(z.reports, e.Context)
		case nativeclient.Deliver:
			z.copies = append(z.copies, e.Context)
		case nativeclient.SendInherited:
			z.reads = append(z.reads, e)
		case nativeclient.WritePosition:
			out = append(out, z.step(nativeclient.PositionWritten{Now: z.now, Context: e.Context, Write: e.Write})...)
		}
	}
	z.effects = append(z.effects, out...)
	return out
}

func (z *accessChain) change(from, to string) {
	z.t.Helper()
	z.see(accessChange(z.rig, from, accessPerson(to)))
}

func (z *accessChain) register(cid string, seq uint64) {
	z.t.Helper()
	effects := z.see(z.step(nativeclient.Subscribed{Now: z.now, Context: cid}))
	reg := one[nativeclient.SendRegistration](z.t, effects)
	z.see(z.step(nativeclient.TailAnswer{Now: z.now, Context: cid, Answer: listenerwire.CatchupTailAnswer{RequestID: one[nativeclient.SendTail](z.t, effects).Request.RequestID, Result: &listenerwire.CatchupTailResult{
		MailboxStreamID: streamA, TailSeq: 10, TailAt: z.now, PredecessorMail: true, Registration: tailRegistration(streamA, z.began),
	}}}))
	z.see(z.registered(cid, reg, seq))
}

func (z *accessChain) readsOf(cid string) []nativeclient.SendInherited {
	return slices.DeleteFunc(slices.Clone(z.reads), func(e nativeclient.SendInherited) bool { return e.Context != cid })
}

func TestAccessChangeChainTellsAPredecessorsGapOnceSavedAndNeverStalls(t *testing.T) {
	covered := []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}
	for _, form := range []string{"item", "copy"} {
		for _, middle := range []string{"registered", "not registered", "never connected"} {
			for _, order := range []string{"wait first", "wait while read", "error while read", "applied while read"} {
				t.Run(form+"/"+middle+"/"+order, func(t *testing.T) {
					z := &accessChain{rig: newRig(t, activatedAt(10))}
					a, b, c := z.ctx, z.sibling, contextID(t, "scope-third")
					z.began = z.now
					p := inheritedMailbox(t, z.rig, "predecessor")
					frame := func(id string) message {
						if form == "item" {
							return inheritedGapItem(z.rig, id, p, 30, 0)
						}
						return inheritedAfterGap(z.rig, id, p, 30, 0, copyHeader(t, p, streamA, 30), envelopeBody(t, 30))
					}
					id := inheritedOffer(z.rig).Request.Request
					z.live(frame(id))
					open := one[nativeclient.ReportGap](t, z.see(inheritedResult(z.rig, id, covered, "")))
					if order == "wait first" {
						z.see(z.host(open.Ticket, nativeclient.HostWait))
					}
					z.change(a, b)
					switch middle {
					case "registered":
						z.register(b, 11)
					case "not registered":
						z.see(z.step(nativeclient.Subscribed{Now: z.now, Context: b}))
					}
					z.change(b, c)
					z.register(c, 12)
					if order != "wait first" {
						if n := len(z.readsOf(c)); n != 0 {
							t.Fatalf("C sent %d reads while A's report is open", n)
						}
						outcome := map[string]nativeclient.HostOutcome{"wait while read": nativeclient.HostWait, "error while read": nativeclient.HostError, "applied while read": nativeclient.HostApplied}[order]
						z.see(z.host(open.Ticket, outcome))
					}
					reads := z.readsOf(c)
					if len(reads) != 1 {
						t.Fatalf("C sent %d reads after A's answer %s, want one", len(reads), order)
					}
					m := frame(reads[0].Request.Request)
					z.see(z.step(nativeclient.LiveMessage{Now: z.now, Context: c, Header: m.header, Data: m.data}))
					result := listenerwire.CatchupInheritedResult(native.InheritedReadAnswer{Request: reads[0].Request.Request, Covered: covered, Next: "predecessor0"})
					effects := z.see(z.step(nativeclient.InheritedAnswer{Now: z.now, Context: c, Answer: listenerwire.CatchupInheritedAnswer{RequestID: reads[0].Request.Request, Result: &result}}))
					want := []string{a}
					if order != "applied while read" {
						want = []string{a, c}
						g := one[nativeclient.ReportGap](t, effects)
						if g.Gap.MailboxSubject != p || g.Gap.MailboxSeq != 30 || g.Gap.Kind != native.GapKindRetention {
							t.Fatalf("C reported %+v", g.Gap)
						}
						effects = z.see(z.step(nativeclient.HostAnswer{Now: z.now, Context: c, Ticket: g.Ticket, Outcome: nativeclient.HostApplied}))
					}
					if form == "copy" {
						d := one[nativeclient.Deliver](t, effects)
						if d.Context != c || d.Copy.MailboxSeq != 30 {
							t.Fatalf("delivery %+v, want P30 in C", d)
						}
						z.see(z.step(nativeclient.HostAnswer{Now: z.now, Context: c, Ticket: d.Ticket, Outcome: nativeclient.HostApplied}))
					}
					reads = z.readsOf(c)
					if len(reads) != 2 || reads[1].Request.From != "predecessor0" || !slices.Equal(reads[1].Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 30}}) {
						t.Fatalf("C's reads %+v, want progress through P30", reads)
					}
					for _, cid := range []string{a, b} {
						z.see(z.step(nativeclient.TimerFired{Now: z.now.Add(time.Hour), Timer: nativeclient.Timer{Kind: nativeclient.TimerHost, Context: cid}}))
					}
					if !slices.Equal(z.reports, want) {
						t.Fatalf("reports %v, want %v", z.reports, want)
					}
					if form == "copy" && !slices.Equal(z.copies, []string{c}) || form == "item" && len(z.copies) != 0 {
						t.Fatalf("copies reached contexts %v", z.copies)
					}
					if middle == "never connected" {
						if retired := contextsOf(all[nativeclient.SendRetirement](z.effects)); !slices.Equal(retired, []string{a}) {
							t.Fatalf("retired %v, want A alone before B connects", retired)
						}
						z.see(z.step(nativeclient.Subscribed{Now: z.now, Context: b}))
					}
					retired := contextsOf(all[nativeclient.SendRetirement](z.effects))
					slices.Sort(retired)
					if want := sorted(a, b); !slices.Equal(retired, want) {
						t.Fatalf("retired %v, want each earlier context once: %v", retired, want)
					}
				})
			}
		}
	}
}

const accessTopic = "notifications.agent.INFRA.s2"

func accessContext(id string, projects, topics []string) nativeclient.ContextConfig {
	return nativeclient.ContextConfig{ID: id, Scope: native.ProjectScopePerson, Projects: projects, Topics: topics}
}

func accessPerson(id string) nativeclient.ContextConfig {
	return accessContext(id, []string{"INFRA"}, []string{originTopic})
}

func accessChange(r *rig, from string, to nativeclient.ContextConfig) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.ChangeScope{Now: r.now, From: from, To: to})
}

func accessRegister(r *rig, cid string, seq uint64, stream string, tail uint64) []nativeclient.Effect {
	r.t.Helper()
	out := r.step(nativeclient.Subscribed{Now: r.now, Context: cid})
	reg := one[nativeclient.SendRegistration](r.t, out)
	check := one[nativeclient.SendTail](r.t, out).Request.RequestID
	out = append(out, r.step(nativeclient.TailAnswer{Now: r.now, Context: cid, Answer: listenerwire.CatchupTailAnswer{
		RequestID: check,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: stream, TailSeq: tail, TailAt: r.now, Registration: r.registrationOf(cid)},
	}})...)
	out = append(out, r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: cid, RequestID: reg.Request.RequestID, Result: &listenerwire.CatchupRegisterResult{
		Commit: commitOf(reg.Request, seq, tail, r.now), MailboxStreamID: stream, AccountedSeq: tail, AccountedAt: r.now,
	}})...)
	for i := 0; i < len(out); i++ {
		if w, ok := out[i].(nativeclient.WritePosition); ok && w.Context == cid {
			out = append(out, r.step(nativeclient.PositionWritten{Now: r.now, Context: cid, Write: w.Write})...)
		}
	}
	return out
}

func accessMove(r *rig, from string, to nativeclient.ContextConfig, seq uint64) []nativeclient.Effect {
	r.t.Helper()
	return append(accessChange(r, from, to), accessRegister(r, to.ID, seq, streamA, 12)...)
}

func accessReads(effects []nativeclient.Effect, cid string) []nativeclient.SendCatchup {
	return slices.DeleteFunc(all[nativeclient.SendCatchup](effects), func(e nativeclient.SendCatchup) bool { return e.Context != cid })
}

func accessRead(r *rig, effects []nativeclient.Effect, cid string) string {
	r.t.Helper()
	reads := accessReads(effects, cid)
	if len(reads) != 1 {
		r.t.Fatalf("context %s sent %d reads, want one; effects: %s", cid, len(reads), show(effects))
	}
	return reads[0].Request.RequestID
}

func accessDone(r *rig, cid, id, stream string, tail, last uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.CatchupAnswer{Now: r.now, Context: cid, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: id,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: stream, TailSeq: tail, TailAt: r.now, LastFrameSeq: last},
	}})
}

func accessDrain(r *rig, effects []nativeclient.Effect) []nativeclient.Deliver {
	r.t.Helper()
	var got []nativeclient.Deliver
	for i := 0; i < len(effects); i++ {
		switch e := effects[i].(type) {
		case nativeclient.Deliver:
			got = append(got, e)
			effects = append(effects, r.hostOf(e.Context, e.Ticket, nativeclient.HostApplied)...)
		case nativeclient.WritePosition:
			effects = append(effects, r.step(nativeclient.PositionWritten{Now: r.now, Context: e.Context, Write: e.Write})...)
		}
	}
	return got
}

func accessWant(t *testing.T, got []nativeclient.Deliver, cid string, want ...uint64) {
	t.Helper()
	var seqs []uint64
	for _, d := range got {
		if d.Context != cid {
			t.Fatalf("copy %d went to context %s, want %s", d.Copy.MailboxSeq, d.Context, cid)
		}
		seqs = append(seqs, d.Copy.MailboxSeq)
	}
	if !slices.Equal(seqs, want) {
		t.Fatalf("the host got copies %v, want %v", seqs, want)
	}
}

func accessHeld(t *testing.T) (*rig, nativeclient.Deliver) {
	t.Helper()
	r := newRig(t, activatedAt(9))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
	none[nativeclient.Deliver](t, r.live(r.liveCopy(11, 10)))
	r.host(d.Ticket, nativeclient.HostWait)
	return r, d
}

func accessLater(r *rig, cid, id string, seq uint64) []nativeclient.Effect {
	r.t.Helper()
	mailbox := mailboxOf(r.t, cid)
	contexts, err := native.SessionContextsHeaderValue(sorted(r.ctx, r.sibling, contextID(r.t, "scope-third")), contextCap)
	if err != nil {
		r.t.Fatal(err)
	}
	stored := copyHeader(r.t, r.mailbox, streamA, seq)
	stored[native.HeaderSessionContexts] = []string{contexts}
	return r.liveOn(cid, serviceFrame(r.t, stored, mailbox, seq, streamA, id, 0, envelopeBody(r.t, seq)))
}

func TestAccessChangeDoesNotWaitForAWait(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before", "during"} {
		for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostError} {
			t.Run(when+"/"+string(outcome), func(t *testing.T) {
				t.Parallel()
				r := newRig(t, activatedAt(9))
				r.settle()
				d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
				var effects []nativeclient.Effect
				if when == "before" {
					r.host(d.Ticket, outcome)
					effects = accessMove(r, r.ctx, accessPerson(r.sibling), 20)
				} else {
					if got := accessReads(accessMove(r, r.ctx, accessPerson(r.sibling), 20), r.sibling); len(got) != 0 {
						t.Fatal("the new context read while the old call was open")
					}
					effects = r.host(d.Ticket, outcome)
				}
				accessRead(r, effects, r.sibling)
				for _, w := range all[nativeclient.WritePosition](effects) {
					if w.Context == r.ctx {
						t.Fatalf("the old position passed the waiting copy: %+v", w.Position)
					}
				}
				if ret := one[nativeclient.SendRetirement](t, effects); ret.Context != r.ctx {
					t.Fatalf("retired %s, want the old context", ret.Context)
				}
				none[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.now.Add(time.Hour)))
			})
		}
	}
}

func TestAccessChangeTwiceWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{true, false} {
		t.Run(map[bool]string{true: "middle registered", false: "middle unregistered"}[registered], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			a, b, c := r.ctx, r.sibling, contextID(t, "scope-third")
			d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
			if registered {
				accessMove(r, a, accessPerson(b), 20)
			} else {
				accessChange(r, a, accessPerson(b))
			}
			if got := accessReads(accessMove(r, b, accessPerson(c), 21), c); len(got) != 0 {
				t.Fatal("C read while A's call was open")
			}
			w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
			if w.Context != a || w.Position.MailboxSeq != 10 {
				t.Fatalf("write %+v, want A's receipt of copy 10", w)
			}
			accessRead(r, r.written(w.Write), c)
		})
	}
}

func TestAccessChangeWaitsForALossTheFirstContextLearnsLate(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	a, b, c := r.ctx, r.sibling, contextID(t, "scope-third")
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	accessChange(r, a, accessPerson(b))
	report := one[nativeclient.ReportGap](t, r.tailOK(tail.Request.RequestID, streamB, 4))
	if report.Context != a || report.Gap.Kind != native.GapKindStreamReplaced {
		t.Fatalf("report %+v, want the first context's stream_replaced", report)
	}
	effects := append(accessChange(r, b, accessPerson(c)), accessRegister(r, c, 21, streamB, 4)...)
	if got := accessReads(effects, c); len(got) != 0 {
		t.Fatalf("the last context read %+v while the first one's report was open", got)
	}
	w := one[nativeclient.WritePosition](t, r.host(report.Ticket, nativeclient.HostApplied))
	accessRead(r, r.written(w.Write), c)
}

func TestAccessChangeANeverConnectedMiddleContextHoldsUpNothing(t *testing.T) {
	t.Parallel()
	r, d := accessHeld(t)
	a, b, c := r.ctx, r.sibling, contextID(t, "scope-third")
	accessChange(r, a, accessPerson(b))
	effects := accessMove(r, b, accessPerson(c), 21)
	if retired := contextsOf(all[nativeclient.SendRetirement](effects)); !slices.Equal(retired, []string{a}) {
		t.Fatalf("retired %v once C was registered, want A alone: B never connected", retired)
	}
	got := accessDrain(r, accessLater(r, c, accessRead(r, effects, c), 12))
	accessWant(t, got, c, 10, 11, 12)
	if got[0].Copy.PublicationDigest != d.Copy.PublicationDigest {
		t.Fatalf("copy 10 came with digest %s, want %s", got[0].Copy.PublicationDigest, d.Copy.PublicationDigest)
	}
	if retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.Subscribed{Now: r.now, Context: b})); retire.Context != b {
		t.Fatalf("retired %s once B connected, want B", retire.Context)
	}
}

func TestAccessChangeWaitsTwoHeartbeatsForAnOwedWrite(t *testing.T) {
	t.Parallel()
	owed := func(t *testing.T) (*rig, uint64, []nativeclient.Effect) {
		t.Helper()
		r := newRig(t, activatedAt(9))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		effects := accessMove(r, r.ctx, accessPerson(r.sibling), 20)
		if got := accessReads(effects, r.sibling); len(got) != 0 {
			t.Fatalf("the new context read %+v before the owed write ended", got)
		}
		return r, w.Write, effects
	}
	ended := func(t *testing.T, r *rig, write uint64, effects []nativeclient.Effect) {
		t.Helper()
		if stop := one[nativeclient.StopPositionWrites](t, effects); stop.Context != r.ctx {
			t.Fatalf("stopped the writes of %s, want the old context's", stop.Context)
		}
		accessRead(r, effects, r.sibling)
		if from := cursorOf(accessReads(effects, r.sibling)[0].Request); from != 0 {
			t.Fatalf("the new context reads from %d, want 0: no write of copy 10 is confirmed", from)
		}
		late := r.written(write)
		wantCounts(t, late, nativeclient.CountStaleAnswer)
		none[nativeclient.WritePosition](t, r.fire(nativeclient.TimerWrite, r.now.Add(time.Hour)))
	}
	t.Run("confirmed within the bound", func(t *testing.T) {
		t.Parallel()
		r, write, _ := owed(t)
		r.now = r.now.Add(2*nativeclient.DefaultHeartbeat - time.Nanosecond)
		effects := r.written(write)
		none[nativeclient.StopPositionWrites](t, effects)
		accessRead(r, effects, r.sibling)
	})
	t.Run("never confirmed", func(t *testing.T) {
		t.Parallel()
		r, write, effects := owed(t)
		at := r.armedAt(effects, nativeclient.TimerHandover)
		if !at.Equal(r.now.Add(2 * nativeclient.DefaultHeartbeat)) {
			t.Fatalf("the wait ends at %s, want two heartbeats after the change", at)
		}
		if early := r.fire(nativeclient.TimerHandover, at.Add(-time.Nanosecond)); len(early) != 0 {
			t.Fatalf("the wait ended early: %s", show(early))
		}
		ended(t, r, write, r.fire(nativeclient.TimerHandover, at))
	})
	t.Run("the connection ended during the change", func(t *testing.T) {
		t.Parallel()
		r, write, _ := owed(t)
		ended(t, r, write, r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx}))
	})
	t.Run("the connection ended before the change", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(9))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		ended(t, r, w.Write, accessMove(r, r.ctx, accessPerson(r.sibling), 20))
	})
	t.Run("an open call answered past the bound", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(9))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		at := r.armedAt(accessMove(r, r.ctx, accessPerson(r.sibling), 20), nativeclient.TimerHandover)
		if got := accessReads(r.fire(nativeclient.TimerHandover, at), r.sibling); len(got) != 0 {
			t.Fatal("the new context read while the old context's call was open")
		}
		effects := r.host(d.Ticket, nativeclient.HostApplied)
		if w := one[nativeclient.WritePosition](t, effects); w.Context != r.ctx || w.Position.MailboxSeq != 10 {
			t.Fatalf("write %+v, want the old context's receipt of copy 10 sent once", w)
		}
		one[nativeclient.StopPositionWrites](t, effects)
		accessRead(r, effects, r.sibling)
	})
}

func TestAccessChangeWaitsTwoHeartbeatsForAnOwedDeadLetter(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{"", listenerwire.CatchupRefusalSubjectNotVisible} {
		t.Run(cmp.Or(string(code), "no answer"), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			dl := one[nativeclient.SendDeadLetter](t, r.live(republished(t, copyHeader(t, r.mailbox, streamA, 10), r.mailbox, 10, 9, []byte("not json"))))
			if code != "" {
				none[nativeclient.WritePosition](t, r.deadLetterRefused(dl, code))
			}
			effects := accessMove(r, r.ctx, accessPerson(r.sibling), 20)
			if got := accessReads(effects, r.sibling); len(got) != 0 {
				t.Fatal("the new context read before the owed dead letter ended")
			}
			effects = r.fire(nativeclient.TimerHandover, r.armedAt(effects, nativeclient.TimerHandover))
			none[nativeclient.SendDeadLetter](t, effects)
			none[nativeclient.WritePosition](t, effects)
			accessRead(r, effects, r.sibling)
			late := r.deadLettered(dl)
			wantCounts(t, late, nativeclient.CountStaleAnswer)
			none[nativeclient.SendDeadLetter](t, r.fire(nativeclient.TimerDeadLetter, r.now.Add(time.Hour)))
		})
	}
}

func TestAccessChangeStaysOpenUntilAStreamLossIsSaved(t *testing.T) {
	t.Parallel()
	r, _ := accessHeld(t)
	o, n := r.ctx, r.sibling
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	none[nativeclient.ReportGap](t, r.tailOK(tail.Request.RequestID, streamB, 4))
	report := one[nativeclient.ReportGap](t, accessChange(r, o, accessPerson(n)))
	effects := accessRegister(r, n, 20, streamB, 4)
	for range 3 {
		if report.Context != o || report.Gap.Kind != native.GapKindStreamReplaced || report.Gap.MailboxStreamID != streamB {
			t.Fatalf("report %+v, want the old context's stream_replaced", report)
		}
		if len(accessReads(effects, n)) != 0 || len(all[nativeclient.SendRetirement](effects)) != 0 {
			t.Fatalf("the change went on before the host saved the loss: %s", show(effects))
		}
		effects = r.host(report.Ticket, nativeclient.HostWait)
		at := r.armedAt(effects, nativeclient.TimerHost)
		effects = r.fire(nativeclient.TimerHost, at)
		report = one[nativeclient.ReportGap](t, effects)
	}
	w := one[nativeclient.WritePosition](t, r.host(report.Ticket, nativeclient.HostApplied))
	accessWant(t, accessDrain(r, r.written(w.Write)), n, 10, 11)
	if v, _ := r.m.View(n); v.MailboxStreamID != streamB || v.MailboxSeq != 0 || v.ReadSeq != 0 {
		t.Fatalf("copies of the earlier stream moved the new context to %+v", v)
	}
}

func TestAccessChangeTheNewContextTellsAnUnsavedStoredMarkerAgain(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostError} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			marker := gapHeader(streamA, native.GapKindRetention)
			report := one[nativeclient.ReportGap](t, r.live(republished(t, marker, r.mailbox, 10, 9, nil)))
			r.host(report.Ticket, outcome)
			o, n := r.ctx, r.sibling
			effects := accessMove(r, o, accessPerson(n), 20)
			for _, w := range all[nativeclient.WritePosition](effects) {
				if w.Context == o {
					t.Fatalf("the old position passed the marker the host did not save: %+v", w.Position)
				}
			}
			if retire := one[nativeclient.SendRetirement](t, effects); retire.Context != o {
				t.Fatalf("retired %s, want the old context", retire.Context)
			}
			again := one[nativeclient.ReportGap](t, r.liveOn(n, serviceFrame(t, marker, r.mailbox, 10, streamA, accessRead(r, effects, n), 0, nil)))
			if again.Context != n || again.Gap.Kind != native.GapKindRetention || again.Gap.MailboxSubject != r.mailbox || again.Gap.MailboxSeq != 10 {
				t.Fatalf("report %+v, want the new context's of the old mailbox's marker at 10", again)
			}
		})
	}
}

func TestAccessChangeHandsOverEachRoleMailboxByItself(t *testing.T) {
	t.Parallel()
	hold := func(r *roleRig, cid string) []nativeclient.Effect {
		r.t.Helper()
		return r.step(nativeclient.RoleHeld{Now: r.now, Context: cid, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
			roleProject: {HandledPosition: 10, ExpiryFloor: 10},
		})})
	}
	owed := func(t *testing.T) (*roleRig, nativeclient.SendReceipt, []nativeclient.Effect) {
		t.Helper()
		r := newRoleRig(t, 10)
		r.items = []stored{roleCopy(15, 10)}
		receipt := r.wantReceipt(r.connect(), 15)
		r.holdReads = true
		effects := accessChange(r.rig, r.ctx, accessPerson(r.sibling))
		none[nativeclient.SendRoleCatchup](t, hold(r, r.sibling))
		registered := accessRegister(r.rig, r.sibling, 20, streamA, 15)
		accessRead(r.rig, registered, r.sibling)
		none[nativeclient.SendRoleCatchup](t, registered)
		none[nativeclient.SendRetirement](t, registered)
		return r, receipt, effects
	}
	handed := func(t *testing.T, r *roleRig, effects []nativeclient.Effect) {
		t.Helper()
		if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != r.sibling || read.Request.Position != 10 {
			t.Fatalf("role read %+v, want the new context's from the handled position 10", read)
		}
		if retire := one[nativeclient.SendRetirement](t, effects); retire.Context != r.ctx {
			t.Fatalf("retired %s, want the old context", retire.Context)
		}
	}
	t.Run("an owed receipt that is durable", func(t *testing.T) {
		t.Parallel()
		r, receipt, _ := owed(t)
		handed(t, r, r.answer(receipt, success(15, 15)))
	})
	t.Run("an owed receipt with no answer", func(t *testing.T) {
		t.Parallel()
		r, receipt, effects := owed(t)
		at := r.armedAt(effects, nativeclient.TimerHandover)
		none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerHandover, at.Add(-time.Nanosecond)))
		handed(t, r, r.fireRole(nativeclient.TimerHandover, at))
		wantCounts(t, r.answer(receipt, success(15, 15)), nativeclient.CountStaleAnswer)
	})
	t.Run("a second role that owes nothing", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.items = []stored{roleCopy(15, 10)}
		r.wantReceipt(r.connect(), 15)
		r.holdReads = true
		second := heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})
		second.Role = "reviewer"
		one[nativeclient.SendRoleCatchup](t, r.step(nativeclient.RoleHeld{Now: r.now, Context: r.ctx, Role: second}))
		accessChange(r.rig, r.ctx, accessPerson(r.sibling))
		effects := append(hold(r, r.sibling), r.step(nativeclient.RoleHeld{Now: r.now, Context: r.sibling, Role: second})...)
		effects = append(effects, accessRegister(r.rig, r.sibling, 20, streamA, 15)...)
		if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != r.sibling || read.Request.Role != second.Role {
			t.Fatalf("role read %+v, want the new context's of the second role alone", read)
		}
	})
	t.Run("an owed receipt of a role the new context does not hold", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.items = []stored{roleCopy(15, 10)}
		receipt := r.wantReceipt(r.connect(), 15)
		r.holdReads = true
		accessChange(r.rig, r.ctx, accessPerson(r.sibling))
		retire := one[nativeclient.SendRetirement](t, accessRegister(r.rig, r.sibling, 20, streamA, 15))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		if end := one[nativeclient.Close](t, r.answer(receipt, success(15, 15))); end.Context != r.ctx {
			t.Fatalf("closed %s once its receipt was durable, want the old context", end.Context)
		}
	})
	t.Run("the connection of an owed receipt ended", func(t *testing.T) {
		t.Parallel()
		r, _, _ := owed(t)
		effects := r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != r.sibling || read.Request.Position != 10 {
			t.Fatalf("role read %+v, want the new context's from the handled position 10", read)
		}
	})
	for _, when := range []string{"before", "during"} {
		t.Run("a copy that waits "+when+" the change", func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.connect()
			r.holdReads = true
			d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
			if when == "before" {
				r.host(d.Ticket, nativeclient.HostWait)
			}
			accessChange(r.rig, r.ctx, accessPerson(r.sibling))
			effects := append(hold(r, r.sibling), accessRegister(r.rig, r.sibling, 20, streamA, 11)...)
			if when == "during" {
				none[nativeclient.SendRoleCatchup](t, effects)
				effects = r.host(d.Ticket, nativeclient.HostWait)
			}
			none[nativeclient.SendReceipt](t, effects)
			if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != r.sibling || read.Request.Position != 10 {
				t.Fatalf("role read %+v, want the new context's from the handled position 10", read)
			}
			none[nativeclient.Deliver](t, r.fireRole(nativeclient.TimerHost, r.now.Add(time.Hour)))
		})
	}
}

func TestAccessChangeARoleAnswerPastTheDeadlineMakesNoReceipt(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostUnopened, nativeclient.HostApplied} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.connect()
			r.holdReads = true
			d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
			accessChange(r.rig, r.ctx, accessPerson(r.sibling))
			effects := r.step(nativeclient.RoleHeld{Now: r.now, Context: r.sibling, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
				roleProject: {HandledPosition: 10, ExpiryFloor: 10},
			})})
			effects = append(effects, accessRegister(r.rig, r.sibling, 20, streamA, 11)...)
			effects = append(effects, r.fireRole(nativeclient.TimerHandover, r.now.Add(2*nativeclient.DefaultHeartbeat))...)
			none[nativeclient.SendRoleCatchup](t, effects)
			effects = r.host(d.Ticket, outcome)
			none[nativeclient.SendReceipt](t, effects)
			if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != r.sibling || read.Request.Position != 10 {
				t.Fatalf("role read %+v, want the new context's from the handled position 10", read)
			}
		})
	}
}

func TestAccessChangeANewerClaimEndsTheOldContextsRoleWork(t *testing.T) {
	t.Parallel()
	const pending = "the receipt has no answer"
	for _, state := range []string{string(nativeclient.HostUnopened), string(nativeclient.HostApplied), pending} {
		for _, named := range []bool{true, false} {
			t.Run(state+map[bool]string{true: ", the claim names the project", false: ", the claim leaves the project out"}[named], func(t *testing.T) {
				t.Parallel()
				r := newRoleRig(t, 10)
				r.connect()
				r.holdReads = true
				project := listenerwire.RoleClaimProject{HandledPosition: 10, ExpiryFloor: 10}
				r.claimProjects(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: project, "DOCS": project})
				d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
				if state == pending {
					one[nativeclient.SendReceipt](t, r.host(d.Ticket, nativeclient.HostApplied))
				}
				accessChange(r.rig, r.ctx, accessPerson(r.sibling))
				claim := map[string]listenerwire.RoleClaimProject{"DOCS": project}
				if named {
					claim[roleProject] = project
				}
				effects := r.step(nativeclient.RoleHeld{Now: r.now, Context: r.sibling, Role: heldRole(2, 1, claim)})
				effects = append(effects, accessRegister(r.rig, r.sibling, 20, streamA, 11)...)
				if state == pending {
					if at, armed := r.inv.armed[nativeclient.Timer{Kind: nativeclient.TimerReceipt, Context: r.ctx, Mailbox: r.subject}]; armed {
						t.Fatalf("the old receipt's timer is armed for %s after the newer claim, want its wait ended", at)
					}
				} else {
					for _, read := range all[nativeclient.SendRoleCatchup](effects) {
						if read.Request.Project == roleProject {
							t.Fatalf("role read %+v while the host has the old context's message of that mailbox", read)
						}
					}
					effects = append(effects, r.host(d.Ticket, nativeclient.HostOutcome(state))...)
				}
				none[nativeclient.SendReceipt](t, effects)
				none[nativeclient.ReadLease](t, effects)
				for _, read := range all[nativeclient.SendRoleCatchup](effects) {
					if read.Context != r.sibling || read.Request.Position != 10 {
						t.Fatalf("role read %+v, want the newer claim's from the handled position 10", read)
					}
				}
				if got := len(all[nativeclient.SendRoleCatchup](effects)); got != len(claim) {
					t.Fatalf("%d role reads after the newer claim, want one for each of its %d projects", got, len(claim))
				}
			})
		}
	}
}

func TestAReturnLeftBeforeItWasToldRepeatsARolesLossReport(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	_, id := r.reconnect()
	r.stream = streamB
	var report nativeclient.ReportGap
	for _, g := range all[nativeclient.ReportGap](r.tailOK(id, streamB, 4)) {
		if g.Gap.MailboxSubject == r.subject {
			report = g
			continue
		}
		r.written(one[nativeclient.WritePosition](t, r.host(g.Ticket, nativeclient.HostApplied)).Write)
	}
	at := r.armedAt(r.host(report.Ticket, nativeclient.HostWait), nativeclient.TimerHost)
	accessChange(r.rig, r.ctx, accessPerson(r.sibling))
	one[nativeclient.ResumeContext](t, r.untold(nativeclient.ChangeScope{Now: r.now, From: r.sibling, To: accessPerson(r.ctx)}))
	position := activatedPosition(r.ctx, 3)
	position.MailboxStreamID = streamB
	one[nativeclient.TellSavedSource](t, r.untold(nativeclient.ContextResumed{Now: r.now, Context: r.ctx, Position: position}))
	r.untold(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: accessPerson(contextID(t, "scope-third"))})
	r.untold(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	r.now = at
	again := one[nativeclient.ReportGap](t, r.untold(nativeclient.TimerFired{Now: at, Timer: nativeclient.Timer{Kind: nativeclient.TimerHost, Context: r.ctx, Mailbox: r.subject}}))
	if again.Gap.Kind != native.GapKindStreamReplaced || again.Gap.MailboxSubject != r.subject {
		t.Fatalf("report %+v, want the role mailbox's replaced stream again", again.Gap)
	}
}

func TestALeavingContextRepeatsARolesLossReport(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10, func(cfg *nativeclient.Config) { cfg.Contexts[0].Position = nil })
	r.holdReads = true
	a, b := r.ctx, r.sibling
	out := r.step(nativeclient.Subscribed{Now: r.now, Context: a})
	effects := r.tailOK(one[nativeclient.SendTail](t, out).Request.RequestID, streamA, 10)
	effects = append(effects, r.registered(a, one[nativeclient.SendRegistration](t, out), 30)...)
	one[nativeclient.WritePosition](t, effects)
	r.step(nativeclient.Disconnected{Now: r.now, Context: a})
	r.stream = streamB
	again := one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: a}))
	lossOf := func(effects []nativeclient.Effect) nativeclient.ReportGap {
		t.Helper()
		reports := slices.DeleteFunc(all[nativeclient.ReportGap](effects), func(g nativeclient.ReportGap) bool { return g.Gap.MailboxSubject != r.subject })
		if len(reports) != 1 || reports[0].Gap.Kind != native.GapKindStreamReplaced {
			t.Fatalf("%d reports of the role mailbox in %s, want its replaced stream's one", len(reports), show(effects))
		}
		return reports[0]
	}
	effects = append(r.tailOK(again.Request.RequestID, streamB, 4), accessChange(r.rig, a, accessPerson(b))...)
	waiting := r.host(lossOf(effects).Ticket, nativeclient.HostWait)
	report := lossOf(r.step(nativeclient.TimerFired{Now: r.armedAt(waiting, nativeclient.TimerHost), Timer: nativeclient.Timer{Kind: nativeclient.TimerHost, Context: a, Mailbox: r.subject}}))
	r.host(report.Ticket, nativeclient.HostApplied)
	effects = r.step(nativeclient.RoleHeld{Now: r.now, Context: b, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})})
	for _, g := range all[nativeclient.ReportGap](effects) {
		r.hostOf(g.Context, g.Ticket, nativeclient.HostApplied)
	}
	if read := one[nativeclient.SendRoleCatchup](t, append(effects, accessRegister(r.rig, b, 31, streamB, 4)...)); read.Context != b {
		t.Fatalf("role read %+v, want the new context's", read)
	}
}

// The old context's connection is gone, so its last write is given up in the step that makes it.
// The report of the replaced stream, which it owes behind that write, waits for nothing more.
func TestAccessChangeGivesAnOwedReportOnceTheLastWriteIsGivenUp(t *testing.T) {
	t.Parallel()
	for _, online := range []bool{false, true} {
		t.Run(map[bool]string{false: "with no connection", true: "on a new connection"}[online], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			open := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			r.tailOK(r.subscribe(), streamB, 5)
			accessChange(r, r.ctx, accessPerson(r.sibling))
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			if online {
				r.tailOK(r.subscribe(), streamB, 5)
			}
			effects := r.host(open.Ticket, nativeclient.HostApplied)
			one[nativeclient.StopPositionWrites](t, effects)
			if g := one[nativeclient.ReportGap](t, effects).Gap; g.Kind != native.GapKindStreamReplaced || g.MailboxStreamID != streamB {
				t.Fatalf("report %+v, want the replaced stream's", g)
			}
		})
	}
}
