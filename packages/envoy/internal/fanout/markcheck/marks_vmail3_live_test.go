//go:build natslive

package markcheck

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// expirySlack is how late after its age a message may still be read: nats-server takes an aged
// message out at its next expiry pass, and the case reads each mailbox once a second.
const expirySlack = 10 * time.Second

// tracked is one message whose expiry case (3) watches: where it was stored, when, and when the case
// first read it gone.
type tracked struct {
	what   string
	stored time.Time
	gone   time.Time
}

// marks-v-mail (3): mark a session and stop its owner; store a session copy and a topic copy for it
// and for the unmarked control session, which stays present and handles nothing; keep the marked
// session without presence past twice the longest of ENVOY_NOTIFICATIONS' age and fan-out's absence
// bound; within the stream's age before the owner starts, store one more copy; then start the owner
// and let it resume the session. Pass: the session and topic copies leave the marked session's
// mailbox at the stream's age counted from their own storage, as the control session's do, its
// position ages out at its keep, it still holds its contexts past fan-out's absence bound, and when
// it wakes it is told of a possible gap below its oldest kept copy and handles the copy stored
// before its owner started.
func TestMarksVMail3(t *testing.T) {
	t.Parallel()
	const sid, control = "ses_kept", "ses_control"
	r := StartRig(t, RigOptions{Sessions: []string{sid}})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	catchup := r.StartCatchup(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("catch-up logged:\n%s", catchup.Output.String())
		}
	})
	s := r.Settings
	ctx := testnats.Context(t)

	marked := []*fanouttest.HeadContext{r.Context(sid, 1, 1), r.Context(sid, 2, 1)}
	controlled := r.Context(control, 1, 1)
	for _, c := range append([]*fanouttest.HeadContext{controlled}, marked...) {
		c.Register(alpha)
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	}
	positions := map[string]*tracked{}
	for _, c := range marked {
		r.Registered(t, c)
		msg, ok := r.PositionKey(t, c)
		if !ok {
			t.Fatalf("%s/%s's position reads absent right after its write", sid, c.Ctx)
		}
		positions[c.Ctx] = &tracked{what: sid + "/" + c.Ctx + "'s position", stored: msg.Time}
	}
	presentAt := time.Now()
	fanouttest.PutPresence(t, r.Ops, sid, "instance-a")
	fanouttest.PutPresence(t, r.Ops, control, "instance-control")
	renewed := time.Now()
	id, _ := r.Mark(t, sid, 1, 1)
	answer := testwait.Until(t, "the owner's mark of "+sid+" to be answered", func() (LaneAnswer, bool) {
		answers := r.AnswersTo(t, sid, id)
		if len(answers) == 0 {
			return LaneAnswer{}, false
		}
		return answers[0], true
	})
	if answer.Applied == nil {
		t.Fatalf("the owner's mark of %s is answered %+v; want applied", sid, answer.MarkAnswer)
	}
	r.Owner.Stop()

	mine, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"session copy"}`))
	if err != nil {
		t.Fatalf("store %s's session copy: %v", sid, err)
	}
	theirs, err := r.Senders.Daemon(ctx, control, []byte(`{"test":"control's session copy"}`))
	if err != nil {
		t.Fatalf("store %s's session copy: %v", control, err)
	}
	topic, err := r.Senders.Topic(ctx, alpha, []byte(`{"test":"topic copy"}`))
	if err != nil {
		t.Fatalf("store the topic copy: %v", err)
	}
	for _, c := range marked {
		r.AwaitItems(t, "the marked session's copies", c, native.MarkerRegistration, CopyOf(mine), CopyOf(topic))
	}
	r.AwaitItems(t, "the control session's copies", controlled, native.MarkerRegistration, CopyOf(theirs), CopyOf(topic))
	copies := map[*fanouttest.HeadContext]map[uint64]*tracked{}
	for _, c := range append([]*fanouttest.HeadContext{controlled}, marked...) {
		copies[c] = map[uint64]*tracked{}
		for _, msg := range r.Copies(t, c) {
			copies[c][msg.Sequence] = &tracked{what: fmt.Sprintf("%s/%s's copy of the source at %s", c.SID, c.Ctx, natsgo.Header(msg.Header).Get(native.HeaderSourceSeq)), stored: msg.Time}
		}
	}

	longest := max(s.NotificationsAge, s.AbsenceBound)
	keptUntil := presentAt.Add(s.PresenceAge + 2*longest)
	testwait.Until(t, fmt.Sprintf("the marked session to stay without presence past twice %s after its presence lapsed", longest), func() (string, bool) {
		if time.Since(renewed) >= s.Heartbeat {
			fanouttest.PutPresence(t, r.Ops, control, "instance-control")
			renewed = time.Now()
		}
		now := time.Now()
		for c, held := range copies {
			present := map[uint64]bool{}
			for _, msg := range r.Copies(t, c) {
				present[msg.Sequence] = true
			}
			for seq, m := range held {
				if !present[seq] && m.gone.IsZero() {
					m.gone = now
				}
			}
		}
		for _, c := range marked {
			if _, ok := r.PositionKey(t, c); !ok && positions[c.Ctx].gone.IsZero() {
				positions[c.Ctx].gone = now
			}
		}
		time.Sleep(time.Second)
		return time.Until(keptUntil).String() + " left", !time.Now().Before(keptUntil)
	})
	for _, held := range copies {
		for _, m := range held {
			requireAgedOut(t, m, s.CopyTTL)
		}
	}
	for _, m := range positions {
		requireAgedOut(t, m, s.PositionKeep)
	}
	for _, c := range marked {
		if value, kept := r.Kept(t, c); !kept {
			t.Errorf("%s's context %s, without presence past twice fan-out's absence bound while marked, has the value %+v; want it kept registered", sid, c.Ctx, value)
		}
	}
	if t.Failed() {
		// The owner's start and the woken session's read below presume the copies aged out and the contexts kept.
		t.FailNow()
	}

	last, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"before the owner starts"}`))
	if err != nil {
		t.Fatalf("store %s's copy before its owner starts: %v", sid, err)
	}
	kept := map[string]bus.SubjectMessage{}
	for _, c := range marked {
		held := testwait.Until(t, fmt.Sprintf("%s/%s's copy of %d, stored before the owner starts", sid, c.Ctx, last), func() ([]bus.SubjectMessage, bool) {
			held := r.Copies(t, c)
			return held, len(held) > 0 && natsgo.Header(held[len(held)-1].Header).Get(native.HeaderSourceSeq) == native.FormatSequence(last)
		})
		if len(held) != 1 {
			t.Fatalf("%s/%s holds %d copies once the one stored before the owner starts landed; want that one alone, every earlier copy aged out", sid, c.Ctx, len(held))
		}
		kept[c.Ctx] = held[0]
	}
	owner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{})
	testwait.Until(t, "the started owner to find a stored wake of "+sid, func() (int, bool) {
		n := owner.Wakes(sid)
		return n, n > 0
	})
	if _, err := owner.End(ctx, sid, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the started owner's end of %s's mark: %v", sid, err)
	}

	for _, c := range marked {
		frames, result := r.CatchupRead(t, c, 0)
		var read []string
		var first *native.Frame
		for i, frame := range frames {
			read = append(read, fmt.Sprintf("%d %s gap %+v", frame.Sequence, frame.Item.Type, frame.GapBefore))
			if frame.Item.Type == native.ItemTypeCopy && first == nil {
				first = &frames[i]
			}
		}
		want := kept[c.Ctx].Sequence
		if first == nil || first.Sequence != want || first.GapBefore == nil || first.GapBefore.Kind != native.GapKindRetention {
			t.Fatalf("the woken session's read of %s from 0 sent the frames [%s] and answered %+v; want its first copy the one stored before its owner started, at %d, told of a retention gap below it", c.Ctx, strings.Join(read, "; "), result, want)
		}
		r.Handle(t, c, kept[c.Ctx])
		if msg, ok := r.PositionKey(t, c); !ok {
			t.Fatalf("%s/%s's position after it handled the copy at %d reads absent, %+v", sid, c.Ctx, want, msg)
		}
	}
}

// requireAgedOut checks that m left its store at its age from its own storage: present until then,
// gone within expirySlack after.
func requireAgedOut(t *testing.T, m *tracked, age time.Duration) {
	t.Helper()
	due := m.stored.Add(age)
	switch {
	case m.gone.IsZero():
		t.Errorf("%s, stored at %s, is still held past its age %s", m.what, m.stored.Format(time.RFC3339Nano), age)
	case m.gone.Before(due):
		t.Errorf("%s, stored at %s, left at %s, before its age %s had passed", m.what, m.stored.Format(time.RFC3339Nano), m.gone.Format(time.RFC3339Nano), age)
	case m.gone.After(due.Add(expirySlack)):
		t.Errorf("%s, stored at %s, left at %s, more than %s after its age %s had passed", m.what, m.stored.Format(time.RFC3339Nano), m.gone.Format(time.RFC3339Nano), expirySlack, age)
	}
}
