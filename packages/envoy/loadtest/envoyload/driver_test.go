package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testexec"
)

// The observers the driver tests register, as side B registers its own: a run selects them by
// name, and each test hands them what they do in its run, by its run id (driverTestCases).
const (
	driverTestObserver = "test_driver"
	driverTestSecond   = "test_driver_second"
)

// driverTestCases holds, by run id, the *driverTestCase of each run that selects the driver test
// observers.
var driverTestCases sync.Map

// driverTestCase is what the driver test observers do in one run: prepare runs in the first's
// Prepare and second in the second's; finalize is the first's finalizer and secondFinalize the
// second's, each passing where nil.
type driverTestCase struct {
	prepare, second          func(oc *ObserverContext) error
	finalize, secondFinalize func(in *FinalizationInput) (FinalizerResult, error)
}

func init() {
	RegisterObserverImpl(driverTestObserverImpl{name: driverTestObserver})
	RegisterObserverImpl(driverTestObserverImpl{name: driverTestSecond})
}

// driverTestObserverImpl is one of the driver test observers.
type driverTestObserverImpl struct{ name string }

func (o driverTestObserverImpl) Name() string { return o.name }

func (o driverTestObserverImpl) testCase(runID string) (*driverTestCase, error) {
	tc, ok := driverTestCases.Load(runID)
	if !ok {
		return nil, fmt.Errorf("observer %s: no driver test case for run %s", o.name, runID)
	}
	return tc.(*driverTestCase), nil
}

func (o driverTestObserverImpl) Prepare(_ context.Context, oc *ObserverContext) error {
	tc, err := o.testCase(oc.Recorder.RunID)
	if err != nil {
		return err
	}
	prepare := tc.prepare
	if o.name == driverTestSecond {
		prepare = tc.second
	}
	if prepare == nil {
		return nil
	}
	return prepare(oc)
}

func (o driverTestObserverImpl) Finalizers() []Finalizer {
	return []Finalizer{{Name: o.name + ".comparison", Run: func(_ context.Context, in *FinalizationInput) (FinalizerResult, error) {
		tc, err := o.testCase(in.RunID)
		if err != nil {
			return FinalizerResult{}, err
		}
		finalize := tc.finalize
		if o.name == driverTestSecond {
			finalize = tc.secondFinalize
		}
		if finalize == nil {
			return FinalizerResult{Verdict: VerdictPass}, nil
		}
		return finalize(in)
	}}}
}

// driverTestRun is newWorkloadTestRun's attempt of runID with observers, the record's run naming
// them, whose driver test observers do what tc says.
func driverTestRun(ctx context.Context, t *testing.T, runID string, observers []string, tc *driverTestCase, events []ScheduledEvent) *workloadTestRun {
	t.Helper()
	run := newWorkloadTestRun(ctx, t, events)
	run.effective.Observers = observers
	run.meta = &RunMeta{File: "runs/test.yaml", FileSHA256: sha256Hex([]byte("run file")), Checks: []string{"h-v-job"}, Observers: observers}
	if tc != nil {
		if _, taken := driverTestCases.LoadOrStore(runID, tc); taken {
			t.Fatalf("run id %s has a driver test case already", runID)
		}
		t.Cleanup(func() { driverTestCases.Delete(runID) })
	}
	return run
}

// driverTestSecondPhase adds to run a second phase, second, as its first with no event.
func driverTestSecondPhase(run *workloadTestRun) {
	phase := run.effective.Phases[0]
	phase.Name, phase.Events = "second", nil
	run.effective.Phases = append(run.effective.Phases, phase)
	source := run.effective.Run.Phases[0]
	source.Name = "second"
	run.effective.Run.Phases = append(run.effective.Run.Phases, source)
}

// driverTestLines is each line of end's event parts, in the order the run wrote them.
func driverTestLines(t *testing.T, store ObjectReader, end EndRecord) []timingTestLine {
	t.Helper()
	parts := make([]string, len(end.EventParts))
	for i, part := range end.EventParts {
		parts[i] = part.Object
	}
	return timingTestLines(t, store, parts)
}

// driverTestHookLine is the index and value of each driver_hooks line of lines.
type driverTestHookLine struct {
	index int
	value driverHooksRecord
}

func driverTestHookLines(t *testing.T, lines []timingTestLine) []driverTestHookLine {
	t.Helper()
	var hooks []driverTestHookLine
	for i, line := range lines {
		if line.Kind != "driver_hooks" {
			continue
		}
		var value driverHooksRecord
		if err := json.Unmarshal(line.Value, &value); err != nil {
			t.Fatalf("driver_hooks line %d: %v", i, err)
		}
		hooks = append(hooks, driverTestHookLine{index: i, value: value})
	}
	return hooks
}

// driverTestLineIndex is the index of the first line of kind at or after from, -1 for none.
func driverTestLineIndex(lines []timingTestLine, from int, kind string) int {
	for i := max(from, 0); i < len(lines); i++ {
		if lines[i].Kind == kind {
			return i
		}
	}
	return -1
}

// driverTestPhase is the part of a phase record the driver tests read.
type driverTestPhase struct {
	Name       string    `json:"name"`
	PreparedAt time.Time `json:"prepared_at"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
}

func driverTestPhases(t *testing.T, raw json.RawMessage) []driverTestPhase {
	t.Helper()
	var phases []driverTestPhase
	if err := json.Unmarshal(raw, &phases); err != nil {
		t.Fatalf("phases %s: %v", raw, err)
	}
	return phases
}

// driverTestEndStop is when the run's one run_end_stop began.
func driverTestEndStop(t *testing.T, end EndRecord) time.Time {
	t.Helper()
	var events map[string][]struct {
		StartedAt time.Time `json:"started_at"`
	}
	if err := json.Unmarshal(end.Events, &events); err != nil || len(events["run_end_stop"]) != 1 {
		t.Fatalf("the events are %s (%v), want one run_end_stop", end.Events, err)
	}
	return events["run_end_stop"][0].StartedAt
}

// driverTestProgram is the program map entry of end whose program is program, and whether it has
// one.
func driverTestProgram(t *testing.T, end EndRecord, program string) (map[string]any, bool) {
	t.Helper()
	var programs []map[string]any
	if err := json.Unmarshal(end.Programs, &programs); err != nil {
		t.Fatalf("programs %s: %v", end.Programs, err)
	}
	i := slices.IndexFunc(programs, func(p map[string]any) bool { return p["program"] == program })
	if i < 0 {
		return nil, false
	}
	return programs[i], true
}

// The driver runs each observer's hooks once at each of its five moments, at each phase's start
// once for each phase, in the run's observer order and then each observer's registration order,
// on the run's real path: the servers serve before any program starts; every first generation
// answers after each listener's start and the route probe and before the rule evaluator reads
// their /metrics; each phase starts before its step prepares and after the step before it ended;
// the producers' stop comes once the last phase's schedule ended; and the moment before the end
// stop comes before the workload cut, which comes before run_end_stop. The record so far, read at
// the second phase's start and once the producers stopped, holds what the run had done by then;
// the settle is the last step's own, readable at both late moments and to a goroutine that waited
// for it; the run's check names no reader case, so the view gives none; and the first observer's
// finalizer, given the recorded cut and the load sections, sets the record's comparison, which
// results.json keeps and its schema takes.
func TestDriverHooksRunOnceAtEachMomentInTheRunsOrder(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var mu sync.Mutex
	var calls []string
	note := func(entry string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, entry)
	}
	var atStart []DriverGeneration
	var atReady []DriverGeneration
	var atSecondPhase, atStopped DriverRecord
	var stoppedSettle, endSettle DriverSettle
	var settleErrs []error
	readerCases := 0
	var waited struct {
		at     time.Time
		settle DriverSettle
		err    error
	}
	waitDone := make(chan struct{})
	var finalizerCut time.Time
	finalizerPhases := -1
	tc := &driverTestCase{
		prepare: func(oc *ObserverContext) error {
			d := oc.Driver
			d.On(MomentServersServe, func(_ context.Context, v *DriverView) error {
				note(driverTestObserver + ":" + string(v.Moment))
				atStart = v.Generations()
				return nil
			})
			d.On(MomentFirstGenerationsReady, func(_ context.Context, v *DriverView) error {
				note(driverTestObserver + ":" + string(v.Moment))
				atReady = v.Generations()
				return nil
			})
			for i := range 2 {
				d.On(MomentPhaseStart, func(ctx context.Context, v *DriverView) error {
					note(fmt.Sprintf("%s:%s:%s#%d", driverTestObserver, v.Moment, v.Phase, i))
					switch {
					case v.Phase == "steady" && i == 0:
						// A goroutine of the observer's own waits for the settle.
						go func() {
							defer close(waitDone)
							s, err := v.Settle(ctx)
							waited.at, waited.settle, waited.err = time.Now().UTC(), s, err
						}()
					case v.Phase == "second" && i == 0:
						atSecondPhase = v.Record()
					}
					return nil
				})
			}
			d.On(MomentProducersStopped, func(ctx context.Context, v *DriverView) error {
				note(driverTestObserver + ":" + string(v.Moment))
				atStopped = v.Record()
				s, err := v.Settle(ctx)
				stoppedSettle, settleErrs = s, append(settleErrs, err)
				if v.ReaderCases() != nil {
					readerCases++
				}
				return nil
			})
			d.On(MomentBeforeEndStop, func(ctx context.Context, v *DriverView) error {
				note(driverTestObserver + ":" + string(v.Moment))
				s, err := v.Settle(ctx)
				endSettle, settleErrs = s, append(settleErrs, err)
				return nil
			})
			d.On(MomentProgramsStopped, func(_ context.Context, v *DriverView) error {
				note(driverTestObserver + ":" + string(v.Moment))
				return nil
			})
			return nil
		},
		second: func(oc *ObserverContext) error {
			for _, m := range driverMoments {
				oc.Driver.On(m, func(_ context.Context, v *DriverView) error {
					entry := driverTestSecond + ":" + string(v.Moment)
					if v.Phase != "" {
						entry += ":" + v.Phase
					}
					note(entry)
					return nil
				})
			}
			return nil
		},
		finalize: func(in *FinalizationInput) (FinalizerResult, error) {
			finalizerCut = in.WorkloadCutAt
			if in.Load != nil {
				var phases []json.RawMessage
				if err := json.Unmarshal(in.Load.Phases, &phases); err != nil {
					return FinalizerResult{}, err
				}
				finalizerPhases = len(phases)
			}
			comparison := workloadRaw(map[string]any{"schema": 1, "workload_cut_at": in.WorkloadCutAt, "phases": finalizerPhases})
			return FinalizerResult{Verdict: VerdictPass, Record: map[string]any{"phases": finalizerPhases}, Comparison: comparison}, nil
		},
	}
	observers := []string{ObserverCore, driverTestObserver, driverTestSecond}
	run := driverTestRun(ctx, t, "driver-moments", observers, tc, []ScheduledEvent{{Name: "reconnect_all", Phase: "steady", At: 200 * time.Millisecond}})
	driverTestSecondPhase(run)
	run.effective.Run.Checks = []string{"h-v-job"}
	end := run.run(ctx, t, "driver-moments")
	if end.Status != StatusComplete || len(end.Failures) != 0 {
		t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
	}

	want := []string{
		driverTestObserver + ":servers_serve", driverTestSecond + ":servers_serve",
		driverTestObserver + ":first_generations_ready", driverTestSecond + ":first_generations_ready",
		driverTestObserver + ":phase_start:steady#0", driverTestObserver + ":phase_start:steady#1", driverTestSecond + ":phase_start:steady",
		driverTestObserver + ":phase_start:second#0", driverTestObserver + ":phase_start:second#1", driverTestSecond + ":phase_start:second",
		driverTestObserver + ":producers_stopped", driverTestSecond + ":producers_stopped",
		driverTestObserver + ":before_end_stop", driverTestSecond + ":before_end_stop",
		driverTestObserver + ":programs_stopped", driverTestSecond + ":programs_stopped",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("the hooks ran as\n%v\nwant\n%v", calls, want)
	}

	lines := driverTestLines(t, run.store, end)
	hooks := driverTestHookLines(t, lines)
	moments := make([]string, len(hooks))
	for i, h := range hooks {
		moments[i] = string(h.value.Moment)
		if h.value.Phase != nil {
			moments[i] += ":" + *h.value.Phase
		}
		observersRun := []string{}
		for _, run := range h.value.Hooks {
			observersRun = append(observersRun, run.Observer)
			if run.Error != nil || run.StartedAt.Before(h.value.StartedAt) || run.EndedAt.After(h.value.EndedAt) {
				t.Errorf("driver_hooks line %s holds hook %+v, want it within the line's times with no error", moments[i], run)
			}
		}
		wantObservers := []string{driverTestObserver, driverTestSecond}
		if h.value.Moment == MomentPhaseStart {
			wantObservers = []string{driverTestObserver, driverTestObserver, driverTestSecond}
		}
		if !slices.Equal(observersRun, wantObservers) {
			t.Errorf("driver_hooks line %s ran the hooks of %v, want %v", moments[i], observersRun, wantObservers)
		}
	}
	if want := []string{"servers_serve", "first_generations_ready", "phase_start:steady", "phase_start:second", "producers_stopped", "before_end_stop"}; !slices.Equal(moments, want) {
		t.Fatalf("the driver_hooks lines are %v, want %v", moments, want)
	}
	serve, ready, steady, second, stopped, beforeEnd := hooks[0], hooks[1], hooks[2], hooks[3], hooks[4], hooks[5]

	// The servers serve before the first program generation starts, and every first generation
	// answers after each listener's start and the route probe.
	firstStart := driverTestLineIndex(lines, 0, "process_start")
	routeProbe := driverTestLineIndex(lines, 0, "route_probe")
	lastStart := firstStart
	for i := firstStart; i >= 0; i = driverTestLineIndex(lines, i+1, "process_start") {
		if i < ready.index {
			lastStart = i
		}
	}
	if firstStart < 0 || serve.index > firstStart || lastStart == firstStart || routeProbe < lastStart || ready.index < routeProbe {
		t.Errorf("servers_serve at line %d, process_start at %d to %d, route_probe at %d, first_generations_ready at %d: want them in that order",
			serve.index, firstStart, lastStart, routeProbe, ready.index)
	}
	if len(atStart) != 0 {
		t.Errorf("at servers_serve the view gave the running generations %+v, want none", atStart)
	}
	if ids := []string{}; len(atReady) == 2 {
		for _, g := range atReady {
			ids = append(ids, g.InstanceID)
		}
		if !slices.Equal(ids, []string{"listener-0", "listener-1"}) {
			t.Errorf("at first_generations_ready the running generations are %v, want both listeners", ids)
		}
	} else {
		t.Errorf("at first_generations_ready the running generations are %+v, want both listeners", atReady)
	}
	// The rule evaluator reads the generations' /metrics at its start, after every first generation
	// answers.
	var evaluator EvaluatorRecord
	if err := json.Unmarshal(end.Evaluator, &evaluator); err != nil || len(evaluator.MetricsAtStart) == 0 {
		t.Fatalf("the evaluator section %s (%v) holds no read at its start", end.Evaluator, err)
	}
	for _, read := range evaluator.MetricsAtStart {
		if read.ReadAt.Before(ready.value.EndedAt) {
			t.Errorf("the evaluator read the /metrics of %s at %v, before first_generations_ready ended at %v", read.InstanceID, read.ReadAt, ready.value.EndedAt)
		}
	}
	// Each phase starts before its step prepares, and after the step before it ended; the producers
	// stopped once the last phase's schedule ended.
	phases := driverTestPhases(t, end.Phases)
	if len(phases) != 2 || phases[0].Name != "steady" || phases[1].Name != "second" {
		t.Fatalf("the phases are %+v, want steady then second", phases)
	}
	if steady.value.EndedAt.After(phases[0].PreparedAt) || second.value.StartedAt.Before(phases[0].EndedAt) || second.value.EndedAt.After(phases[1].PreparedAt) {
		t.Errorf("phase_start of steady ran %v to %v and of second %v to %v; the phases ran %+v: want each start before its phase prepared and after the phase before ended",
			steady.value.StartedAt, steady.value.EndedAt, second.value.StartedAt, second.value.EndedAt, phases)
	}
	if stopped.value.StartedAt.Before(phases[1].EndedAt) {
		t.Errorf("producers_stopped began at %v, before the last phase's schedule ended at %v", stopped.value.StartedAt, phases[1].EndedAt)
	}
	// The moment before the end stop, then the workload cut, then run_end_stop.
	cut := *end.Finalization.WorkloadCutAt
	endStop := driverTestEndStop(t, end)
	if cut.Before(beforeEnd.value.EndedAt) || !cut.Before(endStop) {
		t.Errorf("before_end_stop ended at %v, the workload was cut at %v and run_end_stop began at %v: want them in that order", beforeEnd.value.EndedAt, cut, endStop)
	}
	if event := driverTestLineIndex(lines, beforeEnd.index, "event"); event < 0 {
		t.Errorf("no event line, run_end_stop's, follows before_end_stop at line %d", beforeEnd.index)
	}

	// The record so far: at the second phase's start, the first phase and its event; once the
	// producers stopped, both phases and the last step's frames and sessions.
	if got := driverTestPhases(t, atSecondPhase.Phases); len(got) != 1 || got[0].Name != "steady" {
		t.Errorf("at the second phase's start the record's phases are %+v, want steady alone", got)
	}
	var events map[string][]json.RawMessage
	if err := json.Unmarshal(atSecondPhase.Events, &events); err != nil || len(events["reconnect_all"]) != 1 {
		t.Errorf("at the second phase's start the record's events are %s (%v), want the first phase's reconnect_all", atSecondPhase.Events, err)
	}
	if got := driverTestPhases(t, atStopped.Phases); len(got) != 2 {
		t.Errorf("once the producers stopped the record's phases are %+v, want both", got)
	}
	if len(atStopped.Frames) == 0 || len(atStopped.LiveSessions) != 3 || len(atStopped.Registrations) == 0 {
		t.Errorf("once the producers stopped the record holds %d frames, %d registrations and %d live sessions, want frames, registrations and the 3 sessions",
			len(atStopped.Frames), len(atStopped.Registrations), len(atStopped.LiveSessions))
	}
	// The arrivals run from the first step: those kept by the second phase's start lead the later
	// record's, and each frame the last step recorded arrived no later than it was recorded.
	if len(atSecondPhase.Arrivals) == 0 || len(atStopped.Arrivals) < len(atSecondPhase.Arrivals) ||
		!slices.Equal(atStopped.Arrivals[:len(atSecondPhase.Arrivals)], atSecondPhase.Arrivals) {
		t.Errorf("the record's arrivals are %d at the second phase's start and %d once the producers stopped, want the first step's leading the later record's",
			len(atSecondPhase.Arrivals), len(atStopped.Arrivals))
	}
	for _, f := range atStopped.Frames {
		if !slices.ContainsFunc(atStopped.Arrivals, func(a RelayFrameArrival) bool {
			return a.SessionID == f.SessionID && a.StreamID == f.StreamID && a.StreamSeq == f.StreamSeq && a.Delivered == f.Delivered && !a.ArrivedAt.After(f.ReceivedAt)
		}) {
			t.Errorf("the last step recorded frame %+v, which no arrival holds", f)
			break
		}
	}
	var programs, processes []map[string]any
	if err := errors.Join(json.Unmarshal(atStopped.Programs, &programs), json.Unmarshal(atStopped.Processes, &processes)); err != nil ||
		len(programs) != 2 || len(processes) == 0 {
		t.Errorf("once the producers stopped the record's programs are %s and its processes %s (%v), want both listeners and their samples", atStopped.Programs, atStopped.Processes, err)
	}
	var consumerReads R3ConsumerReads
	if err := json.Unmarshal(atStopped.ConsumerReads, &consumerReads); err != nil || consumerReads.Reads == 0 || len(atStopped.LastConsumerRead) == 0 {
		t.Errorf("once the producers stopped the record's consumer reads are %s and the last %s (%v), want reads", atStopped.ConsumerReads, atStopped.LastConsumerRead, err)
	}
	var recordEvaluator EvaluatorRecord
	if err := json.Unmarshal(atStopped.Evaluator, &recordEvaluator); err != nil || recordEvaluator.Intervals.ListenerScrapeS == 0 {
		t.Errorf("once the producers stopped the record's evaluator is %s (%v), want its intervals", atStopped.Evaluator, err)
	}

	// The settle is the last step's own, the same at both late moments and to the goroutine that
	// waited for it.
	if err := errors.Join(settleErrs...); err != nil || len(settleErrs) != 2 {
		t.Fatalf("the settle reads failed: %v", err)
	}
	select {
	case <-waitDone:
	case <-ctx.Done():
		t.Fatal("the goroutine that waited for the settle never got it")
	}
	if waited.err != nil || waited.at.Before(phases[1].EndedAt) {
		t.Errorf("the waiting goroutine got the settle at %v (%v), want it after the last phase ended at %v", waited.at, waited.err, phases[1].EndedAt)
	}
	for _, s := range []DriverSettle{stoppedSettle, endSettle, waited.settle} {
		if s.Phase != "second" || s.Step != 0 || !s.ProducersStoppedAt.Equal(phases[1].EndedAt) || s.SettledAt.Before(s.ProducersStoppedAt) ||
			s.Fence == 0 || s.LiveWork.Stored == 0 || s.LiveWork.Lost != 0 || len(s.Outstanding) != 0 || len(s.Consumers) == 0 {
			t.Errorf("the settle is %+v, want the second phase's step, stopped when its schedule ended at %v, with its fence, live work and consumers", s, phases[1].EndedAt)
		}
		if s.Census.StartedAt.IsZero() || s.Census.CompletedAt.Before(s.Census.StartedAt) || s.Census.Found || s.Census.Error != "" {
			t.Errorf("the settle's census read is %+v, want one that found no census bucket on the stub cluster", s.Census)
		}
	}
	if readerCases != 0 {
		t.Errorf("a run of h-v-job gave the reader cases' driver-held parts")
	}

	// The comparison of the finalizer that had the recorded cut and the load sections.
	if !finalizerCut.Equal(cut) || finalizerPhases != 2 {
		t.Errorf("the finalizer had the cut %v and %d phases, want the record's cut %v and 2", finalizerCut, finalizerPhases, cut)
	}
	if end.Comparison["schema"] != float64(1) || end.Comparison["phases"] != float64(2) {
		t.Errorf("the record's comparison is %v, want the finalizer's", end.Comparison)
	}
	stored := storedEnd(t, run.store, resultsObject)
	if stored.Comparison["schema"] != float64(1) {
		t.Errorf("results.json holds the comparison %v, want the finalizer's", stored.Comparison)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

// driverTestAudit makes run an audit run on the fake audit reads and connections, and answers the
// fake reads, the audit engine once the run made it, and each connection configuration the fake
// connection was given, in order.
func driverTestAudit(run *workloadTestRun) (*workloadAuditReads, func() *AuditEngine, func() []AuditConnectionConfig) {
	run.effective.Run.Audit = &RunAudit{PendingLimits: &AuditPendingLimits{Msgs: 4096, Bytes: 1 << 24}}
	clock := &auditFakeClock{now: time.Now().UTC()}
	fake := &auditFakeReads{clock: clock, servers: map[string]*auditFakeServer{"nats-0": {name: "nats-0", id: "NSERVER0", cid: 20, total: 100}}}
	reads := &workloadAuditReads{auditFakeReads: fake}
	var mu sync.Mutex
	var engine *AuditEngine
	var connected []AuditConnectionConfig
	run.options.AuditReads, run.options.AuditClock, run.options.Command = reads, clock, reads.command
	run.options.AuditConnect = func(cfg AuditConnectionConfig, sink AuditSink) (AuditConn, error) {
		mu.Lock()
		connected = append(connected, cfg)
		mu.Unlock()
		s := fake.server(cfg.Server)
		e, ok := sink.(*AuditEngine)
		if s == nil || !ok {
			return nil, fmt.Errorf("no fake server %s, or a sink that is no engine", cfg.Server)
		}
		mu.Lock()
		engine = e
		mu.Unlock()
		return &auditFakeConn{
			state: AuditConnState{Server: cfg.Server, ServerID: s.id, ClientID: s.cid, ConnectedAt: clock.Now(), Subscriptions: []string{">"},
				PendingMsgs: cfg.PendingMsgs, PendingBytes: cfg.PendingBytes},
			engine: e, reads: fake, markers: make(chan []byte, 4),
		}, nil
	}
	auditEngine := func() *AuditEngine {
		mu.Lock()
		defer mu.Unlock()
		return engine
	}
	connections := func() []AuditConnectionConfig {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(connected)
	}
	return reads, auditEngine, connections
}

// driverTestAuth is the authorization a run started its cluster with: each user, and the ENVOY
// account's users file as the run wrote it.
type driverTestAuth struct {
	users      []AuthUserSpec
	envoyUsers []byte
}

// driverTestCaptureAuth has run's StartCluster keep the authorization it starts the cluster with,
// which the answer holds once the run started its cluster.
func driverTestCaptureAuth(run *workloadTestRun) *driverTestAuth {
	captured := &driverTestAuth{}
	start := run.options.StartCluster
	run.options.StartCluster = func(ctx context.Context, auth AuthClusterSpec, configs []string) error {
		captured.users = slices.Clone(auth.Users)
		var err error
		if captured.envoyUsers, err = os.ReadFile(filepath.Join(filepath.Dir(configs[0]), "auth", AccountENVOY+".conf")); err != nil {
			return err
		}
		return start(ctx, auth, configs)
	}
	return captured
}

// Every load run records its workload cut after the last phase's producers stopped and before
// run_end_stop: a run of core alone, which runs no hook, writes no driver_hooks line and has no
// observer user in its authorization; and an audit run, whose end stop is the audit's own, with an
// observer whose hook before the end stop ends before the cut. In the audit run the observer opens
// its connection, which the program map records and the run closes before the audit's drain, and an
// advisory of that connection is tallied apart from the measured programs' (AuditTally.Observers),
// a known client and no unknown one.
func TestTheWorkloadCutComesBeforeTheEndStopInEveryRun(t *testing.T) {
	t.Parallel()
	t.Run("core alone", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		run := newWorkloadTestRun(ctx, t, nil)
		auth := driverTestCaptureAuth(run)
		end := run.run(ctx, t, "driver-cut-core")
		users, envoyUsers := auth.users, auth.envoyUsers
		if end.Status != StatusComplete || len(end.Failures) != 0 {
			t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
		}
		phases := driverTestPhases(t, end.Phases)
		cut, endStop := *end.Finalization.WorkloadCutAt, driverTestEndStop(t, end)
		if cut.Before(phases[len(phases)-1].EndedAt) || !cut.Before(endStop) {
			t.Errorf("the last phase ended at %v, the workload was cut at %v and run_end_stop began at %v: want them in that order", phases[len(phases)-1].EndedAt, cut, endStop)
		}
		if hooks := driverTestHookLines(t, driverTestLines(t, run.store, end)); len(hooks) != 0 {
			t.Errorf("a run of core alone wrote driver_hooks lines %+v", hooks)
		}
		if slices.ContainsFunc(users, func(u AuthUserSpec) bool { return u.Name == HarnessObserverUser }) || strings.Contains(string(envoyUsers), HarnessObserverUser) {
			t.Errorf("a run of core alone has the observer user: %s", envoyUsers)
		}
		if _, ok := driverTestProgram(t, end, ProgramObserver); ok {
			t.Errorf("a run of core alone has an observer in its program map: %s", end.Programs)
		}
		requireStoredRecordSchema(t, run.store, resultsObject)
	})
	t.Run("audit run with an observer", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		var reads *workloadAuditReads
		var engine func() *AuditEngine
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			oc.Driver.On(MomentServersServe, func(ctx context.Context, v *DriverView) error {
				_, err := v.ObserverConn(ctx)
				return err
			})
			oc.Driver.On(MomentPhaseStart, func(context.Context, *DriverView) error {
				// One API request of the observer's connection as the audit's connection to nats-0
				// gets it, and the server's api.total that counts it.
				e := engine()
				if e == nil {
					return errors.New("the run made no audit engine")
				}
				// After every /varz read so far, so that the step's window holds the advisory.
				reads.clock.Advance(time.Millisecond)
				fake := reads.auditFakeReads
				fake.mu.Lock()
				fake.servers["nats-0"].total++
				at := fake.clock.Now()
				fake.mu.Unlock()
				a := auditAdv{id: "driver-observer-1", server: "nats-0", account: AccountENVOY, subject: "$JS.API.INFO", client: HarnessObserverUser, at: at}
				e.Receive("nats-0", a.wireSubject(), a.payload())
				return nil
			})
			oc.Driver.On(MomentBeforeEndStop, func(context.Context, *DriverView) error { return nil })
			return nil
		}}
		run := driverTestRun(ctx, t, "driver-cut-audit", []string{ObserverCore, driverTestObserver}, tc, nil)
		reads, engine, _ = driverTestAudit(run)
		end := run.run(ctx, t, "driver-cut-audit")
		if end.Status != StatusComplete || len(end.Failures) != 0 {
			t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
		}
		hooks := driverTestHookLines(t, driverTestLines(t, run.store, end))
		if len(hooks) != 3 || hooks[2].value.Moment != MomentBeforeEndStop {
			t.Fatalf("the driver_hooks lines are %+v, want servers_serve, phase_start and before_end_stop", hooks)
		}
		cut, endStop := *end.Finalization.WorkloadCutAt, driverTestEndStop(t, end)
		if cut.Before(hooks[2].value.EndedAt) || !cut.Before(endStop) {
			t.Errorf("before_end_stop ended at %v, the workload was cut at %v and run_end_stop began at %v: want them in that order", hooks[2].value.EndedAt, cut, endStop)
		}
		observer, ok := driverTestProgram(t, end, ProgramObserver)
		if !ok || observer["measured"] != false || observer["nats_user"] != HarnessObserverUser || observer["inbox_prefix"] != observerInboxPrefix || observer["ended_at"] == nil {
			t.Errorf("the program map's observer is %v (%t), want the closed observer connection, not measured", observer, ok)
		}
		var audit AuditRecord
		if err := json.Unmarshal(end.Audit, &audit); err != nil || len(audit.Steps) != 1 {
			t.Fatalf("the audit is %s (%v), want one step", end.Audit, err)
		}
		tally := audit.Steps[0].Tally
		if tally.Observers[HarnessObserverUser] != 1 || tally.ByClient[HarnessObserverUser] != 1 || len(tally.UnknownClients) != 0 {
			t.Errorf("the step's tally files the observer's advisories as %v of %v, with unknown clients %v; want its one advisory apart and no unknown client",
				tally.Observers, tally.ByClient, tally.UnknownClients)
		}
		requireStoredRecordSchema(t, run.store, resultsObject)
	})
}

// The run's observer connection connects to the run's servers as the observer user, with its own
// inbox prefix: it subscribes every subject its grant names (the JetStream API, acknowledgements,
// the consumer advisories, a generation's inbox), and its own subscription of the API sees its own
// read of it, but the servers refuse it a publish and a subscription outside that grant. The view
// reads every page of a server's /connz, more connections than one page holds, which lists the
// observer's connection as its user, and the server's /varz. The authorization holds the observer
// user with each generation's inbox, and the program map records the connection, not measured,
// closed at the run's end.
func TestTheObserverConnectionStaysWithinTheObserverUsersGrant(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	type observed struct {
		identity   ObserverIdentity
		inbox      string
		apiSubject string
		apiReply   string
		infoErr    error
		refusals   []string
		pages      []json.RawMessage
		connzErr   error
		varz       json.RawMessage
		varzErr    error
		logsBefore []ServerLog
		logsAfter  []ServerLog
		logsErr    []error
	}
	var seen observed
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentServersServe, func(ctx context.Context, v *DriverView) error {
			logs, err := v.ServerLogs(ctx)
			seen.logsBefore, seen.logsErr = logs, append(seen.logsErr, err)
			conn, err := v.ObserverConn(ctx)
			if err != nil {
				return err
			}
			if again, err := v.ObserverConn(ctx); err != nil || again != conn {
				return fmt.Errorf("a second ObserverConn answered %p (%v), want the same connection", again, err)
			}
			seen.identity, seen.inbox = v.ObserverIdentity(), conn.NewRespInbox()
			var mu sync.Mutex
			conn.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				mu.Lock()
				defer mu.Unlock()
				seen.refusals = append(seen.refusals, err.Error())
			})
			api := make(chan *nats.Msg, 64)
			var subs []*nats.Subscription
			defer func() {
				for _, sub := range subs {
					_ = sub.Unsubscribe()
				}
			}()
			sub, err := conn.ChanSubscribe("$JS.API.>", api)
			if err != nil {
				return err
			}
			subs = append(subs, sub)
			for _, subject := range []string{"$JS.ACK.>", "$JS.EVENT.ADVISORY.CONSUMER.>", "_INBOX.listener-0.>", "notifications.>"} {
				sub, err := conn.Subscribe(subject, func(*nats.Msg) {})
				if err != nil {
					return err
				}
				subs = append(subs, sub)
			}
			_, seen.infoErr = conn.Request("$JS.API.INFO", nil, 5*time.Second)
			for {
				select {
				case m := <-api:
					if m.Subject == "$JS.API.INFO" && strings.HasPrefix(m.Reply, observerInboxPrefix+".") {
						seen.apiSubject, seen.apiReply = m.Subject, m.Reply
					}
				default:
				}
				if seen.apiSubject != "" {
					break
				}
				if err := workloadSleep(ctx, 10*time.Millisecond); err != nil {
					return fmt.Errorf("the observer's own $JS.API.> subscription saw no $JS.API.INFO of its own: %w", err)
				}
			}
			if err := conn.Publish("notifications.load.observer", []byte(`{}`)); err != nil {
				return err
			}
			if err := conn.Flush(); err != nil {
				return err
			}
			for deadline := time.Now().Add(5 * time.Second); ; {
				mu.Lock()
				n := len(seen.refusals)
				mu.Unlock()
				if n >= 2 || !time.Now().Before(deadline) {
					break
				}
				if err := workloadSleep(ctx, 10*time.Millisecond); err != nil {
					return err
				}
			}
			seen.pages, seen.connzErr = v.Connz(ctx, "nats-0")
			seen.varz, seen.varzErr = v.Varz(ctx, "nats-0")
			return nil
		})
		oc.Driver.On(MomentBeforeEndStop, func(ctx context.Context, v *DriverView) error {
			logs, err := v.ServerLogs(ctx)
			seen.logsAfter, seen.logsErr = logs, append(seen.logsErr, err)
			return nil
		})
		return nil
	}}
	run := driverTestRun(ctx, t, "driver-observer", []string{ObserverCore, driverTestObserver}, tc, nil)
	run.options.ConnzPageLimit = 2
	// The in-process server writes its log here as it runs, as envoy-node has a Job's server write it.
	serverLog := filepath.Join(t.TempDir(), "nats-0.log")
	run.options.Servers[0].LogFile = serverLog
	auth := driverTestCaptureAuth(run)
	end := run.run(ctx, t, "driver-observer")
	users, envoyUsers := auth.users, auth.envoyUsers
	if end.Status != StatusComplete || len(end.Failures) != 0 {
		t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
	}
	want := ObserverIdentity{User: HarnessObserverUser, Account: AccountENVOY, InboxPrefix: observerInboxPrefix, ConnectionName: HarnessObserverUser}
	if seen.identity != want || !strings.HasPrefix(seen.inbox, observerInboxPrefix+".") {
		t.Errorf("the identity is %+v and a reply inbox %s, want %+v under its own prefix", seen.identity, seen.inbox, want)
	}
	if seen.infoErr != nil || seen.apiSubject == "" {
		t.Errorf("the observer's $JS.API.INFO answered %v and its tap saw %q on %q, want an answer it also tapped", seen.infoErr, seen.apiSubject, seen.apiReply)
	}
	refusedPublish := slices.ContainsFunc(seen.refusals, func(e string) bool {
		return strings.Contains(e, "Permissions Violation for Publish") && strings.Contains(e, "notifications.load.observer")
	})
	refusedSubscribe := slices.ContainsFunc(seen.refusals, func(e string) bool {
		return strings.Contains(e, "Permissions Violation for Subscription") && strings.Contains(e, `"notifications.>"`)
	})
	if !refusedPublish || !refusedSubscribe || len(seen.refusals) != 2 {
		t.Errorf("the servers refused the observer %q, want its publish to notifications.load.observer and its subscription of notifications.> alone", seen.refusals)
	}
	if seen.connzErr != nil || len(seen.pages) < 2 {
		t.Fatalf("connz read %d pages (%v), want every page of more connections than one page holds", len(seen.pages), seen.connzErr)
	}
	total, listed, observerListed := 0, 0, false
	for i, raw := range seen.pages {
		var page struct {
			Total       int `json:"total"`
			Offset      int `json:"offset"`
			Limit       int `json:"limit"`
			Connections []struct {
				Name string `json:"name"`
				User string `json:"authorized_user"`
			} `json:"connections"`
		}
		if err := json.Unmarshal(raw, &page); err != nil || page.Limit != 2 || page.Offset != listed {
			t.Fatalf("connz page %d is %s (%v), want a page of 2 at offset %d", i, raw, err, listed)
		}
		total, listed = page.Total, listed+len(page.Connections)
		for _, c := range page.Connections {
			observerListed = observerListed || (c.Name == HarnessObserverUser && c.User == HarnessObserverUser)
		}
	}
	if total <= 2 || listed != total || !observerListed {
		t.Errorf("connz listed %d of %d connections, the observer's as its user %t; want every one, more than a page, the observer's among them", listed, total, observerListed)
	}
	var varz struct {
		Name string `json:"server_name"`
	}
	if err := json.Unmarshal(seen.varz, &varz); seen.varzErr != nil || err != nil || varz.Name != "nats-0" {
		t.Errorf("varz is %s (%v, %v), want nats-0's", seen.varz, seen.varzErr, err)
	}
	i := slices.IndexFunc(users, func(u AuthUserSpec) bool { return u.Name == HarnessObserverUser })
	if i < 0 || !strings.Contains(string(envoyUsers), HarnessObserverUser) {
		t.Fatalf("the authorization has no observer user: %s", envoyUsers)
	}
	for _, subject := range []string{"$JS.API.>", "$JS.ACK.>", "$JS.EVENT.ADVISORY.CONSUMER.>", "_INBOX.listener-0.>", "_INBOX.listener-1.>", observerInboxPrefix + ".>"} {
		if !slices.Contains(users[i].Permissions.Subscribe, subject) {
			t.Errorf("the observer user subscribes %v, without %s", users[i].Permissions.Subscribe, subject)
		}
	}
	observer, ok := driverTestProgram(t, end, ProgramObserver)
	if !ok || observer["measured"] != false || observer["account"] != AccountENVOY || observer["ended_at"] == nil ||
		!slices.Equal(observer["connection_names"].([]any), []any{HarnessObserverUser}) {
		t.Errorf("the program map's observer is %v (%t), want the closed observer connection, not measured", observer, ok)
	}
	// The server's log, read while it ran: before the observer's refused publish and again before
	// the end stop, which holds the earlier read and, after it, the server's line of the refusal.
	if err := errors.Join(seen.logsErr...); err != nil || len(seen.logsBefore) != 1 || len(seen.logsAfter) != 1 {
		t.Fatalf("the server log reads are %+v then %+v (%v), want one of nats-0 each", seen.logsBefore, seen.logsAfter, err)
	}
	before, after := seen.logsBefore[0], seen.logsAfter[0]
	refusal := `"ENVOY/user:harness-observer" - Publish Violation - Subject "notifications.load.observer"`
	if before.Server != "nats-0" || before.File != serverLog || len(before.Lines) == 0 || strings.Contains(string(before.Lines), refusal) {
		t.Errorf("the first read of nats-0's log is %s at %s (%d bytes), want the server's lines before the refusal", before.Server, before.File, len(before.Lines))
	}
	if !strings.HasPrefix(string(after.Lines), string(before.Lines)) || !strings.Contains(string(after.Lines[len(before.Lines):]), refusal) ||
		!strings.HasSuffix(string(after.Lines), "\n") || after.ReadAt.Before(before.ReadAt) {
		t.Errorf("the second read of nats-0's log is\n%s\nwant the first read's lines, then the line %q, in whole lines", after.Lines, refusal)
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

// driverTestPrometheus is a fake Prometheus that answers the rule evaluator's reads, ready at once,
// with no alert and no rule, and whose targets answer scrapes, each a target's scrape URL and its
// lastScrape.
func driverTestPrometheus(t *testing.T, scrapes map[string]time.Time) string {
	t.Helper()
	var targets []map[string]any
	for url, at := range scrapes {
		targets = append(targets, map[string]any{"scrapePool": "listener", "scrapeUrl": url, "health": "up", "lastError": "", "lastScrape": at})
	}
	targetsAnswer := workloadRaw(map[string]any{"status": "success", "data": map[string]any{"activeTargets": targets, "droppedTargets": []any{}}})
	answers := map[string][]byte{
		evaluatorReadyPath:   []byte("Prometheus Server is Ready.\n"),
		evaluatorAlertsPath:  []byte(`{"status":"success","data":{"alerts":[]}}`),
		evaluatorRulesPath:   []byte(`{"status":"success","data":{"groups":[]}}`),
		evaluatorTargetsPath: targetsAnswer,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path]
		if r.Method != http.MethodGet || !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

// The view reads a running generation's /metrics on demand, whole, and refuses a generation that is
// not running; it gives the run's probe, with the start of its generation, the rule evaluator's
// last scrape of each generation from Prometheus's targets, and the reader of the run's own results
// folder, which lists that folder's runs and reads a run's newest results.
func TestTheDriverViewReadsTheGenerationsTheProbeAndTheirScrapes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var metrics []byte
	var metricsErr, missingErr error
	var running []DriverGeneration
	var probeStarts []ProbeGeneration
	var scrapes []GenerationScrape
	var scrapesErr error
	var folderRuns []string
	var folderErr, newestErr error
	var newest FolderResults
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentFirstGenerationsReady, func(ctx context.Context, v *DriverView) error {
			running = v.Generations()
			metrics, metricsErr = v.Metrics(ctx, "listener-0")
			_, missingErr = v.Metrics(ctx, "listener-0b")
			if p := v.Probe(); p != nil {
				probeStarts = p.Generations()
			}
			return nil
		})
		oc.Driver.On(MomentBeforeEndStop, func(ctx context.Context, v *DriverView) error {
			scrapes, scrapesErr = v.LastScrapes(ctx)
			folder, err := v.ResultsFolder()
			if folderErr = err; err != nil {
				return nil
			}
			folderRuns, folderErr = folder.Runs(ctx)
			newest, newestErr = folder.NewestResults(ctx, "run-a")
			return nil
		})
		return nil
	}}
	run := driverTestRun(ctx, t, "driver-generations", []string{ObserverCore, driverTestObserver}, tc, nil)
	run.effective.Run.ResultsFolder = "driver-folder"
	newestAttempt := driverTestFolder(t, run.store)
	head := capturedBytes(t, "evaluator-head.metrics")
	run.rig.metrics = head
	probeStub := run.rig.listener(t)
	listener0 := run.effective.Run.Programs[0].Generations[0].Address
	probeAddress := strings.TrimPrefix(probeStub.URL, "http://")
	run.effective.Run.Programs[0].Generations = append(run.effective.Run.Programs[0].Generations,
		RunGeneration{InstanceID: "listener-0b", Address: "127.0.0.1:1", InboxPrefix: "_INBOX.listener-0b", NATSUser: "listener-listener-0b"})
	run.effective.Run.Programs = append(run.effective.Run.Programs, RunProgram{Program: programProbe,
		Generations: []RunGeneration{{InstanceID: "probe-a", Address: probeAddress, InboxPrefix: "_INBOX.probe-a", NATSUser: "probe-a"}}})
	run.effective.Builds = append(run.effective.Builds, BuildSpec{Program: programProbe, Commit: testHarnessCommit, BeforeCounters: true})
	scraped := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	run.options.PrometheusAddress = driverTestPrometheus(t, map[string]time.Time{
		"http://" + listener0 + metricsPath:    scraped,
		"http://" + probeAddress + metricsPath: scraped.Add(time.Second),
	})
	end := run.run(ctx, t, "driver-generations")
	if end.Status != StatusComplete || len(end.Failures) != 0 {
		t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
	}
	ids := []string{}
	for _, g := range running {
		ids = append(ids, g.InstanceID)
		if g.StartedAt.IsZero() || g.Address == "" || g.InboxPrefix == "" {
			t.Errorf("the running generation %+v lacks its start, address or inbox prefix", g)
		}
	}
	if !slices.Equal(ids, []string{"listener-0", "listener-1", "probe-a"}) {
		t.Errorf("the running generations are %v, want both listeners and the probe", ids)
	}
	if metricsErr != nil || string(metrics) != string(head) {
		t.Errorf("listener-0's /metrics read %d bytes (%v), want the %d it serves", len(metrics), metricsErr, len(head))
	}
	if missingErr == nil || !strings.Contains(missingErr.Error(), "listener-0b is no running generation") {
		t.Errorf("a read of the /metrics of listener-0b, which never started, answered %v", missingErr)
	}
	if len(probeStarts) != 1 || probeStarts[0].InstanceID != "probe-a" || probeStarts[0].StartedAt.IsZero() || probeStarts[0].EndedAt != nil {
		t.Errorf("the probe's generations are %+v, want probe-a running with its start", probeStarts)
	}
	byInstance := map[string]time.Time{}
	for _, s := range scrapes {
		byInstance[s.InstanceID] = s.LastScrape
	}
	if scrapesErr != nil || len(scrapes) != 2 || !byInstance["listener-0"].Equal(scraped) || !byInstance["probe-a"].Equal(scraped.Add(time.Second)) {
		t.Errorf("the last scrapes are %+v (%v), want listener-0's at %v and probe-a's a second later", scrapes, scrapesErr, scraped)
	}
	if folderErr != nil || !slices.Equal(folderRuns, []string{"run-a", "run-b"}) {
		t.Errorf("the run's results folder lists %v (%v), want run-a and run-b alone", folderRuns, folderErr)
	}
	requireNewestResults(t, newest, newestErr, newestAttempt)
	requireStoredRecordSchema(t, run.store, resultsObject)
}

// The driver-held parts of the reader cases are given only in a run whose check's manifest names a
// reader case: a run of h-v-recipients gets them, and they act on the run there: the profile has
// run once the producers stopped, a listener's next generation is the run file's, a registration
// and a role claim reach the listener generation they name, a role delivery through a listener
// stores a marked message that the role's holder reads from that listener's own connection, and
// the recreation of a machine's binding durable makes it again with its configuration. A role
// nobody holds and a machine with no binding durable are refused. A run of h-v-job, whose manifest
// names none, gets none (TestDriverHooksRunOnceAtEachMomentInTheRunsOrder).
func TestTheReaderCasesDriverIsGivenOnlyForAReaderCaseCheck(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var cases *ReaderCaseDriver
	var profileErr, registerErr, claimErr, deliverErr, unheldErr, durableErr, recreateErr, noDurableErr error
	var next, none string
	var deliveredAt time.Time
	var before, after *nats.ConsumerInfo
	durable := bus.ListenerDurable("machine-0")
	var run *workloadTestRun
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentProducersStopped, func(ctx context.Context, v *DriverView) error {
			if cases = v.ReaderCases(); cases == nil {
				return nil
			}
			profileErr = cases.Profile(ctx)
			next = cases.NextInstance(ReplicaProcess{MachineID: "machine-0", InstanceID: "listener-0"})
			none = cases.NextInstance(ReplicaProcess{MachineID: "machine-1", InstanceID: "listener-1"})
			registerErr = cases.Register(ctx, "listener-0", "reader-case-session", true, []string{"notifications.load.reader"})
			claimErr = cases.ClaimRole(ctx, "listener-0", "reader-case-session", "reader-case-role")
			// The schedule's role, which its session 0 holds through listener-0.
			deliverErr = cases.DeliverRole(ctx, "listener-0", scheduleRoleID(0))
			deliveredAt = time.Now().UTC()
			unheldErr = cases.DeliverRole(ctx, "listener-0", "nobody-holds-this-role")
			// The binding durable machine-0's listener would make, which the stub listeners do not.
			if before, durableErr = run.rig.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: durable, FilterSubject: "notifications.load.binding.>",
				AckPolicy: nats.AckExplicitPolicy, MaxAckPending: 7}); durableErr != nil {
				return nil
			}
			recreateErr = cases.RecreateDurable(ctx, "machine-0")
			after, durableErr = run.rig.js.ConsumerInfo(bus.Stream, durable)
			noDurableErr = cases.RecreateDurable(ctx, "machine-1")
			return nil
		})
		return nil
	}}
	run = driverTestRun(ctx, t, "driver-reader-cases", []string{ObserverCore, driverTestObserver}, tc, nil)
	run.effective.Run.Checks = []string{"h-v-recipients"}
	run.effective.Run.Programs[0].Generations = append(run.effective.Run.Programs[0].Generations,
		RunGeneration{InstanceID: "listener-0b", Address: "127.0.0.1:1", InboxPrefix: "_INBOX.listener-0b", NATSUser: "listener-listener-0b"})
	run.rig.replyInboxes = map[string]string{}
	for _, program := range run.effective.Run.Programs {
		generation := program.Generations[0]
		run.rig.replyInboxes[generation.Address] = generation.InboxPrefix
	}
	end := run.run(ctx, t, "driver-reader-cases")
	if end.Status != StatusComplete || len(end.Failures) != 0 {
		t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
	}
	if cases == nil || cases.Replicas == nil {
		t.Fatalf("a run of h-v-recipients got the reader cases' parts %+v, want each", cases)
	}
	if profileErr != nil || next != "listener-0b" || none != "" {
		t.Errorf("the profile answered %v and the next generations are %q and %q, want nil, listener-0b and none", profileErr, next, none)
	}
	run.rig.mu.Lock()
	registration, registered := run.rig.registrations["reader-case-session"]
	holder := run.rig.roles["reader-case-role"]
	roleHolder := run.rig.roles[scheduleRoleID(0)]
	run.rig.mu.Unlock()
	if registerErr != nil || !registered || !registration.SelfSubscribed || !slices.Equal(registration.Topics, []string{"notifications.load.reader"}) {
		t.Errorf("the registration answered %v and the listener took %+v (%t), want the case's session with its topic", registerErr, registration, registered)
	}
	if claimErr != nil || holder != "reader-case-session" {
		t.Errorf("the role claim answered %v and the listener holds the role for %q, want the case's session", claimErr, holder)
	}
	// The role delivery: the stream holds its marked message on the holder's own subject, and the
	// holder read it, which DeliverRole waited for.
	if deliverErr != nil {
		t.Errorf("the role delivery answered %v, want its holder to read it", deliverErr)
	}
	marked := 0
	for seq, subject := range setupTestStream(t, run) {
		message, err := run.rig.js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(message.Data), "deliver_role "+scheduleRoleID(0)) {
			marked++
			if subject != "notifications.agent."+roleHolder || message.Time.After(deliveredAt) {
				t.Errorf("the role delivery's message is on %s, stored at %v, want the holder %s's subject before DeliverRole returned at %v", subject, message.Time, roleHolder, deliveredAt)
			}
		}
	}
	if marked != 1 {
		t.Errorf("the stream holds %d marked role deliveries, want 1", marked)
	}
	if unheldErr == nil || !strings.Contains(unheldErr.Error(), "no session of the run holds role nobody-holds-this-role") {
		t.Errorf("a delivery to a role nobody holds answered %v", unheldErr)
	}
	// The recreation: the same durable, with its configuration, made again.
	if durableErr != nil || recreateErr != nil {
		t.Fatalf("the binding durable's recreation answered %v (%v)", recreateErr, durableErr)
	}
	if !after.Created.After(before.Created) || after.Config.Durable != durable || after.Config.FilterSubject != before.Config.FilterSubject ||
		after.Config.AckPolicy != before.Config.AckPolicy || after.Config.MaxAckPending != 7 {
		t.Errorf("the binding durable was %+v created at %v and is %+v created at %v, want it made again with its configuration",
			before.Config, before.Created, after.Config, after.Created)
	}
	if noDurableErr == nil || !strings.Contains(noDurableErr.Error(), bus.ListenerDurable("machine-1")) {
		t.Errorf("the recreation of a durable the stream does not hold answered %v", noDurableErr)
	}
}

// A hook that fails ends the run there, with a workload failure and its driver_hooks entry naming
// the observer and the moment, and no later moment runs; a hook registered outside Prepare is
// refused, and fails the run at its next moment; a hook at no moment of the driver fails the
// observer's Prepare, before any build.
func TestADriverHookThatFailsOrIsRefusedEndsTheRunNamingIt(t *testing.T) {
	t.Parallel()
	t.Run("a failing hook", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		later := false
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			oc.Driver.On(MomentFirstGenerationsReady, func(context.Context, *DriverView) error { return errors.New("the taps did not start") })
			oc.Driver.On(MomentPhaseStart, func(context.Context, *DriverView) error {
				later = true
				return nil
			})
			return nil
		}}
		run := driverTestRun(ctx, t, "driver-hook-fails", []string{ObserverCore, driverTestObserver}, tc, nil)
		end := run.run(ctx, t, "driver-hook-fails")
		named := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool {
			return f.Kind == "workload" && strings.Contains(f.Detail, "observer test_driver: driver hook at first_generations_ready: the taps did not start")
		})
		if end.Status != StatusIncomplete || end.LoadOffered || !named || later {
			t.Fatalf("status %s, load offered %t, failures %s, a later hook ran %t; want incomplete with no load, naming the observer and the moment",
				end.Status, end.LoadOffered, workloadRaw(end.Failures), later)
		}
		hooks := driverTestHookLines(t, driverTestLines(t, run.store, end))
		if len(hooks) != 1 || hooks[0].value.Moment != MomentFirstGenerationsReady || hooks[0].value.Hooks[0].Error == nil ||
			*hooks[0].value.Hooks[0].Error != "the taps did not start" {
			t.Errorf("the driver_hooks lines are %+v, want first_generations_ready's with the hook's error", hooks)
		}
		requireStoredRecordSchema(t, run.store, resultsObject)
	})
	t.Run("a hook registered outside Prepare", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		ran := false
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			d := oc.Driver
			d.On(MomentServersServe, func(context.Context, *DriverView) error {
				d.On(MomentPhaseStart, func(context.Context, *DriverView) error {
					ran = true
					return nil
				})
				return nil
			})
			return nil
		}}
		run := driverTestRun(ctx, t, "driver-hook-late", []string{ObserverCore, driverTestObserver}, tc, nil)
		end := run.run(ctx, t, "driver-hook-late")
		refused := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool {
			return f.Kind == "workload" && strings.Contains(f.Detail, "a driver hook at phase_start was registered outside an observer's Prepare, and is refused")
		})
		if end.Status != StatusIncomplete || end.LoadOffered || !refused || ran {
			t.Fatalf("status %s, load offered %t, failures %s, the late hook ran %t; want incomplete with no load, naming the refusal",
				end.Status, end.LoadOffered, workloadRaw(end.Failures), ran)
		}
	})
	t.Run("a hook at no moment", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			oc.Driver.On("after_the_end", func(context.Context, *DriverView) error { return nil })
			oc.Driver.On(MomentPhaseStart, nil)
			return nil
		}}
		run := driverTestRun(ctx, t, "driver-hook-nowhere", []string{ObserverCore, driverTestObserver}, tc, nil)
		rec := testRecorder(run.store, "driver-hook-nowhere", "pod-1", time.Now().UTC(), ExecutorLoad)
		rec.Run = *run.meta
		attempt := &runAttempt{eff: run.effective, rec: rec, workDir: t.TempDir(), controlsDir: t.TempDir(), bound: 3 * time.Second,
			fetch: run.options.Fetch, build: run.options.Build, workload: buildLoadWorkload}
		end, err := attempt.run(WithWorkloadRuntimeOptions(ctx, run.options))
		if err != nil {
			t.Fatal(err)
		}
		var details []string
		for _, f := range end.Failures {
			if f.Kind == "observer" {
				details = append(details, f.Detail)
			}
		}
		detail := strings.Join(details, "; ")
		if end.Status != StatusFailed || len(end.Builds) != 0 || !strings.Contains(detail, `observer test_driver: the driver hook at "after_the_end" is refused: it is no moment of the driver`) ||
			!strings.Contains(detail, "the driver hook at phase_start is refused: it has no function") {
			t.Fatalf("status %s, builds %d, failures %s; want failed before any build, naming both refusals", end.Status, len(end.Builds), workloadRaw(end.Failures))
		}
	})
}

// A hook registered outside Prepare that no moment reported fails the run at its end, a run whose
// work its deadline reserve cut short among them: the cut short forgives the deadline's own error,
// never the refusal, which the workload's error and the record's workload failure both name.
func TestACutShortRunStillNamesAHookRegisteredOutsidePrepare(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	rec := startedRecorder(t, store, "driver-late-cut-short", "pod-1", time.Now().UTC(), ExecutorLoad)
	rec.DeadlineAt = time.Now().Add(DeadlineReserve - time.Second)
	eff := &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore, driverTestObserver}}
	oc := &ObserverContext{Run: eff, Recorder: rec, WorkDir: t.TempDir(), Driver: newLoadDriver(eff)}
	// No observer's Prepare runs, so the driver refuses the hook, and the run reaches no moment.
	oc.Driver.On(MomentPhaseStart, func(context.Context, *DriverView) error { return nil })
	work, err := buildLoadWorkload(context.Background(), oc)
	if err != nil {
		t.Fatal(err)
	}
	ran := &driverTestRanWorkload{LoadWorkload: work}
	end, err := runLoadExecutor(context.Background(), ExecutorInput{Recorder: rec, Workload: ran, Bound: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	const refusal = "a driver hook at phase_start was registered outside an observer's Prepare, and is refused"
	if ran.err == nil || !strings.Contains(ran.err.Error(), refusal) {
		t.Errorf("the cut short workload ended with %v, want the refusal %q", ran.err, refusal)
	}
	named := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return f.Kind == "workload" && strings.Contains(f.Detail, refusal) })
	if end.Status != StatusCutShort || end.LoadOffered || !named {
		t.Fatalf("status %s, load offered %t, failures %s; want cut_short with no load and a workload failure naming the refusal",
			end.Status, end.LoadOffered, workloadRaw(end.Failures))
	}
	requireStoredRecordSchema(t, store, resultsObject)
}

// driverTestRanWorkload runs its workload and keeps the error the run returned.
type driverTestRanWorkload struct {
	LoadWorkload
	err error
}

func (w *driverTestRanWorkload) Run(ctx context.Context, rec *AttemptRecorder) (LoadOutcome, error) {
	out, err := w.LoadWorkload.Run(ctx, rec)
	w.err = err
	return out, err
}

// A second finalizer that sets the record's comparison fails the finalization, naming both, and the
// record keeps the first finalizer's; a comparison that is no object with a schema version of 1 or
// more fails it, naming its finalizer and, where it does not parse as one, why, and the record keeps
// none. One finalizer's comparison landing in a load run's results.json is
// TestDriverHooksRunOnceAtEachMomentInTheRunsOrder's.
func TestASecondOrAnInvalidComparisonFailsTheFinalization(t *testing.T) {
	t.Parallel()
	comparison := func(value any) func(context.Context, *FinalizationInput) (FinalizerResult, error) {
		return func(context.Context, *FinalizationInput) (FinalizerResult, error) {
			return FinalizerResult{Verdict: VerdictPass, Comparison: workloadRaw(value)}, nil
		}
	}
	const invalid = "finalizer a.compare (a) set a comparison that is no JSON object whose schema is a whole number of 1 or more"
	for _, row := range []struct {
		name       string
		finalizers []Finalizer
		schema     any
		failure    string
	}{
		{"two", []Finalizer{{Name: "a.compare", Observer: "a", Run: comparison(map[string]any{"schema": 1})}, {Name: "b.compare", Observer: "b", Run: comparison(map[string]any{"schema": 2})}},
			float64(1), "finalizers a.compare (a) and b.compare (b) both set the comparison; at most one finalizer of a run sets it"},
		{"no whole schema version", []Finalizer{{Name: "a.compare", Observer: "a", Run: comparison(map[string]any{"schema": 0.5})}},
			nil, invalid + " (json: cannot unmarshal number 0.5"},
		{"no object", []Finalizer{{Name: "a.compare", Observer: "a", Run: comparison([]int{1})}}, nil, invalid},
		{"no schema", []Finalizer{{Name: "a.compare", Observer: "a", Run: comparison(map[string]any{})}}, nil, invalid},
		{"schema 0", []Finalizer{{Name: "a.compare", Observer: "a", Run: comparison(map[string]any{"schema": 0})}}, nil, invalid},
		{"null", []Finalizer{{Name: "a.compare", Observer: "a", Run: comparison(nil)}}, nil, invalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := newMemoryStore()
			rec := startedRecorder(t, store, "comparison-"+strings.ReplaceAll(row.name, " ", "-"), "pod-1", time.Now().UTC(), ExecutorLoad)
			rec.Finalizers = row.finalizers
			end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{Bound: 5 * time.Second, LoadOffered: true})
			if err != nil {
				t.Fatal(err)
			}
			failed := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return f.Kind == "finalizer" && strings.Contains(f.Detail, row.failure) })
			if end.Status != StatusIncomplete || !failed {
				t.Fatalf("status %s, failures %s, want incomplete with %q", end.Status, workloadRaw(end.Failures), row.failure)
			}
			// A comparison that parses names no error: the detail ends at the rule it breaks.
			if slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return strings.Contains(f.Detail, "<nil>") }) {
				t.Errorf("failures %s name a nil error", workloadRaw(end.Failures))
			}
			stored := storedEnd(t, store, resultsObject)
			if got := stored.Comparison["schema"]; got != row.schema || (row.schema == nil && stored.Comparison != nil) {
				t.Errorf("results.json holds the comparison %v, want schema %v", stored.Comparison, row.schema)
			}
		})
	}
}

// A finalizer sees the cut the record holds: in an external test's run, the command's end, and in a
// finalization given no cut, its own start.
func TestAFinalizerSeesTheCutTheRecordHolds(t *testing.T) {
	t.Parallel()
	// finalizer notes in seen the cut it was given.
	finalizer := func(seen *time.Time) []Finalizer {
		return []Finalizer{{Name: "cut", Observer: ObserverCore, Run: func(_ context.Context, in *FinalizationInput) (FinalizerResult, error) {
			*seen = in.WorkloadCutAt
			return FinalizerResult{Verdict: VerdictPass}, nil
		}}}
	}
	t.Run("an external test", func(t *testing.T) {
		t.Parallel()
		var seen time.Time
		rec := startedRecorder(t, newMemoryStore(), "cut-external", "pod-1", time.Now().UTC(), ExecutorExternalTest)
		rec.Finalizers = finalizer(&seen)
		executor, ok := LookupExecutor(ExecutorExternalTest)
		if !ok {
			t.Fatal("external_test is not a registered executor")
		}
		runDir := t.TempDir()
		end, err := executor(context.Background(), ExecutorInput{Recorder: rec, ExternalTest: ExternalTestConfig{
			Spec: ExternalTestSpec{SourceCommit: testHarnessCommit, Argv: []string{"/bin/sh", "-c", `mkdir -p "$(dirname "$OUT")" && : > "$OUT"`},
				Env: map[string]string{"OUT": "$RUN/out/result.txt"}, MaxDurationS: 60, ExpectedArtifacts: []string{"out/result.txt"}, Mode: "normal"},
			Dir: runDir, RunDir: runDir, BaseEnv: []string{"PATH=" + os.Getenv("PATH")}, Bound: 20 * time.Second,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if end.Status != StatusComplete || seen.IsZero() || !seen.Equal(*end.Finalization.WorkloadCutAt) {
			t.Errorf("status %s, failures %s: the finalizer saw the cut %v, want the record's %v", end.Status, workloadRaw(end.Failures), seen, *end.Finalization.WorkloadCutAt)
		}
	})
	t.Run("a finalization given no cut", func(t *testing.T) {
		t.Parallel()
		var seen time.Time
		rec := startedRecorder(t, newMemoryStore(), "cut-none", "pod-1", time.Now().UTC(), ExecutorLoad)
		rec.Finalizers = finalizer(&seen)
		end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{Bound: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if end.Status != StatusComplete || seen.IsZero() || !seen.Equal(*end.Finalization.WorkloadCutAt) {
			t.Errorf("status %s, failures %s: the finalizer saw the cut %v, want the record's %v", end.Status, workloadRaw(end.Failures), seen, *end.Finalization.WorkloadCutAt)
		}
	})
}

// A generation's inbox prefix inside the observer connection's own is refused by the run check and
// by the observer user, and the observer user's grant publishes JetStream API reads alone.
func TestTheObserverUsersInboxIsItsOwnAndItsGrantReadsAlone(t *testing.T) {
	t.Parallel()
	if _, err := NewObserverUser("secret", []string{"_INBOX.listener-0", observerInboxPrefix + ".listener-1"}); err == nil ||
		!strings.Contains(err.Error(), "lies inside the observer's own") {
		t.Errorf("an observer user over a generation prefix inside its own answered %v", err)
	}
	if _, err := NewObserverUser("secret", []string{"_INBOX.*"}); err == nil {
		t.Error("an observer user over a wildcard generation prefix was made")
	}
	user, err := NewObserverUser("secret", []string{"_INBOX.listener-0", "_INBOX.listener-0"})
	if err != nil {
		t.Fatal(err)
	}
	reads := []string{"INFO", "STREAM.INFO.", "STREAM.NAMES", "STREAM.LIST", "STREAM.MSG.GET.", "DIRECT.GET.", "CONSUMER.INFO.", "CONSUMER.NAMES.", "CONSUMER.LIST."}
	for _, subject := range user.Permissions.Publish {
		call, ok := strings.CutPrefix(subject, authJSAPI)
		if !ok || !slices.ContainsFunc(reads, func(read string) bool { return strings.HasPrefix(call, read) }) {
			t.Errorf("the observer user publishes %s, which is no JetStream API read", subject)
		}
	}
	if n := strings.Count(strings.Join(user.Permissions.Subscribe, " "), "_INBOX.listener-0.>"); n != 1 || user.Measured || user.Program != ProgramObserver {
		t.Errorf("the observer user is %+v, want each generation's inbox once, not measured, of program %s", user, ProgramObserver)
	}
	if err := (AuthClusterSpec{Users: []AuthUserSpec{user}}).validate(); err != nil {
		t.Errorf("the authorization refuses the observer user: %v", err)
	}
	rf := runTestFile(t, runTestLoadRun)
	rf.Programs[0].Generations[0].InboxPrefix = observerInboxPrefix + ".listener"
	if _, err := ValidateRunFile(rf, nil); err == nil || !strings.Contains(err.Error(), "lies inside the harness observer's own") {
		t.Errorf("a run file whose generation takes the observer's inbox prefix answered %v", err)
	}
}

// bucketRoot is the store of every object of s's, from the root, as GCSAttemptStore's is its
// bucket's: a run on the in-process rig reads its results folder through it (DriverView.ResultsFolder).
func (s memoryStore) bucketRoot() ObjectReader {
	return memoryStore{memoryObjects: s.memoryObjects}
}

// driverTestAttempt writes, under results folder folder of store's bucket, one attempt of run by
// pod, started at startedAt: its started.json, its API proof where proof is not nil, and its end,
// results.json, or failed.json where failed. It answers the attempt's store.
func driverTestAttempt(t *testing.T, store memoryStore, folder, run, pod string, startedAt time.Time, proof []byte, failed bool) memoryStore {
	t.Helper()
	attempt := store.at(AttemptPrefix(folder, run, pod))
	rec := startedRecorder(t, attempt, run, pod, startedAt, ExecutorLoad)
	if proof != nil {
		if _, err := attempt.InsertOnce(context.Background(), apiProofObject, octetStream, proof); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{Bound: 5 * time.Second, Failed: failed}); err != nil {
		t.Fatal(err)
	}
	return attempt
}

// driverTestFolder writes the results folders the results-folder tests read: in driver-folder, run
// run-a's attempts by pod-1 and then by pod-2, each with its API proof, and run run-b's one attempt,
// which failed; in other-folder, run run-c. It answers pod-2's attempt store.
func driverTestFolder(t *testing.T, store memoryStore) memoryStore {
	t.Helper()
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	driverTestAttempt(t, store, "driver-folder", "run-a", "pod-1", at, []byte("the first attempt's proof"), false)
	newest := driverTestAttempt(t, store, "driver-folder", "run-a", "pod-2", at.Add(time.Minute), []byte("the second attempt's proof"), false)
	driverTestAttempt(t, store, "driver-folder", "run-b", "pod-1", at, nil, true)
	driverTestAttempt(t, store, "other-folder", "run-c", "pod-1", at, []byte("another folder's proof"), false)
	return newest
}

// requireNewestResults checks that read is run-a's newest attempt, by pod-2, as newest stores it:
// its results.json and its API proof, each with the generation the bucket lists, its size and its
// SHA-256.
func requireNewestResults(t *testing.T, read FolderResults, err error, newest memoryStore) {
	t.Helper()
	if err != nil {
		t.Fatalf("run-a's newest results: %v", err)
	}
	infos, err := newest.ListObjects(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	generations := map[string]string{}
	for _, info := range infos {
		generations[info.Object] = info.Generation
	}
	prefix := AttemptPrefix("driver-folder", "run-a", "pod-2")
	for _, row := range []struct {
		object *FolderObject
		name   string
	}{{&read.Results, resultsObject}, {read.APIProof, apiProofObject}} {
		want, err := newest.ReadObject(context.Background(), row.name, "")
		if err != nil {
			t.Fatal(err)
		}
		if row.object == nil || row.object.Object != prefix+row.name || row.object.Generation != generations[row.name] ||
			row.object.Bytes != uint64(len(want)) || row.object.SHA256 != sha256Hex(want) || string(row.object.Data) != string(want) {
			t.Errorf("run-a's %s reads %+v, want %s%s at generation %s, %d bytes, SHA-256 %s", row.name, row.object, prefix, row.name, generations[row.name], len(want), sha256Hex(want))
		}
	}
	if read.Run != "run-a" || read.PodUID != "pod-2" || read.State != StatusComplete || string(read.APIProof.Data) != "the second attempt's proof" {
		t.Errorf("run-a's newest results are run %s, pod %s, state %s, proof %q; want the second attempt's, complete", read.Run, read.PodUID, read.State, read.APIProof.Data)
	}
}

// The results folder lists its own runs alone, reads a run's newest attempt, the one
// ReadAttemptState finds, with its results.json and API proof at the generations the bucket lists,
// and refuses a newest attempt with no results.json and a run of another folder with
// ErrNoResults, and any name outside its folder and a folder that is not one plain folder name with
// another error; a list that fails is the store's error, never ErrNoResults.
func TestTheResultsFolderReadsItsOwnRunsNewestResultsAndNothingElse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newMemoryStore()
	newest := driverTestFolder(t, store)
	folder, err := NewResultsFolder(store, "driver-folder")
	if err != nil {
		t.Fatal(err)
	}
	if folder.Prefix() != "results/driver-folder/envoy-harness/" {
		t.Errorf("the folder's prefix is %s", folder.Prefix())
	}
	runs, err := folder.Runs(ctx)
	if err != nil || !slices.Equal(runs, []string{"run-a", "run-b"}) {
		t.Errorf("the folder's runs are %v (%v), want run-a and run-b alone", runs, err)
	}
	read, err := folder.NewestResults(ctx, "run-a")
	requireNewestResults(t, read, err, newest)
	for _, run := range []string{"run-b", "run-c"} {
		if _, err := folder.NewestResults(ctx, run); !errors.Is(err, ErrNoResults) {
			t.Errorf("the newest results of %s, whose newest attempt failed or which has no attempt in the folder, answered %v, want an error that is ErrNoResults", run, err)
		}
	}
	if _, err := folder.NewestResults(ctx, "../other-folder/envoy-harness/run-c"); err == nil || errors.Is(err, ErrNoResults) || !strings.Contains(err.Error(), "is no run id") {
		t.Errorf("the newest results of a name that is no run id answered %v, want a refusal that is not ErrNoResults", err)
	}
	unread, err := NewResultsFolder(driverTestUnlisted{store}, "driver-folder")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unread.NewestResults(ctx, "run-a"); !errors.Is(err, errDriverTestUnlisted) || errors.Is(err, ErrNoResults) {
		t.Errorf("the newest results of a folder whose store does not list answered %v, want the store's error, which is not ErrNoResults", err)
	}
	other := AttemptPrefix("other-folder", "run-c", "pod-1") + resultsObject
	if _, err := folder.reader.ReadObject(ctx, other, ""); err == nil || !strings.Contains(err.Error(), "lies outside results/driver-folder/envoy-harness/") {
		t.Errorf("a read of %s answered %v, want a refusal", other, err)
	}
	escape := folder.Prefix() + "run-a/../../../other-folder/envoy-harness/run-c/pod-1/" + resultsObject
	if _, err := folder.reader.ReadObject(ctx, escape, ""); err == nil || !strings.Contains(err.Error(), "lies outside") {
		t.Errorf("a read of %s answered %v, want a refusal", escape, err)
	}
	if infos, err := folder.reader.ListObjects(ctx, "results/"); err == nil || len(infos) != 0 {
		t.Errorf("a list of results/ answered %d objects (%v), want a refusal", len(infos), err)
	}
	for _, name := range []string{"", "a/b", ".."} {
		if _, err := NewResultsFolder(store, name); err == nil {
			t.Errorf("a results folder %q was made", name)
		}
	}
}

// errDriverTestUnlisted is driverTestUnlisted's error for every list.
var errDriverTestUnlisted = errors.New("the store does not list")

// driverTestUnlisted is a store whose every list fails, and whose reads are its reader's.
type driverTestUnlisted struct{ ObjectReader }

func (driverTestUnlisted) ListObjects(context.Context, string) ([]ObjectInfo, error) {
	return nil, errDriverTestUnlisted
}

// A server's log reads as the server wrote it up to the read, in whole lines: a line it is still
// writing is left out until its newline, and every read holds the one before it. A server whose log
// the run cannot read, and a log that is not there, are errors.
func TestAServerLogReadsWholeLinesAsTheServerWritesThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	log := filepath.Join(dir, "nats-0.log")
	if err := os.WriteFile(log, []byte("[1] ready\n[1] client connected\n[1] Publish Vio"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := &DriverView{w: &loadWorkload{opts: WorkloadRuntimeOptions{Servers: []WorkloadServer{{Name: "nats-0", LogFile: log}}}}}
	first, err := v.ServerLogs(ctx)
	if err != nil || len(first) != 1 || first[0].Server != "nats-0" || first[0].File != log || string(first[0].Lines) != "[1] ready\n[1] client connected\n" {
		t.Fatalf("the first read is %+v (%v), want the two whole lines alone", first, err)
	}
	file, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("lation - User \"x\"\n[1] closed"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := v.ServerLogs(ctx)
	if err != nil || len(second) != 1 || string(second[0].Lines) != "[1] ready\n[1] client connected\n[1] Publish Violation - User \"x\"\n" || second[0].ReadAt.Before(first[0].ReadAt) {
		t.Fatalf("the second read is %q (%v), want the first read's lines and the line finished since", second[0].Lines, err)
	}
	for _, server := range []WorkloadServer{{Name: "nats-1"}, {Name: "nats-2", LogFile: filepath.Join(dir, "none.log")}} {
		v := &DriverView{w: &loadWorkload{opts: WorkloadRuntimeOptions{Servers: []WorkloadServer{server}}}}
		if _, err := v.ServerLogs(ctx); err == nil || !strings.Contains(err.Error(), server.Name) {
			t.Errorf("a read of %s's log answered %v, want an error naming it", server.Name, err)
		}
	}
}

// A consumer read's duration is its read alone: an observer's DriverView.Record that holds recordMu
// from before the read's start until well after its end adds nothing to the read's duration_ms, and
// the read's counts and its gap from the read before are the read's own.
func TestAConsumerReadsDurationLeavesOutAWaitForTheRecord(t *testing.T) {
	t.Parallel()
	server := &sampledConsumerServer{script: map[string][]sampledReply{
		"STREAM.INFO":            {{}},
		"CONSUMER.LIST offset 0": {{names: []string{"load-a"}, total: 1}},
	}}
	w, store := consumerSampler(t, server)
	defer w.conn.Close()
	// A wall clock time alone, so that the gap is the wall clock's, as the record's start is.
	previous := time.Now().Add(-time.Minute).Round(0)
	const hold = 2 * time.Second
	w.recordMu.Lock()
	held := time.Now()
	sampled := make(chan error, 1)
	go func() {
		_, err := w.sampleConsumers(context.Background(), previous)
		sampled <- err
	}()
	// The read has ended once the server took both its requests and the read gave back authReloadMu.
	readEnded := func() bool {
		server.mu.Lock()
		made := len(server.made)
		server.mu.Unlock()
		if made < 2 || !w.authReloadMu.TryLock() {
			return false
		}
		w.authReloadMu.Unlock()
		return true
	}
	for !readEnded() && time.Since(held) < hold {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(hold - time.Since(held))
	released := time.Now()
	w.recordMu.Unlock()
	if err := testwait.Receive(t, "the consumer read to return", sampled); err != nil {
		t.Fatalf("the consumer read answered %v, want success", err)
	}
	record := sampledRecords(t, store, 1)[0]
	duration := time.Duration(*record.DurationMS * float64(time.Millisecond))
	if record.StartedAt.Before(held) || !record.StartedAt.Add(duration).Before(released) {
		t.Errorf("the read started at %v and took %v while recordMu was held from %v to %v: want a start within the hold and a duration that ends before its release",
			record.StartedAt, duration, held, released)
	}
	reads := w.consumerReads
	if reads.Reads != 1 || reads.Missed != 0 || reads.MaxGapS == nil || *reads.MaxGapS != record.StartedAt.Sub(previous).Seconds() ||
		reads.FirstAt == nil || !reads.FirstAt.Equal(record.At) || reads.LastAt == nil || !reads.LastAt.Equal(record.At) {
		t.Errorf("consumer_reads = %s, want one read, none missed, first and last at %v, and the gap %v from the read before", workloadRaw(reads), record.At, record.StartedAt.Sub(previous))
	}
}

// A run with an observer writes each consumers line byte for byte as a run of core alone does, the
// text of a refusal with characters JSON escapes among it, and keeps that line's value as its last
// consumer read (DriverView.Record and Settle).
func TestAnObservedRunWritesTheConsumersLineAsARunOfCoreAloneDoes(t *testing.T) {
	t.Parallel()
	refusal := &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream <system> & its peers are unavailable"}
	// sample is the event part of one consumer read in a bubble of its own, whose clock starts where
	// every bubble's does, and the run's last consumer read after it.
	sample := func(observed bool) (part []byte, last json.RawMessage) {
		synctest.Test(t, func(t *testing.T) {
			server := &sampledConsumerServer{script: map[string][]sampledReply{
				"STREAM.INFO":            {{}},
				"CONSUMER.LIST offset 0": {{names: []string{"incomplete"}, total: 1, refusal: refusal}},
			}}
			w, store := consumerSampler(t, server)
			defer w.conn.Close()
			if observed {
				w.oc.Driver = newLoadDriver(&EffectiveRun{Observers: []string{ObserverCore, driverTestObserver}})
			}
			if _, err := w.sampleConsumers(t.Context(), time.Time{}); !errors.Is(err, refusal) {
				t.Fatalf("the consumer read answered %v, want the server's refusal", err)
			}
			data, err := store.ReadObject(context.Background(), "events-0.jsonl", "")
			if err != nil {
				t.Fatal(err)
			}
			part, last = data, w.lastConsumers
		})
		return part, last
	}
	alone, none := sample(false)
	observed, last := sample(true)
	if none != nil || !bytes.Contains(alone, []byte(`JetStream \u003csystem\u003e \u0026 its peers`)) {
		t.Fatalf("a run of core alone kept the last consumer read %s and wrote\n%s\nwant none kept and the refusal's text escaped", none, alone)
	}
	if !bytes.Equal(observed, alone) {
		t.Errorf("a run with an observer wrote\n%s\nwant the line of a run of core alone\n%s", observed, alone)
	}
	var line struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(observed, &line); err != nil || !bytes.Equal(line.Value, last) {
		t.Errorf("the run's last consumer read is %s and its line's value %s (%v), want the same bytes", last, line.Value, err)
	}
}

// driverTestSchedule is a schedule of newWorkloadTestRun's sessions 0, 1 and 2, with role 0 bound
// to session 0, and the operations of more.
func driverTestSchedule(more Schedule) func(ResolvedProfile, int64, time.Duration) (Schedule, error) {
	return func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		s := more
		s.Seed, s.Duration = seed, time.Second
		for id := range 3 {
			s.Sessions = append(s.Sessions, ProfileSession{ID: id, Topics: 1, AnswerPolicy: "done", RegistrationInterval: time.Hour})
		}
		s.Roles = []ProfileRole{{ID: 0, Session: 0}}
		return s, nil
	}
}

// driverTestComplete fails t unless end is complete with no failure.
func driverTestComplete(t *testing.T, end EndRecord) {
	t.Helper()
	if end.Status != StatusComplete || len(end.Failures) != 0 {
		t.Fatalf("status %s, failures %s, want complete", end.Status, workloadRaw(end.Failures))
	}
}

// The view answers the messages the run's own ordered consumer recorded, once it has recorded the
// stream through the sequence asked for: at producers_stopped, through the stream's last sequence,
// every message the stream holds, in stream order, as a copy a change to which no later read
// holds; and a read whose context ends before the consumer records its sequence fails.
func TestStoredThroughAnswersEveryMessageTheStreamHoldsInOrder(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	type storedID struct {
		seq     uint64
		subject string
	}
	var run *workloadTestRun
	var held, read, again []storedID
	var readErr, lateErr error
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentProducersStopped, func(ctx context.Context, v *DriverView) error {
			info, err := run.rig.js.StreamInfo(bus.Stream)
			if err != nil {
				return err
			}
			for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
				m, err := run.rig.js.GetMsg(bus.Stream, seq)
				if err != nil {
					return err
				}
				held = append(held, storedID{m.Sequence, m.Subject})
			}
			stored, err := v.StoredThrough(ctx, info.State.LastSeq)
			readErr = err
			for i := range stored {
				read = append(read, storedID{stored[i].StreamSeq, stored[i].Subject})
				stored[i].Subject = "changed by the observer"
			}
			stored, err = v.StoredThrough(ctx, info.State.LastSeq)
			readErr = errors.Join(readErr, err)
			for _, m := range stored {
				again = append(again, storedID{m.StreamSeq, m.Subject})
			}
			short, stop := context.WithTimeout(ctx, 100*time.Millisecond)
			defer stop()
			_, lateErr = v.StoredThrough(short, info.State.LastSeq+1)
			return nil
		})
		return nil
	}}
	run = driverTestRun(ctx, t, "driver-stored-through", []string{ObserverCore, driverTestObserver}, tc, nil)
	driverTestComplete(t, run.run(ctx, t, "driver-stored-through"))
	if readErr != nil || len(held) == 0 {
		t.Fatalf("the stream held %d messages and the reads answered %v", len(held), readErr)
	}
	if !slices.Equal(read, held) || !slices.Equal(again, held) {
		t.Errorf("the view answered the stored messages\n%v\nand again\n%v\nwant the stream's, in order\n%v", read, again, held)
	}
	if !errors.Is(lateErr, context.DeadlineExceeded) {
		t.Errorf("a read through a sequence the stream never reached answered %v, want its context's end", lateErr)
	}
}

// Each running generation the view gives carries its own process's output spool, which reads what
// that process wrote while it runs: each stub listener's program writes its own instance id.
func TestEachGenerationTheViewGivesReadsItsOwnProcessOutput(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var run *workloadTestRun
	outputs := map[string]string{}
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentFirstGenerationsReady, func(ctx context.Context, v *DriverView) error {
			for _, g := range v.Generations() {
				if g.Spool == nil {
					continue
				}
				// The spool reads the process's pipes on goroutines of its own, so the line can come
				// after the generation is ready.
				wait, stop := context.WithTimeout(ctx, 10*time.Second)
				for {
					data, err := g.Spool.Snapshot(wait, run.store)
					outputs[g.InstanceID] = string(data)
					if err != nil || strings.Contains(string(data), "instance="+g.InstanceID+"\n") || workloadSleep(wait, 20*time.Millisecond) != nil {
						break
					}
				}
				stop()
			}
			return nil
		})
		return nil
	}}
	run = driverTestRun(ctx, t, "driver-spool", []string{ObserverCore, driverTestObserver}, tc, nil)
	driverTestComplete(t, run.run(ctx, t, "driver-spool"))
	for own, other := range map[string]string{"listener-0": "listener-1", "listener-1": "listener-0"} {
		output, ok := outputs[own]
		if !ok || !strings.Contains(output, "instance="+own+"\n") || strings.Contains(output, "instance="+other+"\n") {
			t.Errorf("the spool of %s read %q (given %t), want its own process's line and not %s's", own, output, ok, other)
		}
	}
}

// driverTestSpanEqual is whether two ledger spans name one generation and one span of time.
func driverTestSpanEqual(a, b LedgerSpan) bool {
	return a.Instance == b.Instance && a.From.Equal(b.From) && (a.To == nil) == (b.To == nil) && (a.To == nil || a.To.Equal(*b.To))
}

// The record's ledger spans each session's accepted registrations at its listener generation, and
// each role claim, as the driver registered, stopped and claimed: reconnect_all moves each session
// to the other listener, whose accepted registration ends its span at the first and opens one at
// the second; the churn of the role's holder ends its span at its stop's accepted delete and its
// role's at its accepted hand-back; and its start again opens a span of each. The plugin and version
// are those the driver's registrations name: none.
func TestTheLedgerSpansTheDriversRegistrationsStopsAndRoleClaims(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var rec DriverRecord
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentBeforeEndStop, func(_ context.Context, v *DriverView) error {
			rec = v.Record()
			return nil
		})
		return nil
	}}
	run := driverTestRun(ctx, t, "driver-ledger", []string{ObserverCore, driverTestObserver}, tc,
		[]ScheduledEvent{{Name: "reconnect_all", Phase: "steady", At: 100 * time.Millisecond}})
	run.options.Schedule = driverTestSchedule(Schedule{Churn: []ProfileChurn{{At: 500 * time.Millisecond, Session: 0}}})
	driverTestComplete(t, run.run(ctx, t, "driver-ledger"))

	holder := scheduleSessionID(0)
	var phases []struct {
		Stops []StopTranscript `json:"session_stops"`
	}
	if err := json.Unmarshal(rec.Phases, &phases); err != nil || len(phases) != 1 || len(phases[0].Stops) != 1 {
		t.Fatalf("the record's phases are %s (%v), want one step with the churn's one stop", rec.Phases, err)
	}
	stop := phases[0].Stops[0]
	if stop.SessionID != holder || stop.Delete.Status != http.StatusOK || len(stop.RoleHandBacks) != 1 || stop.RoleHandBacks[0].Status != http.StatusOK {
		t.Fatalf("the churn's stop is %+v, want %s's, its role handed back and its session deleted", stop, holder)
	}
	accepted := map[string][]RegistrationTranscript{}
	for _, r := range rec.Registrations {
		if r.Status == http.StatusOK {
			accepted[r.SessionID] = append(accepted[r.SessionID], r)
		}
	}
	if len(rec.Ledger.Sessions) != 3 {
		t.Fatalf("the ledger holds sessions %+v, want the run's 3", rec.Ledger.Sessions)
	}
	for i, sess := range rec.Ledger.Sessions {
		id := scheduleSessionID(i)
		registrations := accepted[id]
		want := 2
		if id == holder {
			want = 3
		}
		if len(registrations) != want || registrations[0].ListenerInstance == registrations[1].ListenerInstance {
			t.Fatalf("%s's accepted registrations are %+v, want its start's, its move's to the other listener and, for the role's holder, its start again", id, registrations)
		}
		start, move := registrations[0], registrations[1]
		spans := []LedgerSpan{{Instance: start.ListenerInstance, From: start.At, To: &move.At}, {Instance: move.ListenerInstance, From: move.At}}
		if id == holder {
			again := registrations[2]
			if !again.At.After(stop.Delete.AnsweredAt) || !move.At.Before(stop.StartedAt) {
				t.Fatalf("%s registered %+v around its stop %+v, want its move before the stop and its start again after", id, registrations, stop)
			}
			spans[1].To = &stop.Delete.AnsweredAt
			spans = append(spans, LedgerSpan{Instance: again.ListenerInstance, From: again.At})
		}
		if sess.SessionID != id || sess.Plugin != "" || sess.PluginVersion != "" || !slices.EqualFunc(sess.Listeners, spans, driverTestSpanEqual) {
			t.Errorf("the ledger holds session %+v, want %s with no plugin and the spans %+v", sess, id, spans)
		}
	}
	claims := run.rig.claimsOf("load-role-0")
	roles := rec.Ledger.Roles
	if len(claims) != 2 || len(roles) != len(claims) {
		t.Fatalf("the stubs took the claims %+v of load-role-0 and the ledger holds the role spans %+v, want one for each of the two claims", claims, roles)
	}
	handedBack := stop.RoleHandBacks[0].AnsweredAt
	if r := roles[0]; r.Role != "load-role-0" || r.SessionID != holder || r.From.Before(claims[0].at) || !r.From.Before(stop.StartedAt) || r.To == nil || !r.To.Equal(handedBack) {
		t.Errorf("the role's first span is %+v, want %s's from its first claim, taken at %v, until its hand-back at %v", r, holder, claims[0].at, handedBack)
	}
	if r := roles[1]; r.Role != "load-role-0" || r.SessionID != holder || r.From.Before(claims[1].at) || !r.From.After(stop.Delete.AnsweredAt) || r.To != nil {
		t.Errorf("the role's second span is %+v, want %s's from its claim again, taken at %v, still open", r, holder, claims[1].at)
	}
}

// The record holds each send to a role the run made, in the order sent, matching each publish to
// a role's topic the stub listeners took: the schedule's own, with the run's bearer and no source
// session, and a session's, naming it; each by the path publish and the caller class shared_token,
// with the generation the stub stands for, answered once the stub took it.
func TestTheRecordHoldsEachRoleSendWithItsPathCallerAndGeneration(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var rec DriverRecord
	var token string
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentBeforeEndStop, func(_ context.Context, v *DriverView) error {
			rec, token = v.Record(), v.w.apiToken
			return nil
		})
		return nil
	}}
	run := driverTestRun(ctx, t, "driver-role-sends", []string{ObserverCore, driverTestObserver}, tc, nil)
	run.options.Schedule = driverTestSchedule(Schedule{
		Messages:  []ProfileMessage{{At: 20 * time.Millisecond, Family: "dispatch", Recipients: []ProfileRecipients{{Kind: "role", IDs: []int{0}}}}},
		RoleSends: []ProfileRoleSend{{At: 60 * time.Millisecond, Role: 0}},
	})
	driverTestComplete(t, run.run(ctx, t, "driver-role-sends"))
	instances := map[string]string{}
	for _, program := range run.effective.Run.Programs {
		for _, generation := range program.Generations {
			instances[generation.Address] = generation.InstanceID
		}
	}
	published := run.rig.publishedToRoles()
	if len(published) != 2 || published[0].sourceSession != "" || published[1].sourceSession != scheduleSessionID(0) {
		t.Fatalf("the stubs took the role publishes %+v, want the schedule's and then session 0's", published)
	}
	if len(rec.RoleSends) != len(published) {
		t.Fatalf("the record holds the role sends %+v, want one for each of the stubs' %d", rec.RoleSends, len(published))
	}
	for i, p := range published {
		s := rec.RoleSends[i]
		if s.Role != p.role || s.Path != "publish" || s.CallerClass != "shared_token" || p.authorization != "Bearer "+token ||
			s.Caller != p.sourceSession || s.Instance != instances[p.host] || s.Instance == "" || s.At.Before(p.at) || s.Status != http.StatusOK {
			t.Errorf("role send %d is %+v, want the stub's publish of role %s from %q at %v by its generation %s, with the run's bearer (%t), answered 200",
				i, s, p.role, p.sourceSession, p.at, instances[p.host], p.authorization == "Bearer "+token)
		}
	}
}

// A run whose driver is observed names in its phase record the values its step offered of each
// label of the listener's that a series keeps whole, as the listener labels them; a run of core
// alone writes no offered labels in its phase records.
func TestAnObservedRunsPhaseRecordNamesTheLabelValuesItsStepOffered(t *testing.T) {
	t.Parallel()
	phase := func(t *testing.T, runID string, observers []string, tc *driverTestCase) map[string]json.RawMessage {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		run := driverTestRun(ctx, t, runID, observers, tc, nil)
		run.options.Schedule = driverTestSchedule(Schedule{
			Messages: []ProfileMessage{
				{At: 20 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{0}}}},
				{At: 40 * time.Millisecond, Family: "dispatch", Recipients: []ProfileRecipients{{Kind: "role", IDs: []int{0}}}},
			},
			Webhooks: []ProfileWebhook{{At: 60 * time.Millisecond, Route: "github", Event: "push"}, {At: 80 * time.Millisecond, Route: "slack", Event: "event_callback"}},
		})
		end := run.run(ctx, t, runID)
		driverTestComplete(t, end)
		requireStoredRecordSchema(t, run.store, resultsObject)
		var phases []map[string]json.RawMessage
		if err := json.Unmarshal(end.Phases, &phases); err != nil || len(phases) != 1 {
			t.Fatalf("the record's phases are %s (%v), want one", end.Phases, err)
		}
		return phases[0]
	}
	t.Run("observed", func(t *testing.T) {
		t.Parallel()
		var offered []OfferedLabel
		if err := json.Unmarshal(phase(t, "driver-offered", []string{ObserverCore, driverTestObserver}, &driverTestCase{})["offered_labels"], &offered); err != nil {
			t.Fatal(err)
		}
		want := []OfferedLabel{
			{"envoy_registrations_total", "plugin", []string{""}},
			{"envoy_registrations_total", "plugin_version", []string{""}},
			{"envoy_live_sessions", "plugin", []string{""}},
			{"envoy_live_sessions", "plugin_version", []string{""}},
			{"envoy_webhook_deliveries_total", "route", []string{"github", "slack"}},
			{"envoy_webhook_deliveries_total", "event", []string{"message", "push"}},
			{"envoy_webhook_deliveries_total", "hook", []string{"", "none"}},
			{"envoy_messages_received_total", "source", []string{"agent"}},
			// The role's message is stored as a forward copy on its holder's agent subject, which the
			// listener acknowledges uncounted.
			{"envoy_messages_received_total", "topic_prefix", []string{"notifications.agent", "notifications.dispatch", "notifications.github"}},
			{"envoy_listener_requests_total", "path", []string{"/v1/interests/subscribe", "/v1/messages/publish", "/v1/messages/send", "/v1/roles/set"}},
			{"envoy_webhook_body_refused_total", "path", []string{"/webhook/github", "/webhook/slack"}},
			{"envoy_listener_start_time_seconds", "machine", []string{"machine-0", "machine-1"}},
		}
		if !slices.EqualFunc(offered, want, func(a, b OfferedLabel) bool {
			return a.Metric == b.Metric && a.Label == b.Label && slices.Equal(a.Values, b.Values)
		}) {
			t.Errorf("the phase record's offered labels are\n%+v\nwant\n%+v", offered, want)
		}
	})
	t.Run("core alone", func(t *testing.T) {
		t.Parallel()
		if offered, ok := phase(t, "driver-offered-core", []string{ObserverCore}, nil)["offered_labels"]; ok {
			t.Errorf("a run of core alone wrote the offered labels %s", offered)
		}
	})
}

// A record read after the workload cut, from a finalizer with the view a hook kept, still holds the
// frames, registrations, sessions and arrivals the run's sessions held when the run abandoned them.
func TestARecordReadAfterTheCutKeepsTheAbandonedSessionsRecords(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var view *DriverView
	var before, after DriverRecord
	var cut time.Time
	tc := &driverTestCase{
		prepare: func(oc *ObserverContext) error {
			oc.Driver.On(MomentBeforeEndStop, func(_ context.Context, v *DriverView) error {
				view, before = v, v.Record()
				return nil
			})
			return nil
		},
		finalize: func(in *FinalizationInput) (FinalizerResult, error) {
			cut, after = in.WorkloadCutAt, view.Record()
			return FinalizerResult{Verdict: VerdictPass}, nil
		},
	}
	run := driverTestRun(ctx, t, "driver-after-cut", []string{ObserverCore, driverTestObserver}, tc, nil)
	driverTestComplete(t, run.run(ctx, t, "driver-after-cut"))
	if len(before.Frames) == 0 || len(before.Registrations) == 0 || len(before.Arrivals) == 0 || len(before.LiveSessions) != 3 {
		t.Fatalf("before the end stop the record holds %d frames, %d registrations, %d arrivals and %d sessions, want some of each and the 3 sessions",
			len(before.Frames), len(before.Registrations), len(before.Arrivals), len(before.LiveSessions))
	}
	if !after.At.After(cut) {
		t.Fatalf("the finalizer read the record at %v, not after the cut at %v", after.At, cut)
	}
	for _, part := range []struct {
		name          string
		before, after any
		n             int
	}{
		{"frames", before.Frames, after.Frames, len(before.Frames)},
		{"registrations", before.Registrations, after.Registrations, len(before.Registrations)},
		{"arrivals", before.Arrivals, after.Arrivals, len(before.Arrivals)},
		{"sessions", before.LiveSessions, after.LiveSessions, len(before.LiveSessions)},
	} {
		held := reflect.ValueOf(part.after)
		if held.Len() < part.n || !reflect.DeepEqual(held.Slice(0, part.n).Interface(), part.before) {
			t.Errorf("after the cut the record's %s are %+v, want those it held before the end stop %+v", part.name, part.after, part.before)
		}
	}
}

// driverTestRow is the program map row of end's generation instance, and whether it has one.
func driverTestRow(t *testing.T, end EndRecord, instance string) (map[string]any, bool) {
	t.Helper()
	var programs []map[string]any
	if err := json.Unmarshal(end.Programs, &programs); err != nil {
		t.Fatalf("programs %s: %v", end.Programs, err)
	}
	i := slices.IndexFunc(programs, func(p map[string]any) bool { return p["instance_id"] == instance })
	if i < 0 {
		return nil, false
	}
	return programs[i], true
}

// driverTestSpoolLine is the first line of spool's output that begins with prefix, read through
// store while its process runs, waiting up to 10 seconds for it, since the spool reads the
// process's pipes on goroutines of its own; "" where none comes.
func driverTestSpoolLine(ctx context.Context, spool *ProcessSpool, store ObjectReader, prefix string) string {
	wait, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	for {
		data, err := spool.Snapshot(wait, store)
		for line := range strings.Lines(string(data)) {
			if strings.HasPrefix(line, prefix) {
				return strings.TrimSuffix(line, "\n")
			}
		}
		if err != nil || workloadSleep(wait, 20*time.Millisecond) != nil {
			return ""
		}
	}
}

// driverTestConnection is one connection of a /connz page: its name, its user and the address,
// ip:port, it connected from.
type driverTestConnection struct{ name, user, address string }

// driverTestConnections is each connection pages list, in their order.
func driverTestConnections(t *testing.T, pages []json.RawMessage) []driverTestConnection {
	t.Helper()
	var connections []driverTestConnection
	for _, raw := range pages {
		var page struct {
			Connections []struct {
				Name string `json:"name"`
				User string `json:"authorized_user"`
				IP   string `json:"ip"`
				Port int    `json:"port"`
			} `json:"connections"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatalf("connz page %s: %v", raw, err)
		}
		for _, c := range page.Connections {
			connections = append(connections, driverTestConnection{name: c.Name, user: c.User, address: net.JoinHostPort(c.IP, strconv.Itoa(c.Port))})
		}
	}
	return connections
}

// driverTestEnvs has run's program starts keep each command they make, and answers, once the run
// has ended, each command's environment by its instance id (ENVOY_INSTANCE_ID).
func driverTestEnvs(run *workloadTestRun) func() map[string][]string {
	var mu sync.Mutex
	var cmds []*exec.Cmd
	run.options.Command = func(_ context.Context, name string, args ...string) *exec.Cmd {
		cmd := exec.Command(name, args...)
		mu.Lock()
		cmds = append(cmds, cmd)
		mu.Unlock()
		return cmd
	}
	return func() map[string][]string {
		mu.Lock()
		defer mu.Unlock()
		envs := map[string][]string{}
		for _, cmd := range cmds {
			if id := driverTestSetting(cmd.Env, "ENVOY_INSTANCE_ID"); len(id) == 1 {
				envs[id[0]] = cmd.Env
			}
		}
		return envs
	}
}

// driverTestSetting is each value env gives key, in its order.
func driverTestSetting(env []string, key string) []string {
	var values []string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, key+"="); ok {
			values = append(values, value)
		}
	}
	return values
}

func driverTestUseRealListeners(t *testing.T, run *workloadTestRun, binary string) {
	t.Helper()
	ports := workloadTestPorts(t)
	for i := range run.effective.Run.Programs {
		program := &run.effective.Run.Programs[i]
		if program.Program == programListener {
			program.Generations[0].Address = fmt.Sprintf("127.0.0.1:%d", ports[i])
		}
	}
	build := run.options.Build
	run.options.Build = func(ctx context.Context, spec BuildSpec, out string) error {
		if spec.Program != programListener {
			return build(ctx, spec, out)
		}
		return os.Symlink(binary, out)
	}
}

func driverTestLoggedControl(data []byte) (string, error) {
	for line := range strings.Lines(string(data)) {
		var record struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Msg != "observation control listening" {
			continue
		}
		host, port, err := net.SplitHostPort(record.Addr)
		if err != nil {
			return "", fmt.Errorf("the listener logged an invalid control address %q: %w", record.Addr, err)
		}
		ip := net.ParseIP(host)
		number, numberErr := strconv.Atoi(port)
		if ip == nil || !ip.IsLoopback() || numberErr != nil || number <= 0 || number > 65535 {
			return "", fmt.Errorf("the listener logged control address %q, want loopback and a bound nonzero port", record.Addr)
		}
		return record.Addr, nil
	}
	return "", nil
}

func driverTestLiveControl(t *testing.T, ctx context.Context, run *workloadTestRun, generation DriverGeneration) string {
	t.Helper()
	if generation.Spool == nil {
		t.Fatalf("%s has no process spool", generation.InstanceID)
	}
	return testwait.Until(t, generation.InstanceID+" to log its bound observation control address", func() (string, bool) {
		data, err := generation.Spool.Snapshot(ctx, run.store)
		if err != nil {
			t.Fatalf("%s's live spool: %v", generation.InstanceID, err)
		}
		addr, err := driverTestLoggedControl(data)
		if err != nil {
			t.Fatal(err)
		}
		if addr == "" {
			select {
			case <-generation.Spool.Done():
				t.Fatalf("%s exited without logging its observation control address:\n%s", generation.InstanceID, data)
			case <-ctx.Done():
				t.Fatalf("%s never logged its observation control address: %v\n%s", generation.InstanceID, ctx.Err(), data)
			default:
			}
		}
		return addr, addr != ""
	})
}

// Not parallel: t.Setenv gives the harness an observation address that no child may inherit.
func TestOnlyAnObservedRunGivesTheListenersObservationBuildItsControlAddress(t *testing.T) {
	tagged := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	normal := listenertest.Binary(t, listenertest.Build{})
	t.Setenv(listenerObservationAddrSetting, "127.0.0.1:9")
	for i, row := range []struct {
		name      string
		observers []string
		tags      []string
		binary    string
		want      []string
	}{
		{"an observed run of the observation build", []string{ObserverCore, driverTestObserver}, []string{observationBuildTag}, tagged, []string{"127.0.0.1:0"}},
		{"an observed run of a normal build", []string{ObserverCore, driverTestObserver}, nil, normal, nil},
		{"a run of core alone of the observation build", []string{ObserverCore}, []string{observationBuildTag}, tagged, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			runID := fmt.Sprintf("driver-observation-address-%d", i)
			var run *workloadTestRun
			live := map[string]string{}
			tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
				oc.Driver.On(MomentFirstGenerationsReady, func(ctx context.Context, v *DriverView) error {
					if len(row.want) == 0 {
						return nil
					}
					for _, generation := range v.Generations() {
						addr := driverTestLiveControl(t, ctx, run, generation)
						_ = listenertest.NewControl(t, addr).Events(t, 0)
						live[generation.InstanceID] = addr
					}
					return nil
				})
				return nil
			}}
			run = driverTestRun(ctx, t, runID, row.observers, tc, nil)
			run.effective.Builds[0].Tags = row.tags
			driverTestUseRealListeners(t, run, row.binary)
			envs := driverTestEnvs(run)
			end := run.run(ctx, t, runID)
			driverTestComplete(t, end)
			completed := map[string]string{}
			for _, output := range end.ProcessOutput {
				if output.Program != programListener {
					continue
				}
				var data []byte
				for _, stream := range output.Streams {
					raw, err := ReconstructStream(ctx, run.store, stream)
					if err != nil {
						t.Fatalf("%s's completed spool: %v", output.InstanceID, err)
					}
					data = append(data, raw...)
				}
				addr, err := driverTestLoggedControl(data)
				if err != nil {
					t.Fatal(err)
				}
				completed[output.InstanceID] = addr
			}
			for _, id := range []string{"listener-0", "listener-1"} {
				env, started := envs()[id]
				if got := driverTestSetting(env, listenerObservationAddrSetting); !started || !slices.Equal(got, row.want) {
					t.Errorf("%s started with %s %v (started %t), want %v", id, listenerObservationAddrSetting, got, started, row.want)
				}
				addr, recorded := completed[id]
				if wantControl := len(row.want) != 0; !recorded || (addr != "") != wantControl || (wantControl && live[id] != addr) {
					t.Errorf("%s's completed control address is %q (recorded %t), live address %q; want control %t", id, addr, recorded, live[id], wantControl)
				}
			}
		})
	}
}

// A census case's run gives its reader cases the run's own harness connection, which reads the
// notification stream from a hook at producers_stopped: the stream's last message, as the stream
// holds it. A binding gauge case's run, whose reader cases are given too, gives no harness
// connection.
func TestOnlyACensusCaseRunGivesItsReaderCasesTheHarnessConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		check, variant string
		given          bool
	}{
		{"h-v-recipients", VariantCensusRecordLoss, true},
		{"h-v-traffic", VariantGaugeTwoProcess, false},
	} {
		t.Run(row.variant, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			runID := "driver-harness-conn-" + row.variant
			var run *workloadTestRun
			var cases *ReaderCaseDriver
			var read *jetstream.RawStreamMsg
			var held *nats.RawStreamMsg
			var readErr error
			tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
				oc.Driver.On(MomentProducersStopped, func(ctx context.Context, v *DriverView) error {
					if cases = v.ReaderCases(); cases == nil || cases.HarnessConn == nil {
						return nil
					}
					readErr = func() error {
						js, err := jetstream.New(cases.HarnessConn)
						if err != nil {
							return err
						}
						stream, err := js.Stream(ctx, bus.Stream)
						if err != nil {
							return err
						}
						last := stream.CachedInfo().State.LastSeq
						if read, err = stream.GetMsg(ctx, last); err != nil {
							return err
						}
						held, err = run.rig.js.GetMsg(bus.Stream, last)
						return err
					}()
					return nil
				})
				return nil
			}}
			run = driverTestRun(ctx, t, runID, []string{ObserverCore, driverTestObserver}, tc, nil)
			run.effective.Run.Checks, run.effective.Run.Variant = []string{row.check}, row.variant
			driverTestComplete(t, run.run(ctx, t, runID))
			if cases == nil || (cases.HarnessConn != nil) != row.given {
				t.Fatalf("a %s run of %s gave the reader cases %+v, want them, with a harness connection %t", row.variant, row.check, cases, row.given)
			}
			if !row.given {
				return
			}
			if readErr != nil || read == nil || held == nil || read.Sequence == 0 || read.Sequence != held.Sequence || read.Subject != held.Subject || !bytes.Equal(read.Data, held.Data) {
				t.Errorf("the harness connection read %+v (%v), want the stream's last message %+v", read, readErr, held)
			}
		})
	}
}

// driverTestNATSDialer is a listener stub that dials the first of its NATS_URLS as a NATS client
// does: it reads the server's INFO, signs in with the URL's user and password, writes
// nats=connected once the server answers its PING, and keeps that connection while it runs.
const driverTestNATSDialer = `#!/usr/bin/env bash
url=${NATS_URLS%%,*}
url=${url#*://}
credentials=${url%@*}
address=${url##*@}
exec 3<>"/dev/tcp/${address%:*}/${address##*:}" || exit 1
read -r _ <&3
printf 'CONNECT {"verbose":false,"pedantic":false,"user":"%s","pass":"%s","name":"envoy-listener %s"}\r\nPING\r\n' "${credentials%%:*}" "${credentials#*:}" "$ENVOY_INSTANCE_ID" >&3
while read -r line <&3; do
	case $line in
	PONG*) printf 'nats=connected\n'; break ;;
	-ERR*) printf 'nats=%s\n' "$line"; exit 1 ;;
	esac
done
exec sleep 60
`

// driverTestForwarder relays each TCP connection made to it to one NATS server, as a relay an
// observer interposes in a listener's NATS path does, and keeps the local address of each
// connection it dialed to that server.
type driverTestForwarder struct {
	listener net.Listener
	mu       sync.Mutex
	dialed   []string
}

// driverTestForward starts a forwarder to target, a host and port, which t's end stops.
func driverTestForward(t *testing.T, target string) (*driverTestForwarder, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = listener.Close() })
	f := &driverTestForwarder{listener: listener}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			f.mu.Lock()
			f.dialed = append(f.dialed, server.LocalAddr().String())
			f.mu.Unlock()
			go func() {
				_, _ = io.Copy(server, client)
				_ = server.Close()
			}()
			go func() {
				_, _ = io.Copy(client, server)
				_ = client.Close()
			}()
		}
	}()
	return f, nil
}

func (f *driverTestForwarder) dialedFrom() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.dialed)
}

// driverTestPrepareRefused runs run's attempt of runID, one of whose observers' Prepare the driver
// refuses, and answers the details of its observer failures, joined, failing t unless the attempt
// failed before any build.
func driverTestPrepareRefused(ctx context.Context, t *testing.T, run *workloadTestRun, runID string) string {
	t.Helper()
	rec := testRecorder(run.store, runID, "pod-1", time.Now().UTC(), ExecutorLoad)
	rec.Run = *run.meta
	attempt := &runAttempt{eff: run.effective, rec: rec, workDir: t.TempDir(), controlsDir: t.TempDir(), bound: 3 * time.Second,
		fetch: run.options.Fetch, build: run.options.Build, workload: buildLoadWorkload}
	end, err := attempt.run(WithWorkloadRuntimeOptions(ctx, run.options))
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, f := range end.Failures {
		if f.Kind == "observer" {
			details = append(details, f.Detail)
		}
	}
	if end.Status != StatusFailed || len(end.Builds) != 0 {
		t.Fatalf("status %s, builds %d, failures %s; want failed before any build", end.Status, len(end.Builds), workloadRaw(end.Failures))
	}
	return strings.Join(details, "; ")
}

// In a gauge_binding_expiry run, the NATS interposition an observer registers in its Prepare is
// called before each listener generation starts, with the generation, which has not started, and
// its user and password at the observer server; the generation starts with the answer, a
// forwarder's address, as its NATS address, and connects through it: the server's /connz holds the
// generation's user's connection from the forwarder's own dial. The record names each generation's
// interposed address, its password left out. A generation whose interposition fails is not started
// and the run fails naming it. A run of another variant, a second interposition and one with no
// function fail the observer's Prepare, and one registered outside Prepare fails the run at its
// next moment, each naming why, and gives no listener a hop.
func TestAListenerNATSInterpositionCarriesEachGenerationsConnection(t *testing.T) {
	t.Parallel()
	pass := func(_ context.Context, _ DriverGeneration, natsURL string) (string, error) { return natsURL, nil }
	t.Run("each generation connects through it", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		type interposed struct {
			g         DriverGeneration
			natsURL   string
			forwarder *driverTestForwarder
		}
		var mu sync.Mutex
		calls := map[string]interposed{}
		connected := map[string]string{}
		var pages []json.RawMessage
		var connzErr error
		var run *workloadTestRun
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			oc.Driver.InterposeListenerNATS(func(_ context.Context, g DriverGeneration, natsURL string) (string, error) {
				target, err := url.Parse(natsURL)
				if err != nil {
					return "", err
				}
				f, err := driverTestForward(t, target.Host)
				if err != nil {
					return "", err
				}
				mu.Lock()
				calls[g.InstanceID] = interposed{g: g, natsURL: natsURL, forwarder: f}
				mu.Unlock()
				relay := *target
				relay.Host = f.listener.Addr().String()
				return relay.String(), nil
			})
			oc.Driver.On(MomentFirstGenerationsReady, func(ctx context.Context, v *DriverView) error {
				for _, g := range v.Generations() {
					connected[g.InstanceID] = driverTestSpoolLine(ctx, g.Spool, run.store, "nats=")
				}
				pages, connzErr = v.Connz(ctx, "nats-0")
				return nil
			})
			return nil
		}}
		run = driverTestRun(ctx, t, "driver-interposed", []string{ObserverCore, driverTestObserver}, tc, nil)
		run.effective.Run.Checks, run.effective.Run.Variant = []string{"h-v-traffic"}, VariantGaugeBindingExpiry
		run.options.Build = func(_ context.Context, _ BuildSpec, out string) error {
			return testexec.WriteFile(out, []byte(driverTestNATSDialer), 0o755)
		}
		end := run.run(ctx, t, "driver-interposed")
		driverTestComplete(t, end)
		if connzErr != nil {
			t.Fatalf("nats-0's /connz: %v", connzErr)
		}
		connections := driverTestConnections(t, pages)
		server := fmt.Sprintf("127.0.0.1:%d", run.options.Servers[0].ClientPort)
		mu.Lock()
		defer mu.Unlock()
		for _, id := range []string{"listener-0", "listener-1"} {
			call, ok := calls[id]
			if !ok {
				t.Errorf("the interposition was not called for %s", id)
				continue
			}
			user := "listener-" + id
			given, err := url.Parse(call.natsURL)
			if err != nil || given.User.Username() != user || given.Host != server || call.g.InstanceID != id || call.g.NATSUser != user ||
				call.g.InboxPrefix != "_INBOX."+id || !call.g.StartedAt.IsZero() || call.g.Spool != nil {
				t.Errorf("the interposition of %s got %+v and a NATS URL at %s as %s (%v), want the generation before its start, as %s at %s",
					id, call.g, given.Host, given.User.Username(), err, user, server)
			}
			if connected[id] != "nats=connected" {
				t.Errorf("%s's process wrote %q, want nats=connected", id, connected[id])
			}
			dialed := call.forwarder.dialedFrom()
			if !slices.ContainsFunc(connections, func(c driverTestConnection) bool { return c.user == user && slices.Contains(dialed, c.address) }) {
				t.Errorf("nats-0 lists the connections %+v, want %s's from the forwarder's dials %v", connections, user, dialed)
			}
			row, ok := driverTestRow(t, end, id)
			if want := "nats://" + call.forwarder.listener.Addr().String(); !ok || row["interposed_nats_url"] != want {
				t.Errorf("the program map's row of %s is %v (%t), want interposed_nats_url %s", id, row, ok, want)
			}
		}
		requireStoredRecordSchema(t, run.store, resultsObject)
	})
	t.Run("a generation whose interposition fails is not started", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			oc.Driver.InterposeListenerNATS(func(ctx context.Context, g DriverGeneration, natsURL string) (string, error) {
				if g.InstanceID == "listener-1" {
					return "", errors.New("the relay did not start")
				}
				return pass(ctx, g, natsURL)
			})
			return nil
		}}
		run := driverTestRun(ctx, t, "driver-interposition-fails", []string{ObserverCore, driverTestObserver}, tc, nil)
		run.effective.Run.Checks, run.effective.Run.Variant = []string{"h-v-traffic"}, VariantGaugeBindingExpiry
		end := run.run(ctx, t, "driver-interposition-fails")
		const refusal = "listener generation listener-1 is not started: observer test_driver's NATS interposition failed: the relay did not start"
		named := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return f.Kind == "workload" && strings.Contains(f.Detail, refusal) })
		if end.Status == StatusComplete || end.LoadOffered || !named {
			t.Fatalf("status %s, load offered %t, failures %s; want a failed run naming %q", end.Status, end.LoadOffered, workloadRaw(end.Failures), refusal)
		}
		if row, ok := driverTestRow(t, end, "listener-1"); ok {
			t.Errorf("listener-1 started, as %v", row)
		}
		first, ok := driverTestRow(t, end, "listener-0")
		if want := fmt.Sprintf("nats://127.0.0.1:%d", run.options.Servers[0].ClientPort); !ok || first["interposed_nats_url"] != want {
			t.Errorf("the program map's row of listener-0 is %v (%t), want interposed_nats_url %s", first, ok, want)
		}
	})
	t.Run("a registration the run refuses", func(t *testing.T) {
		t.Parallel()
		for i, row := range []struct {
			name, variant string
			register      func(d *LoadDriver)
			want          []string
		}{
			{"in a run of another variant", VariantNormal, func(d *LoadDriver) { d.InterposeListenerNATS(pass) },
				[]string{`observer test_driver: the listener NATS interposition is refused: only a run of variant gauge_binding_expiry takes one, and this run's is "normal"`}},
			{"a second and one with no function", VariantGaugeBindingExpiry, func(d *LoadDriver) {
				d.InterposeListenerNATS(pass)
				d.InterposeListenerNATS(pass)
				d.InterposeListenerNATS(nil)
			}, []string{
				"the listener NATS interposition is refused: observer test_driver registered the run's one already",
				"the listener NATS interposition is refused: it has no function",
			}},
		} {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			runID := fmt.Sprintf("driver-interposition-refused-%d", i)
			tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
				row.register(oc.Driver)
				return nil
			}}
			run := driverTestRun(ctx, t, runID, []string{ObserverCore, driverTestObserver}, tc, nil)
			run.effective.Run.Checks, run.effective.Run.Variant = []string{"h-v-traffic"}, row.variant
			detail := driverTestPrepareRefused(ctx, t, run, runID)
			cancel()
			for _, want := range row.want {
				if !strings.Contains(detail, want) {
					t.Errorf("%s: the observer failures are %q, want one naming %q", row.name, detail, want)
				}
			}
		}
	})
	t.Run("a registration outside Prepare", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			d := oc.Driver
			d.On(MomentServersServe, func(context.Context, *DriverView) error {
				d.InterposeListenerNATS(pass)
				return nil
			})
			return nil
		}}
		run := driverTestRun(ctx, t, "driver-interposition-late", []string{ObserverCore, driverTestObserver}, tc, nil)
		run.effective.Run.Checks, run.effective.Run.Variant = []string{"h-v-traffic"}, VariantGaugeBindingExpiry
		end := run.run(ctx, t, "driver-interposition-late")
		const refusal = "a listener NATS interposition was registered outside an observer's Prepare, and is refused"
		refused := slices.ContainsFunc(end.Failures, func(f FailureRecord) bool { return f.Kind == "workload" && strings.Contains(f.Detail, refusal) })
		if end.Status == StatusComplete || end.LoadOffered || !refused {
			t.Fatalf("status %s, load offered %t, failures %s; want a failed run naming the refusal", end.Status, end.LoadOffered, workloadRaw(end.Failures))
		}
		for _, id := range []string{"listener-0", "listener-1"} {
			if row, ok := driverTestRow(t, end, id); !ok || row["interposed_nats_url"] != nil {
				t.Errorf("the program map's row of %s is %v (%t), want the generation started with no interposition", id, row, ok)
			}
		}
	})
}

type driverTestNativeAuditSink struct {
	AuditSink
	mu         sync.Mutex
	advisories []AuditAdvisory
}

func (s *driverTestNativeAuditSink) Receive(server, subject string, data []byte) {
	s.AuditSink.Receive(server, subject, data)
	advisory, err := ParseAuditAdvisory(subject, data, "", nil)
	if err != nil || advisory.IsMarker {
		return
	}
	s.mu.Lock()
	s.advisories = append(s.advisories, advisory)
	s.mu.Unlock()
}

func (s *driverTestNativeAuditSink) snapshot() []AuditAdvisory {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.advisories)
}

func driverTestOpenOperation(t *testing.T, ctx context.Context, client *http.Client, addr string, command listenertest.APICommand, want int) {
	t.Helper()
	data, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/test/jsapi", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("open operation client through the listener: %v", err)
	}
	defer response.Body.Close()
	var answer struct {
		Opened bool   `json:"opened"`
		Error  string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the listener's open response (status %d): %v", response.StatusCode, err)
	}
	if response.StatusCode != want {
		t.Fatalf("the listener's open answered %d: %+v, want %d", response.StatusCode, answer, want)
	}
	if want == http.StatusOK && (!answer.Opened || answer.Error != "") {
		t.Fatalf("the listener's open answered %+v, want opened:true without an error", answer)
	}
	if want == http.StatusBadRequest && (answer.Opened || answer.Error == "") {
		t.Fatalf("the listener's open with invalid credentials answered %+v, want a refused open with an error", answer)
	}
}

func TestEachListenerGenerationOfAnObservedTrafficRunHasAnOperationClient(t *testing.T) {
	t.Parallel()
	t.Run("an observed h-v-traffic run of the observation build", func(t *testing.T) {
		t.Parallel()
		binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		transport := &http.Transport{}
		t.Cleanup(transport.CloseIdleConnections)
		httpClient := &http.Client{Transport: transport}
		var run *workloadTestRun
		var engine *AuditEngine
		var native *driverTestNativeAuditSink
		var unknownErr error
		clients := map[string]OperationClient{}
		var identities map[string]OperationIdentity
		connections := map[string][]driverTestConnection{}
		tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
			oc.Driver.On(MomentServersServe, func(_ context.Context, v *DriverView) error {
				if len(v.Generations()) != 0 {
					return errors.New("the operation identities were not read before the first generation")
				}
				identities = v.OperationIdentities()
				if len(identities) != 3 || identities["listener-next"] != (OperationIdentity{NATSUser: "listener-listener-next-operation", InboxPrefix: "_OPERATION.listener-next"}) {
					return fmt.Errorf("the pre-start operation identities omit an unstarted generation: %+v", identities)
				}
				changed := v.OperationIdentities()
				delete(changed, "listener-0")
				changed["listener-1"] = OperationIdentity{}
				if !reflect.DeepEqual(v.OperationIdentities(), identities) {
					return errors.New("changing operation identities changed the driver's identities")
				}
				return nil
			})
			oc.Driver.On(MomentFirstGenerationsReady, func(ctx context.Context, v *DriverView) error {
				_, unknownErr = v.OperationClient(ctx, "listener-9")
				generations := v.Generations()
				if len(generations) != 2 {
					return fmt.Errorf("the driver has %d running generations, want both listeners", len(generations))
				}
				observer, err := v.ObserverConn(ctx)
				if err != nil {
					return err
				}
				for _, generation := range generations {
					addr := driverTestLiveControl(t, ctx, run, generation)
					control := listenertest.NewControl(t, addr)
					client, err := v.OperationClient(ctx, generation.InstanceID)
					if err != nil {
						return err
					}
					clients[generation.InstanceID] = client
					handle := "operation-" + generation.InstanceID
					open := listenertest.APICommand{Action: "open", Client: handle, URL: client.URL, Prefix: client.InboxPrefix, Seed: client.Seed}
					invalid, err := url.Parse(client.URL)
					if err != nil || invalid.User == nil {
						return fmt.Errorf("%s has no operation URL credentials", generation.InstanceID)
					}
					invalid.User = url.UserPassword(invalid.User.Username(), "invalid-operation-password")
					refused := open
					refused.Client, refused.URL = handle+"-invalid", invalid.String()
					driverTestOpenOperation(t, ctx, httpClient, addr, refused, http.StatusBadRequest)
					driverTestOpenOperation(t, ctx, httpClient, addr, open, http.StatusOK)
					api, err := observer.SubscribeSync("$JS.API.>")
					if err != nil {
						return err
					}
					defer func() { _ = api.Unsubscribe() }()
					if err := observer.Flush(); err != nil {
						return err
					}
					call := "driver-raw-stream-state-" + generation.InstanceID
					seq := control.Seq(t)
					result := control.API(t, listenertest.APICommand{Action: "call", Client: handle, Call: call, Method: "raw_stream_state", Timeout: "5s"})
					if result.Error != "" {
						return fmt.Errorf("%s's native stream state call: %s", generation.InstanceID, result.Error)
					}
					event, settled := control.AwaitWithin(t, ctx, seq, call+" to settle natively", func(event listenertest.Event) bool {
						return event.Kind == listenertest.EventAPINativeCallSettled && event.Reason == call
					})
					if !settled || event.API == nil || event.API.Error != "" {
						return fmt.Errorf("%s's native settled event is %+v (found %t)", generation.InstanceID, event, settled)
					}
					tapErr := func() error {
						wait, stop := context.WithTimeout(ctx, 5*time.Second)
						defer stop()
						for {
							message, err := api.NextMsgWithContext(wait)
							if err != nil {
								return err
							}
							if message.Subject == "$JS.API.STREAM.INFO."+bus.Stream && strings.HasPrefix(message.Reply, client.InboxPrefix+".") {
								return nil
							}
						}
					}()
					if tapErr != nil {
						return fmt.Errorf("%s's native request was not tapped with reply prefix %s: %w", generation.InstanceID, client.InboxPrefix, tapErr)
					}
					pages, err := v.Connz(ctx, "nats-0")
					if err != nil {
						return err
					}
					connections[generation.InstanceID] = driverTestConnections(t, pages)
					control.API(t, listenertest.APICommand{Action: "stop", Client: handle})
				}
				return nil
			})
			return nil
		}}
		run = driverTestRun(ctx, t, "driver-operation-client", []string{ObserverCore, driverTestObserver}, tc, nil)
		run.effective.Run.Checks = []string{"h-v-traffic"}
		run.effective.Builds[0].Tags = []string{observationBuildTag}
		run.effective.Run.Audit = &RunAudit{PendingLimits: &AuditPendingLimits{Msgs: 4096, Bytes: 1 << 24}}
		run.effective.Run.Programs[0].Generations = append(run.effective.Run.Programs[0].Generations, RunGeneration{
			InstanceID: "listener-next", Address: "127.0.0.1:1", InboxPrefix: "_INBOX.listener-next", NATSUser: "listener-listener-next",
		})
		driverTestUseRealListeners(t, run, binary)
		run.options.AuditConnect = func(cfg AuditConnectionConfig, sink AuditSink) (AuditConn, error) {
			var ok bool
			engine, ok = sink.(*AuditEngine)
			if !ok {
				return nil, errors.New("the real audit connection has no audit engine")
			}
			native = &driverTestNativeAuditSink{AuditSink: sink}
			return connectPinnedAudit(cfg, native)
		}
		auth := driverTestCaptureAuth(run)
		end := run.run(ctx, t, "driver-operation-client")
		driverTestComplete(t, end)
		if unknownErr == nil || !strings.Contains(unknownErr.Error(), "listener-9 is no running listener generation of the run") {
			t.Errorf("the operation client of a generation the run has none of answered %v", unknownErr)
		}
		if engine == nil || native == nil {
			t.Fatal("the run opened no native audit connection")
		}
		advisories, tally := native.snapshot(), engine.WholeRunTally()
		if len(tally.UnknownClients) != 0 {
			t.Errorf("the native audit has unknown clients %v", tally.UnknownClients)
		}
		observer := slices.IndexFunc(auth.users, func(u AuthUserSpec) bool { return u.Name == HarnessObserverUser })
		for _, id := range []string{"listener-0", "listener-1"} {
			client, givenClient := clients[id]
			if !givenClient {
				t.Fatalf("%s was not exercised through its actual listener control", id)
			}
			if identity, ok := identities[id]; !ok || identity.NATSUser != client.NATSUser || identity.InboxPrefix != client.InboxPrefix {
				t.Errorf("%s's pre-start identity %+v (%t) does not identify its actual native operation client", id, identity, ok)
			}
			given, err := url.Parse(client.URL)
			if err != nil || given.User == nil {
				t.Fatalf("%s has no operation URL credentials", id)
			}
			password, _ := given.User.Password()
			name, inbox := "listener-"+id+"-operation", operationInboxPrefix+"."+id
			if client.NATSUser != name || client.InboxPrefix != inbox || client.Seed != "" || given.User.Username() != name ||
				password == "" || given.Host != fmt.Sprintf("127.0.0.1:%d", run.options.Servers[0].ClientPort) {
				t.Errorf("%s's operation client has host %s, user %s, inbox %s and seed %q, want its operation identity at nats-0", id, given.Host, given.User.Username(), client.InboxPrefix, client.Seed)
			}
			if !slices.ContainsFunc(connections[id], func(c driverTestConnection) bool { return c.user == name }) {
				t.Errorf("nats-0 lists the connections %+v, none as %s", connections[id], name)
			}
			generation, operation := slices.IndexFunc(auth.users, func(u AuthUserSpec) bool { return u.Name == "listener-"+id }),
				slices.IndexFunc(auth.users, func(u AuthUserSpec) bool { return u.Name == name })
			if generation < 0 || operation < 0 || !strings.Contains(string(auth.envoyUsers), `"`+name+`"`) {
				t.Fatalf("the authorization has no operation user %s beside its generation's: %s", name, auth.envoyUsers)
			}
			g, u := auth.users[generation], auth.users[operation]
			if u.Account != AccountENVOY || u.Program != ProgramListener || u.InstanceID != id || u.MachineID != g.MachineID || !u.Measured ||
				u.InboxPrefix != inbox || !slices.Equal(u.Permissions.Publish, g.Permissions.Publish) ||
				!slices.Equal(u.Permissions.Subscribe, append(slices.Clone(g.Permissions.Subscribe), inbox+".>")) {
				t.Errorf("the operation user is %+v, want %s's grant, program and instance, with its own inbox %s", u, g.Name, inbox)
			}
			if observer < 0 || !slices.Contains(auth.users[observer].Permissions.Subscribe, inbox+".>") {
				t.Errorf("the observer user does not subscribe %s's inbox %s", name, inbox)
			}
			row, ok := driverTestRow(t, end, id)
			if want := map[string]any{"nats_user": name, "inbox_prefix": inbox}; !ok || !reflect.DeepEqual(row["operation_client"], want) {
				t.Errorf("the program map's row of %s is %v (%t), want operation_client %v", id, row, ok, want)
			}
			connectionName := "envoy-listener " + id
			var expected, operations int64
			var streamState bool
			// Startup already contributes to this bucket; its count alone cannot prove the
			// operation user's advisories were attributed to this generation.
			for _, advisory := range advisories {
				if advisory.Server != "nats-0" || advisory.Account != AccountENVOY || advisory.ExcludedFromCount {
					continue
				}
				if advisory.ClientName == connectionName || advisory.ClientUser == "listener-"+id {
					expected++
				}
				if advisory.ClientUser != name {
					continue
				}
				expected++
				operations++
				if advisory.ClientName == connectionName {
					t.Errorf("%s's native operation client already has its generation's name, so the proof cannot distinguish user attribution", id)
				}
				if !slices.ContainsFunc(connections[id], func(c driverTestConnection) bool { return c.user == name && c.name == advisory.ClientName }) {
					t.Errorf("%s's native advisory user/name %s/%s is absent from its live connz: %+v", id, advisory.ClientUser, advisory.ClientName, connections[id])
				}
				if advisory.Subject == "$JS.API.STREAM.INFO."+bus.Stream && advisory.ResponseErrorCode == 0 && advisory.ResponseStatus == 0 {
					streamState = true
				}
			}
			if operations == 0 || !streamState || tally.ByClient[connectionName] != expected {
				t.Errorf("%s has %d native operation advisories (successful stream state %t); the audit files %d under %s, want all %d native generation and operation advisories",
					id, operations, streamState, tally.ByClient[connectionName], connectionName, expected)
			}
		}
		var audit AuditRecord
		if err := json.Unmarshal(end.Audit, &audit); err != nil || len(audit.Steps) != 1 || len(audit.Drain) != 1 ||
			audit.Drain[0].TimedOut || audit.Drain[0].Marker.ReceivedAt == nil {
			t.Fatalf("the audit is %s (%v), want one real step drained through its native marker", end.Audit, err)
		}
		requireStoredRecordSchema(t, run.store, resultsObject)
	})
	t.Run("a run that declares no operation user", func(t *testing.T) {
		t.Parallel()
		for i, row := range []struct {
			name      string
			observers []string
			check     string
			tags      []string
		}{
			{"an observed run of h-v-job of the observation build", []string{ObserverCore, driverTestObserver}, "h-v-job", []string{observationBuildTag}},
			{"an observed run of h-v-traffic of a normal build", []string{ObserverCore, driverTestObserver}, "h-v-traffic", nil},
			{"a run of core alone of h-v-traffic of the observation build", []string{ObserverCore}, "h-v-traffic", []string{observationBuildTag}},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				runID := fmt.Sprintf("driver-no-operation-client-%d", i)
				var callErr error
				tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
					oc.Driver.On(MomentFirstGenerationsReady, func(ctx context.Context, v *DriverView) error {
						if identities := v.OperationIdentities(); len(identities) != 0 {
							return fmt.Errorf("a run that declares no operation user gave identities %+v", identities)
						}
						_, callErr = v.OperationClient(ctx, "listener-0")
						return nil
					})
					return nil
				}}
				run := driverTestRun(ctx, t, runID, row.observers, tc, nil)
				run.effective.Run.Checks = []string{row.check}
				run.effective.Builds[0].Tags = row.tags
				auth := driverTestCaptureAuth(run)
				end := run.run(ctx, t, runID)
				driverTestComplete(t, end)
				if slices.ContainsFunc(auth.users, func(u AuthUserSpec) bool { return operationInbox(u.InboxPrefix) }) || strings.Contains(string(auth.envoyUsers), "-operation") {
					t.Errorf("the run declares an operation user: %s", auth.envoyUsers)
				}
				for _, id := range []string{"listener-0", "listener-1"} {
					if row, ok := driverTestRow(t, end, id); !ok || row["operation_client"] != nil {
						t.Errorf("the program map's row of %s is %v (%t), want no operation client", id, row, ok)
					}
				}
				if observed := len(row.observers) > 1; observed && (callErr == nil || !strings.Contains(callErr.Error(), "the run declares no operation client")) {
					t.Errorf("the operation client of listener-0 answered %v, want the run's refusal", callErr)
				}
			})
		}
	})
	t.Run("an inbox the operation users hold", func(t *testing.T) {
		t.Parallel()
		rf := runTestFile(t, runTestLoadRun)
		rf.Programs[0].Generations[0].InboxPrefix = operationInboxPrefix + ".machine-0-a"
		if _, err := ValidateRunFile(rf, nil); err == nil || !strings.Contains(err.Error(), "lies inside the operation clients' own, _OPERATION") {
			t.Errorf("a run file whose generation takes an operation user's inbox prefix answered %v", err)
		}
		if _, err := operationUser(AuthUserSpec{Name: "listener-a..b", InstanceID: "a..b"}); err == nil || !strings.Contains(err.Error(), `inbox prefix "_OPERATION.a..b" holds an empty token`) {
			t.Errorf("the operation user of an instance id that leaves an empty token answered %v", err)
		}
	})
}

// observerSettled waits until every message the servers routed to conn before the call has reached
// its subscriptions' handlers: the answer to a ping, then the connection's barrier. It publishes
// nothing, which the observer user's grant would refuse.
func observerSettled(ctx context.Context, conn *nats.Conn) error {
	if err := conn.FlushWithContext(ctx); err != nil {
		return err
	}
	done := make(chan struct{})
	if err := conn.Barrier(func() { close(done) }); err != nil {
		return err
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestHarnessIdentitiesAttributeAdminAndClosedCensusRequests(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var tap *jsapitap.Recorder
	var identities []ObserverIdentity
	var requests map[string][]string
	var census CensusRead
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentServersServe, func(ctx context.Context, v *DriverView) error {
			identities = v.HarnessIdentities()
			changed := v.HarnessIdentities()
			changed[0] = ObserverIdentity{}
			if !slices.Equal(v.HarnessIdentities(), identities) {
				return errors.New("changing harness identities changed the driver's identities")
			}
			conn, err := v.ObserverConn(ctx)
			if err != nil {
				return err
			}
			prefixes := make([]string, 0, len(identities))
			for _, identity := range identities {
				prefixes = append(prefixes, identity.InboxPrefix)
			}
			tap, err = jsapitap.New(conn, prefixes...)
			if err != nil {
				return err
			}
			return nil
		})
		oc.Driver.On(MomentProducersStopped, func(ctx context.Context, v *DriverView) error {
			settle, err := v.Settle(ctx)
			if err != nil {
				return err
			}
			census = settle.Census
			for {
				pages, err := v.Connz(ctx, "nats-0")
				if err != nil {
					return err
				}
				if !slices.ContainsFunc(driverTestConnections(t, pages), func(connection driverTestConnection) bool { return connection.user == HarnessUser }) {
					break
				}
				if err := workloadSleep(ctx, 10*time.Millisecond); err != nil {
					return fmt.Errorf("the census reader stayed connected after its read: %w", err)
				}
			}
			return nil
		})
		oc.Driver.On(MomentProgramsStopped, func(ctx context.Context, v *DriverView) error {
			conn, err := v.ObserverConn(ctx)
			if err != nil {
				return err
			}
			if _, err := conn.RequestWithContext(ctx, "$JS.API.INFO", nil); err != nil {
				return err
			}
			if _, err := v.w.conn.RequestWithContext(ctx, "$JS.API.INFO", nil); err != nil {
				return err
			}
			if err := v.w.conn.FlushWithContext(ctx); err != nil {
				return err
			}
			if err := observerSettled(ctx, conn); err != nil {
				return err
			}
			requests = tap.Subjects()
			return tap.Close()
		})
		return nil
	}}
	run := driverTestRun(ctx, t, "driver-harness-identities", []string{ObserverCore, driverTestObserver}, tc, nil)
	run.options.SetupHooks = []NamedSetupHook{{Name: "census-record", Hook: func(ctx context.Context, s *SetupContext) error {
		bucket, err := s.JetStream.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.CensusBucket, Storage: jetstream.FileStorage})
		if err != nil {
			return err
		}
		_, err = bucket.Put(ctx, "census/frontier", []byte(`{"frontier":17}`))
		return err
	}}}
	auth := driverTestCaptureAuth(run)
	end := run.run(ctx, t, "driver-harness-identities")
	driverTestComplete(t, end)
	if len(identities) != 3 {
		t.Fatalf("the harness identities are %+v, want observer, admin and census reader", identities)
	}
	for i, identity := range identities {
		if identity.Account != AccountENVOY || identity.ConnectionName != identity.User {
			t.Errorf("the harness identity is %+v, want its real account and connection name", identity)
		}
		if !slices.ContainsFunc(auth.users, func(user AuthUserSpec) bool {
			return user.Name == identity.User && user.InboxPrefix == identity.InboxPrefix
		}) {
			t.Errorf("the authorization does not register identity %+v", identity)
		}
		calls := requests[identity.InboxPrefix]
		if len(calls) == 0 {
			t.Errorf("no actual request was attributed to %+v", identity)
		}
		for _, other := range identities[i+1:] {
			if identity.InboxPrefix == other.InboxPrefix || strings.HasPrefix(identity.InboxPrefix, other.InboxPrefix+".") || strings.HasPrefix(other.InboxPrefix, identity.InboxPrefix+".") {
				t.Errorf("harness identities overlap: %+v and %+v", identity, other)
			}
		}
	}
	if !census.Found || census.Error != "" || string(census.Value) != `{"frontier":17}` {
		t.Errorf("the actual census read is %+v, want its stored record", census)
	}
	reader := slices.IndexFunc(identities, func(identity ObserverIdentity) bool { return identity.User == HarnessUser })
	if reader < 0 {
		t.Fatal("the closed census reader has no registered identity")
	}
	for _, subject := range []string{"$JS.API.STREAM.INFO.KV_envoy_census", "$JS.API.DIRECT.GET.KV_envoy_census"} {
		if !slices.ContainsFunc(requests[identities[reader].InboxPrefix], func(request string) bool { return strings.HasPrefix(request, subject) }) {
			t.Errorf("the closed census reader's tap records %+v omit %s", requests[identities[reader].InboxPrefix], subject)
		}
	}
}

func TestProgramsStoppedKeepsObservationAliveAndCleansEveryHook(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{})
	for _, row := range []struct {
		name                  string
		audit, early, refused bool
	}{
		{name: "normal"},
		{name: "audit", audit: true},
		{name: "early", early: true},
		{name: "early audit", audit: true, early: true},
		{name: "cleanup failure", refused: true},
		{name: "audit cleanup failure", audit: true, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			var view *DriverView
			var conn *nats.Conn
			var requests *jsapitap.Recorder
			var acknowledgements *nats.Subscription
			var spools []*ProcessSpool
			var stoppedAt time.Time
			var calls []string
			var observedAck string
			var lateWrite error
			finalized := false
			cleanup := func(name string) DriverHook {
				return func(ctx context.Context, v *DriverView) error {
					calls = append(calls, name)
					if name == "second observer" {
						return errors.Join(requests.Close(), acknowledgements.Unsubscribe())
					}
					if name != "first" {
						if row.refused && name == "same observer" {
							return errors.New("second cleanup failed")
						}
						return nil
					}
					stoppedAt = time.Now().UTC()
					if row.early {
						if _, err := v.Settle(ctx); err == nil {
							return errors.New("the early-ended workload unexpectedly has a settle")
						}
					}
					for _, spool := range spools {
						select {
						case <-spool.Done():
						default:
							return fmt.Errorf("%s was not fully spooled before programs_stopped", spool.InstanceID)
						}
						if problems := spool.Output().Problems(); len(problems) != 0 {
							return fmt.Errorf("%s has unfinished output: %v", spool.InstanceID, problems)
						}
					}
					if _, err := conn.RequestWithContext(ctx, "$JS.API.INFO", nil); err != nil {
						return fmt.Errorf("the observer could not request after program exit: %w", err)
					}
					if _, err := v.w.js.CreateStream(ctx, jetstream.StreamConfig{Name: "DRIVER_SHUTDOWN", Subjects: []string{"driver.shutdown"}}); err != nil {
						return err
					}
					consumer, err := v.w.js.CreateOrUpdateConsumer(ctx, "DRIVER_SHUTDOWN", jetstream.ConsumerConfig{
						Durable: "driver-shutdown", AckPolicy: jetstream.AckExplicitPolicy,
					})
					if err != nil {
						return err
					}
					if _, err := v.w.js.Publish(ctx, "driver.shutdown", []byte("shutdown")); err != nil {
						return err
					}
					batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
					if err != nil {
						return err
					}
					for message := range batch.Messages() {
						if err := message.DoubleAck(ctx); err != nil {
							return err
						}
					}
					if err := batch.Error(); err != nil {
						return err
					}
					ack, err := acknowledgements.NextMsgWithContext(ctx)
					if err != nil {
						return fmt.Errorf("no actual acknowledgement was observed after program exit: %w", err)
					}
					observedAck = ack.Subject
					if err := observerSettled(ctx, conn); err != nil {
						return err
					}
					if !slices.Contains(requests.Subjects()[observerInboxPrefix], "$JS.API.INFO") {
						return errors.New("the observer's request after program exit was not recorded")
					}
					if !row.audit || row.early {
						_, lateWrite = v.w.oc.Recorder.WriteEventPart(ctx, 0, []json.RawMessage{
							workloadRaw(workloadEventLine{At: time.Now().UTC(), Kind: "late_event", Value: nil}),
						})
					}
					if row.refused {
						v.w.driver().On(MomentProgramsStopped, func(context.Context, *DriverView) error {
							calls = append(calls, "late")
							return nil
						})
						return errors.New("first cleanup failed")
					}
					return nil
				}
			}
			tc := &driverTestCase{
				prepare: func(oc *ObserverContext) error {
					oc.Driver.On(MomentServersServe, func(ctx context.Context, v *DriverView) error {
						view = v
						var err error
						conn, err = v.ObserverConn(ctx)
						if err != nil {
							return err
						}
						requests, err = jsapitap.New(conn, observerInboxPrefix)
						if err != nil {
							return err
						}
						acknowledgements, err = conn.SubscribeSync("$JS.ACK.DRIVER_SHUTDOWN.driver-shutdown.>")
						return err
					})
					oc.Driver.On(MomentFirstGenerationsReady, func(_ context.Context, v *DriverView) error {
						for _, generation := range v.Generations() {
							spools = append(spools, generation.Spool)
						}
						if row.early {
							return errors.New("readiness observer failed")
						}
						return nil
					})
					oc.Driver.On(MomentProgramsStopped, cleanup("first"))
					oc.Driver.On(MomentProgramsStopped, cleanup("same observer"))
					return nil
				},
				second: func(oc *ObserverContext) error {
					oc.Driver.On(MomentProgramsStopped, cleanup("second observer"))
					return nil
				},
				finalize: func(*FinalizationInput) (FinalizerResult, error) {
					finalized = true
					if !conn.IsClosed() {
						return FinalizerResult{}, errors.New("the observer is still open in finalization")
					}
					return FinalizerResult{Verdict: VerdictPass}, nil
				},
			}
			runID := "driver-shutdown-" + strings.ReplaceAll(row.name, " ", "-")
			run := driverTestRun(ctx, t, runID, []string{ObserverCore, driverTestObserver, driverTestSecond}, tc, nil)
			if !row.early && !row.refused {
				driverTestUseRealListeners(t, run, binary)
			}
			if row.audit {
				driverTestAudit(run)
			}
			serverLog := filepath.Join(t.TempDir(), "nats-0.log")
			run.options.Servers[0].LogFile = serverLog
			end := run.run(ctx, t, runID)
			if !slices.Equal(calls, []string{"first", "same observer", "second observer"}) || len(spools) != 2 || observedAck == "" {
				t.Fatalf("shutdown ran %v over %d spools and observed ack %q; failures %s%s", calls, len(spools), observedAck, workloadRaw(end.Failures), storedProgramOutput(run.store, "listener-"))
			}
			if !conn.IsClosed() {
				t.Error("the observer remained open after shutdown")
			}
			if _, err := view.ObserverConn(ctx); err == nil {
				t.Error("the observer reopened after shutdown")
			}
			if (!row.audit || row.early) && (lateWrite == nil || !strings.Contains(lateWrite.Error(), "after the attempt's end began")) {
				t.Errorf("an ordinary event write in shutdown answered %v, want the recorder's ending refusal", lateWrite)
			}
			if row.early || row.refused {
				if end.Status != StatusIncomplete || finalized {
					t.Errorf("failed shutdown status %s, finalizer ran %t; failures %s", end.Status, finalized, workloadRaw(end.Failures))
				}
			} else {
				driverTestComplete(t, end)
				if !finalized {
					t.Error("the finalizer did not run after successful shutdown")
				}
			}
			if row.refused {
				// The audit drain and the shutdown evidence both stop the observers; the hooks' errors
				// belong to the one call that ran them.
				for _, detail := range []string{"first cleanup failed", "second cleanup failed", "outside an observer's Prepare"} {
					reported := 0
					for _, f := range end.Failures {
						if f.Kind == "workload" && strings.Contains(f.Detail, detail) {
							reported++
						}
					}
					if reported != 1 {
						t.Errorf("shutdown failure %q is in %d workload failures, want 1: %s", detail, reported, workloadRaw(end.Failures))
					}
				}
			}
			var shutdown driverHooksRecord
			var storedLog bool
			for _, artifact := range end.Execution.Artifacts {
				if artifact.Path == filepath.Base(serverLog) {
					storedLog = true
				}
				if artifact.Path != "driver-programs-stopped.json" {
					continue
				}
				raw, err := run.store.ReadObject(ctx, artifact.Object, artifact.ObjectGeneration)
				if err != nil || json.Unmarshal(raw, &shutdown) != nil {
					t.Fatalf("the shutdown hook artifact is not readable JSON: %v", err)
				}
			}
			if !storedLog || shutdown.Moment != MomentProgramsStopped || len(shutdown.Hooks) != 3 || shutdown.StartedAt.After(stoppedAt) {
				t.Errorf("shutdown artifact %+v, server log stored %t; want every cleanup hook and the log on every path", shutdown, storedLog)
			}
			observer, ok := driverTestProgram(t, end, ProgramObserver)
			if !ok || observer["ended_at"] == nil {
				t.Errorf("the final program map does not record the observer's close: %+v", observer)
			}
		})
	}
}

// storedProgramOutput is every output part the run's spools stored for the instances whose ids
// start with prefix, each after its object name, for a failure message: a program that ended before
// readiness says why only there.
func storedProgramOutput(store memoryStore, prefix string) string {
	store.mu.Lock()
	defer store.mu.Unlock()
	var names []string
	for name := range store.objects {
		if strings.Contains(name, "output/"+prefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "\n%s:\n%s", name, store.objects[name].data)
	}
	return b.String()
}

// Knob session_plugins gives schedule session n the offer's entry at n modulo its length, and each
// registration a listener takes names it: the sessions' starts, the scheduled registrations of the
// sessions the second step carries, and the churned session's start again in each step. The record's
// ledger and each phase's offered labels name the same pairs.
func TestSessionPluginsFollowEachScheduleSessionThroughCarryAndChurn(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pi, claude := sessionPlugin{Plugin: "@sjawhar/pi-envoy", PluginVersion: "16.12.1"}, sessionPlugin{Plugin: "@sjawhar/claude-envoy", PluginVersion: "1.0.0"}
	want := map[string]sessionPlugin{scheduleSessionID(0): pi, scheduleSessionID(1): claude, scheduleSessionID(2): pi}
	type taken struct {
		session string
		plugin  sessionPlugin
		at      time.Time
	}
	var mu sync.Mutex
	var registrations []taken
	var rec DriverRecord
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentBeforeEndStop, func(_ context.Context, v *DriverView) error {
			rec = v.Record()
			return nil
		})
		return nil
	}}
	run := driverTestRun(ctx, t, "driver-session-plugins", []string{ObserverCore, driverTestObserver}, tc, nil)
	driverTestSecondPhase(run)
	run.effective.Run.Knobs = map[string]any{sessionPluginsKnob: []any{
		map[string]any{"plugin": pi.Plugin, "plugin_version": pi.PluginVersion},
		map[string]any{"plugin": claude.Plugin, "plugin_version": claude.PluginVersion},
	}}
	run.options.Schedule = driverTestSchedule(Schedule{
		Churn:         []ProfileChurn{{At: 500 * time.Millisecond, Session: 0}},
		Registrations: []ProfileRegistration{{At: 200 * time.Millisecond, Session: 1, Topics: 1}, {At: 200 * time.Millisecond, Session: 2, Topics: 1}},
	})
	run.rig.beforeSubscribe = func(_ *http.Request, body listenerwire.SubscribeRequest) error {
		mu.Lock()
		defer mu.Unlock()
		registrations = append(registrations, taken{body.SessionID, sessionPlugin{Plugin: body.Plugin, PluginVersion: body.PluginVersion}, time.Now().UTC()})
		return nil
	}
	end := run.run(ctx, t, "driver-session-plugins")
	driverTestComplete(t, end)

	var phases []struct {
		StartedAt time.Time        `json:"started_at"`
		EndedAt   time.Time        `json:"ended_at"`
		Sessions  stepSessions     `json:"sessions"`
		Stops     []StopTranscript `json:"session_stops"`
		Offered   []OfferedLabel   `json:"offered_labels"`
	}
	if err := json.Unmarshal(end.Phases, &phases); err != nil || len(phases) != 2 {
		t.Fatalf("the record's phases are %s (%v), want two steps", end.Phases, err)
	}
	if carried := phases[1].Sessions; carried.Carried != 3 || carried.Started != 0 {
		t.Fatalf("the second step came by its sessions as %+v, want all 3 carried", carried)
	}
	mu.Lock()
	seen := slices.Clone(registrations)
	mu.Unlock()
	for _, r := range seen {
		if r.plugin != want[r.session] {
			t.Errorf("the listener took a registration of %s naming %+v, want %+v", r.session, r.plugin, want[r.session])
		}
	}
	within := func(session string, from, to time.Time) bool {
		return slices.ContainsFunc(seen, func(r taken) bool { return r.session == session && r.at.After(from) && r.at.Before(to) })
	}
	for _, id := range []string{scheduleSessionID(1), scheduleSessionID(2)} {
		if !within(id, phases[1].StartedAt, phases[1].EndedAt) {
			t.Errorf("carried session %s made no registration the listener took in the second step %v to %v", id, phases[1].StartedAt, phases[1].EndedAt)
		}
	}
	for i, phase := range phases {
		if len(phase.Stops) != 1 || phase.Stops[0].SessionID != scheduleSessionID(0) {
			t.Fatalf("step %d stopped %+v, want the churn of %s", i, phase.Stops, scheduleSessionID(0))
		}
		if !within(scheduleSessionID(0), phase.Stops[0].Delete.AnsweredAt, phase.EndedAt) {
			t.Errorf("step %d's churned session made no registration after its stop at %v", i, phase.Stops[0].Delete.AnsweredAt)
		}
		for label, values := range map[string][]string{"plugin": {claude.Plugin, pi.Plugin}, "plugin_version": {claude.PluginVersion, pi.PluginVersion}} {
			if !slices.ContainsFunc(phase.Offered, func(o OfferedLabel) bool {
				return o.Metric == "envoy_registrations_total" && o.Label == label && slices.Equal(o.Values, values)
			}) {
				t.Errorf("step %d offered labels %+v, want envoy_registrations_total %s %v", i, phase.Offered, label, values)
			}
		}
	}
	if len(rec.Ledger.Sessions) != 3 {
		t.Fatalf("the ledger holds sessions %+v, want the run's 3", rec.Ledger.Sessions)
	}
	for _, sess := range rec.Ledger.Sessions {
		if got := (sessionPlugin{Plugin: sess.Plugin, PluginVersion: sess.PluginVersion}); got != want[sess.SessionID] {
			t.Errorf("the ledger names session %s's plugin %+v, want %+v", sess.SessionID, got, want[sess.SessionID])
		}
	}
}

// A hook pauses the registrations of real sessions on real listeners: the pause returns once each
// registration sent before it has its answer recorded, none begins while it holds, and the sessions'
// keep-alive registrations go on once it resumes. A run with no session driver yet refuses a pause.
func TestTheDriverPausesRealSessionRegistrationsAndResumesThem(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var absentErr error
	var pausedAt, resumedAt time.Time
	var registrations []RegistrationTranscript
	var before, during int
	tc := &driverTestCase{prepare: func(oc *ObserverContext) error {
		oc.Driver.On(MomentServersServe, func(_ context.Context, v *DriverView) error {
			resume, err := v.PauseRegistrations()
			absentErr = err
			if resume != nil {
				resume()
				return errors.New("a run with no session driver returned a registration resume function")
			}
			return nil
		})
		oc.Driver.On(MomentBeforeEndStop, func(ctx context.Context, v *DriverView) error {
			resume, err := v.PauseRegistrations()
			if err != nil {
				return err
			}
			defer resume()
			pausedAt = time.Now().UTC()
			initial := v.Record().Ledger.Registrations
			before = len(initial)
			for _, registration := range initial {
				if registration.At.After(pausedAt) {
					return fmt.Errorf("the pause returned before registration %+v had its answer recorded", registration)
				}
			}
			if err := workloadSleep(ctx, 450*time.Millisecond); err != nil {
				return err
			}
			during = len(v.Record().Ledger.Registrations)
			resumedAt = time.Now().UTC()
			resume()
			for {
				registrations = v.Record().Ledger.Registrations
				if slices.ContainsFunc(registrations, func(r RegistrationTranscript) bool {
					return !r.SentAt.Before(resumedAt) && r.Status == http.StatusOK
				}) {
					return nil
				}
				if err := workloadSleep(ctx, 10*time.Millisecond); err != nil {
					return fmt.Errorf("no session registered after the driver resumed registrations: %w", err)
				}
			}
		})
		return nil
	}}
	run := driverTestRun(ctx, t, "driver-pause-registrations", []string{ObserverCore, driverTestObserver}, tc, nil)
	run.options.Schedule = func(_ ResolvedProfile, seed int64, _ time.Duration) (Schedule, error) {
		return Schedule{Seed: seed, Duration: time.Second, Sessions: []ProfileSession{
			{ID: 0, Topics: 1, AnswerPolicy: "done", RegistrationInterval: 100 * time.Millisecond},
			{ID: 1, Topics: 1, AnswerPolicy: "done", RegistrationInterval: 100 * time.Millisecond},
			{ID: 2, Topics: 1, AnswerPolicy: "done", RegistrationInterval: 100 * time.Millisecond},
		}}, nil
	}
	driverTestUseRealListeners(t, run, binary)
	end := run.run(ctx, t, "driver-pause-registrations")
	driverTestComplete(t, end)
	if absentErr == nil || !strings.Contains(absentErr.Error(), "no session driver") {
		t.Errorf("pausing before the run has sessions answered %v, want the named cause", absentErr)
	}
	if before < 3 || during != before || resumedAt.Sub(pausedAt) < 450*time.Millisecond {
		t.Errorf("the pause from %v to %v recorded %d then %d registrations, want at least 3 before and none added", pausedAt, resumedAt, before, during)
	}
	for _, registration := range registrations {
		if !registration.RequestRecorded || registration.SentAt.IsZero() || registration.At.Before(registration.SentAt) {
			t.Errorf("a real registration lacks its request/answer bracket: %+v", registration)
		}
		if !registration.SentAt.Before(pausedAt) && registration.SentAt.Before(resumedAt) {
			t.Errorf("a real registration began while the driver was paused: %+v", registration)
		}
	}
}
