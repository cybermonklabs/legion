//go:build natslive

package markcheck

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// marks-v-mail (7): mark a session and let the owner freeze it, and mark at binding_generation 1 a
// fifth session whose live contexts all name the mark's owner at binding_generation 0, and a sixth
// such session whose generation-0 contexts then all retire by their own stored retirement during
// the stop; store a copy, let fan-out copy it, then stop fan-out for twice the stream's age, during
// which a later source of the session ages out; early in the stop, let an operator put, by
// compare-and-set, the end of a second marked session's mark, and let a third marked session retire
// all its own contexts by their stored retirement. Start fan-out, store another copy, and let the
// first session's owner resume it; then take a fourth marked session's partition over, and let that
// session retire all its own contexts by their stored retirement after the deposed owner stops
// serving the partition and before the new owner's takeover completes. Pass: the mark still holds,
// the session keeps its contexts and is told of a possible gap below the copy stored after fan-out
// started, which covers the expired copy and the source that fan-out never copied, and it handles
// that copy, and the operator's end takes effect when fan-out starts and is answered ended, and the
// third and fourth sessions' marks end with case c at fan-out's start and at the takeover, while
// the fifth session's mark still stands after fan-out's start and its contexts are kept, and the
// sixth session's mark ends with case c at fan-out's start.
func TestMarksVMail7(t *testing.T) {
	t.Parallel()
	const (
		frozen    = "ses_stopped_frozen"
		operated  = "ses_stopped_operator_end"
		stoppedC  = "ses_stopped_own_retirement"
		takenC    = "ses_takeover_own_retirement"
		genKept   = "ses_gen0_kept"
		genRetire = "ses_gen0_retired"
	)
	r := StartRig(t, RigOptions{Sessions: []string{frozen}})
	ctx := testnats.Context(t)
	s := r.Settings
	a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, a)
	r.StartCatchup(t)

	gen0 := func(sid string, n int) *fanouttest.HeadContext {
		projects := []string{Project}
		if n > 1 {
			projects = append(projects, fmt.Sprintf("P%d", n))
		}
		return r.Heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, projects, nativeaccounts.RigOwner, 0))
	}
	contexts := map[string][]*fanouttest.HeadContext{
		frozen:    {r.Context(frozen, 1, 1), r.Context(frozen, 2, 1)},
		operated:  {r.Context(operated, 1, 1)},
		stoppedC:  {r.Context(stoppedC, 1, 1), r.Context(stoppedC, 2, 1)},
		takenC:    {r.Context(takenC, 1, 1), r.Context(takenC, 2, 1)},
		genKept:   {gen0(genKept, 1), gen0(genKept, 2)},
		genRetire: {gen0(genRetire, 1), gen0(genRetire, 2)},
	}
	for _, sid := range []string{frozen, operated, stoppedC, takenC, genKept, genRetire} {
		for _, c := range contexts[sid] {
			c.Register()
			r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		}
		fanouttest.PutPresence(t, r.Ops, sid, "instance-a")
	}
	presentAt := time.Now()
	for _, c := range contexts[frozen] {
		r.Handle(t, c, r.Mailbox(t, c)[0])
	}
	if answer, err := r.Owner.Suspend(ctx, frozen, 1, 1); err != nil || answer.Applied == nil || r.Owner.Agent(frozen) != fanouttest.AgentFrozen {
		t.Fatalf("the owner's suspend of %s ended with %+v, %v and its agent %s; want applied and frozen", frozen, answer, err, r.Owner.Agent(frozen))
	}
	for _, sid := range []string{operated, stoppedC, takenC, genKept, genRetire} {
		if answer := r.AwaitAnswer(t, sid, first(r.Mark(t, sid, 1, 1))); answer.Applied == nil {
			t.Fatalf("the mark of %s at binding 1 is answered %+v, want applied", sid, answer.MarkAnswer)
		}
	}

	copied, err := r.Senders.Daemon(ctx, frozen, []byte(`{"test":"copied before the stop"}`))
	if err != nil {
		t.Fatalf("store %s's copy before the stop: %v", frozen, err)
	}
	for _, c := range contexts[frozen] {
		r.AwaitItems(t, "the copy before the stop", c, native.MarkerRegistration, CopyOf(copied))
	}
	testwait.Until(t, "the checkpoint to pass the copy before the stop", func() (uint64, bool) {
		got := r.Checkpoint(t, 0)
		return got, got >= copied
	})
	testwait.Span(t, time.Until(presentAt.Add(s.PresenceAge+s.AbsenceBound+absenceSlack)), "the marked sessions stay absent past fan-out's absence bound while it runs, so its start's saved absence is past the bound")

	a.Stop(t)
	stoppedAt := time.Now()
	operatorEnd, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1)
	if err != nil {
		t.Fatalf("the operator's end of %s early in the stop: %v", operated, err)
	}
	for _, sid := range []string{stoppedC, genRetire} {
		for _, c := range contexts[sid] {
			c.Retire()
		}
	}
	uncopied, err := r.Senders.Daemon(ctx, frozen, []byte(`{"test":"stored during the stop"}`))
	if err != nil {
		t.Fatalf("store %s's source during the stop: %v", frozen, err)
	}
	t.Logf("early in the stop: the operator's end at %d of envoy_session_ends, and %s's source at %d of ENVOY_NOTIFICATIONS, which ages out before fan-out starts", operatorEnd, frozen, uncopied)
	testwait.Span(t, time.Until(stoppedAt.Add(2*s.NotificationsAge)), "fan-out stays stopped for twice the stream's age")

	b := r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, b)
	requireEnded(t, "the operator's end put while fan-out was stopped", endAnswered(t, r, "at fan-out's start", operated, endKey(t, operated, true), native.MarkEndCaseB, 2), native.MarkEndCaseB, 2)
	endedAt(t, r, "the operator's end put while fan-out was stopped", operated, native.MarkEndCaseB, 2)
	for _, sid := range []string{stoppedC, genRetire} {
		requireEnded(t, "an own retirement while fan-out was stopped", endAnswered(t, r, "at fan-out's start", sid, "", native.MarkEndCaseC, 1), native.MarkEndCaseC, 1)
		endedAt(t, r, "an own retirement while fan-out was stopped", sid, native.MarkEndCaseC, 1)
	}
	for _, sid := range []string{frozen, genKept} {
		requireStands(t, r, "after fan-out stood stopped for twice the stream's age", sid, 1)
		for _, c := range contexts[sid] {
			if value, kept := r.Kept(t, c); !kept {
				t.Errorf("after the stop %s's context %s has the value %+v, want it kept registered", sid, c.Ctx, value)
			}
		}
	}

	after, err := r.Senders.Daemon(ctx, frozen, []byte(`{"test":"after fan-out started"}`))
	if err != nil {
		t.Fatalf("store %s's copy after fan-out started: %v", frozen, err)
	}
	for _, c := range contexts[frozen] {
		testwait.Until(t, fmt.Sprintf("%s/%s to hold the copy of %d alone, the earlier copy expired", frozen, c.Ctx, after), func() ([]string, bool) {
			items := r.Items(t, c)
			held := r.Copies(t, c)
			return items, len(held) == 1 && natsgo.Header(held[0].Header).Get(native.HeaderSourceSeq) == native.FormatSequence(after)
		})
	}
	for _, sid := range []string{frozen, genKept} {
		requireNoRetirement(t, r, "after fan-out started on a saved absence past its bound", sid, contextIDs(contexts[sid])...)
	}
	if _, err := r.Owner.End(ctx, frozen, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end (a) of %s: %v", frozen, err)
	}
	endedAt(t, r, "the owner's resume", frozen, native.MarkEndCaseA, 1)
	for _, c := range contexts[frozen] {
		frames, result := r.CatchupRead(t, c, 0)
		var read []string
		var copyFrame *native.Frame
		for i, frame := range frames {
			read = append(read, fmt.Sprintf("%d %s gap %+v", frame.Sequence, frame.Item.Type, frame.GapBefore))
			if frame.Item.Type == native.ItemTypeCopy && copyFrame == nil {
				copyFrame = &frames[i]
			}
		}
		held := r.Copies(t, c)
		if copyFrame == nil || len(held) != 1 || copyFrame.Sequence != held[0].Sequence || copyFrame.GapBefore == nil || copyFrame.GapBefore.Kind != native.GapKindRetention {
			t.Fatalf("the resumed session's read of %s from 0 sent the frames [%s] and answered %+v; want its first copy the one of %d stored after fan-out started, told of a retention gap below it covering the expired copy of %d and the uncopied source %d", c.Ctx, strings.Join(read, "; "), result, after, copied, uncopied)
		}
		r.Handle(t, c, held[0])
	}

	reached, release := make(chan struct{}), make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	takerOpts := r.HookedFanoutOptions("fanout-c", CopyHooks{Marks: scan.MarksHooks{BeforeTakeoverEndC: func(uint32) {
		reachedOnce.Do(func() { close(reached) })
		<-release
	}}})
	taker := r.StartFanout(t, 1, takerOpts)
	b.Proxy.Withhold(livenessSubject(0), "")
	testwait.Receive(t, "the new owner's takeover to reach its derivation of end (c)", reached)
	for _, request := range r.RetirementRequests(t, takenC) {
		for _, c := range contexts[takenC] {
			if request.ContextID == c.Ctx {
				t.Fatalf("before the session's own retirement during takeover: fan-out requested the retirement of %s/%s at revision %d, want none while its mark stands", takenC, c.Ctx, request.Revision)
			}
		}
	}
	for _, c := range contexts[takenC] {
		c.Retire()
	}
	releaseOnce.Do(func() { close(release) })
	r.AwaitRuns(t, taker, 0)
	requireEnded(t, "an own retirement during the takeover", endAnswered(t, r, "at the takeover", takenC, "", native.MarkEndCaseC, 1), native.MarkEndCaseC, 1)
	endedAt(t, r, "an own retirement during the takeover", takenC, native.MarkEndCaseC, 1)
	requireStands(t, r, "after the takeover", genKept, 1)
	for _, c := range contexts[genKept] {
		if value, ok := r.ContextValue(t, c); !ok || value.Status != listenerwire.FanoutContextStatusRegistered {
			t.Errorf("%s's generation-0 context %s reads %+v (present %t), want it kept registered", genKept, c.Ctx, value, ok)
		}
	}
	requireNoRetirement(t, r, "after the takeover", genKept, contextIDs(contexts[genKept])...)
}
