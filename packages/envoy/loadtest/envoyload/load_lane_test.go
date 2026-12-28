package envoyload

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// A listener's rows count a session of the run's only while its row is live: not one the listener
// marks stopped, one it last saw longer than its live window ago, or one of no session the run
// holds. A role counts once, where the row of a live session holds its topic, and not one the run
// never claimed.
func TestAListenersRowsCountOnlyTheRunsLiveSessionsAndTheirRoles(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	row := func(id string, seen time.Duration, stopped bool, roles ...string) listenerwire.InterestRow {
		topics := []string{"notifications.load.topic"}
		for _, role := range roles {
			topics = append(topics, contracts.RoleTopicPrefix+role)
		}
		return listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: id, Topics: topics, Stopped: stopped}, LastSeen: now.Add(-seen).UnixMilli()}
	}
	live, held := heldRows([]listenerwire.InterestRow{
		row("live", contracts.SessionLiveWindow, false, "a", "never-claimed"),
		row("moved", 0, false, "a"),
		row("lapsed", contracts.SessionLiveWindow+time.Millisecond, false, "b"),
		row("stopped", 0, true, "c"),
		row("another-run", 0, false, "d"),
	}, map[string]bool{"live": true, "moved": true, "lapsed": true, "stopped": true, "lost": true},
		map[string]string{"a": "live", "b": "lapsed", "c": "stopped", "d": "live"}, now)
	if live != 2 || held != 1 {
		t.Errorf("the rows hold %d live sessions and %d roles, want 2 and the 1 role of a live one", live, held)
	}
}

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
		var err error
		sched, err = resolvePhysicalSchedule(sched)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var start time.Time
		var late []time.Duration
		_, err = RunScheduleOnSessions(t.Context(), sched, sessions, nil, ScheduleRunOptions{Events: e,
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
// others ran after the window's end or never; registrations, each at its time, are never short. A
// webhook of the ramp is in neither count, and the lag is how late the latest one began.
func TestAStepShortOfItsScheduleIsNoLoadPoint(t *testing.T) {
	t.Parallel()
	const ramp, end, webhooks = 10 * time.Second, 110 * time.Second, "webhook_deliveries_per_s/github/push"
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, sent := range []int{81, 79} {
		actions := []loadAction{{at: ramp - time.Second, kind: "webhook", axes: []axisLoad{{webhooks, 1}}}}
		timings := []loadTiming{{startedAt: start.Add(ramp - time.Second)}}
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
		load := stepLoad(ScheduleKept{start: start, actions: actions, timings: timings}, ramp, end, nil, nil)
		if want := sent >= 80; load.LoadPoint != want || (len(load.Short) == 0) != want || !want && !slices.Equal(load.Short, []string{webhooks}) {
			t.Errorf("with %d of 100 webhooks sent the step is a load point: %t, short on %v", sent, load.LoadPoint, load.Short)
		}
		if got := load.Steady[webhooks]; got != (LoadCounts{Planned: 100, Sent: float64(sent), Accepted: float64(sent)}) || load.NotStarted != 1 || load.Waited[waitedForBound] != 99-sent {
			t.Errorf("with %d of 100 webhooks sent the step records %+v, %d not started and the waits %v", sent, got, load.NotStarted, load.Waited)
		}
		if got := load.Steady["topics_per_session"]; got != (LoadCounts{Planned: 300, Sent: 300, Accepted: 300}) {
			t.Errorf("the registrations' topics are %+v, want 300 planned and sent", got)
		}
		if late := end + time.Second - (ramp + time.Duration(sent)*time.Second); *load.Lag["webhook"].MaxMS != float64(late/time.Millisecond) || *load.Lag["registration"].MaxMS != 0 {
			t.Errorf("the lags are %s, want the first late webhook's %s and none for a registration", workloadRaw(load.Lag), late)
		}
	}
}

// An action counts as planned where it was due and as sent where it started, so one that started just
// past an end of the steady window sets the two counts apart, and the step names it. One that started
// in another minute can move the burst alone. An action that stays in its minute is not named.
func TestAStepNamesEachActionThatStartedInAnotherMinuteThanItsOwn(t *testing.T) {
	t.Parallel()
	const ramp, end, late = 10 * time.Second, 130 * time.Second, 2 * time.Millisecond
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name          string
		due           time.Duration
		crosses       bool
		planned, sent float64
	}{
		{"due before the window and started in it", ramp - time.Millisecond, true, 1, 2},
		{"due in the window and started after it", end - time.Millisecond, true, 2, 1},
		{"due in one minute and started in the next", ramp + time.Minute - time.Millisecond, true, 2, 2},
		{"due and started in one minute", ramp + time.Second, false, 2, 2},
		{"due and started before the window", ramp - time.Second, false, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			axes := []axisLoad{{"question_map_per_s", 1}, {"burst", 1}, {"burst", 1}}
			load := stepLoad(ScheduleKept{start: start,
				actions: []loadAction{{at: ramp + 30*time.Second, kind: actionQuestionMap, axes: axes}, {at: row.due, kind: actionQuestionMap, axes: axes}},
				timings: []loadTiming{{startedAt: start.Add(ramp + 30*time.Second)}, {startedAt: start.Add(row.due + late), lag: late}}}, ramp, end, nil, nil)
			if got := load.Steady["question_map_per_s"]; got.Planned != row.planned || got.Sent != row.sent {
				t.Errorf("the step planned %g and sent %g, want %g and %g", got.Planned, got.Sent, row.planned, row.sent)
			}
			var want []CrossedAction
			if row.crosses {
				want = []CrossedAction{{Action: actionQuestionMap, DueAt: start.Add(row.due), StartedAt: start.Add(row.due + late), Axes: map[string]float64{"question_map_per_s": 1, "burst": 2}}}
			}
			if !reflect.DeepEqual(load.Crossed, want) {
				t.Errorf("the step names %s, want %s", workloadRaw(load.Crossed), workloadRaw(want))
			}
		})
	}
}

// A step is no load point where the stream stored a family short of its profile by more than 20% and
// by more than one message. A family above its profile fails nothing, and neither does what a build
// from before the counters should have written by itself, or what a replay sends in place of the
// profile's webhooks. Both numbers are on record in each case, and the ramp is in neither.
func TestAFamilyStoredShortOfItsProfileIsNoLoadPoint(t *testing.T) {
	t.Parallel()
	const ramp, steady = time.Minute, 10 * time.Minute
	for _, row := range []struct {
		name, family       string
		profile, stored    int
		periodic, webhooks int
		before, replayed   bool
		want               float64
		point              bool
	}{
		{"28% above it", "legion", 1916, 2452, 2, 0, false, false, 1916, true},
		{"one of two", "slack", 2, 1, 0, 0, false, false, 2, true},
		{"half of 30", "github", 30, 15, 0, 0, false, false, 30, false},
		{"half of 30, which no build writes by itself", "github", 30, 15, 0, 0, true, false, 30, false},
		{"what a build before the counters does not write", "envoy_github_rate", 15, 5, 10, 0, true, false, 15, true},
		{"what a build with the counters does not write", "envoy_github_rate", 15, 5, 10, 0, false, false, 15, false},
		{"the stores of its webhooks beside no replay", "github", 30, 5, 0, 25, false, false, 30, false},
		{"the stores of its webhooks, which a replay replaces", "github", 30, 5, 0, 25, false, true, 5, true},
		{"fewer than its webhooks, which a replay replaces", "slack", 3, 0, 0, 4, false, true, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			schedule := Schedule{Duration: ramp + steady, resolved: &resolvedSchedule{}}
			add := func(at time.Duration, kind causeKind) {
				schedule.Messages = append(schedule.Messages, ProfileMessage{At: at, Family: row.family})
				schedule.resolved.messages = append(schedule.resolved.messages, resolvedPublication{path: publicationObserved, cause: publicationCause{kind: kind}})
			}
			add(ramp-time.Second, causePeriodic)
			add(ramp-time.Second, causeWebhook)
			for range row.periodic {
				add(ramp, causePeriodic)
			}
			for range row.webhooks {
				add(ramp, causeWebhook)
			}
			var axes ProfileAxes
			axes.StoredPerSByFamily.Value = map[string]float64{row.family: float64(row.profile) / steady.Seconds()}
			load := stepLoad(ScheduleKept{}, ramp, schedule.Duration, nil, familyStores(axes, schedule, ramp, row.replayed, row.before,
				slices.Repeat([]StoredMessage{{Family: row.family}}, row.stored)))
			axis := "stored_per_s_by_family/" + row.family
			if load.LoadPoint != row.point || !row.point && !slices.Equal(load.Short, []string{axis}) {
				t.Errorf("the step is a load point: %t, short on %v, want %t", load.LoadPoint, load.Short, row.point)
			}
			if got := load.StoredByFamily[row.family]; math.Abs(got.Profile-row.want) > 1e-6 || got.Stored != float64(row.stored) {
				t.Errorf("the step records %+v of %s, want %d stored beside the profile's %g", got, row.family, row.stored, row.want)
			}
			if said := load.shortfall(); (said == "") != row.point || !row.point && !strings.Contains(said, axis) {
				t.Errorf("the shortfall says %q, want the family named only where the step is no load point", said)
			}
		})
	}
}

// Of 100 webhooks due in the steady window and all sent, a step whose system refused 20 is that
// load's point, with the refusals in plain view, and one whose system refused 25 is not: its record
// names the axis with what was sent and what was accepted. A message refused at one of its ten
// recipients was accepted for the other nine, one refused whole was not accepted into the busiest
// minute, and a session refused twice before it started counts as refused once. A refusal that the
// schedule plans is not accepted and makes no axis short, though 30 of 100 are.
func TestAStepWhoseSystemRefusedAQuarterIsNoLoadPoint(t *testing.T) {
	t.Parallel()
	const end, webhooks, recipients, starts, roles = 100 * time.Second, "webhook_deliveries_per_s/github/push", "recipients_per_message_by_kind/role", "session_starts_and_ends_per_min", "role_sends_per_s"
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, refused := range []int{20, 25} {
		var actions []loadAction
		var timings []loadTiming
		add := func(at time.Duration, axes []axisLoad, refuse func(*loadOutcome)) {
			timing := loadTiming{startedAt: start.Add(at)}
			if refuse != nil {
				refuse(&timing.outcome)
			}
			actions, timings = append(actions, loadAction{at: at, axes: axes}), append(timings, timing)
		}
		for i := range 100 {
			var refuse func(*loadOutcome)
			if i < refused {
				refuse = func(o *loadOutcome) { o.refuse(loadRefusal{status: "503"}, nil) }
			}
			add(time.Duration(i)*time.Second, []axisLoad{{webhooks, 1}}, refuse)
		}
		add(0, append(familyLoad(ProfileMessage{Family: "agent"}), recipientLoad(RecipientRole, 10)...), func(o *loadOutcome) {
			o.refuse(loadRefusal{status: "504", explained: true}, recipientLoad(RecipientRole, 1))
		})
		add(0, familyLoad(ProfileMessage{Family: "agent"}), func(o *loadOutcome) { o.refuse(loadRefusal{status: "503"}, nil) })
		add(0, []axisLoad{{starts, 1}}, func(o *loadOutcome) {
			o.refuse(loadRefusal{status: "503", explained: true}, nil)
			o.refuse(loadRefusal{status: "timeout"}, nil)
		})
		for i := range 100 {
			timing := loadTiming{startedAt: start}
			if i < 30 {
				timing.outcome.refuse(loadRefusal{status: "404", expected: true}, []axisLoad{{roles, 1}})
			}
			actions, timings = append(actions, loadAction{kind: actionRoleSend, axes: []axisLoad{{roles, 1}}}), append(timings, timing)
		}
		load := stepLoad(ScheduleKept{start: start, actions: actions, timings: timings}, 0, end, nil, nil)
		short := []string{"burst", starts, "stored_per_s_by_family/agent", webhooks}
		if refused == 20 {
			short = short[:3]
		}
		if !slices.Equal(load.Short, short) || load.Steady[webhooks] != (LoadCounts{Planned: 100, Sent: 100, Accepted: float64(100 - refused)}) || load.Refused[webhooks].Unexplained["503"] != float64(refused) {
			t.Errorf("with %d of 100 webhooks refused the step is short on %v, with %+v and %+v refused", refused, load.Short, load.Steady[webhooks], load.Refused[webhooks])
		}
		if said := load.shortfall(); refused == 25 && !strings.Contains(said, webhooks+" sent 100 and accepted 75 of 100 planned") {
			t.Errorf("the shortfall says %q, want the axis with both numbers", said)
		}
		if got := load.Steady[recipients]; got != (LoadCounts{Planned: 10, Sent: 10, Accepted: 9}) || load.Refused[recipients].Explained["504"] != 1 || load.Steady["burst"] != (LoadCounts{Planned: 2, Sent: 2, Accepted: 1}) {
			t.Errorf("a message refused at one of ten recipients, beside one refused whole, records %+v, %+v and the burst %+v", got, load.Refused[recipients], load.Steady["burst"])
		}
		if got := load.Steady[roles]; got != (LoadCounts{Planned: 100, Sent: 100, Accepted: 70, ExpectedRefusals: 30}) || load.Refused[roles].Expected["404"] != 30 ||
			len(load.Refused[roles].Unexplained) != 0 || load.RefusedActions[actionRoleSend].Expected["404"] != 30 {
			t.Errorf("of 100 role sends, 30 to be refused by plan, the step records %+v, %+v and %+v", got, load.Refused[roles], load.RefusedActions)
		}
		if got := load.Refused[starts]; len(got.Explained) != 0 || got.Unexplained["timeout"] != 1 {
			t.Errorf("a session started at the third try records %+v, want one refusal, which nothing explains", got)
		}
	}
}

// A build with no question-map route is sent none of that load: its requests are planned, and
// neither sent nor accepted, and the step's record names the axis as not served, with no refusal
// and no lag, since none began.
func TestAQuestionMapThatNoRouteServesIsNeitherSentNorAccepted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, s, _ := newLaneTestContext(t)
		w := newLoadWorkload(nil, WorkloadRuntimeOptions{})
		w.beforeCounters[programDispatch] = true
		sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}},
			QuestionMaps: []time.Duration{time.Second, 2 * time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		var kept ScheduleKept
		if _, err := RunScheduleOnSessions(t.Context(), sched, s, nil, ScheduleRunOptions{Events: e, Kept: &kept, QuestionMap: w.questionMap}); err != nil {
			t.Fatal(err)
		}
		load := stepLoad(kept, 0, sched.Duration, nil, nil)
		if got := load.Steady[questionMapAxis]; got != (LoadCounts{Planned: 2}) || load.NotServed[questionMapAxis] != 2 || load.LoadPoint || !slices.Equal(load.Short, []string{questionMapAxis}) {
			t.Errorf("the step records %+v with %v not served, short on %v, want 2 planned, none sent and 2 not served", got, load.NotServed, load.Short)
		}
		if _, began := load.Lag[actionQuestionMap]; began || len(load.Refused) != 0 || load.NotStarted != 0 {
			t.Errorf("the step records the lags %s, %+v refused and %d not started, want none of a request never sent", workloadRaw(load.Lag), load.Refused, load.NotStarted)
		}
	})
}

// An action with no answer 10 seconds after the schedule's end is a timeout of the system's: it is
// recorded and its step ends as any other. The control is a run cut from outside, whose actions are
// no refusals.
func TestAnActionUnansweredAtTheDrainsEndIsATimeout(t *testing.T) {
	t.Parallel()
	for _, cut := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			e, s, _ := newLaneTestContext(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if cut {
				time.AfterFunc(5*time.Second, cancel)
			}
			sched, err := resolvePhysicalSchedule(Schedule{Seed: 1, Duration: 10 * time.Second, Sessions: []ProfileSession{{ID: 0, Topics: 1}}, QuestionMaps: []time.Duration{time.Second}})
			if err != nil {
				t.Fatal(err)
			}
			var kept ScheduleKept
			start := time.Now()
			_, err = RunScheduleOnSessions(ctx, sched, s, nil, ScheduleRunOptions{Events: e, Kept: &kept,
				QuestionMap: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }})
			if cut {
				if !errors.Is(err, context.Canceled) || len(kept.Errors) != 0 {
					t.Errorf("a cut run ended with %v and the load errors %+v, want it cut and none", err, kept.Errors)
				}
				return
			}
			if err != nil || time.Since(start) != sched.Duration+loadDrainBound || len(kept.Errors) != 1 || kept.Errors[0].Event != nil || kept.Errors[0].Status != loadTimeout {
				t.Errorf("after %s the step ended with %v and the load errors %+v, want one timeout and the step whole", time.Since(start), err, kept.Errors)
			}
		})
	}
}
