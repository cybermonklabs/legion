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

// wakeP99 is the Verification's bound on the 99th percentile of the session-mail wake times.
const wakeP99 = 2 * time.Second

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
// presence expires where it lapsed, and time its owner's wake from the message's storage. Pass: no
// alert fires while the owners run, each owner gets a wake, and the 99th percentile of the 67
// session-mail wake times is at most 2 seconds.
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
	for _, w := range sessions {
		var id string
		if w.owner == nativeaccounts.RigOwner {
			id, _ = r.Mark(t, w.sid, 1, 1)
		} else {
			id = ownerMark(t, secondOwner, second, w.sid, 1, 1)
		}
		if answer := answeredWithin(t, r, "the mark of a session that handled all its mail", w.owner, w.sid, id); answer.Applied == nil {
			t.Fatalf("the mark of %s by %s is answered %+v, want applied", w.sid, w.owner, answer.MarkAnswer)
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
		stored[w.sid] = sourceStoredAt(t, r, seq)
	}
	if late := time.Since(expired); late > sendAfterLapse {
		t.Fatalf("the session-mail messages were sent over %s after the lapsed sessions' presence expired, want within %s", late, sendAfterLapse)
	}

	waits := map[string]time.Duration{}
	testwait.Until(t, "a wake of each session-mail session on its owner's lane", func() (int, bool) {
		scraped = append(scraped, f.Scrape(t)[service.CopyUnhandledAgeSeries])
		for _, w := range sessions {
			at, ok := stored[w.sid]
			if !ok {
				continue
			}
			if _, done := waits[w.sid]; done {
				continue
			}
			for _, wake := range r.WakesOf(t, w.owner, w.sid) {
				if !wake.Before(at) {
					waits[w.sid] = wake.Sub(at)
					break
				}
			}
		}
		return len(stored) - len(waits), len(waits) == len(stored)
	})
	// The owners run and the copies wait unhandled; the series is read for half the checks' alert hour, so it shows
	// the waiting copies' age while it stays below the rule's threshold.
	for until := expired.Add(r.Settings.UnhandledAlert / 2); time.Now().Before(until); time.Sleep(time.Second) {
		scraped = append(scraped, f.Scrape(t)[service.CopyUnhandledAgeSeries])
	}
	if slices.Max(scraped) <= 0 {
		t.Errorf("%s read %v over the %s after the messages, with copies waiting unhandled; want it to show their age", service.CopyUnhandledAgeSeries, scraped, r.Settings.UnhandledAlert/2)
	}
	for name, o := range owners {
		var read bool
		for _, w := range sessions {
			if w.owner == name && w.send != nil && o.Wakes(w.sid) > 0 {
				read = true
				break
			}
		}
		if !read {
			testwait.Until(t, "the owner "+name+" to read a wake", func() (bool, bool) {
				for _, w := range sessions {
					if w.owner == name && w.send != nil && o.Wakes(w.sid) > 0 {
						return true, true
					}
				}
				return false, false
			})
		}
	}
	all := make([]time.Duration, 0, len(waits))
	for _, d := range waits {
		all = append(all, d)
	}
	slices.Sort(all)
	p99 := all[(len(all)*99+99)/100-1]
	t.Logf("the %d session-mail wake times: median %s, 99th percentile %s, longest %s", len(all), all[len(all)/2], p99, all[len(all)-1])
	if len(all) != 67 {
		t.Errorf("timed %d session-mail wakes, want 67", len(all))
	}
	if p99 > wakeP99 {
		t.Errorf("the 99th percentile of the %d session-mail wake times is %s, want at most %s; the times sorted: %v", len(all), p99, wakeP99, all)
	}
	for _, age := range scraped {
		if age > alert {
			t.Errorf("while the owners ran %s read %.1f s, past the %.0f s at which envoy_marks_copy_unhandled_hour fires", service.CopyUnhandledAgeSeries, age, alert)
			break
		}
	}
}
