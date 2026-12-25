package envoyload

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// countingDriver is a session driver whose every start and stop takes took and counts how many
// run at once; a start of fail is refused.
type countingDriver struct {
	workloadDriver
	took time.Duration
	fail string

	mu               sync.Mutex
	running, most    int
	started, stopped []string
}

func (d *countingDriver) enter() {
	d.mu.Lock()
	d.running++
	d.most = max(d.most, d.running)
	d.mu.Unlock()
	time.Sleep(d.took)
}

func (d *countingDriver) StartSession(_ context.Context, spec SessionSpec) error {
	d.enter()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.running--
	if spec.ID == d.fail {
		return errors.New("the start is refused")
	}
	d.started = append(d.started, spec.ID)
	return nil
}

func (d *countingDriver) StopSession(_ context.Context, id string) error {
	d.enter()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.running--
	d.stopped = append(d.stopped, id)
	return nil
}

// nativeStartTest is a native workload whose plan names absent absent sessions, and its sessions
// on driver, preparing a step, with running of them and stale absent sessions the plan no longer
// names already running.
func nativeStartTest(driver *countingDriver, absent, running, stale int) (*loadWorkload, *workloadSessions, *nativePlan) {
	w := newLoadWorkload(&ObserverContext{Run: &EffectiveRun{}}, WorkloadRuntimeOptions{})
	w.native = newNativeWorkload(&EffectiveRun{Native: &EffectiveNative{}})
	plan := &nativePlan{contexts: map[string][]SessionContext{}}
	for n := range absent {
		plan.absent = append(plan.absent, nativeAbsentSessionID(n+1))
	}
	w.native.plan = plan
	sessions := &workloadSessions{workloadDriver: driver, work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}, preparing: true}
	for _, id := range plan.absent[:running] {
		sessions.specs[id] = SessionSpec{ID: id, Policy: AnswerPolicy{Absent: true}}
	}
	for n := range stale {
		id := nativeAbsentSessionID(absent + n + 1)
		sessions.specs[id] = SessionSpec{ID: id, Policy: AnswerPolicy{Absent: true}}
	}
	return w, sessions, plan
}

// A native step starts its absent sessions and stops the stale ones nativeStartConcurrency at a
// time, every one of them, the running ones left as they are, and records the start: its bound,
// its sessions, its span and rate, and each start's time. A refused start stops the rest: no start
// begins after it, and the step answers it. Its controls each fail it: startAbsent one session at
// a time as before, a runBounded that runs every index at once, and one that goes on after an
// error.
func TestANativeStepStartsAndStopsItsAbsentSessionsAtItsBound(t *testing.T) {
	t.Parallel()
	t.Run("every session at the bound", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			driver := &countingDriver{took: 100 * time.Millisecond}
			w, sessions, plan := nativeStartTest(driver, 330, 10, 70)
			if err := w.startAbsent(t.Context(), sessions, plan); err != nil {
				t.Fatal(err)
			}
			if driver.most != nativeStartConcurrency {
				t.Errorf("%d starts and stops ran at once at the most, want the bound, %d", driver.most, nativeStartConcurrency)
			}
			want := slices.Clone(plan.absent[10:])
			slices.Sort(driver.started)
			if !slices.Equal(driver.started, want) || len(driver.stopped) != 70 {
				t.Errorf("the step started %d sessions and stopped %d, want each of the %d absent sessions not running and the 70 stale ones", len(driver.started), len(driver.stopped), len(want))
			}
			// 70 stops in 3 rounds of 32, then 320 starts in 10, each round 100 ms.
			start := sessions.sessionStart(nativeStartConcurrency)
			if start.Concurrency != nativeStartConcurrency || start.Sessions != 320 || start.Latency.Count != 320 || start.DurationS != 1 ||
				start.PerS == nil || *start.PerS != 320 || *start.Latency.MaxMS != 100 {
				t.Errorf("the start record is %+v, want 320 sessions of 100 ms each over 1 s at %d at once", start, nativeStartConcurrency)
			}
			if p := w.progress.snapshot(); p.Sessions != 320 || p.Started != 320 || p.Stops != 70 || p.Stopped != 70 {
				t.Errorf("the step's progress is %+v, want 320 of 320 sessions started and 70 of 70 stopped", p)
			}
		})
	})
	t.Run("a refused start stops the rest", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			driver := &countingDriver{took: 100 * time.Millisecond, fail: nativeAbsentSessionID(1)}
			w, sessions, plan := nativeStartTest(driver, 330, 0, 0)
			err := w.startAbsent(t.Context(), sessions, plan)
			if err == nil || err.Error() != "the start is refused" {
				t.Fatalf("the step answered %v, want the refused start's error", err)
			}
			if len(driver.started) >= 2*nativeStartConcurrency {
				t.Errorf("the step started %d sessions, want none after the refused one's round", len(driver.started))
			}
		})
	})
}

// A native step's schedule starts its sessions nativeStartConcurrency at a time, every one of them,
// as its absent sessions start; a step on the listener starts its sessions
// workloadSessionConcurrency at a time.
func TestANativeStepsScheduleStartsItsSessionsAtTheNativeBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		driver := &countingDriver{took: 100 * time.Millisecond}
		w, sessions, _ := nativeStartTest(driver, 0, 0, 0)
		if listener := newLoadWorkload(&ObserverContext{Run: &EffectiveRun{}}, WorkloadRuntimeOptions{}); listener.startConcurrency() != workloadSessionConcurrency {
			t.Errorf("a run on the listener starts %d sessions at once, want %d", listener.startConcurrency(), workloadSessionConcurrency)
		}
		sched := Schedule{Seed: 7, Duration: time.Millisecond}
		for id := range 200 {
			sched.Sessions = append(sched.Sessions, ProfileSession{ID: id, AnswerPolicy: "absent"})
		}
		e := &EventContext{Replicas: []ReplicaProcess{{InstanceID: "r0"}}}
		if _, err := RunScheduleOnSessions(t.Context(), sched, sessions, nil, ScheduleRunOptions{Events: e, StartConcurrency: w.startConcurrency()}); err != nil {
			t.Fatal(err)
		}
		if driver.most != nativeStartConcurrency || len(driver.started) != 200 {
			t.Errorf("the schedule started %d sessions, %d at once at the most; want all 200, %d at once", len(driver.started), driver.most, nativeStartConcurrency)
		}
		if start := sessions.sessionStart(w.startConcurrency()); start.Sessions != 200 || fmt.Sprint(start.DurationS) != "0.7" {
			t.Errorf("the start record is %+v, want 200 sessions over 0.7 s, 7 rounds of 100 ms", start)
		}
	})
}
