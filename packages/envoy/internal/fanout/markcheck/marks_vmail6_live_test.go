//go:build natslive

package markcheck

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sendAfterLapse is the Verification's window after a session's presence expires within which its
// message is sent.
const sendAfterLapse = 10 * time.Second

// waked is one of case (6)'s marked sessions: its owner, its context, how its one message is sent,
// and whether its presence is kept.
type waked struct {
	sid, owner string
	ctx        *fanouttest.HeadContext
	send       func(ctx context.Context, data []byte) (uint64, error)
	present    bool
}

// sourceStoredAt is the time ENVOY_NOTIFICATIONS stored its message at seq, read at its leader.
func sourceStoredAt(t *testing.T, r *Rig, seq uint64) time.Time {
	t.Helper()
	msg, err := r.Ops.Leader(bus.Stream).NextBySubject(testnats.Context(t), bus.Stream, ">", seq)
	if err != nil || msg.Sequence != seq {
		t.Fatalf("read %s's message at %d at its leader: %+v, %v", bus.Stream, seq, msg.Sequence, err)
	}
	return msg.Time
}

// marks-v-mail (6): while the owners run, let 100 marked sessions handle all their mail, 34 of a
// project, 33 in no project and 33 whose only mail is role mail; let 90 lose their presence and keep
// 10 frozen but present. Send each session-mail session one message, within 10 seconds after its
// presence expires where it lapsed, and time its owner's receipt of the wake from the message's
// storage. Each owner suspends its sessions, so their agents are frozen before the presence phase.
// Pass: no alert fires while the owners run, each owner gets a wake, and the 99th percentile of the
// 67 session-mail receipt times is at most 2 seconds.
func TestMarksVMail6(t *testing.T) {
	t.Parallel()
	const second = "owner-b"
	r := StartRig(t, RigOptions{Owners: []string{second}})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	alert := unhandledHour(t, r.Settings)
	secondOwner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{Token: second})
	owners := map[string]*fanouttest.Owner{nativeaccounts.RigOwner: r.Owner, second: secondOwner}

	var sessions []*waked
	for i := range 100 {
		w := &waked{sid: fmt.Sprintf("ses_wake_%03d", i), owner: []string{nativeaccounts.RigOwner, second}[i%2], present: i%10 == 0}
		var topics []string
		switch {
		case i < 34:
			w.ctx = r.Heads.ContextOf(w.sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, w.owner, 1))
			w.send = func(ctx context.Context, data []byte) (uint64, error) { return r.Senders.Daemon(ctx, w.sid, data) }
		case i < 67:
			topic := fmt.Sprintf("notifications.team.wake%03d", i)
			topics = []string{topic}
			w.ctx = r.Heads.ContextOf(w.sid, native.NewContextAuthority(native.ProjectScopePerson, false, nil, w.owner, 1))
			w.send = func(ctx context.Context, data []byte) (uint64, error) { return r.Senders.Topic(ctx, topic, data) }
		default:
			w.ctx = r.Heads.ContextOf(w.sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, w.owner, 1))
		}
		w.ctx.Register(topics...)
		sessions = append(sessions, w)
	}
	for _, w := range sessions {
		r.AwaitItems(t, "the registration", w.ctx, native.MarkerRegistration)
		r.Handle(t, w.ctx, r.Mailbox(t, w.ctx)[0])
	}
	type suspended struct {
		answer native.MarkAnswer
		err    error
	}
	done := map[string]chan suspended{}
	for _, w := range sessions {
		suspendedBy := make(chan suspended, 1)
		done[w.sid] = suspendedBy
		go func() {
			answer, err := owners[w.owner].Suspend(testnats.Context(t), w.sid, 1, 1)
			suspendedBy <- suspended{answer, err}
		}()
	}
	for _, w := range sessions {
		got, ok := testwait.Within(done[w.sid], freezeWithin)
		if !ok {
			t.Fatalf("the suspend of %s by %s did not freeze its agent within %s of its handled mail", w.sid, w.owner, freezeWithin)
		}
		if got.err != nil || got.answer.Applied == nil || owners[w.owner].Agent(w.sid) != fanouttest.AgentFrozen {
			t.Fatalf("the suspend of %s by %s ended with %+v, %v and its agent %s; want applied and frozen", w.sid, w.owner, got.answer, got.err, owners[w.owner].Agent(w.sid))
		}
	}
	var lastPresence time.Time
	for _, w := range sessions {
		if w.present {
			defer keepPresent(t, r, w.sid)()
		} else {
			fanouttest.PutPresence(t, r.Ops, w.sid, "instance-a")
		}
		lastPresence = time.Now()
	}

	testwait.Span(t, time.Until(lastPresence.Add(r.Settings.PresenceAge)), "the lapsing sessions' presence keys expire")
	expired := time.Now()
	sources := map[string]uint64{}
	stored := map[string]time.Time{}
	var scraped []float64
	for _, w := range sessions {
		if w.send == nil {
			continue
		}
		seq, err := w.send(testnats.Context(t), []byte(`{"test":"wake me"}`))
		if err != nil {
			t.Fatalf("store the message of %s: %v", w.sid, err)
		}
		sources[w.sid], stored[w.sid] = seq, sourceStoredAt(t, r, seq)
	}
	if late := time.Since(expired); late > sendAfterLapse {
		t.Fatalf("the session-mail messages were sent over %s after the lapsed sessions' presence expired, want within %s", late, sendAfterLapse)
	}

	received := map[string]wakeReceipt{}
	testwait.Until(t, "each session-mail session's owner to receive the wake stored after its message", func() (int, bool) {
		scraped = append(scraped, f.Scrape(t)[service.CopyUnhandledAgeSeries])
		lanes := map[string][]LaneMessage{}
		for _, w := range sessions {
			source, sent := sources[w.sid]
			if _, done := received[w.sid]; !sent || done {
				continue
			}
			lane, read := lanes[w.owner]
			if !read {
				lane = r.Lane(t, w.owner)
				lanes[w.owner] = lane
			}
			for _, m := range lane {
				if wake := m.MarkedMail; wake == nil || wake.Session != w.sid || m.Seq <= source {
					continue
				}
				if at, ok := owners[w.owner].WakeReceivedAt(m.Seq); ok {
					received[w.sid] = wakeReceipt{sid: w.sid, source: source, wake: m.Seq, sourceAt: stored[w.sid], wakeAt: m.Time, receivedAt: at}
				}
				break
			}
		}
		return len(sources) - len(received), len(received) == len(sources)
	})
	// The owners run and the copies wait unhandled; the series is read for half the checks' alert hour, so it shows
	// the waiting copies' age while it stays below the rule's threshold.
	for until := expired.Add(r.Settings.UnhandledAlert / 2); time.Now().Before(until); time.Sleep(time.Second) {
		scraped = append(scraped, f.Scrape(t)[service.CopyUnhandledAgeSeries])
	}
	if slices.Max(scraped) <= 0 {
		t.Errorf("%s read %v over the %s after the messages, with copies waiting unhandled; want it to show their age", service.CopyUnhandledAgeSeries, scraped, r.Settings.UnhandledAlert/2)
	}
	for name := range owners {
		if !slices.ContainsFunc(sessions, func(w *waked) bool { _, ok := received[w.sid]; return ok && w.owner == name }) {
			t.Errorf("the owner %s received no wake of its session-mail sessions", name)
		}
	}
	var all []wakeReceipt
	for _, w := range sessions {
		if rec, ok := received[w.sid]; ok {
			all = append(all, rec)
			t.Logf("%s: source %d stored %s; wake %d stored %s; received %s, %s after its source", rec.sid, rec.source, rec.sourceAt.Format(time.RFC3339Nano), rec.wake, rec.wakeAt.Format(time.RFC3339Nano), rec.receivedAt.Format(time.RFC3339Nano), rec.receivedAt.Sub(rec.sourceAt))
		}
	}
	waits, p99, err := receiptWaits(all, 67, wakeP99)
	if len(waits) > 0 {
		t.Logf("the %d session-mail receipt times: median %s, 99th percentile %s, longest %s", len(waits), waits[len(waits)/2], p99, waits[len(waits)-1])
	}
	if err != nil {
		t.Error(err)
	}
	for _, w := range sessions {
		if w.present && owners[w.owner].Agent(w.sid) != fanouttest.AgentFrozen {
			t.Errorf("%s's agent is %s after its presence was kept, want it frozen", w.sid, owners[w.owner].Agent(w.sid))
		}
	}
	for _, age := range scraped {
		if age > alert {
			t.Errorf("while the owners ran %s read %.1f s, past the %.0f s at which envoy_marks_copy_unhandled_hour fires", service.CopyUnhandledAgeSeries, age, alert)
			break
		}
	}
}
