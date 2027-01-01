package notice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var start = time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)

func after(offset time.Duration) time.Time { return start.Add(offset) }

type rig struct {
	*Notices
	clock     *clocktest.Fake
	steps     map[time.Duration]func()
	service   func(now time.Time) ReadService
	presence  map[string]time.Time
	projects  map[string]string
	ends      map[string]string
	isRead    bool
	refusing  bool
	refuses   string
	sent      []string
	events    []string
	messageID []string
}

func newRig(border time.Time) *rig {
	r := &rig{clock: clocktest.New(start), steps: map[time.Duration]func(){}, service: serviceRuns,
		presence: map[string]time.Time{}, projects: map[string]string{}, ends: map[string]string{}}
	r.Notices = New(r, Config{Presences: r, Slice: r, Border: border, Clock: r.clock})
	return r
}

func serviceRuns(now time.Time) ReadService {
	return ReadService{StoredAt: now, ReadServiceRecord: native.ReadServiceRecord{Since: after(-time.Hour), Previous: now.Add(-30 * time.Second)}}
}

func (r *rig) note(what, session string) {
	r.events = append(r.events, fmt.Sprintf("%s %s at %s", what, session, r.clock.Now().Sub(start)))
}

func (r *rig) ReadService(context.Context) (ReadService, error) {
	return r.service(r.clock.Now()), nil
}

func (r *rig) Newest(_ context.Context, session string) (time.Time, error) {
	return r.presence[session], nil
}

func (r *rig) End(_ context.Context, mailbox string) (string, error) {
	return cmp.Or(r.ends[mailbox], mailbox), nil
}

func (r *rig) Unread(ctx context.Context, mailbox string) (string, bool, error) {
	end, err := r.End(ctx, mailbox)
	return end, !r.isRead, err
}

func (r *rig) Project(session string) (string, bool, error) {
	project, isNamed := r.projects[session]
	if !isNamed {
		project = "INFRA"
	}
	return project, project == "SECRET", nil
}

func (r *rig) WakeOwed(Copy) {}

func (r *rig) WakeDone(cause Copy) {
	if cause.LogSeq == 0 {
		panic("a wake without its cause")
	}
	r.note("wake done", cause.Session)
}

func (r *rig) ReadyAccepted(session string, _ native.FanoutListID) { r.note("ready accepted", session) }

func (r *rig) Failed(error) {}

func (r *rig) PublishMsg(_ context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	r.messageID = append(r.messageID, msg.Header.Get(jetstream.MsgIDHeader))
	r.sent = append(r.sent, msg.Subject)
	if r.refusing || msg.Subject == r.refuses {
		return nil, jetstream.ErrNoStreamResponse
	}
	return &jetstream.PubAck{}, nil
}

func (r *rig) copyAt(offset time.Duration, logSeq uint64) {
	r.steps[offset] = func() { r.Copied(Copy{Session: "ses_a", LogID: "log", LogSeq: logSeq}) }
}

func (r *rig) seenAt(offset time.Duration) {
	r.steps[offset] = func() { r.presence["ses_a"] = after(offset) }
}

func (r *rig) run(end time.Duration) []string {
	for offset := time.Duration(0); offset <= end; offset += time.Second {
		r.clock.Set(after(offset))
		if step := r.steps[offset]; step != nil {
			step()
		}
		for due := r.take(); len(due) > 0; due = r.take() {
			service := r.readService(context.Background())
			for _, owed := range due {
				r.settle(context.Background(), service, owed)
			}
		}
	}
	return r.events
}

func TestAnUnreadCopyWakesItsSessionOnceForEachAbsence(t *testing.T) {
	for name, c := range map[string]struct {
		given func(r *rig)
		want  []string
	}{
		"no-presence":        {func(*rig) {}, []string{"wake done ses_a at 1m0s"}},
		"presence-300-s-old": {func(r *rig) { r.presence["ses_a"] = after(-240 * time.Second) }, []string{"wake done ses_a at 2m0s"}},
		"presence-301-s-old": {func(r *rig) { r.presence["ses_a"] = after(-241 * time.Second) }, []string{"wake done ses_a at 1m0s"}},
		"looks-while-unread": {func(r *rig) { r.presence["ses_a"] = start }, []string{"wake done ses_a at 6m0s"}},
		"unknown-presence":   {func(r *rig) { r.service = func(time.Time) ReadService { return ReadService{} } }, nil},
		"presence-known-again-without-a-new-copy": {func(r *rig) {
			r.service = func(now time.Time) ReadService {
				if now.Before(after(5 * time.Minute)) {
					return ReadService{}
				}
				return serviceRuns(now)
			}
		}, []string{"wake done ses_a at 5m0s"}},
		"second-copy":                        {func(r *rig) { r.copyAt(90*time.Second, 8) }, []string{"wake done ses_a at 1m0s"}},
		"second-absence":                     {func(r *rig) { r.seenAt(90 * time.Second) }, []string{"wake done ses_a at 1m0s", "wake done ses_a at 7m0s"}},
		"nothing-waits":                      {func(r *rig) { r.steps[30*time.Second] = func() { r.NothingWaits("ses_a") } }, nil},
		"former-owner-s-copy":                {func(r *rig) { r.steps[0] = func() { r.TakeUp(Copy{Session: "ses_a", LogID: "log", LogSeq: 7}) } }, []string{"wake done ses_a at 1m0s"}},
		"daemon-input-of-a-replaced-session": {func(r *rig) { r.isRead = true }, nil},
		"read-and-then-another-copy": {func(r *rig) {
			r.isRead = true
			r.steps[90*time.Second] = func() { r.isRead = false }
			r.copyAt(3*time.Minute, 8)
		}, []string{"wake done ses_a at 4m0s"}},
		"its-successor-is-present": {func(r *rig) { r.ends["ses_a"], r.presence["ses_b"] = "ses_b", after(5*time.Minute) }, nil},
		"handed-over-after-the-wake": {func(r *rig) {
			r.steps[90*time.Second] = func() { r.ends["ses_a"] = "ses_b" }
		}, []string{"wake done ses_a at 1m0s", "wake done ses_a at 2m0s"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(time.Time{})
			r.copyAt(0, 7)
			c.given(r)
			if events := r.run(10 * time.Minute); !slices.Equal(events, c.want) {
				t.Fatalf("%s: %q, want %q", name, events, c.want)
			}
		})
	}
}

func TestARefusedWakeIsSentAgainUnderItsIDUntilItIsAccepted(t *testing.T) {
	r := newRig(time.Time{})
	r.projects["ses_a"] = "SECRET"
	r.copyAt(0, 7)
	r.refusing = true
	r.steps[80*time.Second] = func() { r.refusing = false }
	r.seenAt(90 * time.Second)
	want := []string{"wake done ses_a at 1m20s", "wake done ses_a at 7m0s"}
	if events := r.run(10 * time.Minute); !slices.Equal(events, want) {
		t.Fatalf("%q, want %q", events, want)
	}
	first, second := r.messageID[0], r.messageID[len(r.messageID)-1]
	if first == second || !slices.Equal(r.messageID, []string{first, first, first, first, first, second}) {
		t.Fatalf("message ids: %q, want one for the five tries of the first absence and another for the second", r.messageID)
	}
}

func TestAWakeIsDoneWhenNothingWaitsAnyMore(t *testing.T) {
	r := newRig(time.Time{})
	r.projects["ses_a"] = "SECRET"
	r.copyAt(0, 7)
	r.refusing = true
	r.steps[62*time.Second] = func() { r.NothingWaits("ses_a") }
	if events, want := r.run(10*time.Minute), []string{"wake done ses_a at 1m2s"}; !slices.Equal(events, want) {
		t.Fatalf("%q, want %q", events, want)
	}
	if len(r.messageID) != 1 {
		t.Fatalf("%d tries, want the one before nothing waited", len(r.messageID))
	}
}

func TestReadyGoesOutOnceTheFirstListAndTheBorderHavePassed(t *testing.T) {
	border := after(5 * time.Minute)
	first := native.FanoutListID{LogSeq: 10, WriteID: "first"}
	for name, c := range map[string]struct {
		given func(r *rig, passes func(offset time.Duration, logSeq uint64, storedAt time.Time))
		want  []string
	}{
		"only-the-clock-is-past-the-border": {func(r *rig, passes func(time.Duration, uint64, time.Time)) {
			passes(time.Second, 10, start)
			passes(6*time.Minute, 11, border.Add(-time.Nanosecond))
		}, nil},
		"a-message-at-the-border-passes": {func(r *rig, passes func(time.Duration, uint64, time.Time)) {
			passes(time.Second, 10, start)
			passes(2*time.Second, 11, border)
			passes(3*time.Second, 12, border.Add(time.Second))
		}, []string{"ready accepted ses_a at 2s"}},
		"the-first-list-is-at-the-border": {func(r *rig, passes func(time.Duration, uint64, time.Time)) {
			passes(time.Second, 10, border)
		}, []string{"ready accepted ses_a at 1s"}},
		"the-border-passed-before-the-first-list": {func(r *rig, passes func(time.Duration, uint64, time.Time)) {
			passes(time.Second, 9, border)
			passes(2*time.Second, 10, border.Add(-time.Second))
		}, []string{"ready accepted ses_a at 2s"}},
		"both-passed-under-the-former-owner": {func(r *rig, _ func(time.Duration, uint64, time.Time)) {
			r.steps[0] = func() { r.Passed(12, border.UnixNano()); r.OweReady("ses_a", first) }
		}, []string{"ready accepted ses_a at 0s"}},
		"refused-until-7-s": {func(r *rig, passes func(time.Duration, uint64, time.Time)) {
			r.refusing = true
			passes(time.Second, 10, border)
			r.steps[7*time.Second] = func() { r.refusing = false }
		}, []string{"ready accepted ses_a at 11s"}},
		"the-session-ended": {func(r *rig, passes func(time.Duration, uint64, time.Time)) {
			r.steps[time.Second] = func() { r.Forget("ses_a") }
			passes(2*time.Second, 10, border)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(border)
			r.steps[0] = func() { r.OweReady("ses_a", first) }
			c.given(r, func(offset time.Duration, logSeq uint64, storedAt time.Time) {
				r.steps[offset] = func() { r.Passed(logSeq, storedAt.UnixNano()) }
			})
			if events := r.run(10 * time.Minute); !slices.Equal(events, c.want) {
				t.Fatalf("%s: %q, want %q", name, events, c.want)
			}
		})
	}
}

func TestARowOwesReadyThoughNoBorderIsSet(t *testing.T) {
	first := native.FanoutListID{LogSeq: 10, WriteID: "first"}
	without := newRig(time.Time{})
	row := native.FanoutRow{ReadyOwed: without.OweReady("ses_a", first)}
	without.Passed(11, after(time.Hour).UnixNano())
	if events := without.run(time.Minute); len(events) != 0 {
		t.Fatalf("%q without the setting, want nothing", events)
	}
	restarted := newRig(after(5 * time.Minute))
	if row.ReadyOwed != nil {
		restarted.OweReady("ses_a", *row.ReadyOwed)
	}
	restarted.Passed(12, after(5*time.Minute).UnixNano())
	if events, want := restarted.run(time.Minute), []string{"ready accepted ses_a at 0s"}; !slices.Equal(events, want) {
		t.Fatalf("after the restart with the setting: %q, want %q", events, want)
	}
}

type busyPresences struct {
	now               func() time.Time
	reading, mostRead atomic.Int64
	reads             atomic.Int64
	release           chan struct{}
}

func (b *busyPresences) ReadService(context.Context) (ReadService, error) {
	return serviceRuns(b.now()), nil
}

func (b *busyPresences) Newest(ctx context.Context, _ string) (time.Time, error) {
	reading := b.reading.Add(1)
	defer b.reading.Add(-1)
	for most := b.mostRead.Load(); reading > most && !b.mostRead.CompareAndSwap(most, reading); most = b.mostRead.Load() {
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	}
	b.reads.Add(1)
	return b.now(), nil
}

func TestTheLooksAtManySessionsShareOneTimerAndABoundedNumberOfReads(t *testing.T) {
	const sessions = 21_700
	r := newRig(time.Time{})
	presences := &busyPresences{now: r.clock.Now, release: make(chan struct{})}
	n := New(r, Config{Presences: presences, Slice: r, Clock: r.clock})
	for i := range sessions {
		n.TakeUp(Copy{Session: fmt.Sprintf("ses_%d", i), LogID: "log", LogSeq: 7})
	}
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		if err := n.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Run ended with %v, want its context's end", err)
		}
	})
	defer running.Wait()
	defer cancel()
	if armed := r.clock.AwaitArmed(t, "the first looks", 1); !slices.Equal(armed, []time.Time{after(time.Minute)}) {
		t.Fatalf("timers at %s, want one a minute after the takeover", armed)
	}
	r.clock.Advance(time.Minute)
	testwait.Eventually(t, "as many reads at once as are allowed", func() bool { return presences.reading.Load() == inFlight })
	close(presences.release)
	testwait.Eventually(t, "a look at each session", func() bool { return presences.reads.Load() == sessions })
	r.clock.AwaitArmedWhere(t, "the next looks", func(armed []time.Time) bool {
		return slices.Equal(armed, []time.Time{after(2 * time.Minute)})
	})
	if most := presences.mostRead.Load(); most != inFlight {
		t.Fatalf("%d presences were read at once, want at most %d", most, inFlight)
	}
}

func TestAWakeGoesToTheLanesOfItsProjectAndAgainOnlyToTheOneThatRefused(t *testing.T) {
	const shared, project, private = "notifications.legion.wake", "notifications.legion.infra.wake", "private.SECRET.notifications.legion.wake"
	for name, c := range map[string]struct {
		project, refuses string
		want             []string
	}{
		"public":                            {"INFRA", "", []string{shared, project}},
		"public-shared-lane-refused-once":   {"INFRA", shared, []string{shared, project, shared}},
		"public-projects-lane-refused-once": {"INFRA", project, []string{shared, project, project}},
		"private":                           {"SECRET", "", []string{private}},
		"no-project":                        {"", "", []string{shared}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(time.Time{})
			r.projects["ses_a"], r.refuses = c.project, c.refuses
			r.copyAt(0, 7)
			r.steps[62*time.Second] = func() { r.refuses = "" }
			r.run(2 * time.Minute)
			if !slices.Equal(r.sent, c.want) {
				t.Fatalf("sent on %q, want %q", r.sent, c.want)
			}
			ids := map[string]string{}
			for i, lane := range r.sent {
				if before, isAgain := ids[lane]; isAgain && before != r.messageID[i] {
					t.Errorf("the second try on %s has the id %s, want %s again", lane, r.messageID[i], before)
				}
				ids[lane] = r.messageID[i]
			}
			if len(ids) == 2 && ids[shared] == ids[project] {
				t.Errorf("both lanes' messages have the id %s, so the log drops the second", ids[shared])
			}
		})
	}
}

func TestAProjectThatHasNoLaneKeepsTheWakeOwed(t *testing.T) {
	r := newRig(time.Time{})
	r.copyAt(0, 7)
	r.projects["ses_a"] = "---"
	r.steps[70*time.Second] = func() { r.projects["ses_a"] = "INFRA" }
	if events, want := r.run(10*time.Minute), []string{"wake done ses_a at 1m10s"}; !slices.Equal(events, want) {
		t.Fatalf("%q, want %q", events, want)
	}
	if len(r.messageID) != 2 || !strings.HasPrefix(r.messageID[0], "legion.wake.fanout.ses_a.") {
		t.Fatalf("messages %q, want the one wake on its two lanes once the project has one", r.messageID)
	}
}
