//go:build natslive

package markcheck

import (
	"context"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// marks-v-mail (2): stop the owner right after it writes a mark, before the agent is frozen, while
// copies wait; then start it again. Pass: the agent stays awake and handles each copy waiting at the
// mark, and the session's mail stored after the mark is delivered too.
func TestMarksVMail2(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)

	m := &mailed{sid: "ses_stopped_at_mark", send: func(ctx context.Context, data []byte) (uint64, error) {
		return r.Senders.Daemon(ctx, "ses_stopped_at_mark", data)
	}}
	m.contexts = []*fanouttest.HeadContext{r.Context(m.sid, 1, 1), r.Context(m.sid, 2, 1)}
	for _, c := range m.contexts {
		c.Register()
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	}
	m.mail(t, r, "waiting 1")
	m.mail(t, r, "waiting 2")

	id, p := r.Mark(t, m.sid, 1, 1)
	r.Owner.Stop()
	testwait.Until(t, "fan-out to write the record of the mark at "+strconv.FormatUint(p, 10), func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, m.sid)
		return rec, ok && rec.N == 1 && rec.Ended == nil
	})
	m.mail(t, r, "after the mark")
	for _, c := range m.contexts {
		for _, msg := range r.Copies(t, c) {
			r.Handle(t, c, msg)
		}
	}

	owner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{})
	answer := testwait.Until(t, "the mark's answer on the owner's lane", func() (LaneAnswer, bool) {
		answers := r.AnswersTo(t, m.sid, id)
		if len(answers) == 0 {
			return LaneAnswer{}, false
		}
		return answers[0], true
	})
	lane := r.Lane(t, nativeaccounts.RigOwner)
	owner.AwaitRead(t, lane[len(lane)-1].Seq)
	if got := owner.Agent(m.sid); got != fanouttest.AgentAwake {
		t.Fatalf("the started owner holds %s's agent %s, want it awake: the stopped owner froze nothing", m.sid, got)
	}
	if answer.Applied == nil {
		t.Fatalf("the mark of %s is answered %+v, want applied", m.sid, answer.MarkAnswer)
	}
	requireAppliedPositions(t, r, nativeaccounts.RigOwner, m)
	if rec, ok := r.Record(t, m.sid); !ok || rec.Ended != nil {
		t.Fatalf("%s's record reads %+v, %t once its agent handled every copy, want the mark standing", m.sid, rec, ok)
	}
}
