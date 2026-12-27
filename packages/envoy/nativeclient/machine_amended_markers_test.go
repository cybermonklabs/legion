package nativeclient_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func amendedMarker(kind, ctx string) map[string][]string {
	h := gapHeader(streamA, kind)
	if kind == native.GapKindContextUnknown {
		h[native.HeaderGapContext] = []string{ctx}
		h[native.HeaderGapLoss] = []string{strings.Repeat("ab", 32)}
	}
	return h
}

func TestAmendedMarkersRestartPassesFinishedOwnItems(t *testing.T) {
	r := newRig(t, activatedAt(35))
	r.settle()
	moved := native.ContextRetirementPair{Seq: 9, Stream: restoredStream}
	w := one[nativeclient.WritePosition](t, r.inForce(r.live(r.pairMarker("", 40, 35, moved.Seq, "src-restored")), moved, 38, r.now.Add(-time.Minute)))
	id := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
	var got []uint64
	take := func(effects []nativeclient.Effect) {
		t.Helper()
		for len(effects) > 0 {
			e := effects[0]
			effects = effects[1:]
			switch e := e.(type) {
			case nativeclient.Deliver:
				got = append(got, e.Copy.MailboxSeq)
				if e.Copy.MailboxSubject == r.mailbox {
					t.Fatalf("finished own copy %d reached Handle", e.Copy.MailboxSeq)
				}
				effects = append(effects, r.host(e.Ticket, nativeclient.HostApplied)...)
			case nativeclient.ReportGap:
				t.Fatalf("finished own marker was reported: %+v", e.Gap)
			case nativeclient.WritePosition:
				effects = append(effects, r.written(e.Write)...)
			}
		}
	}
	take(r.live(r.catchCopy(id, r.mailbox, 20, 0)))
	take(r.live(serviceFrame(t, amendedMarker(native.GapKindRepositoryWithheld, ""), r.mailbox, 25, streamA, id, 20, nil)))
	take(r.live(r.catchCopy(id, r.siblingMailbox, 37, 25)))
	if !slices.Equal(got, []uint64{37}) {
		t.Fatalf("Handle sequences %v, want sibling 37 alone", got)
	}
	if v := r.view(); v.ReadSeq != 37 || v.MailboxSeq != 35 {
		t.Fatalf("position %+v, want read_seq 37 and own floor 35", v)
	}
}

func TestAmendedMarkersEachKindPassesOnlyAfterItsAnswer(t *testing.T) {
	for _, kind := range []string{native.GapKindRetention, native.GapKindRepositoryWithheld, native.GapKindStreamReplaced, native.GapKindContextUnknown} {
		for _, own := range []bool{false, true} {
			for _, answer := range []nativeclient.HostOutcome{nativeclient.HostApplied, nativeclient.HostAlreadyApplied} {
				t.Run(kind+"/"+map[bool]string{true: "own", false: "merged"}[own]+"/"+string(answer), func(t *testing.T) {
					r := newRig(t, withPosition(3, 3))
					id := r.connect(3).Request.RequestID
					mailbox, floor := r.siblingMailbox, uint64(3)
					if own {
						mailbox, floor = r.mailbox, 4
					}
					g := one[nativeclient.ReportGap](t, r.live(serviceFrame(t, amendedMarker(kind, contextID(t, "gone")), mailbox, 4, streamA, id, 3, nil)))
					if kind == native.GapKindContextUnknown {
						if g.Gap.Context != contextID(t, "gone") || g.Gap.RecordKey == "" || g.Gap.MailboxSeq != 0 || g.Gap.MailboxSubject != "" || g.Gap.MailboxStreamID != "" {
							t.Fatalf("loss report %+v", g.Gap)
						}
					} else if g.Gap.Kind != kind || g.Gap.MailboxSubject != mailbox || g.Gap.MailboxStreamID != streamA || g.Gap.MailboxSeq != 4 {
						t.Fatalf("stored marker report %+v", g.Gap)
					}
					for _, wait := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostError} {
						effects := r.host(g.Ticket, wait)
						none[nativeclient.WritePosition](t, effects)
						if v := r.view(); v.ReadSeq != 3 || v.MailboxSeq != 3 {
							t.Fatalf("unsaved marker moved position %+v", v)
						}
						g = one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
					}
					effects := r.host(g.Ticket, answer)
					none[nativeclient.SendTail](t, effects)
					none[nativeclient.SendRegistration](t, effects)
					w := one[nativeclient.WritePosition](t, effects)
					if p := w.Position; p.ReadSeq != 4 || p.MailboxSeq != floor || p.SourceSeq != 3 || p.SourceStreamID != sourceStream || p.Outcome != native.OutcomeGap || p.MailboxStreamID != streamA {
						t.Fatalf("marker position %+v", p)
					}
					r.written(w.Write)
				})
			}
		}
	}
}

func TestAmendedMarkersSelfUnknownHoldsMailUntilRecovery(t *testing.T) {
	for _, challenged := range []bool{false, true} {
		t.Run(map[bool]string{false: "registered", true: "challenge"}[challenged], func(t *testing.T) {
			r := newRig(t, activatedAt(3))
			r.settle()
			g := one[nativeclient.ReportGap](t, r.live(republished(t, amendedMarker(native.GapKindContextUnknown, r.ctx), r.mailbox, 4, 3, nil)))
			r.live(r.liveCopy(5, 4))
			effects := r.host(g.Ticket, nativeclient.HostApplied)
			tail := one[nativeclient.SendTail](t, effects)
			for _, w := range all[nativeclient.WritePosition](effects) {
				effects = append(effects, r.written(w.Write)...)
			}
			none[nativeclient.Deliver](t, effects)
			effects = r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{RequestID: tail.Request.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable}}})
			none[nativeclient.Deliver](t, effects)
			tail = one[nativeclient.SendTail](t, r.fire(nativeclient.TimerTail, r.armedAt(effects, nativeclient.TimerTail)))
			if !challenged {
				effects = r.tailOK(tail.Request.RequestID, streamA, 5)
				none[nativeclient.SendRegistration](t, effects)
			} else {
				binding := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
				effects = r.challengeTail(r.ctx, tail.Request.RequestID, binding)
				none[nativeclient.Deliver](t, effects)
				g = one[nativeclient.ReportGap](t, effects)
				reg := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied))
				effects = r.registered(r.ctx, reg, registrationSeq+1)
				for _, w := range all[nativeclient.WritePosition](effects) {
					effects = append(effects, r.written(w.Write)...)
				}
				read := one[nativeclient.SendCatchup](t, effects)
				effects = append(effects, r.live(r.catchCopy(read.Request.RequestID, r.mailbox, 5, cursorOf(read.Request)))...)
			}
			if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 5 {
				t.Fatalf("recovery released %+v, want copy 5", d.Copy)
			}
		})
	}
}

func TestAmendedMarkersOfAnEarlierViewMoveNoReadSeq(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		own, replaced bool
		want          uint64
	}{
		{name: "own mailbox, earlier registration", own: true, want: 4},
		{name: "other mailbox, earlier registration", want: 3},
		{name: "own mailbox, earlier stream", own: true, replaced: true, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, withPosition(3, 3))
			id, mailbox := r.connect(3).Request.RequestID, r.siblingMailbox
			if tc.own {
				mailbox = r.mailbox
			}
			g := one[nativeclient.ReportGap](t, r.live(serviceFrame(t, amendedMarker(native.GapKindRepositoryWithheld, ""), mailbox, 4, streamA, id, 3, nil)))
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			tail := one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}))
			if tc.replaced {
				r.tailOK(tail.Request.RequestID, streamB, 5)
			} else {
				r.challengeTail(r.ctx, tail.Request.RequestID, bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now))
			}
			r.host(g.Ticket, nativeclient.HostApplied)
			if v := r.view(); v.ReadSeq != 3 || v.MailboxSeq != tc.want {
				t.Fatalf("cursors read_seq %d mailbox_seq %d, want 3 and %d", v.ReadSeq, v.MailboxSeq, tc.want)
			}
		})
	}
}

func TestAmendedMarkersPredecessorAllKindsWaitForTheHost(t *testing.T) {
	for _, kind := range []string{native.GapKindRetention, native.GapKindRepositoryWithheld, native.GapKindStreamReplaced, native.GapKindContextUnknown} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t, activatedAt(10))
			id, mailbox := inheritedOffer(r).Request.Request, inheritedMailbox(t, r, "predecessor")
			r.live(serviceFrame(t, amendedMarker(kind, contextID(t, "gone")), mailbox, 20, streamA, id, 0, nil))
			g := one[nativeclient.ReportGap](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "predecessor0"))
			effects := r.host(g.Ticket, nativeclient.HostWait)
			none[nativeclient.SendInherited](t, effects)
			g = one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
			tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
			if p := inheritedTailProgress(tail.Request); len(p) != 0 {
				t.Fatalf("with the report of marker 20 unanswered the tail check reported progress %+v", p)
			}
			r.tailOK(tail.Request.RequestID, streamA, 10)
			effects = r.host(g.Ticket, nativeclient.HostAlreadyApplied)
			none[nativeclient.WritePosition](t, effects)
			none[nativeclient.SendTail](t, effects)
			if next := one[nativeclient.SendInherited](t, effects); !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
				t.Fatalf("predecessor progress %+v", next.Request.Progress)
			}
		})
	}
}

func TestAmendedMarkersCopySourceMetadata(t *testing.T) {
	t.Parallel()
	t.Run("session own and sibling", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, withPosition(3, 3))
		id := r.connect(5).Request.RequestID
		own := one[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 4, 3)))
		if own.Copy.Source == nil || *own.Copy.Source != (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 4}) {
			t.Fatalf("own copy source %+v, want %s/4", own.Copy.Source, sourceStream)
		}
		r.written(one[nativeclient.WritePosition](t, r.host(own.Ticket, nativeclient.HostApplied)).Write)
		sibling := one[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.siblingMailbox, 5, 4)))
		if sibling.Copy.Source == nil || *sibling.Copy.Source != (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 5}) {
			t.Fatalf("sibling copy source %+v, want %s/5", sibling.Copy.Source, sourceStream)
		}
	})
	t.Run("predecessor", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10))
		id, mailbox := inheritedOffer(r).Request.Request, inheritedMailbox(t, r, "predecessor")
		r.live(r.catchCopy(id, mailbox, 20, 0))
		pred := one[nativeclient.Deliver](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, ""))
		if pred.Copy.Source == nil || *pred.Copy.Source != (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 20}) {
			t.Fatalf("predecessor copy source %+v, want %s/20", pred.Copy.Source, sourceStream)
		}
	})
}

func TestAmendedMarkersFrameAndAnswerRetentionPassNoFirstSeq(t *testing.T) {
	t.Parallel()
	t.Run("frame retention gap", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, withPosition(3, 3))
		id := r.connect(5).Request.RequestID
		frame := r.catchCopy(id, r.mailbox, 5, 3)
		frame.header[native.HeaderGapKind] = []string{native.GapKindRetention}
		frame.header[native.HeaderGapFirstSeq] = []string{"5"}
		g := one[nativeclient.ReportGap](t, r.live(frame))
		if g.Gap.Kind != native.GapKindRetention || g.Gap.FirstSeq != 5 {
			t.Fatalf("gap %+v, want retention first_seq 5", g.Gap)
		}
		effects := r.host(g.Ticket, nativeclient.HostApplied)
		none[nativeclient.WritePosition](t, effects)
		if v := r.view(); v.ReadSeq != 3 || v.MailboxSeq != 3 {
			t.Fatalf("frame retention gap moved position to %+v", v)
		}
		d := one[nativeclient.Deliver](t, effects)
		if d.Copy.MailboxSeq != 5 {
			t.Fatalf("delivered %+v, want copy 5", d.Copy)
		}
	})
	t.Run("answer retention gap", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, withPosition(3, 3))
		id := r.connect(5).Request.RequestID
		g := one[nativeclient.ReportGap](t, r.step(nativeclient.CatchupAnswer{
			Now:     r.now,
			Context: r.ctx,
			Answer: listenerwire.CatchupCatchupAnswer{
				RequestID: id,
				Result: &listenerwire.CatchupFramesResult{
					MailboxStreamID: streamA,
					TailSeq:         5,
					TailAt:          r.now,
					LastFrameSeq:    3,
					Gap:             &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: 6},
				},
			},
		}))
		if g.Gap.Kind != native.GapKindRetention || g.Gap.FirstSeq != 6 {
			t.Fatalf("gap %+v, want retention first_seq 6", g.Gap)
		}
		effects := r.host(g.Ticket, nativeclient.HostApplied)
		w := one[nativeclient.WritePosition](t, effects)
		if w.Position.ReadSeq != 5 || w.Position.MailboxSeq != 3 {
			t.Fatalf("answer retention gap wrote %+v, want read_seq at tail 5 not first_seq 6", w.Position)
		}
	})
}

func TestAmendedMarkersMarkerOnlyPageAdvancesToNextPage(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	page1 := r.connect(8).Request.RequestID
	kinds := []string{native.GapKindRetention, native.GapKindRepositoryWithheld, native.GapKindStreamReplaced, native.GapKindContextUnknown}
	var effects []nativeclient.Effect
	last := uint64(3)
	for i, kind := range kinds {
		seq := uint64(4 + i)
		effects = append(effects, r.live(serviceFrame(t, amendedMarker(kind, contextID(t, "gone")), r.siblingMailbox, seq, streamA, page1, last, nil))...)
		last = seq
	}
	effects = append(effects, r.step(nativeclient.CatchupAnswer{
		Now:     r.now,
		Context: r.ctx,
		Answer: listenerwire.CatchupCatchupAnswer{
			RequestID: page1,
			Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: 8, TailAt: r.now, LastFrameSeq: last, BoundEnded: true},
		},
	})...)
	var page2 *nativeclient.SendCatchup
	var reported int
	for len(effects) > 0 {
		e := effects[0]
		effects = effects[1:]
		switch e := e.(type) {
		case nativeclient.ReportGap:
			reported++
			effects = append(effects, r.host(e.Ticket, nativeclient.HostApplied)...)
		case nativeclient.WritePosition:
			if e.Position.Outcome != native.OutcomeGap || e.Position.MailboxSeq != 3 {
				t.Fatalf("marker write %+v, want outcome gap and own floor 3", e.Position)
			}
			effects = append(effects, r.written(e.Write)...)
		case nativeclient.SendCatchup:
			cp := e
			page2 = &cp
		}
	}
	if reported != len(kinds) {
		t.Fatalf("reported %d markers, want %d", reported, len(kinds))
	}
	if page2 == nil || page2.Request.ReadSeq == nil || *page2.Request.ReadSeq != last {
		t.Fatalf("next page %+v, want read_seq %d", page2, last)
	}
	d := one[nativeclient.Deliver](t, r.live(r.catchCopy(page2.Request.RequestID, r.siblingMailbox, 8, last)))
	if d.Copy.MailboxSeq != 8 {
		t.Fatalf("delivered %+v, want copy 8 on page 2", d.Copy)
	}
}

func TestAmendedMarkersQueuedEarlierViewMarkerCannotMoveNewView(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	oldRead := r.connect(25).Request.RequestID
	moved := native.ContextRetirementPair{Seq: 9, Stream: restoredStream}
	effects := r.live(r.pairMarker(oldRead, 15, 10, moved.Seq, "src-restored"))
	effects = append(effects, r.live(serviceFrame(t, amendedMarker(native.GapKindRepositoryWithheld, ""), r.siblingMailbox, 20, streamA, oldRead, 15, nil))...)
	w := one[nativeclient.WritePosition](t, r.inForce(effects, moved, 10, r.now.Add(-time.Minute)))
	if w.Position.ReadSeq != 0 || w.Position.MailboxSeq != 10 {
		t.Fatalf("pair restart wrote %+v, want read_seq 0 and mailbox_seq 10", w.Position)
	}
	newRead := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request
	if newRead.ReadSeq == nil || *newRead.ReadSeq != 0 {
		t.Fatalf("restarted read %+v, want read_seq 0", newRead)
	}
	effects = r.live(r.catchCopy(newRead.RequestID, r.siblingMailbox, 5, 0))
	d := one[nativeclient.Deliver](t, effects)
	if d.Copy.MailboxSeq != 5 || r.view().ReadSeq != 0 {
		t.Fatalf("delivered %+v at view %+v, want older sibling copy 5 before marker 20", d.Copy, r.view())
	}
}

// lossOfAStartedContext is a rig whose context started again, is not registered yet, and has met
// its own loss marker, which the host applied. It returns the registration in flight and the
// effects of that answer.
func lossOfAStartedContext(t *testing.T) (*rig, nativeclient.SendRegistration, []nativeclient.Effect) {
	t.Helper()
	r := newRig(t, activatedAt(3))
	r.settle()
	busy := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	accessChange(r, r.ctx, accessPerson(r.sibling))
	none[nativeclient.ResumeContext](t, accessChange(r, r.sibling, accessPerson(r.ctx)))
	w := one[nativeclient.WritePosition](t, r.host(busy.Ticket, nativeclient.HostApplied))
	one[nativeclient.ResumeContext](t, r.written(w.Write))
	r.step(nativeclient.ContextResumed{Now: r.now, Context: r.ctx, Position: &w.Position})
	start := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	reg := one[nativeclient.SendRegistration](t, start)
	r.tailOK(one[nativeclient.SendTail](t, start).Request.RequestID, streamA, 4)
	marker := one[nativeclient.ReportGap](t, r.live(republished(t, amendedMarker(native.GapKindContextUnknown, r.ctx), r.mailbox, 5, 4, nil)))
	return r, reg, r.host(marker.Ticket, nativeclient.HostApplied)
}

// Catch-up's registered answer ends the check after a context's own loss, also where the context
// still waits for the answer to its own registration.
func TestAmendedMarkersARegisteredTailAnswerEndsTheOwnLossCheck(t *testing.T) {
	t.Parallel()
	r, _, told := lossOfAStartedContext(t)
	r.written(one[nativeclient.WritePosition](t, told).Write)
	none[nativeclient.Deliver](t, r.live(r.liveCopy(6, 5)))
	if d := one[nativeclient.Deliver](t, r.tailOK(one[nativeclient.SendTail](t, told).Request.RequestID, streamA, 6)); d.Copy.MailboxSeq != 6 {
		t.Fatalf("delivered %+v, want copy 6", d.Copy)
	}
}

// Catch-up can have given a registration's answer before the loss that the context then meets, so
// only the answer to the check's own tail request ends the check.
func TestAmendedMarkersAnOlderRegistrationAnswerDoesNotEndTheOwnLossCheck(t *testing.T) {
	t.Parallel()
	r, reg, told := lossOfAStartedContext(t)
	effects := r.written(one[nativeclient.WritePosition](t, told).Write)
	effects = append(effects, r.registered(r.ctx, reg, 30)...)
	for _, w := range all[nativeclient.WritePosition](effects) {
		effects = append(effects, r.written(w.Write)...)
	}
	if v := r.view(); !v.Registered {
		t.Fatalf("view %+v, want the registration taken", v)
	}
	none[nativeclient.Deliver](t, append(effects, r.live(r.liveCopy(6, 5))...))
}
