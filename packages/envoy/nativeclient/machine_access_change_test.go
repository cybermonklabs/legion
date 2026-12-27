package nativeclient_test

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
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

func accessResume(r *rig, position *native.NativePosition, seq uint64) []nativeclient.Effect {
	r.t.Helper()
	none[nativeclient.SendRegistration](r.t, r.step(nativeclient.ContextResumed{Now: r.now, Context: r.ctx, Position: position}))
	return accessRegister(r, r.ctx, seq, streamA, 12)
}

func TestAccessReturnBeforeTheRetirementWentDropsIt(t *testing.T) {
	t.Parallel()
	for _, offline := range []bool{false, true} {
		t.Run(map[bool]string{false: "the middle context did not register", true: "the first context was not connected"}[offline], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			a, b := r.ctx, r.sibling
			if offline {
				r.step(nativeclient.Disconnected{Now: r.now, Context: a})
				none[nativeclient.SendRetirement](t, accessMove(r, a, accessPerson(b), 20))
			} else {
				accessChange(r, a, accessPerson(b))
			}
			effects := accessChange(r, b, accessPerson(a))
			one[nativeclient.ResumeContext](t, effects)
			if !offline {
				effects = append(effects, r.step(nativeclient.Subscribed{Now: r.now, Context: b})...)
			}
			effects = append(effects, accessResume(r, activatedPosition(a, 9), 30)...)
			if retired := contextsOf(all[nativeclient.SendRetirement](effects)); !slices.Equal(retired, []string{b}) {
				t.Fatalf("retired %v, want B alone: the session is back in A", retired)
			}
			accessWant(t, accessDrain(r, r.live(r.catchCopy(accessRead(r, effects, a), r.mailbox, 12, 0))), a, 12)
		})
	}
}

func TestAccessReturnWaitsForTheEarlierRunsOpenCall(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostApplied, nativeclient.HostWait} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			a, b := r.ctx, r.sibling
			d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
			accessChange(r, a, accessPerson(b))
			none[nativeclient.ResumeContext](t, accessChange(r, b, accessPerson(a)))
			effects := r.host(d.Ticket, outcome)
			position := activatedPosition(a, 9)
			want := []uint64{10, 12}
			if outcome == nativeclient.HostApplied {
				none[nativeclient.ResumeContext](t, effects)
				w := one[nativeclient.WritePosition](t, effects)
				position, want = &w.Position, []uint64{12}
				effects = r.written(w.Write)
			}
			one[nativeclient.ResumeContext](t, effects)
			wantCounts(t, r.host(d.Ticket, nativeclient.HostApplied), nativeclient.CountStaleAnswer)
			read := accessRead(r, accessResume(r, position, 30), a)
			accessWant(t, accessDrain(r, r.live(r.catchCopy(read, r.mailbox, 12, 0))), a, want...)
		})
	}
}

func TestAccessReturnRepeatsASentRetirementUntilItsFinalAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	a, b := r.ctx, r.sibling
	first := one[nativeclient.SendRetirement](t, accessMove(r, a, accessPerson(b), 20))
	effects := accessChange(r, b, accessPerson(a))
	none[nativeclient.ResumeContext](t, effects)
	again := one[nativeclient.SendRetirement](t, r.fire(nativeclient.TimerRetirement, r.now.Add(nativeclient.DefaultCatchupAnswer)))
	if again.Context != a || again.Request.Change != first.Request.Change || again.Request.RequestID == first.Request.RequestID {
		t.Fatalf("the retirement went again as %+v, want change %s under a new request id", again, first.Request.Change)
	}
	effects = r.retirementAnswer(again, nil)
	one[nativeclient.ResumeContext](t, effects)
	none[nativeclient.Close](t, effects)
	r.step(nativeclient.ContextResumed{Now: r.now, Context: a, Position: activatedPosition(a, 9)})
	challenge := bindingOf(t, a, native.ContextChallengeRetired, digestOf([]byte("retired")), r.now)
	effects = r.challengeTail(a, r.subscribe(), challenge)
	gap := one[nativeclient.ReportGap](t, effects)
	if gap.Gap.Kind != nativeclient.GapContextRetired || gap.Gap.Context != a {
		t.Fatalf("report %+v, want one context_retired of A", gap.Gap)
	}
	effects = r.host(gap.Ticket, nativeclient.HostApplied)
	reg := one[nativeclient.SendRegistration](t, effects)
	if reg.Request.Acknowledges == nil {
		t.Fatalf("registration %+v, want one that acknowledges the retirement", reg.Request)
	}
	effects = r.registered(a, reg, 30)
	none[nativeclient.ReportGap](t, effects)
	if retire := one[nativeclient.SendRetirement](t, effects); retire.Context != b {
		t.Fatalf("retired %s, want B once A is registered again", retire.Context)
	}
}

func TestAccessChangeAdmitsByTheRegistrationsTopicsNotLaterFollows(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{true, false} {
		t.Run(map[bool]string{true: "the registration names the topic", false: "a later follow added it"}[registered], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			c := contextID(t, "scope-third")
			frame := func(seq uint64) message {
				return republished(t, copyHeaderOf(t, r.mailbox, streamA, seq, accessTopic, "INFRA"), r.mailbox, seq, seq-1, envelopeBody(t, seq))
			}
			d := one[nativeclient.Deliver](t, r.live(frame(10)))
			topics := []string{originTopic}
			if registered {
				topics = append(topics, accessTopic)
			}
			accessMove(r, r.ctx, accessContext(c, []string{"INFRA"}, topics), 20)
			if !registered {
				r.followAnswer(one[nativeclient.SendFollow](t, r.follow(c, 1, accessTopic)), nil)
			}
			read := accessRead(r, r.host(d.Ticket, nativeclient.HostWait), c)
			want := []uint64{12}
			if registered {
				want = []uint64{10, 12}
			}
			accessWant(t, accessDrain(r, accessLater(r, c, read, 12)), c, want...)
		})
	}
}

func TestAFollowOfAPendingReturnEndsOnlyWithItsCommit(t *testing.T) {
	t.Parallel()
	pending := func(t *testing.T) (*rig, nativeclient.Deliver) {
		t.Helper()
		r := newRig(t, activatedAt(9))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		accessChange(r, r.ctx, accessPerson(r.sibling))
		accessChange(r, r.sibling, accessPerson(r.ctx))
		none[nativeclient.TopicsChanged](t, r.follow(r.ctx, 1, accessTopic))
		return r, d
	}
	ended := func(t *testing.T, effects []nativeclient.Effect, want error) {
		t.Helper()
		if got := one[nativeclient.TopicsChanged](t, effects); got.Ticket != 1 || got.Err != want {
			t.Fatalf("the follow ended %+v, want %v", got, want)
		}
	}
	t.Run("the context starts again", func(t *testing.T) {
		t.Parallel()
		r, d := pending(t)
		one[nativeclient.ResumeContext](t, r.host(d.Ticket, nativeclient.HostWait))
		effects := accessResume(r, activatedPosition(r.ctx, 9), 30)
		if reg := one[nativeclient.SendRegistration](t, effects); slices.Contains(reg.Request.Topics, accessTopic) {
			t.Fatalf("the registration names %v, with a follow nothing committed", reg.Request.Topics)
		}
		none[nativeclient.TopicsChanged](t, effects)
		ended(t, r.followAnswer(one[nativeclient.SendFollow](t, effects), nil), nil)
	})
	t.Run("the session moves on first", func(t *testing.T) {
		t.Parallel()
		r, _ := pending(t)
		ended(t, accessChange(r, r.ctx, accessPerson(contextID(t, "scope-third"))), nativeclient.ErrContextLeaving)
	})
	t.Run("the session ends first", func(t *testing.T) {
		t.Parallel()
		r, _ := pending(t)
		ended(t, r.step(nativeclient.EndSession{Now: r.now}), nativeclient.ErrEnding)
	})
	t.Run("the session is suspended first", func(t *testing.T) {
		t.Parallel()
		r, _ := pending(t)
		ended(t, r.step(nativeclient.Suspend{Now: r.now}), nativeclient.ErrEnding)
	})
	t.Run("the open Handle then drops the topic", func(t *testing.T) {
		t.Parallel()
		r, d := pending(t)
		effects := r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 2, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{accessTopic}, HandleTicket: d.Ticket})
		if got := one[nativeclient.TopicsChanged](t, effects); got.Ticket != 2 || got.Err != nil {
			t.Fatalf("the Handle's own unfollow ended %+v, want it taken while its Handle is open", got)
		}
		one[nativeclient.ResumeContext](t, r.host(d.Ticket, nativeclient.HostWait))
		effects = r.followAnswer(one[nativeclient.SendFollow](t, accessResume(r, activatedPosition(r.ctx, 9), 30)), nil)
		ended(t, effects, nil)
		if drop := one[nativeclient.SendUnfollow](t, effects); !slices.Equal(drop.Request.Topics, []string{accessTopic}) {
			t.Fatalf("the unfollow names %v, want the topic the follow before it added", drop.Request.Topics)
		}
	})
}

func TestAccessReturnTakesTopicChangesBeforeItStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	a, b := r.ctx, r.sibling
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
	accessChange(r, a, accessPerson(b))
	accessChange(r, b, accessContext(a, []string{"INFRA"}, []string{originTopic, accessTopic}))
	ended := one[nativeclient.TopicsChanged](t, r.step(nativeclient.ChangeTopics{Now: r.now, Context: a, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{accessTopic}, HandleTicket: d.Ticket}))
	if ended.Err != nil || ended.Ticket != 1 {
		t.Fatalf("the unfollow of the pending run ended %+v, want it taken while the earlier run's Handle is open", ended)
	}
	one[nativeclient.ResumeContext](t, r.host(d.Ticket, nativeclient.HostWait))
	reg := one[nativeclient.SendRegistration](t, accessResume(r, activatedPosition(a, 9), 30))
	if !slices.Equal(reg.Request.Topics, []string{originTopic}) {
		t.Fatalf("the registration names %v, want the topic removed", reg.Request.Topics)
	}
}

func TestAccessReturnThatMovesOnAgainStillRetiresTheEarlierRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	a, b, c := r.ctx, r.sibling, contextID(t, "scope-third")
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
	r.live(r.liveCopy(11, 10))
	accessChange(r, a, accessPerson(b))
	accessChange(r, b, accessPerson(a))
	effects := accessMove(r, a, accessPerson(c), 21)
	none[nativeclient.SendRetirement](t, effects)
	effects = r.host(d.Ticket, nativeclient.HostWait)
	none[nativeclient.ResumeContext](t, effects)
	if retire := one[nativeclient.SendRetirement](t, effects); retire.Context != a {
		t.Fatalf("retired %s, want A", retire.Context)
	}
	accessWant(t, accessDrain(r, accessLater(r, c, accessRead(r, effects, c), 12)), c, 10, 11, 12)
}

func TestAccessChangeANewerClaimEndsTheOldContextsRoleWork(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostUnopened, nativeclient.HostApplied} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.connect()
			r.holdReads = true
			d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
			accessChange(r.rig, r.ctx, accessPerson(r.sibling))
			effects := r.step(nativeclient.RoleHeld{Now: r.now, Context: r.sibling, Role: heldRole(2, 1, map[string]listenerwire.RoleClaimProject{
				roleProject: {HandledPosition: 10, ExpiryFloor: 10},
			})})
			none[nativeclient.SendRoleCatchup](t, append(effects, accessRegister(r.rig, r.sibling, 20, streamA, 11)...))
			effects = r.host(d.Ticket, outcome)
			none[nativeclient.SendReceipt](t, effects)
			if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != r.sibling || read.Request.Position != 10 {
				t.Fatalf("role read %+v, want the newer claim's from the handled position 10", read)
			}
		})
	}
}

func TestAccessReturnKeepsTheDeadlineOfAnEarlierRunsReceipt(t *testing.T) {
	t.Parallel()
	held := heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostApplied, nativeclient.HostUnopened} {
		for _, again := range []string{"before the deadline", "before the deadline and a third change", "after the deadline", "after a third change"} {
			t.Run(string(outcome)+", held again "+again, func(t *testing.T) {
				t.Parallel()
				r := newRoleRig(t, 10)
				r.connect()
				r.holdReads = true
				a, b := r.ctx, r.sibling
				d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
				receipt := one[nativeclient.SendReceipt](t, r.host(d.Ticket, outcome))
				start := r.now
				accessChange(r.rig, a, accessPerson(b))
				effects := accessChange(r.rig, b, accessPerson(a))
				one[nativeclient.ResumeContext](t, effects)
				accessResume(r.rig, activatedPosition(a, 3), 30)
				hold := func() []nativeclient.Effect {
					return r.step(nativeclient.RoleHeld{Now: r.now, Context: a, Role: held})
				}
				if strings.HasPrefix(again, "before") {
					none[nativeclient.Deliver](t, hold())
				}
				last := a
				if strings.HasSuffix(again, "third change") {
					r.now = r.now.Add(nativeclient.DefaultHeartbeat)
					last = contextID(t, "scope-third")
					accessChange(r.rig, a, accessPerson(last))
				}
				deadline := start.Add(2 * nativeclient.DefaultHeartbeat)
				timer := nativeclient.Timer{Kind: nativeclient.TimerHandover, Context: a, Mailbox: d.Copy.MailboxSubject}
				none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.TimerFired{Now: deadline.Add(-time.Nanosecond), Timer: timer}))
				r.now = deadline
				effects = r.step(nativeclient.TimerFired{Now: deadline, Timer: timer})
				if last != a || again == "after the deadline" {
					effects = append(effects, r.step(nativeclient.RoleHeld{Now: r.now, Context: last, Role: held})...)
				}
				if last != a {
					effects = append(effects, accessRegister(r.rig, last, 31, streamA, 12)...)
				}
				if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != last || read.Request.Position != 10 {
					t.Fatalf("role read %+v, want %s's from the handled position 10", read, last)
				}
				wantCounts(t, r.answer(receipt, success(11, 11)), nativeclient.CountStaleAnswer)
			})
		}
	}
}

func TestAccessReturnKeepsARoleMailboxExclusive(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	a, b := r.ctx, r.sibling
	d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
	accessChange(r.rig, a, accessPerson(b))
	effects := accessChange(r.rig, b, accessPerson(a))
	one[nativeclient.ResumeContext](t, effects)
	accessResume(r.rig, activatedPosition(a, 3), 30)
	effects = r.step(nativeclient.RoleHeld{Now: r.now, Context: a, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
		roleProject: {HandledPosition: 10, ExpiryFloor: 10},
	})})
	none[nativeclient.SendRoleCatchup](t, effects)
	none[nativeclient.Deliver](t, effects)
	effects = r.host(d.Ticket, nativeclient.HostApplied)
	r.wantReceipt(effects, 11)
	if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != a || read.Request.Position != 11 {
		t.Fatalf("role read %+v, want A's past the copy its earlier run handled", read)
	}
}
