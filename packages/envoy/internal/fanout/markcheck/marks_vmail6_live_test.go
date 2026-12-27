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

// wakeP99 is the Verification's bound on the 99th percentile of the times from each session-mail
// message's storage to its owner's receipt of the wake.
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

// wakeReceipt is one session-mail session's timed wake: its source message's sequence and stored
// time in ENVOY_NOTIFICATIONS, the sequence and stored time of the wake fan-out stored on its owner's
// lane after that source, and when the owner accepted that wake from its lane.
type wakeReceipt struct {
	sid                          string
	source, wake                 uint64
	sourceAt, wakeAt, receivedAt time.Time
}

// receiptWaits is case (6)'s timing decision: each of want sessions has its owner's receipt of the
// wake stored after its source, and the 99th percentile of the waits from each source's storage to
// that receipt is at most bound. It returns the waits sorted and their 99th percentile.
func receiptWaits(receipts []wakeReceipt, want int, bound time.Duration) ([]time.Duration, time.Duration, error) {
	if len(receipts) != want || want == 0 {
		return nil, 0, fmt.Errorf("timed %d session-mail receipts, want %d", len(receipts), want)
	}
	waits := make([]time.Duration, 0, len(receipts))
	for _, r := range receipts {
		switch {
		case r.wake <= r.source:
			return nil, 0, fmt.Errorf("%s's wake at %d is not stored after its source at %d", r.sid, r.wake, r.source)
		case r.receivedAt.Before(r.sourceAt):
			return nil, 0, fmt.Errorf("%s's owner received its wake at %d at %s, before its source at %d was stored at %s", r.sid, r.wake, r.receivedAt.Format(time.RFC3339Nano), r.source, r.sourceAt.Format(time.RFC3339Nano))
		}
		waits = append(waits, r.receivedAt.Sub(r.sourceAt))
	}
	slices.Sort(waits)
	p99 := waits[(len(waits)*99+99)/100-1]
	if p99 > bound {
		return waits, p99, fmt.Errorf("the 99th percentile of the %d session-mail receipt times is %s, want at most %s; the times sorted: %v", len(waits), p99, bound, waits)
	}
	return waits, p99, nil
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

// Case (6)'s timing judges each owner's receipt of its wake, not the wake's storage: 67 receipts
// 150 ms after their sources pass, a wake stored promptly but received past the bound fails it, and a
// missing or misattributed receipt fails before any percentile is judged.
func TestCaseSixJudgesTheOwnersReceiptNotTheWakesStorage(t *testing.T) {
	t.Parallel()
	source := time.Date(2026, time.December, 27, 4, 0, 0, 0, time.UTC)
	var healthy []wakeReceipt
	for i := range 67 {
		healthy = append(healthy, wakeReceipt{sid: fmt.Sprintf("ses_wake_%03d", i), source: uint64(2*i + 1), wake: uint64(2*i + 2), sourceAt: source, wakeAt: source.Add(100 * time.Millisecond), receivedAt: source.Add(150 * time.Millisecond)})
	}
	if _, p99, err := receiptWaits(healthy, 67, wakeP99); err != nil || p99 != 150*time.Millisecond {
		t.Fatalf("67 receipts 150 ms after their sources judge %s, %v; want a 150 ms 99th percentile and no error", p99, err)
	}
	late := slices.Clone(healthy)
	late[40].receivedAt = source.Add(wakeP99 + time.Second)
	if _, p99, err := receiptWaits(late, 67, wakeP99); err == nil {
		t.Fatalf("a wake stored 100 ms after its source but received %s after it passed with a %s 99th percentile; want the bound to fail", wakeP99+time.Second, p99)
	}
	missing := slices.Clone(healthy)
	missing[10].receivedAt = time.Time{}
	if _, _, err := receiptWaits(missing, 67, wakeP99); err == nil {
		t.Fatal("66 receipts and one wake never received passed; want the missing receipt to fail")
	}
	if _, _, err := receiptWaits(healthy[:66], 67, wakeP99); err == nil {
		t.Fatal("66 of 67 sessions timed passed; want incomplete coverage to fail")
	}
	before := slices.Clone(healthy)
	before[5].receivedAt = source.Add(-time.Millisecond)
	if _, _, err := receiptWaits(before, 67, wakeP99); err == nil {
		t.Fatal("a receipt before its source's storage passed; want a receipt of another message to fail")
	}
	earlier := slices.Clone(healthy)
	earlier[7].wake = earlier[7].source
	if _, _, err := receiptWaits(earlier, 67, wakeP99); err == nil {
		t.Fatal("a wake stored at or before its source's sequence passed; want a wake of an earlier message to fail")
	}
}
