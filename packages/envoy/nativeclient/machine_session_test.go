package nativeclient_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The tests of the session's operations on its contexts: the scope change's order, and the
// session-end and suspension cases of libs-v-send-dial. A session of several contexts is the rig's
// context with more contexts of the same session beside it, each activated at 3.

// withContexts adds a context of each scope beside the rig's own, activated at 3.
func withContexts(t *testing.T, scopes ...string) func(*nativeclient.Config) {
	t.Helper()
	return func(cfg *nativeclient.Config) {
		for _, scope := range scopes {
			id := contextID(t, scope)
			cfg.Contexts = append(cfg.Contexts, nativeclient.ContextConfig{
				ID: id, Scope: scope, Projects: []string{"INFRA"}, Topics: []string{originTopic},
				Position: activatedPosition(id, 3),
			})
		}
	}
}

// settleOn connects context ctx at its position 3 and completes its connect read with no frame.
func (r *rig) settleOn(ctx string) {
	r.t.Helper()
	tail := one[nativeclient.SendTail](r.t, r.step(nativeclient.Subscribed{Now: r.now, Context: ctx})).Request.RequestID
	read := one[nativeclient.SendCatchup](r.t, r.step(nativeclient.TailAnswer{Now: r.now, Context: ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}}))
	r.step(nativeclient.CatchupAnswer{Now: r.now, Context: ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: read.Request.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, LastFrameSeq: 3},
	}})
}

// sessionOf is a rig whose session holds the rig's context and one of each scope, all connected
// and idle at 3; it returns the rig and every context id in order.
func sessionOf(t *testing.T, scopes ...string) (*rig, []string) {
	t.Helper()
	r := newRig(t, activatedAt(3), withContexts(t, scopes...))
	ids := []string{r.ctx}
	r.settle()
	for _, scope := range scopes {
		id := contextID(t, scope)
		r.settleOn(id)
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return r, ids
}

// retirementAnswer answers retirement s with result, or with refusal when it is not nil, one
// second after the rig's now.
func (r *rig) retirementAnswer(s nativeclient.SendRetirement, refusal *listenerwire.CatchupRefusal) []nativeclient.Effect {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	ans := nativeclient.RetirementAnswer{Now: r.now, Context: s.Context, RequestID: s.Request.RequestID, Refusal: nativeRefusal(s.Request.Change, refusal)}
	if refusal == nil {
		ans.Result = retiredBy(s.Request)
	}
	return r.step(ans)
}

// retirementFailed answers retirement s with err, as the session answers a NATS Services error
// 400, one second after the rig's now.
func (r *rig) retirementFailed(s nativeclient.SendRetirement, err error) []nativeclient.Effect {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	return r.step(nativeclient.RetirementAnswer{Now: r.now, Context: s.Context, RequestID: s.Request.RequestID, Err: err})
}

func contextsOf(rets []nativeclient.SendRetirement) []string {
	var out []string
	for _, s := range rets {
		out = append(out, s.Context)
	}
	return out
}

// wantEnd requires effects to end with the EndReport and then the session's Close, and returns
// the report.
func wantEnd(t *testing.T, effects []nativeclient.Effect) nativeclient.EndReport {
	t.Helper()
	one[nativeclient.EndReport](t, effects)
	one[nativeclient.Close](t, effects)
	n := len(effects)
	if effects[n-1] != (nativeclient.Close{}) {
		t.Fatalf("effects %s, want the session's Close last", show(effects))
	}
	report, ok := effects[n-2].(nativeclient.EndReport)
	if !ok {
		t.Fatalf("effects %s, want the EndReport just before Close", show(effects))
	}
	return report
}

// liveOn is the step of live message msg on context ctx's live subject.
func (r *rig) liveOn(ctx string, msg message) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.LiveMessage{Now: r.now, Context: ctx, Header: msg.header, Data: msg.data})
}

// The scope change, in its four steps: the new context N registers once its subscription
// is confirmed; the old context O takes no new item and finishes the copy it holds; N reads its
// merged view from read_seq 0 only once O's last position write is durable, and O's retirement goes
// in the same step, so N's read waits for nothing of it; O's failed retirement closes O's
// connection and blocks nothing, and N handles its copies under its own position, a new context's,
// which its registration writes first under N's own key, at mailbox_seq and read_seq 0 with no
// source, and which takes no source_seq of O's. Before N passes its activation point a live copy
// only wakes its merged read. The bugs it catches are a client that reads N's merged view before
// O's last receipt is durable, so the view reads O's mailbox below copies O handled and hands them
// to the host again, one that waits for O's retirement before N reads, and one that gives N O's
// mailbox_seq or source_seq.
func TestAScopeChangeRegistersStopsReadsAndRetiresInOrder(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	o, n := r.ctx, r.sibling
	read := r.connect(9)
	none[nativeclient.WritePosition](t, r.readDone(read.Request.RequestID, 9, 9))
	held := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))

	effects := r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{
		ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
	}})
	none[nativeclient.SendRegistration](t, effects)
	none[nativeclient.SendRetirement](t, effects)

	// Step 1: N registers on its confirmed subscription; it reads nothing before its registration
	// is in force.
	effects = r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := one[nativeclient.SendRegistration](t, effects)
	if reg.Context != n || reg.Request.Scope != "scope-n" {
		t.Fatalf("registration %+v, want N's", reg)
	}
	none[nativeclient.SendCatchup](t, r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
		RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 12, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}}))
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n,
		RequestID: reg.Request.RequestID,
		Result: &listenerwire.CatchupRegisterResult{
			Commit: commitOf(reg.Request, 20, 12, r.now), MailboxStreamID: streamA, AccountedSeq: 12, AccountedAt: r.now,
		},
	})
	// N's registration is in force: N writes its position from it on, a new context's, under its
	// own key.
	nw := one[nativeclient.WritePosition](t, effects)
	want := native.NativePosition{
		MailboxStreamID: streamA, MailboxSubject: r.siblingMailbox, RegistrationSeq: 20, RegistrationStream: registrationStream,
		AccountedSeq: 12, AccountedAt: r.now, Outcome: native.OutcomeRegistered,
	}
	if nw.Context != n || nw.Position != want {
		t.Fatalf("write %+v, want N's registration written as %+v", nw, want)
	}
	effects = r.step(nativeclient.PositionWritten{Now: r.now, Context: n, Write: nw.Write})
	// Step 2: O still holds copy 10, so N waits, and O does not retire.
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.SendRetirement](t, effects)
	none[nativeclient.Deliver](t, r.live(r.liveCopy(11, 10)))
	w := one[nativeclient.WritePosition](t, r.host(held.Ticket, nativeclient.HostApplied))
	if w.Context != o || w.Position.MailboxSeq != 10 {
		t.Fatalf("write %+v, want O's receipt of copy 10", w)
	}

	// Steps 3 and 4 together once O's receipt is durable: O takes copy 11 no more.
	effects = r.written(w.Write)
	none[nativeclient.Deliver](t, effects)
	merged := one[nativeclient.SendCatchup](t, effects)
	retire := one[nativeclient.SendRetirement](t, effects)
	if q := merged.Request; merged.Context != n || q.ReadSeq == nil || *q.ReadSeq != 0 || q.MailboxStreamID != streamA {
		t.Fatalf("catch-up %+v, want N's merged view from read_seq 0", merged)
	}
	if retire.Context != o {
		t.Fatalf("retirement %+v, want O's", retire)
	}

	effects = r.retirementFailed(retire, &nativeclient.ServiceRefused{Code: string(listenerwire.CatchupRefusalBadRequest)})
	if c := one[nativeclient.Close](t, effects); c.Context != o {
		t.Fatalf("close %+v, want O's connection", c)
	}
	none[nativeclient.SendRetirement](t, effects)
	if _, ok := r.m.View(o); ok {
		t.Fatal("the machine still holds O after its retirement's final answer")
	}
	wantCounts(t, r.live(r.liveCopy(12, 11)), nativeclient.CountUnknownContext)

	// N's read goes on: its own copy 5, whose source is below O's source_seq 9.
	id := merged.Request.RequestID
	d := one[nativeclient.Deliver](t, r.liveOn(n, serviceFrame(t, copyHeader(t, r.siblingMailbox, streamA, 5), r.siblingMailbox, 5, streamA, id, 0, envelopeBody(t, 5))))
	w = one[nativeclient.WritePosition](t, r.step(nativeclient.HostAnswer{Now: r.now, Context: n, Ticket: d.Ticket, Outcome: nativeclient.HostApplied}))
	if p := w.Position; w.Context != n || p.MailboxSeq != 5 || p.ReadSeq != 5 || p.SourceSeq != 5 || p.RegistrationSeq != 20 || p.MailboxSubject != r.siblingMailbox {
		t.Fatalf("write %+v, want N's own position at 5 with source_seq 5", w)
	}
	r.step(nativeclient.PositionWritten{Now: r.now, Context: n, Write: w.Write})
	// A live copy before N's activation point only wakes a merged read.
	none[nativeclient.Deliver](t, r.liveOn(n, republished(t, copyHeader(t, r.siblingMailbox, streamA, 13), r.siblingMailbox, 13, 12, envelopeBody(t, 13))))
	d = one[nativeclient.Deliver](t, r.liveOn(n, serviceFrame(t, copyHeader(t, r.siblingMailbox, streamA, 13), r.siblingMailbox, 13, streamA, id, 5, envelopeBody(t, 13))))
	w = one[nativeclient.WritePosition](t, r.step(nativeclient.HostAnswer{Now: r.now, Context: n, Ticket: d.Ticket, Outcome: nativeclient.HostApplied}))
	none[nativeclient.Deliver](t, r.step(nativeclient.PositionWritten{Now: r.now, Context: n, Write: w.Write}))
	r.liveOn(n, serviceFrame(t, registrationMarkerHeader(streamA, 20), r.siblingMailbox, 14, streamA, id, 13, nil))
	if v, _ := r.m.View(n); !v.Activated || v.ReadSeq != 14 {
		t.Fatalf("N's view %+v, want N activated at its registration's marker 14", v)
	}
}

// The scope change: the old context retires only once the new context's registration is
// in force, even when the old one holds nothing, and its retirement's result closes its
// connection. The bug it catches is a client that retires O before N's registration is in force,
// so mail published between reaches neither context.
func TestAScopeChangeRetiresTheOldContextOnlyOnceTheNewRegistrationIsInForce(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	o, n := r.ctx, r.sibling
	r.settle()
	none[nativeclient.SendRetirement](t, r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{
		ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
	}}))
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	none[nativeclient.SendRetirement](t, effects)
	reg := one[nativeclient.SendRegistration](t, effects).Request
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
		RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}})
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n,
		RequestID: reg.RequestID,
		Result:    &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, 8, 3, r.now), MailboxStreamID: streamA},
	})
	retire := one[nativeclient.SendRetirement](t, effects)
	w := one[nativeclient.WritePosition](t, effects)
	if c := one[nativeclient.SendCatchup](t, r.step(nativeclient.PositionWritten{Now: r.now, Context: n, Write: w.Write})); c.Context != n {
		t.Fatalf("catch-up %+v, want N's merged read", c)
	}
	// O's retirement went with N's registration in force, before N's first write was durable.
	if c := one[nativeclient.Close](t, r.retirementAnswer(retire, nil)); c.Context != o {
		t.Fatalf("close %+v, want O's connection", c)
	}
	if _, ok := r.m.View(o); ok {
		t.Fatal("the machine still holds O after its retirement")
	}
}

// libs-v-send-dial, retirement: a retirement is one change, whose change id its first attempt draws
// and every retry carries, each attempt under a request id of its own: a scope change's retirement
// of the old context after no answer within R, after a send the driver could not make and after a
// reconnect; then at the session's end, whose attempt takes the place of the one in flight; then
// after an unavailable answer. The new context's registration and its retirement at the end are
// changes of their own, each with its own change id. The bug it catches is a client that draws a
// new change id for a retry, which the service takes for another change.
func TestARetirementKeepsItsChangeIDAcrossEveryRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	o, n := r.ctx, r.sibling
	r.settle()
	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{
		ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
	}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := one[nativeclient.SendRegistration](t, effects).Request
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
		RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}})
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n,
		RequestID: reg.RequestID,
		Result:    &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, 8, 3, r.now), MailboxStreamID: streamA},
	})
	first := one[nativeclient.SendRetirement](t, effects)
	if first.Context != o || first.Request.Change != drawnChange(2) || reg.Change != drawnChange(1) {
		t.Fatalf("N's registration under change %s and O's retirement %+v, want changes %s and %s, each its own draw", reg.Change, first, drawnChange(1), drawnChange(2))
	}
	sent := []listenerwire.CatchupRetireRequest{first.Request}
	// retried requires s to be O's retirement again: the same change under a request id no earlier
	// attempt had.
	retried := func(after string, s nativeclient.SendRetirement) nativeclient.SendRetirement {
		t.Helper()
		for _, earlier := range sent {
			if s.Context != o || s.Request.Change != first.Request.Change || s.Request.RequestID == earlier.RequestID {
				t.Fatalf("after %s the retirement went as %+v, want O's change %s again under a new request id; earlier attempts %+v", after, s, first.Request.Change, sent)
			}
		}
		sent = append(sent, s.Request)
		return s
	}

	effects = r.fire(nativeclient.TimerRetirement, r.armedAt(effects, nativeclient.TimerRetirement))
	s := retried("no answer within R", one[nativeclient.SendRetirement](t, effects))
	effects = r.step(nativeclient.RequestFailed{Now: r.now, Context: o, Verb: listenerwire.CatchupVerbRetire, RequestID: s.Request.RequestID})
	retried("a send that failed", one[nativeclient.SendRetirement](t, r.fire(nativeclient.TimerRetirement, r.armedAt(effects, nativeclient.TimerRetirement))))
	r.step(nativeclient.Disconnected{Now: r.now, Context: o})
	retried("a reconnect", one[nativeclient.SendRetirement](t, r.step(nativeclient.Subscribed{Now: r.now, Context: o})))

	var atEnd nativeclient.SendRetirement
	for _, s := range all[nativeclient.SendRetirement](r.step(nativeclient.EndSession{Now: r.now})) {
		if s.Context == n {
			if s.Request.Change != drawnChange(3) {
				t.Fatalf("N's retirement at the end went as %+v, want a change of its own, %s", s, drawnChange(3))
			}
			continue
		}
		atEnd = retried("the session's end", s)
	}
	if atEnd.Context != o {
		t.Fatal("the session's end sent no retirement of O")
	}
	effects = r.retirementAnswer(atEnd, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable})
	retried("an unavailable answer", one[nativeclient.SendRetirement](t, r.fire(nativeclient.TimerRetirement, r.armedAt(effects, nativeclient.TimerRetirement))))
}

// libs-v-send-dial, session end: a session of three contexts ends with the retirement of every
// context sent in the one step, before any answer; each answer is reported with its send and
// answer time, and the report and then the session's Close follow the last answer. No registration,
// tail check or read goes with the end, and the session takes no input after its Close. The bugs it
// catches are a client that skips one context's retirement, and one that retires the contexts one
// after another.
func TestTheSessionEndRetiresEveryContextAtOnceAndReportsEachAnswer(t *testing.T) {
	t.Parallel()
	r, ids := sessionOf(t, "scope-n", "scope-x")
	r.now = r.now.Add(time.Minute)
	ended := r.now
	effects := r.step(nativeclient.EndSession{Now: r.now})
	rets := all[nativeclient.SendRetirement](effects)
	if got := contextsOf(rets); !slices.Equal(got, ids) {
		t.Fatalf("retirements of %v, want every context %v in the end's one step", got, ids)
	}
	none[nativeclient.SendRegistration](t, effects)
	none[nativeclient.SendTail](t, effects)
	none[nativeclient.SendCatchup](t, effects)

	var want []nativeclient.RetirementReport
	for i, s := range rets {
		effects = r.retirementAnswer(s, nil)
		want = append(want, nativeclient.RetirementReport{Context: s.Context, SentAt: ended, AnsweredAt: r.now, Result: retiredBy(s.Request)})
		if i < len(rets)-1 {
			none[nativeclient.EndReport](t, effects)
			none[nativeclient.Close](t, effects)
		}
	}
	report := wantEnd(t, effects)
	if !reportsEqual(report.Retirements, want) {
		t.Fatalf("report %+v, want %+v", report.Retirements, want)
	}
	for _, id := range ids {
		if v, _ := r.m.View(id); v.Registered {
			t.Fatalf("context %s %+v, want it retired", id, v)
		}
	}
	wantCounts(t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)), nativeclient.CountSessionEnded)
}

func reportsEqual(got, want []nativeclient.RetirementReport) bool {
	return slices.EqualFunc(got, want, func(a, b nativeclient.RetirementReport) bool {
		return a.Context == b.Context && a.SentAt.Equal(b.SentAt) && a.AnsweredAt.Equal(b.AnsweredAt) &&
			(a.Result == nil) == (b.Result == nil) && (a.Result == nil || *a.Result == *b.Result) &&
			(a.Refusal == nil) == (b.Refusal == nil) && (a.Refusal == nil || *a.Refusal == *b.Refusal) &&
			(a.Err == nil) == (b.Err == nil)
	})
}

// libs-v-send-dial, session end: catch-up answers one retirement unavailable, and the same
// retirement goes again after its interval under a new request id; the report holds the
// unavailable answer and the retry's success, each with its own send and answer time. The bug it
// catches is a client that drops a retried answer from the report, so the caller never learns the
// service was unavailable.
func TestTheSessionEndReportsAnUnavailableRetirementAndItsRetry(t *testing.T) {
	t.Parallel()
	r, ids := sessionOf(t, "scope-n")
	ended := r.now
	rets := all[nativeclient.SendRetirement](r.step(nativeclient.EndSession{Now: r.now}))
	if len(rets) != len(ids) {
		t.Fatalf("retirements %+v, want one of each of %v", rets, ids)
	}
	wait := uint64(2500)
	unavailable := &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait}
	effects := r.retirementAnswer(rets[0], unavailable)
	refused := r.now
	none[nativeclient.EndReport](t, effects)
	at := r.armedAt(effects, nativeclient.TimerRetirement)
	if !at.Equal(r.now.Add(2500 * time.Millisecond)) {
		t.Fatalf("retirement retry armed at %s, want retry_after_ms from the answer", at)
	}
	none[nativeclient.EndReport](t, r.retirementAnswer(rets[1], nil))
	other := r.now
	r.now = at
	again := one[nativeclient.SendRetirement](t, r.step(nativeclient.TimerFired{Now: at, Timer: nativeclient.Timer{Kind: nativeclient.TimerRetirement, Context: rets[0].Context}}))
	if again.Context != rets[0].Context || again.Request.RequestID == rets[0].Request.RequestID || again.Request.Change != rets[0].Request.Change {
		t.Fatalf("retry %+v, want %s's retirement again, the same change %s under a new request id", again, rets[0].Context, rets[0].Request.Change)
	}
	report := wantEnd(t, r.retirementAnswer(again, nil))
	want := []nativeclient.RetirementReport{
		{Context: rets[0].Context, SentAt: ended, AnsweredAt: refused, Refusal: nativeRefusal(rets[0].Request.Change, unavailable)},
		{Context: rets[1].Context, SentAt: ended, AnsweredAt: other, Result: retiredBy(rets[1].Request)},
		{Context: rets[0].Context, SentAt: at, AnsweredAt: r.now, Result: retiredBy(again.Request)},
	}
	if !reportsEqual(report.Retirements, want) {
		t.Fatalf("report %+v, want %+v", report.Retirements, want)
	}
}

// libs-v-send-dial, session end: one retirement fails with a refusal no retry can change; the
// failure is reported, its context stays registered, and it is not asked again, so the end
// finishes with the other contexts' answers. The bug it catches is a client that reports a failed
// context as retired, or that retries a failed retirement for ever and never closes.
func TestTheSessionEndReportsAFailedRetirementAndItsContextStaysRegistered(t *testing.T) {
	t.Parallel()
	r, _ := sessionOf(t, "scope-n", "scope-x")
	rets := all[nativeclient.SendRetirement](r.step(nativeclient.EndSession{Now: r.now}))
	failed := rets[1]
	effects := r.retirementFailed(failed, &nativeclient.ServiceRefused{Code: string(listenerwire.CatchupRefusalBadRequest)})
	none[nativeclient.SendRetirement](t, effects)
	none[nativeclient.Arm](t, effects)
	wantCounts(t, effects, nativeclient.CountRefusal)
	none[nativeclient.EndReport](t, r.retirementAnswer(rets[0], nil))
	report := wantEnd(t, r.retirementAnswer(rets[2], nil))
	var refused *nativeclient.ServiceRefused
	if len(report.Retirements) != 3 || report.Retirements[0].Context != failed.Context || report.Retirements[0].Refusal != nil ||
		!errors.As(report.Retirements[0].Err, &refused) || refused.Code != string(listenerwire.CatchupRefusalBadRequest) {
		t.Fatalf("report %+v, want the failure first among three answers", report.Retirements)
	}
	if v, _ := r.m.View(failed.Context); !v.Registered {
		t.Fatalf("context %s %+v, want it still registered after its failed retirement", failed.Context, v)
	}
	if v, _ := r.m.View(rets[0].Context); v.Registered {
		t.Fatalf("context %s %+v, want it retired", rets[0].Context, v)
	}
}

// libs-v-send-dial, suspension: a suspension sends no retirement; it closes the session's
// connection with every context still registered, and the machine takes no input after. The bug
// it catches is a client that retires its contexts at a suspension, which loses the mail a
// resumed agent's contexts wait for.
func TestASuspensionSendsNoRetirement(t *testing.T) {
	t.Parallel()
	r, ids := sessionOf(t, "scope-n")
	effects := r.step(nativeclient.Suspend{Now: r.now})
	none[nativeclient.SendRetirement](t, effects)
	if len(effects) != 1 || effects[0] != (nativeclient.Close{}) {
		t.Fatalf("effects %s, want the session's Close alone", show(effects))
	}
	for _, id := range ids {
		if v, _ := r.m.View(id); !v.Registered {
			t.Fatalf("context %s %+v, want it still registered", id, v)
		}
	}
	effects = r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))
	none[nativeclient.SendRetirement](t, effects)
	wantCounts(t, effects, nativeclient.CountSessionEnded)
}

// pendingRecovery is a session of four contexts, A (the rig's), B, C and D, set up for an end
// while recovery is pending: B and C each have a tail check in flight, and D's tail check
// answered an unknown challenge, whose report the host holds unanswered, so D's registration again
// waits for that report, and D's connection is lost. It returns the rig, the contexts in order,
// B's and C's tail requests and the ticket of D's report.
func pendingRecovery(t *testing.T) (r *rig, a, b, c, d, tailB, tailC string, reportD uint64) {
	t.Helper()
	r, _ = sessionOf(t, "scope-n", "scope-x", "scope-y")
	a, b, c, d = r.ctx, r.sibling, contextID(t, "scope-x"), contextID(t, "scope-y")
	beat := r.now.Add(nativeclient.DefaultHeartbeat)
	r.now = beat
	tailOf := func(ctx string) string {
		return one[nativeclient.SendTail](t, r.step(nativeclient.TimerFired{Now: beat, Timer: nativeclient.Timer{Kind: nativeclient.TimerHeartbeat, Context: ctx}})).Request.RequestID
	}
	tailB, tailC = tailOf(b), tailOf(c)
	effects := r.gone(d, tailOf(d), listenerwire.CatchupRefusalUnknown)
	none[nativeclient.SendRegistration](t, effects)
	reportD = one[nativeclient.ReportGap](t, effects).Ticket
	r.step(nativeclient.Disconnected{Now: r.now, Context: d})
	return r, a, b, c, d, tailB, tailC, reportD
}

// gone answers tail request id of context ctx with the challenge of code: retired, naming its
// record (retiredAt), or unknown over a head that carries lost.
func (r *rig) gone(ctx, id string, code listenerwire.CatchupRefusalCode) []nativeclient.Effect {
	r.t.Helper()
	reason := native.ContextChallengeUnknown
	if code == listenerwire.CatchupRefusalRetired {
		reason = native.ContextChallengeRetired
	}
	return r.challengeTail(ctx, id, bindingOf(r.t, ctx, reason, lostState, r.now))
}

// hostOf answers the host's ticket of context ctx with outcome.
func (r *rig) hostOf(ctx string, ticket uint64, outcome nativeclient.HostOutcome) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.HostAnswer{Now: r.now, Context: ctx, Ticket: ticket, Outcome: outcome})
}

// libs-v-send-dial, session end: the session ends while one retirement's answer is held and
// another has completed, a retired and an unknown challenge of tail checks, a reconnect, and the
// host's success for a challenge's report whose registration was pending arrive during the end: no
// registration and no report is sent during or after it; the reconnected context gets its
// retirement and nothing else, and the session's Close follows the last answer. A running session
// given the same answers reports each challenge and, after the host's success, registers each
// context again, as its control shows. The bug it catches is a client that keeps challenge
// recovery or reconnect recovery on during the end, so contexts the end retires register again and
// take copies for ever.
func TestNoRegistrationGoesDuringOrAfterTheSessionEnd(t *testing.T) {
	t.Parallel()
	t.Run("a running session registers again", func(t *testing.T) {
		t.Parallel()
		r, _, b, c, d, tailB, tailC, reportD := pendingRecovery(t)
		for _, gone := range []struct {
			ctx, tail string
			code      listenerwire.CatchupRefusalCode
		}{{b, tailB, listenerwire.CatchupRefusalRetired}, {c, tailC, listenerwire.CatchupRefusalUnknown}} {
			effects := r.gone(gone.ctx, gone.tail, gone.code)
			none[nativeclient.SendRegistration](t, effects)
			reg := one[nativeclient.SendRegistration](t, r.hostOf(gone.ctx, one[nativeclient.ReportGap](t, effects).Ticket, nativeclient.HostApplied))
			if reg.Context != gone.ctx || reg.Request.Acknowledges == nil {
				t.Fatalf("registration %+v, want %s's acknowledging its challenge", reg, gone.ctx)
			}
		}
		none[nativeclient.SendRegistration](t, r.step(nativeclient.Subscribed{Now: r.now, Context: d}))
		one[nativeclient.SendRegistration](t, r.hostOf(d, reportD, nativeclient.HostApplied))
	})
	t.Run("an ending session", func(t *testing.T) {
		t.Parallel()
		r, a, b, c, d, tailB, tailC, reportD := pendingRecovery(t)
		var during []nativeclient.Effect
		step := func(effects []nativeclient.Effect) []nativeclient.Effect {
			during = append(during, effects...)
			return effects
		}
		rets := all[nativeclient.SendRetirement](step(r.step(nativeclient.EndSession{Now: r.now})))
		if got := contextsOf(rets); !slices.Equal(got, sorted(a, b, c)) {
			t.Fatalf("retirements of %v, want each connected context's: %v", got, sorted(a, b, c))
		}
		byContext := map[string]nativeclient.SendRetirement{}
		for _, s := range rets {
			byContext[s.Context] = s
		}
		step(r.retirementAnswer(byContext[a], nil))
		step(r.gone(b, tailB, listenerwire.CatchupRefusalRetired))
		step(r.gone(c, tailC, listenerwire.CatchupRefusalUnknown))
		step(r.hostOf(d, reportD, nativeclient.HostApplied))
		reconnect := step(r.step(nativeclient.Subscribed{Now: r.now, Context: d}))
		retireD := one[nativeclient.SendRetirement](t, reconnect)
		if retireD.Context != d {
			t.Fatalf("retirement %+v, want the reconnected D's", retireD)
		}
		none[nativeclient.SendTail](t, reconnect)
		step(r.retirementAnswer(byContext[b], nil))
		step(r.retirementAnswer(byContext[c], nil))
		wantEnd(t, step(r.retirementAnswer(retireD, nil)))

		// After the end: the same answers and timers change nothing.
		after := r.gone(c, tailC, listenerwire.CatchupRefusalUnknown)
		after = append(after, r.step(nativeclient.Subscribed{Now: r.now, Context: d})...)
		after = append(after, r.fire(nativeclient.TimerRegistration, r.now.Add(time.Hour))...)
		wantCounts(t, after, nativeclient.CountSessionEnded, nativeclient.CountSessionEnded, nativeclient.CountSessionEnded)
		none[nativeclient.SendRegistration](t, append(during, after...))
		none[nativeclient.Deliver](t, during)
		none[nativeclient.ReportGap](t, during)
	})
}

func sorted(ids ...string) []string {
	return slices.Sorted(slices.Values(ids))
}
