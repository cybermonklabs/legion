//go:build natslive

package markcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// mail8Within bounds a case (8) wait on one step of fan-out or the listener: retire's done once
// its hook can decide, and a message's delivery through the session consumer; each takes fan-out
// or the listener seconds, so a wait past it fails at the step rather than at the test's deadline.
const mail8Within = 3 * time.Minute

// mail8Retire is what the move tool's stand-in's retire of a session came to, and when it returned.
type mail8Retire struct {
	replies []native.MoveBackReply
	err     error
	at      time.Time
}

// mail8StartRetire sends retire of sid from the move tool's stand-in, again until fan-out answers
// done, on a goroutine, and answers the channel its outcome arrives on.
func mail8StartRetire(t *testing.T, r *Rig, sid string) <-chan mail8Retire {
	t.Helper()
	tool := r.Rig.MoveTool(t, 0)
	run := "run-" + freshID(t)
	ctx := testnats.Context(t)
	done := make(chan mail8Retire, 1)
	go func() {
		replies, err := tool.Retire(ctx, sid, run)
		done <- mail8Retire{replies: replies, err: err, at: time.Now()}
	}()
	return done
}

// mail8AwaitDone waits up to mail8Within until retire of sid answers done.
func mail8AwaitDone(t *testing.T, what, sid string, done <-chan mail8Retire) mail8Retire {
	t.Helper()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("%s: the move tool's retire of %s answered %+v, %v; want done", what, sid, got.replies, got.err)
		}
		return got
	case <-time.After(mail8Within):
		t.Fatalf("%s: the move tool's retire of %s answered no done within %s", what, sid, mail8Within)
		return mail8Retire{}
	}
}

// mail8NotDone fails the test where retire of sid has already answered.
func mail8NotDone(t *testing.T, what, sid string, done <-chan mail8Retire) {
	t.Helper()
	select {
	case got := <-done:
		t.Fatalf("%s: retire of %s answered %+v, %v; want it not done yet", what, sid, got.replies, got.err)
	default:
	}
}

func mail8NotDoneDuringQuiet(t *testing.T, what, sid string, done <-chan mail8Retire) {
	t.Helper()
	select {
	case got := <-done:
		t.Fatalf("%s: retire of %s answered %+v, %v; want it not done yet", what, sid, got.replies, got.err)
	case <-time.After(vcopyQuiet):
	}
}

// mail8Head is c's head key's newest value in envoy_context_records, read at its leader.
func mail8Head(t *testing.T, r *Rig, c *fanouttest.HeadContext) listenerwire.CatchupContextHead {
	t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	msg, err := r.Ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	if err != nil {
		t.Fatalf("read the head of %s/%s at its leader: %v", c.SID, c.Ctx, err)
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
	if err != nil {
		t.Fatalf("decode the head of %s/%s: %v", c.SID, c.Ctx, err)
	}
	return head
}

// mail8RequireWireRetired fails the test unless c's stored head reads retired at its leader under
// the registration it held before the move back.
func mail8RequireWireRetired(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext, registration string) {
	t.Helper()
	if head := mail8Head(t, r, c); head.Status != listenerwire.CatchupStatusRetired || head.Registration.ID != registration {
		t.Errorf("%s: the stored head of %s/%s reads %s under the registration %s, want retired under %s, with no re-registration", what, c.SID, c.Ctx, head.Status, head.Registration.ID, registration)
	}
}

// mail8EndM is the first end (m) answer to sid's mark on the rig owner's lane: an answer with no end
// key, of case m.
func mail8EndM(t *testing.T, r *Rig, sid string) (LaneEnd, bool) {
	t.Helper()
	for _, a := range r.EndAnswersOf(t, nativeaccounts.RigOwner, sid) {
		if a.Echo.Key == "" && a.Echo.Case == native.MarkEndCaseM {
			return a, true
		}
	}
	return LaneEnd{}, false
}

// mail8RequireEndedM fails the test unless, read once retire answered done, sid's record reads ended
// with case m at n and the owner's lane holds the end (m) answer, stored before retire returned.
func mail8RequireEndedM(t *testing.T, r *Rig, what, sid string, n uint64, got mail8Retire) {
	t.Helper()
	if rec, ok := r.Record(t, sid); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM || rec.Ended.N != n {
		t.Errorf("%s: once retire answered done %s's record reads %+v (present %t), want it ended (m) at N %d", what, sid, rec, ok, n)
	}
	answer, ok := mail8EndM(t, r, sid)
	if !ok {
		t.Errorf("%s: once retire answered done the owner's lane holds no end (m) answer of %s", what, sid)
		return
	}
	if answer.Time.After(got.at) {
		t.Errorf("%s: %s's end (m) answer was stored at %s, after retire answered done at %s", what, sid, answer.Time.Format(time.RFC3339Nano), got.at.Format(time.RFC3339Nano))
	}
}

// mail8NoAppliedAfter fails the test where, within a quiet span, the owner's lane holds an applied
// answer to a mark of sid stored after at.
func mail8NoAppliedAfter(t *testing.T, r *Rig, what, sid string, at time.Time) {
	t.Helper()
	testwait.Span(t, vcopyQuiet, "an applied answer after retire's done would be stored within this span")
	for _, a := range r.AnswersOf(t, nativeaccounts.RigOwner, sid) {
		if a.Applied != nil && a.Time.After(at) {
			t.Errorf("%s: the owner's lane holds the applied answer %+v of %s at %s, after retire answered done", what, a.MarkAnswer, sid, a.Time.Format(time.RFC3339Nano))
		}
	}
}

// mail8WithRetireEnd is opts with wrap as the service's wrap of its retire-end hook.
func mail8WithRetireEnd(opts service.Options, wrap func(next service.RetireEndFunc) service.RetireEndFunc) service.Options {
	var hooks service.MarksTestHooks
	if opts.Marks.TestHooks != nil {
		hooks = *opts.Marks.TestHooks
	}
	hooks.WrapRetireEnd = wrap
	opts.Marks.TestHooks = &hooks
	return opts
}

// mail8Seen is a retire-end wrap that runs see before each call of the hook for sid.
func mail8Seen(sid string, see func()) func(next service.RetireEndFunc) service.RetireEndFunc {
	return func(next service.RetireEndFunc) service.RetireEndFunc {
		return func(ctx context.Context, s string) (bool, error) {
			if s == sid {
				see()
			}
			return next(ctx, s)
		}
	}
}

// mail8Suspended has the rig's owner suspend sid at N 1 of binding 1, applied, and waits until it
// holds the session's agent frozen.
func mail8Suspended(t *testing.T, r *Rig, sid string) {
	t.Helper()
	if answer, err := r.Owner.Suspend(testnats.Context(t), sid, 1, 1); err != nil || answer.Applied == nil {
		t.Fatalf("the owner's suspend of %s is answered %+v, %v; want applied", sid, answer, err)
	}
	testwait.Until(t, "the owner to freeze "+sid+"'s agent", func() (fanouttest.AgentState, bool) {
		got := r.Owner.Agent(sid)
		return got, got == fanouttest.AgentFrozen
	})
}

// mail8Contexts registers two contexts of sid naming the rig's owner at binding 1, each with its
// registration marker handled, and answers them with each one's registration id.
func mail8Contexts(t *testing.T, r *Rig, sid string) ([]*fanouttest.HeadContext, map[*fanouttest.HeadContext]string) {
	t.Helper()
	var cs []*fanouttest.HeadContext
	registrations := map[*fanouttest.HeadContext]string{}
	for n := 1; n <= 2; n++ {
		c := r.Context(sid, n, 1)
		c.Register()
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		r.Handle(t, c, r.Mailbox(t, c)[0])
		cs = append(cs, c)
		registrations[c] = c.Head().Registration.ID
	}
	return cs, registrations
}

// mail8Register registers session sid with l the legacy way, as cmd/listener's own tests do: a
// consumer registration on /v1/interests/subscribe, self-subscribed, following its own agent
// subject in every project, where the rig's senders store its direct mail.
func mail8Register(t *testing.T, l *Listener, sid string) {
	t.Helper()
	body, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: sid, Topics: []string{contracts.AgentSubject("*", sid)}, SelfSubscribed: true, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-" + freshID(t)}})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sid, err)
	}
	ctx, cancel := context.WithTimeout(testnats.Context(t), time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, l.URL+"/v1/interests/subscribe", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("the registration request of %s: %v", sid, err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerAPIToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("register %s with the listener: %v", sid, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the listener answered the registration of %s with %s", sid, response.Status)
	}
}

// mail8Yielded waits up to mail8Within until sid's session consumer on ENVOY_NOTIFICATIONS, which
// the listener made at its registration, yields the message at seq to a pull, as it yields it to
// the session through the listener.
func mail8Yielded(t *testing.T, r *Rig, sid string, seq uint64) {
	t.Helper()
	name, ok := bus.SessionConsumerName(sid)
	if !ok {
		t.Fatalf("no session consumer can be named after %s", sid)
	}
	js := r.Ops.JetStream(bus.Stream)
	ctx, cancel := context.WithTimeout(testnats.Context(t), mail8Within)
	defer cancel()
	var yielded []uint64
	last := "no read yet"
	for ctx.Err() == nil {
		consumer, err := js.Consumer(ctx, bus.Stream, name)
		if err != nil {
			last = "the consumer: " + err.Error()
			time.Sleep(time.Second)
			continue
		}
		info, err := consumer.Info(ctx)
		if err != nil {
			last = "the consumer's info: " + err.Error()
			time.Sleep(time.Second)
			continue
		}
		state := fmt.Sprintf("filters %q from %d, delivered through %d, %d pending", info.Config.FilterSubjects, info.Config.OptStartSeq, info.Delivered.Stream, info.NumPending)
		batch, err := consumer.Fetch(32, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			last = fmt.Sprintf("yielded %v; %s; fetch: %v", yielded, state, err)
			time.Sleep(time.Second)
			continue
		}
		for msg := range batch.Messages() {
			if meta, err := msg.Metadata(); err == nil {
				yielded = append(yielded, meta.Sequence.Stream)
			}
		}
		if slices.Contains(yielded, seq) {
			return
		}
		last = fmt.Sprintf("yielded %v; %s; batch: %v", yielded, state, batch.Error())
	}
	t.Fatalf("within %s %s's session consumer %s yielded no message at %d; last read: %s\nthe servers say of it:\n%s", mail8Within, sid, name, seq, last, r.SaysOf(bus.Stream, name))
}

// mail8HeldHook takes over, or restarts in its place, the deposed owner of d's partition 0 with the
// new owner's retire-end hook held for d's session: retire reaches the new owner's heads view and
// its hook, whose wrap answers not done until released, so the partition's goroutine goes on serving
// the owner's retry of N n, a source above the retirement, which finds no live head and is answered
// not_owner; then the held call is released, and only then does the deposed write land.
func mail8HeldHook(t *testing.T, r *Rig, d *vcopyDeposed, restart bool, n uint64) {
	t.Helper()
	settled, reached := newVcopySignal(d.sid), newVcopySignal(d.sid)
	var released atomic.Bool
	holder := "fanout-b"
	if restart {
		holder = d.a.Holder
	}
	opts := r.FanoutOptions(holder)
	opts.LagReadHooks.ReconcileSettled = settled.see
	opts = mail8WithRetireEnd(opts, func(next service.RetireEndFunc) service.RetireEndFunc {
		return func(ctx context.Context, s string) (bool, error) {
			if s == d.sid && !released.Load() {
				reached.see(s)
				return false, nil
			}
			return next(ctx, s)
		}
	})
	if restart {
		d.a.conn.Close()
		b := r.StartFanout(t, 0, opts)
		testwait.Until(t, b.Holder+" restarted to run partition 0", func() (bool, bool) { return b.Owner(0) != nil, b.Owner(0) != nil })
	} else {
		d.takeOver(t, opts)
	}
	testwait.Receive(t, "the new owner's reconcile to write the deposed copy back", settled.seen)
	done := mail8StartRetire(t, r, d.sid)
	vcopyRetireAtRequest(t, r, d.c)
	testwait.Receive(t, "retire to reach the new owner's heads view and its held hook", reached.seen)
	retry, _ := r.Mark(t, d.sid, 1, n)
	refusedNotOwner(t, "the owner's retry of N "+strconv.FormatUint(n, 10)+" past the retirement", r.AwaitAnswer(t, d.sid, retry))
	mail8NotDone(t, "while the hook's call is held", d.sid, done)
	if rec, ok := r.Record(t, d.sid); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM || rec.Ended.N != n {
		t.Fatalf("while the retire-end hook is held after the owner's retry, %s's record reads %+v (present %t), want the retry's fence ended (m) at N %d", d.sid, rec, ok, n)
	}
	if answer, ok := mail8EndM(t, r, d.sid); !ok || answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseM || answer.Ended.N != n {
		t.Fatalf("while the retire-end hook is held after the owner's retry, the owner's lane holds %+v (present %t), want the end (m) answer at N %d", answer.EndAnswer, ok, n)
	}
	released.Store(true)
	got := mail8AwaitDone(t, "once the held call is released", d.sid, done)
	mail8RequireEndedM(t, r, "once the held call is released", d.sid, n, got)
	d.requireRefused(t, "the deposed write released after the retry's decision")
	mail8NoAppliedAfter(t, r, "after the deposed write's release", d.sid, got.at)
}

// marks-v-mail (8): stop the owner of a marked session and let the move tool's stand-in move a
// cohort that holds it back to the listener, ending with retire. Repeat with its stored
// wire-registered contexts carrying Lost, with decoded authority kept, without re-registration.
// After the move back, store a message for the session, then start its owner. Then let the owner
// mark the session again. Also move back a session whose mark ended by (a) before the move and whose
// record is still kept, then let its owner mark it again. Also let the owner of a third session mark
// it after retire's requests are published and before the leader-read stored heads show the
// retirement, and hold that mark's record write in a fixture before it reaches envoy_session_marks,
// so that it lands only after the hook's call. Also let the owner of a fourth session mark it, let
// the deposed owner's checkpoint pass the mark's source at INFRA-8633's checkpoint batch bound while
// its create is in flight, so that the new owner has no replay of that source, take that session's
// partition over, let retire for the fourth session reach the new owner's hook once its reconcile
// has written back that session's copy, hold the deposed create in a fixture and release it as the
// new owner's hook is called, so that it races the hook's write; then, for a fifth session, let the
// deposed owner's checkpoint pass the mark's source at the batch bound while its create is in
// flight, as for the fourth session, take its partition over, let retire for it reach the new
// owner's heads view while part (2)'s RegisterRetireEnd call for the session is held in a fixture,
// let the owner retry the same N, a source above the retirement, which finds no live head, release
// the held call once that retry has been decided, and let the deposed create land only after that
// decision; run the fifth session twice, once with the takeover and once with a restart of the
// partition's owner in its place; then the same as the fifth for a sixth session whose earlier mark
// ended by (a) and whose ended record is still kept, so that the deposed write is a retake of that
// record. Also, for a seventh marked session whose owner runs with the agent frozen, crash its
// partition's owner after its write of the record ended with case m and before it stores the end's
// answer, and let the move tool's stand-in send retire again, which reaches the new owner. Also, for
// an eighth marked session, let the deposed owner's checkpoint pass its mark's source at INFRA-8633's
// checkpoint batch bound before a takeover while its create is held in a fixture, stop that
// session's owner before it retries, and let the move tool's stand-in send retire for it; release
// the deposed create once retire answers done; run the eighth session twice, once so and once with a
// restart of the new owner's process after its reconcile's write-back and before retire reaches it.
// Also, for a ninth marked session, take its partition over while the deposed owner's create is in
// flight, hold the new owner's reconcile in a test hook, in one run before its listing of
// markcopy.* returns and in another after it and before it reaches that session's copy, let the
// deposed owner's checkpoint pass the mark's source at the batch bound before the takeover, as for
// the fourth session, so that the new owner has no replay of that source, let retire for it reach
// the new owner's hook, then release the deposed create and, once it has landed, the reconcile.
// Pass: also in the loss-mark repeat, each stored head reads wire-retired without re-registration,
// retire answers done only after the mark is written ended with case m and its answer is stored on
// the owner's lane, the stopped owner is woken by it, the message stored after the move back reaches
// the session through the listener, fan-out stores no copy for the retired contexts, and both new
// marks, the first mark and the retake, are refused not_owner, and the third session's mark is ended
// with case m and its answer stored before retire answers done; and retire answers done for the
// fourth, fifth and sixth sessions only once each record reads ended with case m, whichever of the
// fourth session's two writes lands first, the fifth session's deposed create, in both its runs, and
// the sixth's deposed retake are refused, and no owner gets an applied answer after that; and for
// the seventh session retire answers done only once the end (m) answer is stored, and its running
// owner gets that answer and resumes its agent; and for the eighth session, in both runs, retire
// answers done while its owner is still stopped, once the record reads ended with case m, and the
// released deposed create is refused; and for the ninth session retire answers done only once the
// record that the deposed create wrote reads ended with case m.
//
// The move tool's stand-in sends retire alone, and the case answers each retirement request fan-out
// publishes as catch-up commits it. The session reaches the listener as a legacy session does: it
// registers with the rig's listener, a consumer registration, and a message reaches it once its
// session consumer on ENVOY_NOTIFICATIONS yields the message. The fifth and sixth sessions' held
// hook call answers not done until released, since the hook runs on the partition's goroutine,
// whose views hand-off the retry's decision needs.
func TestMarksVMail8(t *testing.T) {
	t.Parallel()

	t.Run("1 to 3: the move back, its loss-mark repeat, a kept ended record, and a mark held across retire's hook", func(t *testing.T) {
		const moved, lost, ended, held = "ses_mail8_moved", "ses_mail8_lost", "ses_mail8_ended", "ses_mail8_held"
		r := StartRig(t, RigOptions{})
		ctx := testnats.Context(t)
		hooks := fanouttest.NewMarkHooks()
		hookCalled := newVcopySignal(held)
		opts := mail8WithRetireEnd(r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks}), mail8Seen(held, func() { hookCalled.see(held) }))
		f := r.StartFanout(t, 0, opts)
		r.AwaitMarksOn(t, f)
		listener := r.StartListener(t, 1, ListenerOptions{})

		contexts := map[string][]*fanouttest.HeadContext{}
		registrations := map[*fanouttest.HeadContext]string{}
		for _, sid := range []string{moved, lost, ended, held} {
			cs, regs := mail8Contexts(t, r, sid)
			contexts[sid] = cs
			for c, id := range regs {
				registrations[c] = id
			}
		}
		mail8Suspended(t, r, moved)
		mail8Suspended(t, r, lost)
		markApplied(t, r, ended, 1, 1)
		if _, err := r.Owner.End(ctx, ended, native.MarkEndCaseA, 1, 1); err != nil {
			t.Fatalf("the owner's end (a) of %s: %v", ended, err)
		}
		awaitRecord(t, r, "the owner's end (a) of "+ended+" before the move", ended, endedBy(native.MarkEndCaseA, 1))
		for _, c := range contexts[lost] {
			lossMarked(t, r, c)
		}
		r.Owner.Stop()

		for _, sid := range []string{moved, lost} {
			done := mail8StartRetire(t, r, sid)
			if sid == lost {
				if !testwait.Holds(mail8Within, 50*time.Millisecond, func() bool {
					requests := r.RetirementRequests(t, sid)
					for _, c := range contexts[sid] {
						if !slices.ContainsFunc(requests, func(req listenerwire.CatchupOwnerRetirementRequest) bool { return req.ContextID == c.Ctx }) {
							return false
						}
					}
					return true
				}) {
					t.Fatalf("the loss-mark move back: fan-out requested %v, want every loss-mark context's retirement within %s", r.RetirementRequests(t, sid), mail8Within)
				}
				for _, c := range contexts[sid] {
					if head := mail8Head(t, r, c); head.Status != listenerwire.CatchupStatusRegistered || head.Lost != listenerwire.CatchupLostKept {
						t.Fatalf("before the loss-mark retirement commits, %s/%s's stored head reads %+v, want wire-registered with its loss marker kept", sid, c.Ctx, head)
					}
				}
				mail8NotDoneDuringQuiet(t, "while the loss-mark contexts' stored heads still read registered", sid, done)
			}
			for _, c := range contexts[sid] {
				vcopyRetireAtRequest(t, r, c)
			}
			got := mail8AwaitDone(t, "the move back", sid, done)
			mail8RequireEndedM(t, r, "the move back of "+sid, sid, 1, got)
			for _, c := range contexts[sid] {
				mail8RequireWireRetired(t, r, "the move back of "+sid, c, registrations[c])
			}
		}
		done := mail8StartRetire(t, r, ended)
		for _, c := range contexts[ended] {
			vcopyRetireAtRequest(t, r, c)
		}
		mail8AwaitDone(t, "the move back of a kept ended record", ended, done)
		if rec, ok := r.Record(t, ended); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 {
			t.Errorf("after the move back %s's record reads %+v (present %t), want its end (a) at N 1 kept", ended, rec, ok)
		}

		after := map[string]uint64{}
		for _, sid := range []string{moved, lost} {
			mail8Register(t, listener, sid)
			seq, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"after the move back"}`))
			if err != nil {
				t.Fatalf("store %s's message after the move back: %v", sid, err)
			}
			after[sid] = seq
		}
		owner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{})
		for _, sid := range []string{moved, lost} {
			mail8Yielded(t, r, sid, after[sid])
		}
		testwait.Span(t, vcopyQuiet, "a copy fan-out made of a message after the move back would be stored within this span")
		for _, sid := range []string{moved, lost} {
			for _, c := range contexts[sid] {
				if items := r.Items(t, c); slices.Contains(items, CopyOf(after[sid])) {
					t.Errorf("fan-out stored a copy of %d in %s's retired context %s: %v", after[sid], sid, c.Ctx, items)
				}
			}
		}
		lane := r.Lane(t, nativeaccounts.RigOwner)
		for _, sid := range []string{moved, lost} {
			if _, ok := mail8EndM(t, r, sid); !ok {
				t.Fatalf("before the started owner reads its lane after retire answered done, the lane holds no end (m) answer of %s", sid)
			}
		}
		owner.AwaitRead(t, lane[len(lane)-1].Seq)
		for _, sid := range []string{moved, lost} {
			if got := owner.Agent(sid); got != fanouttest.AgentAwake {
				t.Errorf("the started owner holds %s's agent %s once it read the end (m) answer, want it resumed", sid, got)
			}
		}
		for _, sid := range []string{moved, lost, ended} {
			id := ownerMark(t, owner, nativeaccounts.RigOwner, sid, 1, 2)
			refusedNotOwner(t, "the owner's mark of "+sid+" after the move back", r.AwaitAnswer(t, sid, id))
		}

		done = mail8StartRetire(t, r, held)
		for _, c := range contexts[held] {
			testwait.Until(t, "retire's request of "+c.SID+"/"+c.Ctx+" to be published", func() ([]listenerwire.CatchupOwnerRetirementRequest, bool) {
				got := r.RetirementRequests(t, held)
				return got, slices.ContainsFunc(got, func(req listenerwire.CatchupOwnerRetirementRequest) bool { return req.ContextID == c.Ctx })
			})
		}
		mail8NotDoneDuringQuiet(t, "while the third session's heads still read live", held, done)
		put := hooks.HoldRecordWrite(held)
		t.Cleanup(put.Release)
		ownerMark(t, owner, nativeaccounts.RigOwner, held, 1, 1)
		testwait.Receive(t, "the third session's record write to be held", put.Held())
		for _, c := range contexts[held] {
			vcopyRetireAtRequest(t, r, c)
		}
		testwait.Receive(t, "retire to reach the hook while the third session's record write is held", hookCalled.seen)
		mail8NotDoneDuringQuiet(t, "while the third session's record write is held", held, done)
		mail8NotDone(t, "while the third session's record write is held", held, done)
		put.Release()
		got := mail8AwaitDone(t, "the mark held across retire's hook", held, done)
		mail8RequireEndedM(t, r, "the mark held across retire's hook", held, 1, got)
		mail8NoAppliedAfter(t, r, "the mark held across retire's hook", held, got.at)
	})

	t.Run("4: the deposed create released as the new owner's hook is called", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		d := vcopyDeposedCreate(t, r, "ses_mail8_race", 1, true, nil)
		settled, called := newVcopySignal(d.sid), newVcopySignal(d.sid)
		var release sync.Once
		opts := r.FanoutOptions("fanout-b")
		opts.LagReadHooks.ReconcileSettled = settled.see
		opts = mail8WithRetireEnd(opts, mail8Seen(d.sid, func() {
			called.see(d.sid)
			release.Do(d.create.Release)
		}))
		d.takeOver(t, opts)
		testwait.Receive(t, "the new owner's reconcile to write the deposed copy back", settled.seen)
		done := mail8StartRetire(t, r, d.sid)
		vcopyRetireAtRequest(t, r, d.c)
		testwait.Receive(t, "retire to reach the new owner's hook", called.seen)
		got := mail8AwaitDone(t, "the deposed create racing the hook's write", d.sid, done)
		mail8RequireEndedM(t, r, "the deposed create racing the hook's write", d.sid, 1, got)
		at := vcopyRecordMessage(t, r, d.sid)
		mail8NoAppliedAfter(t, r, "the deposed create racing the hook's write", d.sid, got.at)
		if now := vcopyRecordMessage(t, r, d.sid); now.Sequence != at.Sequence {
			t.Errorf("after retire answered done %s's record moved from %d to %d", d.sid, at.Sequence, now.Sequence)
		}
	})

	for _, row := range []struct {
		name    string
		restart bool
	}{
		{name: "5: the takeover"},
		{name: "5: a restart of the partition's owner", restart: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			d := vcopyDeposedCreate(t, r, "ses_mail8_fifth", 1, true, nil)
			mail8HeldHook(t, r, d, row.restart, 1)
		})
	}

	for _, row := range []struct {
		name    string
		restart bool
	}{
		{name: "6: a retake of a kept ended record, the takeover"},
		{name: "6: a retake of a kept ended record, a restart of the partition's owner", restart: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			const sid = "ses_mail8_sixth"
			d := vcopyDeposedCreate(t, r, sid, 2, true, func() {
				markApplied(t, r, sid, 1, 1)
				if _, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 1, 1); err != nil {
					t.Fatalf("the owner's end (a) of %s: %v", sid, err)
				}
				awaitRecord(t, r, "the owner's end (a) of "+sid, sid, endedBy(native.MarkEndCaseA, 1))
			})
			mail8HeldHook(t, r, d, row.restart, 2)
		})
	}

	t.Run("7: a crash between the end (m) write and its answer", func(t *testing.T) {
		r := StartRig(t, RigOptions{})
		const sid = "ses_mail8_crash"
		a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
		r.AwaitMarksOn(t, a)
		cs, _ := mail8Contexts(t, r, sid)
		mail8Suspended(t, r, sid)
		dropped := a.Proxy.DropPublishes(native.OwnerWakePrefix)
		done := mail8StartRetire(t, r, sid)
		for _, c := range cs {
			vcopyRetireAtRequest(t, r, c)
		}
		endedWait := time.NewTimer(mail8Within)
		defer endedWait.Stop()
		endedPoll := time.NewTicker(50 * time.Millisecond)
		defer endedPoll.Stop()
		for {
			rec, ok := r.Record(t, sid)
			if ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseM && rec.Ended.N == 1 {
				break
			}
			select {
			case got := <-done:
				t.Fatalf("while the end's answer publish is dropped: retire of %s answered %+v, %v while its record reads %+v (present %t), want ended (m) at N 1 before done", sid, got.replies, got.err, rec, ok)
			case <-endedWait.C:
				t.Fatalf("within %s while the end's answer publish is dropped, %s's record reads %+v (present %t), want ended (m) at N 1", mail8Within, sid, rec, ok)
			case <-endedPoll.C:
			}
		}
		testwait.Until(t, "the end's answer to reach the dropped publish", func() (int, bool) {
			n := len(dropped.Publishes())
			return n, n > 0
		})
		mail8NotDone(t, "while the end's answer is unstored", sid, done)
		a.Crash(t)
		if answer, ok := mail8EndM(t, r, sid); ok {
			t.Fatalf("after the crash the owner's lane holds the end (m) answer %+v, want none", answer.EndAnswer)
		}
		b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
		r.AwaitRuns(t, b, 0)
		got := mail8AwaitDone(t, "retire again on the new owner", sid, done)
		mail8RequireEndedM(t, r, "retire again on the new owner", sid, 1, got)
		if _, ok := mail8EndM(t, r, sid); !ok {
			t.Fatalf("before the running owner resumes its agent after retire answered done, the lane holds no end (m) answer of %s", sid)
		}
		testwait.Until(t, "the running owner to resume "+sid+"'s agent on the end (m) answer", func() (fanouttest.AgentState, bool) {
			got := r.Owner.Agent(sid)
			return got, got == fanouttest.AgentAwake
		})
	})

	for _, row := range []struct {
		name    string
		restart bool
	}{
		{name: "8: the owner stopped"},
		{name: "8: the owner stopped, the new owner restarted after its write-back", restart: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			d := vcopyDeposedCreate(t, r, "ses_mail8_stopped", 1, true, nil)
			r.Owner.Stop()
			settled := newVcopySignal(d.sid)
			opts := r.FanoutOptions("fanout-b")
			opts.LagReadHooks.ReconcileSettled = settled.see
			b := d.takeOver(t, opts)
			testwait.Receive(t, "the new owner's reconcile to write the deposed copy back", settled.seen)
			if row.restart {
				b.Stop(t)
				b = r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))
				testwait.Until(t, "the restarted owner to set the view pending again", func() (marks.Pending, bool) {
					p := b.Owner(0)
					if p == nil {
						return nil, false
					}
					pending := p.MarkPending(d.sid)
					_, ok := pending.(marks.PendingWrittenBack)
					return pending, ok
				})
			}
			done := mail8StartRetire(t, r, d.sid)
			vcopyRetireAtRequest(t, r, d.c)
			got := mail8AwaitDone(t, "retire while the owner is stopped", d.sid, done)
			mail8RequireEndedM(t, r, "retire while the owner is stopped", d.sid, 1, got)
			d.requireRefused(t, "the deposed create released once retire answered done")
		})
	}

	for _, row := range []struct {
		name    string
		listing bool
	}{
		{name: "9: the reconcile held before its markcopy listing returns", listing: true},
		{name: "9: the reconcile held after its listing, before the session's copy"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := StartRig(t, RigOptions{})
			d := vcopyDeposedCreate(t, r, "ses_mail8_held_reconcile", 1, true, nil)
			hold, called := newVcopyHold(t), newVcopySignal(d.sid)
			defer hold.Release()
			opts := r.FanoutOptions("fanout-b")
			if row.listing {
				opts.LagReadHooks.BeforeMarkcopyListing = hold.wait
			} else {
				opts.LagReadHooks.BeforeReconcileSession = func(s string) {
					if s == d.sid {
						hold.wait()
					}
				}
			}
			opts = mail8WithRetireEnd(opts, mail8Seen(d.sid, func() { called.see(d.sid) }))
			d.takeOver(t, opts)
			hold.await(t, "the new owner's reconcile to be held")
			done := mail8StartRetire(t, r, d.sid)
			vcopyRetireAtRequest(t, r, d.c)
			testwait.Receive(t, "retire to reach the new owner's hook while its reconcile is held", called.seen)
			mail8NotDoneDuringQuiet(t, "while the new owner's reconcile is held and the deposed create is still withheld", d.sid, done)
			landed := d.landCreate(t)
			hold.Release()
			got := mail8AwaitDone(t, "retire once the reconcile goes on", d.sid, done)
			mail8RequireEndedM(t, r, "retire once the reconcile goes on", d.sid, 1, got)
			if rec, ok := r.Record(t, d.sid); !ok || rec.PublicationID != landed.PublicationID || rec.Version <= landed.Version {
				t.Errorf("once retire answered done %s's record reads %+v (present %t), want the record the deposed create wrote, %+v, ended (m)", d.sid, rec, ok, landed)
			}
		})
	}
}
