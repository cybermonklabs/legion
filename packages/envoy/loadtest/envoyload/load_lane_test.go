package envoyload

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func laneSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	return sleepContext(ctx, d)
}

// An action that answers after 5 seconds delays no other: each of the 100 webhooks due 10 ms
// apart after it is sent at its own time. Its control, a schedule that runs its actions one after
// another, sends them all 5 seconds late.
func TestALoadActionThatBlocksDelaysNoOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, sessions, _ := newEventTestContext(t, 0)
		e := &EventContext{Replicas: []ReplicaProcess{{MachineID: "m0", InstanceID: "r0"}}}
		sched := Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}}, QuestionMaps: []time.Duration{0}}
		for i := range 100 {
			sched.Webhooks = append(sched.Webhooks, ProfileWebhook{At: time.Duration(i+1) * 10 * time.Millisecond, Route: "github", Event: "push"})
		}
		var mu sync.Mutex
		var start time.Time
		var late []time.Duration
		_, err := RunScheduleOnSessions(t.Context(), sched, sessions, nil, ScheduleRunOptions{Events: e,
			ScheduleStarted: func(at time.Time) { start = at },
			QuestionMap:     func(ctx context.Context) error { return sleepContext(ctx, 5*time.Second) },
			Webhook: func(_ context.Context, hook ProfileWebhook) error {
				mu.Lock()
				defer mu.Unlock()
				late = append(late, time.Since(start)-hook.At)
				return nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		if len(late) != 100 || slices.Max(late) != 0 {
			t.Errorf("%d webhooks were sent, the latest %s after its time, want 100, each at its time", len(late), slices.Max(late))
		}
	})
}

// Two actions of one session run one after another in schedule order, and an event that holds a
// session keeps its later actions waiting, while another session's actions run at their time.
func TestALoadLaneKeepsEachSessionsOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lane := newLoadLane(time.Now, laneSleep, maxOutstandingActions)
		start := time.Now()
		var mu sync.Mutex
		var ran []string
		action := func(name, turn string, at, took time.Duration) loadAction {
			return loadAction{at: at, kind: name, turn: turn, run: func(ctx context.Context) error {
				mu.Lock()
				ran = append(ran, name+" "+time.Since(start).String())
				mu.Unlock()
				return sleepContext(ctx, took)
			}}
		}
		var event sync.WaitGroup
		event.Go(func() {
			if err := sleepContext(t.Context(), 1500*time.Millisecond); err != nil {
				t.Error(err)
				return
			}
			held, err := lane.hold(t.Context(), []string{"a"})
			if err != nil {
				t.Error(err)
				return
			}
			if since := time.Since(start); since != 5*time.Second {
				t.Errorf("the hold began %s in, want 5s, once the two actions queued before it had run", since)
			}
			if err := sleepContext(t.Context(), time.Second); err != nil {
				t.Error(err)
			}
			held.release()
		})
		err := lane.run(t.Context(), start, 10*time.Second, []loadAction{
			action("a1", "a", 0, 3*time.Second), action("a2", "a", time.Second, 2*time.Second),
			action("b1", "b", 1200*time.Millisecond, 0), action("a3", "a", 2*time.Second, 0),
		})
		event.Wait()
		if want := []string{"a1 0s", "b1 1.2s", "a2 3s", "a3 6s"}; err != nil || !slices.Equal(ran, want) {
			t.Errorf("the lane ran %v with error %v, want %v", ran, err, want)
		}
		if last := lane.timings[3]; last.lag != 4*time.Second || last.waited != waitedForTurn {
			t.Errorf("the action the hold kept waiting has the lag %s and waited for %q, want 4s for its turn", last.lag, last.waited)
		}
	})
}

// With every slot taken, the next action waits for one and runs late: its lag is recorded and it
// is not dropped.
func TestALoadLaneRecordsTheLagOfAnActionItsBoundDelays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound = 4
		lane := newLoadLane(time.Now, laneSleep, bound)
		var actions []loadAction
		for i := range bound + 2 {
			actions = append(actions, loadAction{at: time.Duration(i) * time.Millisecond, kind: "webhook",
				run: func(ctx context.Context) error { return sleepContext(ctx, 2*time.Second) }})
		}
		if err := lane.run(t.Context(), time.Now(), 5*time.Second, actions); err != nil {
			t.Fatal(err)
		}
		for i, timing := range lane.timings {
			want, waited := time.Duration(0), ""
			if i >= bound {
				want, waited = 2*time.Second-bound*time.Millisecond, waitedForBound
			}
			if timing.startedAt.IsZero() || timing.lag != want || timing.waited != waited {
				t.Errorf("action %d started %v with the lag %s, having waited for %q, want it started with %s and %q", i, timing.startedAt, timing.lag, timing.waited, want, waited)
			}
		}
	})
}

// The first error ends the lane: the actions still running are cancelled and the later ones never
// start. An action with no answer loadDrainBound after the schedule's end is such an error.
func TestALoadLaneEndsAtItsFirstErrorAndAtItsDrainBound(t *testing.T) {
	t.Parallel()
	refused := errors.New("the listener refused it")
	for _, row := range []struct {
		name  string
		run   func(context.Context) error
		ended time.Duration
		want  string
	}{
		{"an error", func(ctx context.Context) error { return errors.Join(sleepContext(ctx, time.Second), refused) }, time.Second, refused.Error()},
		{"no answer", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 3*time.Second + loadDrainBound, "no answer 10s after the schedule's end"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				lane := newLoadLane(time.Now, laneSleep, maxOutstandingActions)
				start := time.Now()
				late := loadAction{at: 2 * time.Second, kind: "webhook", run: func(context.Context) error { return nil }}
				err := lane.run(t.Context(), start, 3*time.Second, []loadAction{{kind: "question_map", run: row.run}, late})
				if err == nil || !strings.Contains(err.Error(), row.want) || time.Since(start) != row.ended {
					t.Errorf("the lane ended with %v after %s, want %q after %s", err, time.Since(start), row.want, row.ended)
				}
				if ran := !lane.timings[1].startedAt.IsZero(); ran != (row.ended > 2*time.Second) {
					t.Errorf("the action due at 2s ran: %t, with the lane ended at %s", ran, row.ended)
				}
			})
		})
	}
}

// Nothing starts after the schedule's end: neither the actions a full lane kept waiting nor one
// whose session an event still holds, and the lane does not wait for that event.
func TestALoadLaneStartsNothingAfterTheScheduleEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lane := newLoadLane(time.Now, laneSleep, 1)
		start := time.Now()
		held, err := lane.hold(t.Context(), []string{"a"})
		if err != nil {
			t.Fatal(err)
		}
		slow := func(ctx context.Context) error { return sleepContext(ctx, 3*time.Second) }
		actions := []loadAction{{kind: "webhook", run: slow}, {at: time.Millisecond, kind: "registration", turn: "a", run: slow},
			{at: 2 * time.Millisecond, kind: "webhook", run: slow}, {at: 3 * time.Millisecond, kind: "webhook", run: slow}}
		if err := lane.run(t.Context(), start, 5*time.Second, actions); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 6*time.Second {
			t.Errorf("the lane ended after %s, want 6s, when its second webhook answered", took)
		}
		held.release()
		synctest.Wait()
		for i, want := range []bool{true, false, true, false} {
			if started := !lane.timings[i].startedAt.IsZero(); started != want {
				t.Errorf("action %d started: %t, want %t", i, started, want)
			}
		}
	})
}

// A step is that load's point only where every axis was sent within 20% of its schedule over the
// steady window. Of 100 webhooks due in it, 81 sent in it keep the step and 79 do not, whether the
// others ran after the window's end or never; registrations, each at its time, are never short.
func TestAStepShortOfItsScheduleIsNoLoadPoint(t *testing.T) {
	t.Parallel()
	const ramp, end, webhooks = 10 * time.Second, 110 * time.Second, "webhook_deliveries_per_s/github/push"
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, sent := range []int{81, 79} {
		var actions []loadAction
		var timings []loadTiming
		for i := range 100 {
			at := ramp + time.Duration(i)*time.Second
			webhook := loadTiming{startedAt: start.Add(at)}
			if i >= sent {
				webhook = loadTiming{startedAt: start.Add(end + time.Second), lag: end + time.Second - at, waited: waitedForBound}
			}
			if i == 99 {
				webhook = loadTiming{}
			}
			actions = append(actions, loadAction{at: at, kind: "webhook", axes: []axisLoad{{webhooks, 1}}},
				loadAction{at: at, kind: "registration", axes: registrationLoad(ProfileRegistration{Topics: 3})})
			timings = append(timings, webhook, loadTiming{startedAt: start.Add(at)})
		}
		load := stepLoad(ScheduleKept{start: start, actions: actions, timings: timings}, ramp, end, nil)
		if want := sent >= 80; load.LoadPoint != want || (len(load.Short) == 0) != want || !want && !slices.Equal(load.Short, []string{webhooks}) {
			t.Errorf("with %d of 100 webhooks sent the step is a load point: %t, short on %v", sent, load.LoadPoint, load.Short)
		}
		if got := load.Steady[webhooks]; got != (LoadCounts{100, float64(sent)}) || load.NotStarted != 1 || load.Waited[waitedForBound] != 99-sent {
			t.Errorf("with %d of 100 webhooks sent the step records %+v, %d not started and the waits %v", sent, got, load.NotStarted, load.Waited)
		}
		if got := load.Steady["topics_per_session"]; got != (LoadCounts{300, 300}) {
			t.Errorf("the registrations' topics are %+v, want 300 planned and sent", got)
		}
	}
}
