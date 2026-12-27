package nativeclient_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestAccessChangeHandsOverOnlyWhatTheNewViewAdmits(t *testing.T) {
	t.Parallel()
	const named, unnamed = "scope-n", "scope-third"
	other, github := accessTopic, "notifications.github.acme.repo.issues.opened"
	for _, tc := range []struct {
		name, context, origin, project, source string
		to                                     nativeclient.ContextConfig
		handed                                 bool
	}{
		{"direct mail with no topic", unnamed, originTopic, "INFRA", "agent", accessContext("", []string{"INFRA"}, nil), true},
		{"a topic the registration names", unnamed, other, "INFRA", "agent", accessContext("", []string{"INFRA"}, []string{"notifications.agent.INFRA.*"}), true},
		{"a copy that names the new context", named, other, "INFRA", "agent", accessContext("", []string{"INFRA"}, nil), true},
		{"a topic the registration does not name", unnamed, other, "INFRA", "agent", accessContext("", []string{"INFRA"}, []string{"notifications.agent.INFRA.s3"}), false},
		{"a project the access does not permit", named, originTopic, "INFRA", "agent", accessContext("", []string{"DOCS"}, []string{originTopic}), false},
		{"a public project the token does not list", named, "notifications.agent.OPS.s1", "OPS", "agent", nativeclient.ContextConfig{Scope: native.ProjectScopePublic, Projects: []string{"DOCS"}, Topics: []string{"notifications.agent.>"}}, false},
		{"a read-only access", named, originTopic, "INFRA", "agent", nativeclient.ContextConfig{Scope: native.ProjectScopePerson, ReadOnly: true, Projects: []string{"INFRA"}, Topics: []string{originTopic}}, false},
		{"GitHub mail, whose authority the library cannot tell", named, github, "INFRA", "github", accessContext("", []string{"INFRA"}, []string{"notifications.github.>"}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			frame := func(seq uint64) message {
				body := bytes.Replace(envelopeBody(t, seq), []byte(`"source":"agent"`), []byte(`"source":"`+tc.source+`"`), 1)
				return republished(t, copyHeaderOf(t, r.mailbox, streamA, seq, tc.origin, tc.project), r.mailbox, seq, seq-1, body)
			}
			d := one[nativeclient.Deliver](t, r.live(frame(10)))
			r.live(frame(11))
			r.host(d.Ticket, nativeclient.HostWait)
			tc.to.ID = contextID(t, tc.context)
			read := accessRead(r, accessMove(r, r.ctx, tc.to, 20), tc.to.ID)
			got := accessDrain(r, accessLater(r, tc.to.ID, read, 12))
			if !tc.handed {
				accessWant(t, got, tc.to.ID, 12)
				return
			}
			accessWant(t, got, tc.to.ID, 10, 11, 12)
			if got[0].Copy.PublicationDigest != d.Copy.PublicationDigest || !got[0].Copy.StoredAt.Equal(d.Copy.StoredAt) {
				t.Fatalf("copy 10 came as %+v, want the held copy %+v", got[0].Copy, d.Copy)
			}
		})
	}
}

func TestAccessChangeTheLastAccessDecides(t *testing.T) {
	t.Parallel()
	refuses := []string{"DOCS"}
	for _, tc := range []struct {
		name         string
		middle, last []string
		want         []uint64
	}{
		{"the middle access refuses and the last permits", refuses, []string{"INFRA"}, []uint64{10, 11, 12}},
		{"the middle access permits and the last refuses", []string{"INFRA"}, refuses, []uint64{12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _ := accessHeld(t)
			b, c := r.sibling, contextID(t, "scope-third")
			accessChange(r, r.ctx, accessContext(b, tc.middle, []string{originTopic}))
			read := accessRead(r, accessMove(r, b, accessContext(c, tc.last, []string{originTopic}), 21), c)
			accessWant(t, accessDrain(r, accessLater(r, c, read, 12)), c, tc.want...)
		})
	}
}

func TestAccessChangeTheViewsOwnFrameReplacesAHeldCopy(t *testing.T) {
	t.Parallel()
	r, _ := accessHeld(t)
	n := r.sibling
	id := accessRead(r, accessMove(r, r.ctx, accessPerson(n), 20), n)
	effects := r.liveOn(n, r.catchCopy(id, r.mailbox, 10, 0))
	effects = append(effects, r.liveOn(n, r.catchCopy(id, r.mailbox, 11, 10))...)
	accessWant(t, accessDrain(r, append(effects, accessDone(r, n, id, streamA, 12, 11)...)), n, 10, 11)
}

func TestAHeldPredecessorCopyGoesInTheEndedSessionsStoredOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, held string
		want       []uint64
	}{
		{"another mailbox of the same ended session", "predecessor", []uint64{21, 30}},
		{"an ended session the read does not cover", "other", []uint64{30, 21}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10))
			id, mailbox := inheritedOffer(r).Request.Request, inheritedMailbox(t, r, tc.held)
			r.live(r.catchCopy(id, mailbox, 20, 0))
			r.live(r.catchCopy(id, mailbox, 21, 20))
			d := one[nativeclient.Deliver](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: tc.held, LastSeq: 21}}, ""))
			r.host(d.Ticket, nativeclient.HostWait)
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			inheritedTail(r, r.subscribe())
			again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.now.Add(nativeclient.DefaultRetry)))
			id = one[nativeclient.SendInherited](t, r.host(again.Ticket, nativeclient.HostApplied)).Request.Request
			later, err := native.SessionMailboxSubject("predecessor", r.sibling)
			if err != nil {
				t.Fatal(err)
			}
			r.live(r.catchCopy(id, later, 30, 0))
			accessWant(t, accessDrain(r, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, "")), r.ctx, tc.want...)
		})
	}
}

func TestAccessChangeHandsOverNoReplayAndNoUndecidedFrame(t *testing.T) {
	t.Parallel()
	t.Run("an operator's replay", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(9))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 8), r.mailbox, 8, 7, "operator-1", envelopeBody(t, 8))))
		r.host(d.Ticket, nativeclient.HostWait)
		read := accessRead(r, accessMove(r, r.ctx, accessPerson(r.sibling), 20), r.sibling)
		accessWant(t, accessDrain(r, accessLater(r, r.sibling, read, 12)), r.sibling, 12)
	})
	t.Run("a frame that waits for its identity", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(9))
		r.settle()
		one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 10, 9)))
		read := accessRead(r, accessMove(r, r.ctx, accessPerson(r.sibling), 20), r.sibling)
		accessWant(t, accessDrain(r, accessLater(r, r.sibling, read, 12)), r.sibling, 12)
	})
}

func TestAccessChangeHandsOverAPredecessorsCopy(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	id, p := inheritedOffer(r).Request.Request, inheritedMailbox(t, r, "predecessor")
	r.live(r.catchCopy(id, p, 20, 0))
	r.live(r.catchCopy(id, p, 21, 20))
	d := one[nativeclient.Deliver](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 21}}, ""))
	r.host(d.Ticket, nativeclient.HostWait)
	got := accessDrain(r, accessMove(r, r.ctx, accessPerson(r.sibling), 20))
	accessWant(t, got, r.sibling, 20, 21)
	if v, _ := r.m.View(r.sibling); v.MailboxSeq != 0 || v.ReadSeq != 0 {
		t.Fatalf("a predecessor's copies moved the new context's position: %+v", v)
	}
}

func TestAHeldCopyOutlivesALostConnection(t *testing.T) {
	t.Parallel()
	redelivered := func(t *testing.T, r *rig) string {
		t.Helper()
		r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		none[nativeclient.SendCatchup](t, r.tailOK(r.subscribe(), streamA, 12))
		again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.now.Add(nativeclient.DefaultRetry)))
		if again.Copy.MailboxSeq != 10 {
			t.Fatalf("copy %d went again after the reconnect, want the waiting copy 10", again.Copy.MailboxSeq)
		}
		w := one[nativeclient.WritePosition](t, r.host(again.Ticket, nativeclient.HostApplied))
		return one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
	}
	t.Run("the stream lost the queued copy", func(t *testing.T) {
		t.Parallel()
		r, _ := accessHeld(t)
		accessWant(t, accessDrain(r, r.live(r.catchCopy(redelivered(t, r), r.mailbox, 12, 10))), r.ctx, 11, 12)
	})
	t.Run("nothing follows the queued copy", func(t *testing.T) {
		t.Parallel()
		r, _ := accessHeld(t)
		accessWant(t, accessDrain(r, r.readDone(redelivered(t, r), 10, 10)), r.ctx, 11)
		if v := r.view(); v.MailboxSeq != 11 || v.Reading {
			t.Fatalf("view %+v, want the position at copy 11 and the read ended", v)
		}
	})
	t.Run("the view brings the queued copy", func(t *testing.T) {
		t.Parallel()
		r, _ := accessHeld(t)
		id := redelivered(t, r)
		effects := append(r.live(r.catchCopy(id, r.mailbox, 11, 10)), r.live(r.catchCopy(id, r.mailbox, 12, 11))...)
		accessWant(t, accessDrain(r, effects), r.ctx, 11, 12)
	})
	t.Run("the change follows the loss", func(t *testing.T) {
		t.Parallel()
		r, _ := accessHeld(t)
		r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		read := accessRead(r, accessMove(r, r.ctx, accessPerson(r.sibling), 20), r.sibling)
		accessWant(t, accessDrain(r, accessLater(r, r.sibling, read, 12)), r.sibling, 10, 11, 12)
	})
}

func TestNoHeldCopyIsLostToTheLiveBuffersBound(t *testing.T) {
	t.Parallel()
	full := func(t *testing.T) *rig {
		t.Helper()
		r := newRig(t, activatedAt(9), func(cfg *nativeclient.Config) { cfg.BufferFrames = 1 })
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		none[nativeclient.Count](t, r.live(r.liveCopy(11, 10)))
		r.host(d.Ticket, nativeclient.HostWait)
		return r
	}
	t.Run("one change", func(t *testing.T) {
		t.Parallel()
		r := full(t)
		read := accessRead(r, accessMove(r, r.ctx, accessPerson(r.sibling), 20), r.sibling)
		accessWant(t, accessDrain(r, accessLater(r, r.sibling, read, 12)), r.sibling, 10, 11, 12)
	})
	t.Run("two changes", func(t *testing.T) {
		t.Parallel()
		r := full(t)
		last := contextID(t, "scope-third")
		accessChange(r, r.ctx, accessPerson(r.sibling))
		read := accessRead(r, accessMove(r, r.sibling, accessPerson(last), 21), last)
		accessWant(t, accessDrain(r, accessLater(r, last, read, 12)), last, 10, 11, 12)
	})
	t.Run("a lost connection, then a change", func(t *testing.T) {
		t.Parallel()
		r := full(t)
		r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		read := accessRead(r, accessMove(r, r.ctx, accessPerson(r.sibling), 20), r.sibling)
		accessWant(t, accessDrain(r, accessLater(r, r.sibling, read, 12)), r.sibling, 10, 11, 12)
	})
	t.Run("live mail past the bound waits for a read", func(t *testing.T) {
		t.Parallel()
		r := full(t)
		r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
		r.tailOK(r.subscribe(), streamA, 11)
		past := func(seq uint64) {
			t.Helper()
			effects := r.live(r.liveCopy(seq, seq-1))
			wantCounts(t, effects, nativeclient.CountBufferOverflow)
			if v := r.view(); len(v.Live) != 0 || !v.Reading {
				t.Fatalf("view %+v after live copy %d, want it unbuffered and a read wanted", v, seq)
			}
		}
		past(12)
		again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.now.Add(nativeclient.DefaultRetry)))
		w := one[nativeclient.WritePosition](t, r.host(again.Ticket, nativeclient.HostApplied))
		id := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
		past(13)
		accessWant(t, accessDrain(r, r.live(r.catchCopy(id, r.mailbox, 12, 10))), r.ctx, 11, 12)
		effects := r.readDone(id, 12, 12)
		for _, w := range all[nativeclient.WritePosition](effects) {
			effects = append(effects, r.written(w.Write)...)
		}
		id = one[nativeclient.SendCatchup](t, effects).Request.RequestID
		accessWant(t, accessDrain(r, r.live(r.catchCopy(id, r.mailbox, 13, 12))), r.ctx, 13)
	})
}

func TestAHeldCopyOutlivesANewStartOfTheView(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	pair := native.ContextRetirementPair{Seq: registrationSeq + 1, Stream: registrationStream}
	id := r.connect(6).Request.RequestID
	d := one[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 4, 3)))
	r.live(r.catchRegistration(id, r.mailbox, 5, 4, pair.Seq))
	r.live(r.catchCopy(id, r.mailbox, 6, 5))
	w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
	again := one[nativeclient.WritePosition](t, r.inForce(r.written(w.Write), pair, 3, r.now))
	if again.Position.ReadSeq != 0 || again.Position.RegistrationSeq != pair.Seq {
		t.Fatalf("write %+v, want the view started again under the new pair", again.Position)
	}
	id = one[nativeclient.SendCatchup](t, r.written(again.Write)).Request.RequestID
	_, effects := r.accounted(r.live(r.catchRegistration(id, r.mailbox, 5, 0, pair.Seq)))
	none[nativeclient.Deliver](t, effects)
	accessWant(t, accessDrain(r, r.live(r.catchCopy(id, r.mailbox, 7, 5))), r.ctx, 6, 7)
}

func TestAQueuedLiveCopyOutlivesAReadThatNoLongerBringsIt(t *testing.T) {
	t.Parallel()
	t.Run("the view started again", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(9))
		r.settle()
		pair := native.ContextRetirementPair{Seq: registrationSeq + 1, Stream: registrationStream}
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		r.live(republished(t, registrationMarkerHeader(streamA, pair.Seq), r.mailbox, 11, 10, nil))
		r.live(r.liveCopy(12, 11))
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		again := one[nativeclient.WritePosition](t, r.inForce(r.written(w.Write), pair, 9, r.now))
		if again.Position.ReadSeq != 0 || again.Position.RegistrationSeq != pair.Seq {
			t.Fatalf("write %+v, want the view started again under the new pair", again.Position)
		}
		id := one[nativeclient.SendCatchup](t, r.written(again.Write)).Request.RequestID
		_, effects := r.accounted(r.live(r.catchRegistration(id, r.mailbox, 11, 0, pair.Seq)))
		none[nativeclient.Deliver](t, effects)
		accessWant(t, accessDrain(r, r.readDone(id, 12, 11)), r.ctx, 12)
	})
	t.Run("a tail check started a read of the same view", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(9))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		r.live(r.liveCopy(11, 10))
		tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
		r.tailOK(tail.Request.RequestID, streamA, 11)
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		id := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
		accessWant(t, accessDrain(r, r.readDone(id, 11, 10)), r.ctx, 11)
	})
}

func TestAHeldCopyOfAnEarlierStreamGoesFirstAndMovesNoPosition(t *testing.T) {
	t.Parallel()
	still := func(t *testing.T, r *rig, before nativeclient.ContextView) {
		t.Helper()
		if v := r.view(); v.MailboxSeq != before.MailboxSeq || v.ReadSeq != before.ReadSeq || v.SourceSeq != before.SourceSeq || v.SourceStreamID != before.SourceStreamID || v.Repeats != before.Repeats {
			t.Fatalf("copies of an earlier stream moved the position from %+v to %+v", before, v)
		}
	}
	t.Run("the stream was replaced under the same context", func(t *testing.T) {
		t.Parallel()
		r, _ := accessHeld(t)
		tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
		none[nativeclient.Deliver](t, r.tailOK(tail.Request.RequestID, streamB, 4))
		again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.now))
		w := one[nativeclient.WritePosition](t, r.host(again.Ticket, nativeclient.HostApplied))
		gap := one[nativeclient.ReportGap](t, r.written(w.Write))
		if gap.Gap.Kind != native.GapKindStreamReplaced {
			t.Fatalf("gap %+v, want stream_replaced before a copy of the earlier stream", gap.Gap)
		}
		w = one[nativeclient.WritePosition](t, r.host(gap.Ticket, nativeclient.HostApplied))
		effects := r.written(w.Write)
		before := r.view()
		held := one[nativeclient.Deliver](t, effects)
		if held.Copy.MailboxSeq != 11 {
			t.Fatalf("copy %d came first after the replacement, want the held copy 11", held.Copy.MailboxSeq)
		}
		effects = r.host(held.Ticket, nativeclient.HostAlreadyApplied)
		none[nativeclient.WritePosition](t, effects)
		still(t, r, before)
		one[nativeclient.SendCatchup](t, effects)
	})
	t.Run("the position under the new stream is past their sequences", func(t *testing.T) {
		t.Parallel()
		r, _ := accessHeld(t)
		a, b := r.ctx, r.sibling
		accessChange(r, a, accessPerson(b))
		one[nativeclient.ResumeContext](t, accessChange(r, b, accessPerson(a)))
		position := activatedPosition(a, 20)
		position.MailboxStreamID = streamB
		r.registrations[a] = tailRegistrationOf(native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, streamA, t0)
		r.step(nativeclient.ContextResumed{Now: r.now, Context: a, Position: position})
		effects := accessRegister(r, a, 30, streamB, 20)
		before := r.view()
		if before.MailboxSeq != 20 || before.MailboxStreamID != streamB {
			t.Fatalf("view %+v, want its own mailbox at 20 under the new stream", before)
		}
		for _, seq := range []uint64{10, 11} {
			d := one[nativeclient.Deliver](t, effects)
			if d.Copy.MailboxSeq != seq || d.Copy.MailboxSubject != r.mailbox {
				t.Fatalf("delivered %+v, want the held copy %d of the context's own mailbox", d.Copy, seq)
			}
			effects = r.host(d.Ticket, nativeclient.HostApplied)
			none[nativeclient.WritePosition](t, effects)
		}
		still(t, r, before)
		one[nativeclient.SendCatchup](t, effects)
	})
}

// accessMoved connects context cid, whose first registration meets a challenge and whose acknowledged
// one meets the registration of another instance, which the next tail check then names.
func accessMoved(r *rig, cid string, seq, tail uint64) []nativeclient.Effect {
	r.t.Helper()
	out := r.step(nativeclient.Subscribed{Now: r.now, Context: cid})
	b := bindingOf(r.t, cid, native.ContextChallengeUnknown, digestOf([]byte(`{"lost":"loss-1"}`)), r.now)
	effects := r.challengeTail(cid, one[nativeclient.SendTail](r.t, out).Request.RequestID, b)
	effects = append(effects, r.challengeRegistration(cid, one[nativeclient.SendRegistration](r.t, out).Request, b, time.Time{})...)
	ack := one[nativeclient.SendRegistration](r.t, r.hostOf(cid, one[nativeclient.ReportGap](r.t, effects).Ticket, nativeclient.HostApplied)).Request
	check := one[nativeclient.SendTail](r.t, r.movedRegistration(cid, ack)).Request.RequestID
	out = r.step(nativeclient.TailAnswer{Now: r.now, Context: cid, Answer: listenerwire.CatchupTailAnswer{RequestID: check, Result: &listenerwire.CatchupTailResult{
		MailboxStreamID: streamA, TailSeq: tail, TailAt: r.now,
		Registration: tailRegistrationOf(native.ContextRetirementPair{Seq: seq, Stream: registrationStream}, streamA, r.now),
	}}})
	for i := 0; i < len(out); i++ {
		if w, ok := out[i].(nativeclient.WritePosition); ok && w.Context == cid {
			out = append(out, r.step(nativeclient.PositionWritten{Now: r.now, Context: cid, Write: w.Write})...)
		}
	}
	return out
}

func TestAccessChangeAdmitsByTheRequestedTopicsNotLaterFollows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		requested, moved bool
	}{
		{"the registration names the topic", true, false},
		{"a later follow added it", false, false},
		{"the refused registration named the topic", true, true},
		{"a later follow added it to another instance's registration", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			c := contextID(t, "scope-third")
			frame := func(seq uint64) message {
				return republished(t, copyHeaderOf(t, r.mailbox, streamA, seq, accessTopic, "INFRA"), r.mailbox, seq, seq-1, envelopeBody(t, seq))
			}
			d := one[nativeclient.Deliver](t, r.live(frame(10)))
			topics := []string{originTopic}
			if tc.requested {
				topics = append(topics, accessTopic)
			}
			accessChange(r, r.ctx, accessContext(c, []string{"INFRA"}, topics))
			if tc.moved {
				accessMoved(r, c, 20, 12)
			} else {
				accessRegister(r, c, 20, streamA, 12)
			}
			if !tc.requested {
				r.followAnswer(one[nativeclient.SendFollow](t, r.follow(c, 1, accessTopic)), nil)
			}
			read := accessRead(r, r.host(d.Ticket, nativeclient.HostWait), c)
			want := []uint64{12}
			if tc.requested {
				want = []uint64{10, 12}
			}
			accessWant(t, accessDrain(r, accessLater(r, c, read, 12)), c, want...)
		})
	}
}

func TestAHeldCopyTheStreamLostGoesBeforeALaterOwnRead(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"a refused inherited read comes due", "a tail check offers predecessor mail"} {
		for _, during := range []bool{true, false} {
			t.Run(way+map[bool]string{true: " during the own read", false: " never"}[during], func(t *testing.T) {
				t.Parallel()
				refused := way == "a refused inherited read comes due"
				r := newRig(t, activatedAt(9))
				r.settle()
				tail := func(id string, mail bool) []nativeclient.Effect {
					return r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{RequestID: id, Result: &listenerwire.CatchupTailResult{
						MailboxStreamID: streamA, TailSeq: 14, TailAt: r.now, PredecessorMail: listenerwire.CatchupPredecessorMail(mail), Registration: r.registrationOf(r.ctx),
					}}})
				}
				r.host(one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9))).Ticket, nativeclient.HostWait)
				for seq := uint64(11); seq <= 13; seq++ {
					r.live(r.liveCopy(seq, seq-1))
				}
				r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
				tail(r.subscribe(), refused)
				again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.now.Add(nativeclient.DefaultRetry)))
				effects := r.written(one[nativeclient.WritePosition](t, r.host(again.Ticket, nativeclient.HostApplied)).Write)
				var due time.Time
				if refused {
					wait := uint64(1000)
					effects = r.step(nativeclient.InheritedAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupInheritedAnswer{
						RequestID: one[nativeclient.SendInherited](t, effects).Request.Request,
						Refusal:   &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
					}})
					due = r.armedAt(effects, nativeclient.TimerInherited)
				}
				own := one[nativeclient.SendCatchup](t, effects).Request.RequestID
				open := one[nativeclient.Deliver](t, append(r.live(r.catchCopy(own, r.mailbox, 14, 10)), r.readDone(own, 14, 14)...))
				switch {
				case during && refused:
					r.fire(nativeclient.TimerInherited, due)
				case during:
					follow := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, accessTopic))
					check := one[nativeclient.SendTail](t, r.followAnswer(follow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown}))
					tail(check.Request.RequestID, true)
				}
				got := append([]nativeclient.Deliver{open}, accessDrain(r, r.host(open.Ticket, nativeclient.HostApplied))...)
				accessWant(t, got, r.ctx, 11, 12, 13, 14)
			})
		}
	}
}
