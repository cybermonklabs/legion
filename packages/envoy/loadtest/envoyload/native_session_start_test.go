package envoyload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/router"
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

// fanoutCheckpoints answers ENVOY_NOTIFICATIONS' last sequence, last, and at each poll two
// partitions' committed checkpoints, the lowest of them the poll's of polls, the last of polls once
// they run out; read counts the polls.
func fanoutCheckpoints(last uint64, polls ...uint64) (func(context.Context) (uint64, error), func(context.Context) (map[uint32]uint64, *uint64, error), *int) {
	read := new(int)
	return func(context.Context) (uint64, error) { return last, nil },
		func(context.Context) (map[uint32]uint64, *uint64, error) {
			seq := polls[min(*read, len(polls)-1)]
			*read++
			return map[uint32]uint64{0: seq, 1: seq + 5}, nil, nil
		}, read
}

// A native step's catch-up waits, before its clock, until each partition's committed checkpoint is
// at or past ENVOY_NOTIFICATIONS' last sequence once its sessions started, polling each half
// second, and records when it began and ended, that sequence and the checkpoints; at its bound it
// fails the step with "catch-up not reached". Each poll is a step of progress. Its controls each
// fail it: a catch-up that ends after its first poll, and one with no bound.
func TestANativeStepCatchesUpBeforeItsClockOrFailsAtItsBound(t *testing.T) {
	t.Parallel()
	t.Run("the checkpoints reach the last sequence", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var progress stepProgress
			last, checkpoints, polls := fanoutCheckpoints(1000, 400, 700, 1000)
			record, err := catchUp(t.Context(), catchUpBound, last, checkpoints, nil, &progress)
			if err != nil || !record.Reached || record.WaitS != 1 || *polls != 3 || record.LastSource != 1000 ||
				record.Checkpoints[0] != 1000 || !record.EndedAt.Equal(record.BeganAt.Add(time.Second)) {
				t.Errorf("the catch-up answered %+v after %d polls (%v), want it reached at the third poll, 1 s in", record, *polls, err)
			}
			if p := progress.snapshot(); p.Operations != 3 || p.CatchUp == nil || *p.CatchUp != (CatchUpPosition{LastSource: 1000, Checkpoint: 1000}) {
				t.Errorf("the catch-up's progress is %+v, want 3 polls ending at checkpoint 1000 of 1000", p)
			}
		})
	})
	t.Run("the bound passes first", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var progress stepProgress
			last, checkpoints, _ := fanoutCheckpoints(1000, 999)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type answer struct {
				record CatchUpRecord
				err    error
			}
			done := make(chan answer, 1)
			go func() {
				record, err := catchUp(ctx, catchUpBound, last, checkpoints, nil, &progress)
				done <- answer{record, err}
			}()
			select {
			case a := <-done:
				if a.err == nil || !strings.HasPrefix(a.err.Error(), "catch-up not reached: ") || a.record.Reached || a.record.WaitS != catchUpBound.Seconds() {
					t.Errorf("the catch-up answered %+v, %v; want it unreached at its bound, %s, with catch-up not reached", a.record, a.err, catchUpBound)
				}
			case <-time.After(2 * catchUpBound):
				cancel()
				<-done
				t.Fatalf("the catch-up had not ended %s after it began", 2*catchUpBound)
			}
		})
	})
}

// readOnceCheckpoints answers ENVOY_NOTIFICATIONS' last sequence, last; at each poll the router's
// committed checkpoint of routers, the last of them once they run out, beside partitions'; and the
// router's routes as the run read them, routes, counting how often they are read.
func readOnceCheckpoints(last uint64, partitions map[uint32]uint64, routes routerRoutes, routers ...uint64) (func(context.Context) (uint64, error),
	func(context.Context) (map[uint32]uint64, *uint64, error), func(context.Context, uint64) (routerRoutes, error), *int) {
	polls, reads := 0, new(int)
	return func(context.Context) (uint64, error) { return last, nil },
		func(context.Context) (map[uint32]uint64, *uint64, error) {
			router := routers[min(polls, len(routers)-1)]
			polls++
			return partitions, &router, nil
		},
		func(_ context.Context, through uint64) (routerRoutes, error) {
			*reads++
			if through != last {
				return routerRoutes{}, fmt.Errorf("the routes were read through %d, not the last sequence %d", through, last)
			}
			return routes, nil
		}, reads
}

// On the read-once arm a step catches up once the router's committed checkpoint is at or past
// ENVOY_NOTIFICATIONS' last sequence and each partition's is at or past the last source the router
// routed to it at or below that sequence, which the wait reads once the router's has passed it: a
// partition the router routed none is caught up at any checkpoint, and the record keeps each
// routed-through source beside the checkpoints. A partition below its routed source holds the wait
// to its bound, and so do routes the trace may lack one of (routesComplete), whatever the
// checkpoints. Its controls each fail it: the scanning arm's rule on the read-once arm, a rule that
// reads the router's checkpoint alone, and one that takes routes the trace may lack one of.
func TestAReadOnceStepCatchesUpByTheRoutersRoutes(t *testing.T) {
	t.Parallel()
	t.Run("each partition reaches its routed source", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var progress stepProgress
			partitions, routed := map[uint32]uint64{0: 640, 1: 0}, map[uint32]uint64{0: 640}
			last, checkpoints, routes, reads := readOnceCheckpoints(1000, partitions, routerRoutes{Through: routed}, 900, 1000)
			record, err := catchUp(t.Context(), catchUpBound, last, checkpoints, routes, &progress)
			if err != nil || !record.Reached || record.WaitS != 0.5 || *reads != 1 || record.Router == nil || *record.Router != 1000 ||
				!maps.Equal(record.RoutedThrough, routed) || !maps.Equal(record.Checkpoints, partitions) {
				t.Errorf("the catch-up answered %+v after %d reads of the routes (%v), want it reached at the router's second poll, half a second in, with partition 0 at its routed 640 and partition 1, routed none, at 0", record, *reads, err)
			}
		})
	})
	missed := "the trace read 3 of the 4 route steps fanoutproto-0 counted by 2000-01-01T00:00:00Z, so it may lack a route"
	for _, row := range []struct {
		name       string
		partitions map[uint32]uint64
		routes     routerRoutes
		want       string
	}{
		{"a partition below its routed source", map[uint32]uint64{0: 600, 1: 0}, routerRoutes{Through: map[uint32]uint64{0: 640}}, "partition 0's checkpoint was 600, below 640"},
		{"routes the trace may lack one of", map[uint32]uint64{0: 640, 1: 0}, routerRoutes{Through: map[uint32]uint64{0: 640}, Missed: missed}, missed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var progress stepProgress
				last, checkpoints, routes, _ := readOnceCheckpoints(1000, row.partitions, row.routes, 1000)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				type answer struct {
					record CatchUpRecord
					err    error
				}
				done := make(chan answer, 1)
				go func() {
					record, err := catchUp(ctx, catchUpBound, last, checkpoints, routes, &progress)
					done <- answer{record, err}
				}()
				select {
				case a := <-done:
					if a.err == nil || !strings.Contains(a.err.Error(), "catch-up not reached: ") || !strings.Contains(a.err.Error(), row.want) ||
						a.record.Reached || a.record.WaitS != catchUpBound.Seconds() {
						t.Errorf("the catch-up answered %+v, %v; want it unreached at its bound, %s, naming %q", a.record, a.err, catchUpBound, row.want)
					}
				case <-time.After(2 * catchUpBound):
					cancel()
					<-done
					t.Fatalf("the catch-up had not ended %s after it began", 2*catchUpBound)
				}
			})
		})
	}
}

// The trace's route steps are held against each replica's own count of them, from its log's counts
// lines: a running replica's newest line since the router's checkpoint passed the sequence, at a
// moment no route step of it was read within routeQuiet of, must count no more steps than the trace
// read by then; an ended replica's newest such line, whenever it was logged. A missed step, and a
// running replica with no such line yet, each mean the trace may lack a route. Its control, a
// routesComplete that takes a line counting more steps than the trace read, fails it.
func TestTheRoutesAreHeldAgainstEachReplicasOwnCountOfThem(t *testing.T) {
	t.Parallel()
	at := func(s int) time.Time { return time.Date(2026, 12, 25, 7, 0, s, 0, time.UTC) }
	countsLine := func(s int, routes uint64) string {
		return fmt.Sprintf(`{"time":%q,"level":"INFO","msg":%q,"routing":true,"routes":%d}`+"\n", at(s).Format(time.RFC3339Nano), fanoutCountsLine, routes)
	}
	// fanoutproto-0's route steps were read at 1 s, 2 s, 30 s and 61 s; fanoutproto-1, ended, read
	// its two at 5 s and 6 s.
	reads := map[string][]time.Time{"fanoutproto-0": {at(1), at(2), at(30), at(61)}, "fanoutproto-1": {at(5), at(6)}}
	traced := func(replica string, when time.Time) (int, bool) {
		n, quiet := 0, true
		for _, read := range reads[replica] {
			if !read.After(when) {
				n++
			}
			if d := read.Sub(when); d > -routeQuiet && d <= routeQuiet {
				quiet = false
			}
		}
		return n, quiet
	}
	ended := map[string]bool{"fanoutproto-1": true}
	for _, row := range []struct {
		name   string
		logs   map[string][]byte
		since  time.Time
		missed string
	}{
		{"every step traced", map[string][]byte{"fanoutproto-0": []byte(countsLine(10, 2) + countsLine(40, 3) + countsLine(61, 4)), "fanoutproto-1": []byte(countsLine(8, 2))}, at(20), ""},
		{"a step the trace missed", map[string][]byte{"fanoutproto-0": []byte(countsLine(40, 4)), "fanoutproto-1": []byte(countsLine(8, 2))}, at(20), "the trace read 3 of the 4 route steps fanoutproto-0 counted by"},
		{"no quiet line since the router passed", map[string][]byte{"fanoutproto-0": []byte(countsLine(40, 3) + countsLine(61, 4)), "fanoutproto-1": []byte(countsLine(8, 2))}, at(50), "fanoutproto-0 logged no count of its route steps at a quiet moment"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			counts, missed := routesComplete(row.logs, ended, row.since, traced)
			if (row.missed == "") != (missed == "") || !strings.Contains(missed, row.missed) {
				t.Errorf("the routes are held %v as %q, want %q", counts, missed, row.missed)
			}
		})
	}
}

// The trace keeps the source of each copy step the read-once arm's router sends a partition's
// owner, as its replicas' proxies read the route's body, and answers each partition's last one at
// or below a sequence; a commit step, and a publish on another subject, route nothing.
func TestTheTraceKeepsTheRoutersRoutedSourcesByPartition(t *testing.T) {
	t.Parallel()
	trace, err := newRequestTrace(filepath.Join(t.TempDir(), fanoutTraceFile))
	if err != nil {
		t.Fatal(err)
	}
	route := func(p uint32, step router.Step, seq uint64) ProxyRequest {
		body := parseRequestBody(workloadRaw(router.Route{Step: step, Term: 3, StreamID: "stream", Seq: seq, After: seq - 1}))
		return ProxyRequest{Subject: router.RouteSubject(p), Seq: body.Seq, Step: body.Step}
	}
	if !readsBody([]byte(router.RouteSubject(7))) {
		t.Errorf("the proxy reads no body of a route to partition 7's owner, %s", router.RouteSubject(7))
	}
	requests := []ProxyRequest{route(0, router.StepCopy, 120), route(0, router.StepCopy, 640), route(0, router.StepCopy, 1200),
		route(1, router.StepCommit, 900), route(2, router.StepCopy, 30), {Subject: "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES", Seq: 990}}
	if err := trace.add("fanoutproto-0", requests); err != nil {
		t.Fatal(err)
	}
	if got, want := trace.routedThrough(1000), map[uint32]uint64{0: 640, 2: 30}; !maps.Equal(got, want) {
		t.Errorf("the trace answers %v routed through 1000, want %v", got, want)
	}
}
