package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const runTestDigest = "registry.example/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// runTestLoadRun is a whole load run: two listener replicas, the second generation of one that a
// rolling restart starts, Dispatch for the profile's question-map rate, and two events of R3.
const runTestLoadRun = `checks: [h-v-job]
driver: listener
executor: load
seed: 20261201
observers: [core]
builds:
  - program: listener
    digest: ` + runTestDigest + `
    before_counters: true
  - program: dispatch
    digest: ` + runTestDigest + `
    before_counters: true
programs:
  - program: listener
    machine_id: machine-0
    generations:
      - instance_id: machine-0-a
        address: 127.0.0.1:18080
        inbox_prefix: _INBOX.machine-0-a
        nats_user: listener-machine-0-a
      - instance_id: machine-0-b
        address: 127.0.0.1:18081
        inbox_prefix: _INBOX.machine-0-b
        nats_user: listener-machine-0-b
  - program: listener
    machine_id: machine-1
    generations:
      - instance_id: machine-1-a
        address: 127.0.0.1:18082
        inbox_prefix: _INBOX.machine-1-a
        nats_user: listener-machine-1-a
  - program: dispatch
    generations:
      - instance_id: dispatch-a
        address: 127.0.0.1:18090
        inbox_prefix: _INBOX.dispatch-a
        nats_user: dispatch-a
session_assignment:
  - machine_id: machine-0
    share: 0.5
  - machine_id: machine-1
    share: 0.5
phases:
  - name: one-times
    profile: provisional-measure-2026-12-01
    scale: "1"
    ramp: 2m
    duration: 30m
    events:
      - event: rolling_restart
        at: 10m
        machine_id: machine-0
        new_instance_id: machine-0-b
        messages_after_move: 200
      - event: kill_delivering_replica
        at: 20m
        machine_id: machine-1
        messages_after_move: 200
settle:
  bound: 2m
`

// The observer and the run rule a test registers, as side B registers its own: side A's code
// names neither.
const (
	runTestObserver  = "test_counters"
	runTestRule      = "test-run-rule"
	runTestRuleCheck = "test-run-rule-check"
	runTestRuleKnob  = "test_run_rule_marker"
)

// runTestRuleJudged is the checks of each run file the test rule judged.
var runTestRuleJudged struct {
	sync.Mutex
	checks [][]string
}

func init() {
	RegisterObserverImpl(testCountersObserver{})
	RegisterRunRule(runTestRule, func(rf *RunFile) bool {
		return slices.Contains(rf.Checks, runTestRuleCheck)
	}, func(rf *RunFile) error {
		runTestRuleJudged.Lock()
		runTestRuleJudged.checks = append(runTestRuleJudged.checks, slices.Clone(rf.Checks))
		runTestRuleJudged.Unlock()
		if rf.Knobs[runTestRuleKnob] != true {
			return fmt.Errorf("knobs.%s must be true for check %s", runTestRuleKnob, runTestRuleCheck)
		}
		return nil
	})
}

// testCountersObserver is an observer of another side: its finalizer judges each listener's
// shutdown relay end, which the listener writes on its stdout at its SIGTERM.
type testCountersObserver struct{}

func (testCountersObserver) Name() string { return runTestObserver }

func (testCountersObserver) Prepare(_ context.Context, oc *ObserverContext) error {
	if !slices.Contains(oc.Run.Observers, runTestObserver) || oc.Recorder == nil {
		return errors.New("prepared for a run that did not select it")
	}
	return nil
}

func (testCountersObserver) Finalizers() []Finalizer {
	return []Finalizer{{Name: "test_counters.shutdown_relay_end", Run: judgeShutdownRelayEnd}}
}

// judgeShutdownRelayEnd reads each listener's stdout from the store and fails a relay end whose
// open receipts lie above its bound. It fails as well where an end record already exists.
func judgeShutdownRelayEnd(ctx context.Context, in *FinalizationInput) (FinalizerResult, error) {
	store, ok := in.Store.(ObjectReader)
	if !ok {
		return FinalizerResult{}, errors.New("the attempt's store cannot be read")
	}
	for _, end := range []string{resultsObject, failedObject} {
		if _, err := store.ReadObject(ctx, end, ""); !errors.Is(err, ErrNotFound) {
			return FinalizerResult{Verdict: VerdictFail, Record: map[string]any{"end_record_before_finalizers": end}}, nil
		}
	}
	judged := 0
	for _, o := range in.Outputs {
		if o.Program != programListener {
			continue
		}
		stdout, err := ReconstructStream(ctx, store, o.Streams[0])
		if err != nil {
			return FinalizerResult{}, err
		}
		open, bound, found := 0, 0, false
		for line := range strings.Lines(string(stdout)) {
			if _, err := fmt.Sscanf(line, "relay_end open_receipts=%d bound=%d", &open, &bound); err == nil {
				found = true
			}
		}
		record := map[string]any{"instance_id": o.InstanceID, "open_receipts": open, "bound": bound}
		if !found || open > bound {
			return FinalizerResult{Verdict: VerdictFail, Record: record}, nil
		}
		judged++
	}
	if judged == 0 {
		return FinalizerResult{Verdict: VerdictFail, Record: map[string]any{"listeners": 0}}, nil
	}
	return FinalizerResult{Verdict: VerdictPass, Record: map[string]any{"listeners": judged}}, nil
}

// shutdownWorkload starts one listener stand-in that writes its relay end, with open open
// receipts, at its SIGTERM.
type shutdownWorkload struct{ open int }

func (w shutdownWorkload) Run(ctx context.Context, rec *AttemptRecorder) (LoadOutcome, error) {
	script := fmt.Sprintf(`trap 'printf "relay_end open_receipts=%d bound=2\n"; exit 0' TERM
printf 'ready\n'
while :; do sleep 0.05; done`, w.open)
	spool, err := rec.StartChild(ctx, programListener, "machine-0-a", exec.Command("/bin/sh", "-c", script))
	if err != nil {
		return LoadOutcome{}, err
	}
	// The stand-in writes ready once its trap is set.
	deadline := time.Now().Add(30 * time.Second)
	for spool.Output().Streams[0].Bytes == 0 {
		if time.Now().After(deadline) {
			return LoadOutcome{}, errors.New("the listener stand-in did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return LoadOutcome{LoadOffered: true, WorkloadCutAt: time.Now().UTC()}, nil
}

func runTestFile(t *testing.T, text string) *RunFile {
	t.Helper()
	rf, err := ParseRunFile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return rf
}

func runTestYAML(t *testing.T, rf *RunFile) string {
	t.Helper()
	data, err := yaml.Marshal(rf)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestARunFileNamesItsBuildsPhasesEventsAndFault(t *testing.T) {
	t.Parallel()

	t.Run("a whole run file is applied with its defaults", func(t *testing.T) {
		t.Parallel()
		eff, err := ValidateRunFile(runTestFile(t, runTestLoadRun), nil)
		if err != nil {
			t.Fatal(err)
		}
		if eff.Executor != ExecutorLoad || eff.Run.Driver != DriverListener || eff.Run.Variant != VariantNormal || eff.Run.ObserverServer != "nats-0" || !eff.Dispatch {
			t.Errorf("defaults: executor %s driver %s variant %s observer server %s dispatch %v", eff.Executor, eff.Run.Driver, eff.Run.Variant, eff.Run.ObserverServer, eff.Dispatch)
		}
		if !slices.Equal(eff.Observers, []string{ObserverCore}) || eff.ObserversOverride != nil {
			t.Errorf("observers %v, override %v; want [core] and none", eff.Observers, eff.ObserversOverride)
		}
		if want := DefaultLoadBuildAllowance + 2*time.Minute + 32*time.Minute; eff.Duration != want {
			t.Errorf("duration %s, want %s", eff.Duration, want)
		}
		if len(eff.Builds) != 2 || eff.Builds[0].Digest != runTestDigest || !eff.Builds[0].BeforeCounters {
			t.Errorf("builds %+v", eff.Builds)
		}
		if len(eff.Phases) != 1 || len(eff.Phases[0].Profiles) != 1 || eff.Phases[0].QuestionMapPerS <= 0 {
			t.Fatalf("phases %+v", eff.Phases)
		}
		events := eff.Phases[0].Events
		if len(events) != 2 || events[0].Name != "rolling_restart" || events[0].At != 10*time.Minute || events[0].Phase != "one-times" || events[1].Params["machine_id"] != "machine-1" {
			t.Errorf("events %+v", events)
		}
	})

	t.Run("each broken rule is refused", func(t *testing.T) {
		t.Parallel()
		rows := []struct {
			name, want string
			mutate     func(*RunFile)
		}{
			{"a session with no assigned listener", "so a session would have no assigned listener replica", func(rf *RunFile) {
				rf.Sessions = rf.Sessions[:1]
			}},
			{"a session share of a machine no listener runs", "names no listener replica of programs", func(rf *RunFile) {
				rf.Sessions[1].MachineID = "machine-9"
			}},
			{"no session assignment", "a session with no assigned listener replica is refused", func(rf *RunFile) {
				rf.Sessions = nil
			}},
			{"a listener without its machine id", "a listener needs its machine_id", func(rf *RunFile) {
				rf.Programs[1].MachineID = ""
			}},
			{"a generation without its instance id", "a generation needs its instance_id", func(rf *RunFile) {
				rf.Programs[2].Generations[0].InstanceID = ""
			}},
			{"an instance id with whitespace", "holds whitespace", func(rf *RunFile) {
				rf.Programs[1].Generations[0].InstanceID = "machine 1 a"
			}},
			{"a duplicate instance id", `instance_id "machine-0-a" is a duplicate`, func(rf *RunFile) {
				rf.Programs[1].Generations[0].InstanceID = "machine-0-a"
			}},
			{"a shared address", `address "127.0.0.1:18080" is a duplicate`, func(rf *RunFile) {
				rf.Programs[2].Generations[0].Address = "127.0.0.1:18080"
			}},
			{"an address that is not loopback", "is not a loopback host and port", func(rf *RunFile) {
				rf.Programs[2].Generations[0].Address = "192.0.2.1:18090"
			}},
			{"a program without its own nats user", "no nats_user of its own", func(rf *RunFile) {
				rf.Programs[2].Generations[0].NATSUser = ""
			}},
			{"a nats user of another generation", `nats_user "listener-machine-0-a" is a duplicate`, func(rf *RunFile) {
				rf.Programs[1].Generations[0].NATSUser = "listener-machine-0-a"
			}},
			{"an unknown event", `event "no_such_event" is not in the catalogues`, func(rf *RunFile) {
				rf.Phases[0].Events[0].Event = "no_such_event"
			}},
			{"the driver's own end as an event", "never an event of a run file", func(rf *RunFile) {
				rf.Phases[0].Events[0] = PhaseEvent{Event: "run_end_stop", At: "1m", Params: map[string]any{}}
			}},
			{"an event after its phase", "is not a time inside the phase", func(rf *RunFile) {
				rf.Phases[0].Events[1].At = "40m"
			}},
			{"a rolling restart to no later generation", "is not a later generation of machine machine-0", func(rf *RunFile) {
				rf.Phases[0].Events[0].Params["new_instance_id"] = "machine-0-a"
			}},
			{"a kill of the observer server", "the observer_server, is refused", func(rf *RunFile) {
				rf.Phases[0].Events = append(rf.Phases[0].Events, PhaseEvent{Event: "kill_nats_server", At: "15m", Params: map[string]any{"server": "nats-0", "down_for": "30s"}})
			}},
			{"an unknown fault", `fault "no_such_fault" has no maker`, func(rf *RunFile) {
				rf.Phases[0].Fault = &PhaseFault{Fault: "no_such_fault", Params: map[string]any{}}
			}},
			{"a fault whose build lacks its tag", "count_at_send needs a listener build with tags: [envoyharnessfault]", func(rf *RunFile) {
				rf.Phases[0].Fault = &PhaseFault{Fault: "count_at_send", Params: map[string]any{"absent_share": 0.1}}
			}},
			{"an unknown observer", `observer "no_such_observer" is not registered`, func(rf *RunFile) {
				rf.Observers = []string{ObserverCore, "no_such_observer"}
			}},
			{"a missing seed", "seed is required", func(rf *RunFile) {
				rf.Seed = 0
			}},
			{"a build of an unknown program", `unknown program "relay"`, func(rf *RunFile) {
				rf.Builds = append(rf.Builds, RunBuild{Program: "relay", Digest: runTestDigest})
			}},
			{"a program with no build", "program dispatch has no build", func(rf *RunFile) {
				rf.Builds = rf.Builds[:1]
			}},
			{"an unknown profile version", `unknown version "no-such-version"`, func(rf *RunFile) {
				rf.Phases[0].Profile = "no-such-version"
			}},
			{"an unknown axis", `unknown axis "no_such_axis"`, func(rf *RunFile) {
				rf.Phases[0].Axes = map[string]float64{"no_such_axis": 2}
			}},
			{"a scale beside steps", "scale is refused beside steps", func(rf *RunFile) {
				rf.Phases[0].Steps, rf.Phases[0].StepDuration, rf.Phases[0].Duration = []float64{1, 2}, "5m", ""
			}},
			{"must_pass beside expect_fail", "must_pass is refused beside a non-empty expect_fail", func(rf *RunFile) {
				rf.MustPass, rf.ExpectFail = true, []string{"job.cluster"}
			}},
		}
		for _, row := range rows {
			rf := runTestFile(t, runTestLoadRun)
			row.mutate(rf)
			if _, err := ValidateRunFile(rf, nil); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("%s: %v, want a refusal naming %q", row.name, err, row.want)
			}
		}
		if _, err := ParseRunFile([]byte(runTestLoadRun + "no_such_field: 1\n")); err == nil || !strings.Contains(err.Error(), "no_such_field") {
			t.Errorf("a field the README does not name: %v, want a refusal naming it", err)
		}
	})

	t.Run("-observers selects a registered observer, and the record keeps it", func(t *testing.T) {
		t.Parallel()
		override := []string{ObserverCore, runTestObserver}
		eff, err := ValidateRunFile(runTestFile(t, runTestLoadRun), override)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(eff.Observers, override) || !slices.Equal(eff.ObserversOverride, override) {
			t.Errorf("observers %v, override %v; want both %v", eff.Observers, eff.ObserversOverride, override)
		}
		meta, err := eff.Meta("loadtest/envoyload/runs/test.yaml", []byte(runTestLoadRun))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(meta.Observers, override) || !slices.Equal(meta.ObserversOverride, override) || !reflect.DeepEqual(meta.Effective["observers"], []any{ObserverCore, runTestObserver}) {
			t.Errorf("the record's observers %v, override %v, effective %v", meta.Observers, meta.ObserversOverride, meta.Effective["observers"])
		}
		if _, err := ValidateRunFile(runTestFile(t, runTestLoadRun), []string{ObserverCore, "no_such_observer"}); err == nil || !strings.Contains(err.Error(), `observer "no_such_observer" is not registered`) {
			t.Errorf("-observers with an unknown observer: %v, want a refusal", err)
		}

		path := filepath.Join(t.TempDir(), "run.yaml")
		if err := os.WriteFile(path, []byte(runTestLoadRun), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := RunCommand([]string{"-run", path, "-dry-run", "-observers", "core," + runTestObserver}); err != nil {
			t.Errorf("envoy-run -dry-run -observers core,%s: %v", runTestObserver, err)
		}
		if err := RunCommand([]string{"-run", path, "-dry-run", "-observers", "core,no_such_observer"}); err == nil || !strings.Contains(err.Error(), "no_such_observer") {
			t.Errorf("envoy-run -dry-run with an unknown observer: %v, want a refusal", err)
		}
	})

	t.Run("a registered rule judges its check's run files and no other", func(t *testing.T) {
		t.Parallel()
		ruled := runTestFile(t, runTestLoadRun)
		ruled.Checks = []string{runTestRuleCheck}
		if _, err := ValidateRunFile(ruled, nil); err == nil || !strings.Contains(err.Error(), "run rule "+runTestRule) {
			t.Errorf("a run file of the rule's check that breaks it: %v, want a refusal naming the rule", err)
		}
		ruled.Knobs = map[string]any{runTestRuleKnob: true}
		if _, err := ValidateRunFile(ruled, nil); err != nil {
			t.Errorf("a run file of the rule's check that keeps it: %v", err)
		}
		if _, err := ValidateRunFile(runTestFile(t, runTestLoadRun), nil); err != nil {
			t.Errorf("a run file of another check, without the rule's knob: %v", err)
		}
		runTestRuleJudged.Lock()
		defer runTestRuleJudged.Unlock()
		if len(runTestRuleJudged.checks) == 0 {
			t.Error("the rule judged no run file")
		}
		for _, checks := range runTestRuleJudged.checks {
			if !slices.Contains(checks, runTestRuleCheck) {
				t.Errorf("the rule judged a run file of checks %v", checks)
			}
		}
	})

	t.Run("an observer's finalizer judges the shutdown evidence through the results hook", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			open   int
			status string
		}{
			{"valid", 1, StatusComplete},
			{"invalid", 5, StatusIncomplete},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				eff, err := ValidateRunFile(runTestFile(t, runTestLoadRun), []string{ObserverCore, runTestObserver})
				if err != nil {
					t.Fatal(err)
				}
				meta, err := eff.Meta("loadtest/envoyload/runs/test.yaml", []byte(runTestLoadRun))
				if err != nil {
					t.Fatal(err)
				}
				run := "shutdown-" + row.name
				store := newMemoryStore().at(AttemptPrefix("folder", run, "pod-1"))
				rec := testRecorder(store, run, "pod-1", time.Now().UTC(), ExecutorLoad)
				rec.Run = meta
				a := &runAttempt{
					eff:     eff,
					rec:     rec,
					workDir: t.TempDir(),
					bound:   20 * time.Second,
					fetch: func(_ context.Context, program, _, out string) error {
						return os.WriteFile(out, []byte("the binary of "+program), 0o755)
					},
					workload: func(context.Context, *ObserverContext) (LoadWorkload, error) {
						return shutdownWorkload{open: row.open}, nil
					},
				}
				end, err := a.run(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if end.Status != row.status {
					t.Fatalf("status %s (failures %+v), want %s", end.Status, end.Failures, row.status)
				}
				if names := stepNames(end.Finalization); slices.Index(names, "finalizers") < 0 || slices.Index(names, "finalizers") > slices.Index(names, "write_results") {
					t.Errorf("finalization order %v: the finalizers run before the record is written", names)
				}
				if len(end.Finalizers) != 2 || end.Finalizers[0].Observer != ObserverCore || end.Finalizers[0].Verdict != VerdictPass || end.Finalizers[1].Observer != runTestObserver {
					t.Fatalf("finalizers %+v, want core's then %s's", end.Finalizers, runTestObserver)
				}
				judged := end.Finalizers[1]
				stored := storedEnd(t, store, resultsObject)
				switch row.status {
				case StatusComplete:
					if judged.Verdict != VerdictPass || len(end.Failures) != 0 {
						t.Errorf("valid shutdown evidence: verdict %s, failures %+v", judged.Verdict, end.Failures)
					}
				default:
					if judged.Verdict != VerdictFail || judged.Record["open_receipts"] != row.open || !slices.Contains(failureKinds(end.Failures), "finalizer") {
						t.Errorf("invalid shutdown evidence: verdict %s record %v failures %+v; want a failed finalizer that prevents complete", judged.Verdict, judged.Record, end.Failures)
					}
				}
				if stored.Status != row.status || !slices.Equal(stored.Run.ObserversOverride, []string{ObserverCore, runTestObserver}) {
					t.Errorf("results.json status %s, observers override %v", stored.Status, stored.Run.ObserversOverride)
				}
				if _, err := store.ReadObject(ctx, failedObject, ""); !errors.Is(err, ErrNotFound) {
					t.Errorf("failed.json beside results.json: %v", err)
				}
			})
		}
	})

	t.Run("the committed baseline run file", func(t *testing.T) {
		t.Parallel()
		data, err := os.ReadFile("runs/h-v-job-9c715778.yaml")
		if err != nil {
			t.Fatal(err)
		}
		eff, err := ValidateRunFile(runTestFile(t, string(data)), nil)
		if err != nil {
			t.Fatal(err)
		}
		const baseline = "ghcr.io/cybermonklabs/legion/envoy@sha256:2430ff9ba93d623bf9cd22ff89f3fe580ab14451f297771187e7119816fcf60a"
		for _, b := range eff.Builds {
			if b.Digest != baseline || !b.BeforeCounters || b.Commit != "" {
				t.Errorf("build %+v, want the 9c715778 image by digest, before_counters", b)
			}
		}
		if !slices.Equal(eff.Run.Checks, []string{"h-v-job"}) || eff.Run.Seed != 20261201 || !slices.Equal(eff.Observers, []string{ObserverCore}) || len(eff.Phases) != 1 || eff.Phases[0].Duration != 10*time.Minute || eff.Phases[0].Profiles[0].Version != "provisional-measure-2026-12-01" || eff.Phases[0].Profiles[0].Scale != "1" {
			t.Errorf("the run %+v", eff)
		}
		if _, err := RenderJobManifest(jobTestOptions(string(data))); err != nil {
			t.Errorf("the render of the committed run file: %v", err)
		}
	})
}

func TestTheRendererRefusesAControlOrFlagOnAnImageDigest(t *testing.T) {
	t.Parallel()
	if _, err := RenderJobManifest(jobTestOptions(runTestLoadRun)); err != nil {
		t.Fatalf("a run by digest: %v", err)
	}
	for _, row := range []struct {
		field  string
		mutate func(*RunBuild)
	}{
		{"tags", func(b *RunBuild) { b.Tags = []string{faultBuildTag} }},
		{"ldflags", func(b *RunBuild) { b.LDFlags = []string{"-s"} }},
		{"flags", func(b *RunBuild) { b.Flags = map[string]string{"maxWindowBuild": "5s"} }},
		{"controls", func(b *RunBuild) { b.Controls = []string{"controls/h-v-memory-gcsys.patch"} }},
	} {
		rf := runTestFile(t, runTestLoadRun)
		row.mutate(&rf.Builds[0])
		if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err == nil || !strings.Contains(err.Error(), "need a build from a commit, not a digest") {
			t.Errorf("%s on a digest build: %v, want a refusal", row.field, err)
		}
		rf.Builds[0].Digest, rf.Builds[0].Commit = "", testHarnessCommit
		if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err != nil {
			t.Errorf("%s on a build from a commit: %v", row.field, err)
		}
	}
}

func TestARunWithAQuestionMapRateRunsDispatch(t *testing.T) {
	t.Parallel()
	withoutDispatch := func(rf *RunFile) {
		rf.Builds = slices.DeleteFunc(rf.Builds, func(b RunBuild) bool { return b.Program == programDispatch })
		rf.Programs = slices.DeleteFunc(rf.Programs, func(p RunProgram) bool { return p.Program == programDispatch })
	}

	on, err := ValidateRunFile(runTestFile(t, runTestLoadRun), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !on.Dispatch || on.Phases[0].QuestionMapPerS <= 0 {
		t.Errorf("the profile's question-map rate %g with Dispatch %v, want a rate and Dispatch", on.Phases[0].QuestionMapPerS, on.Dispatch)
	}

	off := runTestFile(t, runTestLoadRun)
	off.Dispatch = DispatchOff
	withoutDispatch(off)
	if _, err := ValidateRunFile(off, nil); err == nil || !strings.Contains(err.Error(), "dispatch: off is refused: phase one-times has a question-map rate") {
		t.Errorf("dispatch: off at a question-map rate: %v, want a refusal", err)
	}
	if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, off))); err == nil || !strings.Contains(err.Error(), "dispatch: off is refused") {
		t.Errorf("the render of dispatch: off at a question-map rate: %v, want a refusal", err)
	}

	off.Phases[0].Axes = map[string]float64{questionMapAxis: 0}
	eff, err := ValidateRunFile(off, nil)
	if err != nil {
		t.Fatalf("dispatch: off with no question-map rate: %v", err)
	}
	if eff.Dispatch || eff.Phases[0].QuestionMapPerS != 0 || eff.Phases[0].Profiles[0].Axes.QuestionMapPerS.Value != 0 {
		t.Errorf("dispatch %v, rate %g, profile's rate %g; want no Dispatch and no rate", eff.Dispatch, eff.Phases[0].QuestionMapPerS, eff.Phases[0].Profiles[0].Axes.QuestionMapPerS.Value)
	}
	if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, off))); err != nil {
		t.Errorf("the render of dispatch: off with no question-map rate: %v", err)
	}

	listed := runTestFile(t, runTestLoadRun)
	listed.Dispatch = DispatchOff
	listed.Phases[0].Axes = map[string]float64{questionMapAxis: 0}
	if _, err := ValidateRunFile(listed, nil); err == nil || !strings.Contains(err.Error(), "dispatch: off runs no Dispatch") {
		t.Errorf("dispatch: off with Dispatch listed: %v, want a refusal", err)
	}

	missing := runTestFile(t, runTestLoadRun)
	withoutDispatch(missing)
	if _, err := ValidateRunFile(missing, nil); err == nil || !strings.Contains(err.Error(), "dispatch: on runs Dispatch") {
		t.Errorf("a question-map rate with no Dispatch build or program: %v, want a refusal", err)
	}

	unknown := runTestFile(t, runTestLoadRun)
	unknown.Dispatch = "sometimes"
	if _, err := ValidateRunFile(unknown, nil); err == nil || !strings.Contains(err.Error(), `dispatch "sometimes" is not on or off`) {
		t.Errorf("dispatch: sometimes: %v, want a refusal", err)
	}
}

func TestTheRunFileRefusesAnUnknownDriver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		driver string
		ok     bool
	}{
		{"", true},
		{DriverListener, true},
		{"native", false},
		{"bogus", false},
	} {
		rf := runTestFile(t, runTestLoadRun)
		rf.Driver = row.driver
		eff, err := ValidateRunFile(rf, nil)
		switch {
		case row.ok && (err != nil || eff.Run.Driver != DriverListener):
			t.Errorf("driver %q: %v, want the listener driver", row.driver, err)
		case !row.ok && (err == nil || !strings.Contains(err.Error(), fmt.Sprintf("driver %q is refused", row.driver))):
			t.Errorf("driver %q: %v, want a refusal", row.driver, err)
		}
		if !row.ok {
			if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err == nil || !strings.Contains(err.Error(), "driver") {
				t.Errorf("the render of driver %q: %v, want a refusal", row.driver, err)
			}
		}
	}
}

func runTestJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func loadResultsSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("testdata/results-v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

// schemaAt is the schema node at path from the root.
func schemaAt(t *testing.T, schema map[string]any, path ...string) map[string]any {
	t.Helper()
	node := schema
	for _, p := range path {
		next, ok := node[p].(map[string]any)
		if !ok {
			t.Fatalf("results-v1.schema.json has no %s", strings.Join(path, "."))
		}
		node = next
	}
	return node
}

// schemaFields is a node's properties, with those of each allOf it refers to, and its own
// required names.
func schemaFields(t *testing.T, schema, node map[string]any) (props map[string]bool, required []string) {
	t.Helper()
	props = map[string]bool{}
	for name := range node["properties"].(map[string]any) {
		props[name] = true
	}
	for _, r := range node["required"].([]any) {
		required = append(required, r.(string))
	}
	all, _ := node["allOf"].([]any)
	for _, a := range all {
		ref := strings.TrimPrefix(a.(map[string]any)["$ref"].(string), "#/")
		inherited, _ := schemaFields(t, schema, schemaAt(t, schema, strings.Split(ref, "/")...))
		for name := range inherited {
			props[name] = true
		}
	}
	return props, required
}

// jsonFieldNames is the JSON names of a struct's fields, those of an embedded struct among them.
func jsonFieldNames(typ reflect.Type) []string {
	var names []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		if f.Anonymous {
			names = append(names, jsonFieldNames(f.Type)...)
			continue
		}
		names = append(names, strings.Split(f.Tag.Get("json"), ",")[0])
	}
	return names
}

func TestTheRunRecordHoldsEveryCountAndTimeOfR3(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := start.Add(d); return &v }
	num := func(v float64) *float64 { return &v }
	latency := func(n int, p50, p99, peak float64) LatencySummary {
		return LatencySummary{Count: n, P50MS: num(p50), P99MS: num(p99), MaxMS: num(peak)}
	}
	answers := func(n int, p50 float64) AnswerSummary {
		return AnswerSummary{LatencySummary: latency(n, p50, 4*p50, 9*p50), ByStatus: map[string]int{"200": n - 1, "transport_error": 1}}
	}
	streamBytes := uint64(9_600_000)
	memory, endMemory := uint64(512<<20), uint64(480<<20)
	instance := "machine-0-a"
	want := R3Summary{
		Phases: []R3Phase{{
			Name: "one-times",
			Offered: &OfferedMeasures{
				LiveSessions: 400, SessionStartsAndEndsPerMin: OfferedTurnover{Starts: 12, Ends: 12},
				StoredPerSByFamily: map[string]float64{"direct": 40}, RecipientsPerMessageByKind: map[string]float64{"session": 1.4},
				RegistrationsPerS: 2, TopicsPerSession: 3, RolesHeld: 20, RoleSendsPerS: 1.5,
				WebhookDeliveriesPerS: map[string]map[string]float64{"github": {"issues": 0.4}}, Burst: 1.5, QuestionMapPerS: 85,
			},
			Counts: &StorageToReceiptSummary{
				Stored: 1200, Eligible: 4800, Delivered: 4790, DeliveredTwice: 3, Lost: 0, Absent: 10, Gaps: 2,
				StorageToReceipt: latency(4790, 12, 80, 140),
			},
			Answers:                 &R3Answers{SendDirect: answers(600, 8), SendRole: answers(300, 9), Publish: answers(900, 11), Webhook: answers(240, 30)},
			KVWritesPerS:            map[string]float64{"envoy_census": 4.5},
			StreamBytesRead:         &streamBytes,
			StreamBytesPerDelivered: num(2004.2),
		}},
		ReconnectAll:          []R3ReconnectAll{{Sessions: 400, CurrentAgain: latency(400, 900, 2400, 3100), NotCurrent: 0}},
		KillDeliveringReplica: []R3ReplicaKill{{MachineID: "machine-1", InstanceID: "machine-1-a", KilledAt: at(20 * time.Minute), MovedSessions: 200, MessagesAfterMove: 200, NextDelivery: latency(200, 1100, 2900, 3300), NoDelivery: 0}},
		KillNATSServer:        []R3ServerKill{{Server: "nats-2", KilledAt: at(25 * time.Minute), RestartedAt: at(25*time.Minute + 30*time.Second), StreamAcceptsAgainMS: num(1800)}},
		RevokeCredential: []R3RevokeCredential{{Sessions: []R3RevokedSession{{
			SessionID: "session-7", RevokedAt: *at(28 * time.Minute),
			LastMessageByPath: R3LastMessages{Direct: at(28*time.Minute - time.Second), Role: at(28*time.Minute - 2*time.Second), Topic: at(28*time.Minute - 3*time.Second)},
		}}}},
		ConsumerReads: &R3ConsumerReads{IntervalS: 10, Reads: 180, Missed: 0, FirstAt: at(2 * time.Minute), LastAt: at(32 * time.Minute), MaxGapS: num(10.4)},
		Processes: []R3Process{{
			Name: "listener", Kind: "program", InstanceID: &instance, MemorySource: "rss",
			ProcessResourceSummary: ProcessResourceSummary{PeakMemoryBytes: &memory, EndMemoryBytes: &endMemory, PeakCPUCores: num(1.2), EndCPUCores: num(0.3), CPUSeconds: num(640)},
		}},
	}
	events := map[string]any{
		"reconnect_all":           want.ReconnectAll,
		"kill_delivering_replica": want.KillDeliveringReplica,
		"kill_nats_server":        want.KillNATSServer,
		"revoke_credential":       want.RevokeCredential,
	}
	record := EndRecord{
		Schema: ResultsSchema, RunID: "r3", Status: StatusComplete, Failures: []FailureRecord{},
		Execution: ExecutionRecord{Executor: ExecutorLoad}, LoadOffered: true,
		LoadSections: &LoadSections{
			Phases:        runTestJSON(t, want.Phases),
			Events:        runTestJSON(t, events),
			ConsumerReads: runTestJSON(t, want.ConsumerReads),
			Processes:     runTestJSON(t, want.Processes),
		},
	}

	// The judge reads results.json: the sections sit at the schema's paths of the record.
	data := runTestJSON(t, record)
	var top map[string]any
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"phases", "events", "consumer_reads", "processes"} {
		if _, ok := top[key]; !ok {
			t.Errorf("results.json has no %s", key)
		}
	}
	var read EndRecord
	if err := json.Unmarshal(data, &read); err != nil {
		t.Fatal(err)
	}
	got, err := SummarizeR3(read)
	if err != nil {
		t.Fatal(err)
	}
	if missing := got.Missing(); len(missing) > 0 {
		t.Errorf("a whole record lacks %v", missing)
	}
	encoded := runTestJSON(t, got)
	if wanted := runTestJSON(t, want); !bytes.Equal(encoded, wanted) {
		t.Errorf("the summary of the record\n%s\nis not the summary written\n%s", encoded, wanted)
	}
	var again R3Summary
	if err := json.Unmarshal(encoded, &again); err != nil {
		t.Fatal(err)
	}
	if twice := runTestJSON(t, again); !bytes.Equal(twice, encoded) {
		t.Errorf("the summary does not round-trip through JSON:\n%s\n%s", encoded, twice)
	}

	// Each R3 name is the schema's, and each type holds every value its schema requires.
	schema := loadResultsSchema(t)
	for _, row := range []struct {
		value any
		path  []string
		whole bool
	}{
		{R3Phase{}, []string{"$defs", "phase"}, false},
		{OfferedMeasures{}, []string{"$defs", "offered"}, true},
		{StorageToReceiptSummary{}, []string{"$defs", "counts"}, true},
		{LatencySummary{}, []string{"$defs", "latency_summary"}, true},
		{AnswerSummary{}, []string{"$defs", "answer_summary"}, true},
		{R3Answers{}, []string{"$defs", "answers"}, true},
		{R3ReconnectAll{}, []string{"$defs", "reconnect_all_event"}, true},
		{R3ReplicaKill{}, []string{"$defs", "kill_delivering_replica_event"}, true},
		{R3ServerKill{}, []string{"$defs", "kill_nats_server_event"}, true},
		{R3RevokeCredential{}, []string{"$defs", "revoke_credential_event"}, true},
		{R3RevokedSession{}, []string{"$defs", "revoke_credential_event", "properties", "sessions", "items"}, true},
		{R3LastMessages{}, []string{"$defs", "revoke_credential_event", "properties", "sessions", "items", "properties", "last_message_by_path"}, true},
		{R3ConsumerReads{}, []string{"$defs", "consumer_reads"}, true},
		{R3Process{}, []string{"$defs", "process_resources"}, true},
		{StopTranscript{}, []string{"$defs", "session_stop"}, true},
		{RoleHandBack{}, []string{"$defs", "session_stop", "properties", "role_hand_backs", "items"}, true},
		{StopAnswer{}, []string{"$defs", "session_stop", "properties", "delete"}, true},
	} {
		typ := reflect.TypeOf(row.value)
		props, required := schemaFields(t, schema, schemaAt(t, schema, row.path...))
		names := jsonFieldNames(typ)
		for _, name := range names {
			if !props[name] {
				t.Errorf("%s.%s is not a field of %s", typ.Name(), name, strings.Join(row.path, "."))
			}
		}
		if row.whole {
			for _, name := range required {
				if !slices.Contains(names, name) {
					t.Errorf("%s lacks %s, which %s requires", typ.Name(), name, strings.Join(row.path, "."))
				}
			}
		}
	}
	for _, key := range []string{"phases", "consumer_reads", "processes"} {
		if _, ok := schemaAt(t, schema, "properties")[key]; !ok {
			t.Errorf("results-v1.schema.json has no top-level %s", key)
		}
	}
	for _, key := range []string{"reconnect_all", "kill_delivering_replica", "kill_nats_server", "revoke_credential"} {
		if _, ok := schemaAt(t, schema, "$defs", "events", "properties")[key]; !ok {
			t.Errorf("results-v1.schema.json has no events.%s", key)
		}
	}

	// A value left out is named, never read as present.
	fresh := func() R3Summary {
		var s R3Summary
		if err := json.Unmarshal(encoded, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, row := range []struct {
		want   string
		mutate func(*R3Summary)
	}{
		{"events.kill_nats_server[0].stream_accepts_again_ms", func(s *R3Summary) { s.KillNATSServer[0].StreamAcceptsAgainMS = nil }},
		{"phases[one-times].answers.webhook", func(s *R3Summary) { s.Phases[0].Answers.Webhook = AnswerSummary{} }},
		{"phases[one-times].counts.storage_to_receipt", func(s *R3Summary) { s.Phases[0].Counts = nil }},
		{"phases[one-times].stream_bytes_per_delivered", func(s *R3Summary) { s.Phases[0].StreamBytesPerDelivered = nil }},
		{"phases[one-times].kv_writes_per_s", func(s *R3Summary) { s.Phases[0].KVWritesPerS = nil }},
		{"events.reconnect_all[0].current_again", func(s *R3Summary) { s.ReconnectAll[0].CurrentAgain = LatencySummary{} }},
		{"events.kill_delivering_replica[0].next_delivery", func(s *R3Summary) { s.KillDeliveringReplica[0].NextDelivery.P99MS = nil }},
		{"last_message_by_path", func(s *R3Summary) { s.RevokeCredential[0].Sessions[0].LastMessageByPath.Topic = nil }},
		{"consumer_reads", func(s *R3Summary) { s.ConsumerReads = nil }},
		{"processes[listener]: peak and end memory", func(s *R3Summary) { s.Processes[0].EndMemoryBytes = nil }},
		{"processes", func(s *R3Summary) { s.Processes = nil }},
	} {
		s := fresh()
		row.mutate(&s)
		if missing := s.Missing(); !slices.ContainsFunc(missing, func(m string) bool { return strings.Contains(m, row.want) }) {
			t.Errorf("a summary without %s: missing %v", row.want, missing)
		}
	}
	if _, err := SummarizeR3(EndRecord{Schema: ResultsSchema}); err == nil {
		t.Error("a record with no load sections was summarized")
	}
}

// catalogueRow is one row of an event catalogue: its name, kind and record field.
type catalogueRow struct{ file, name, kind, record string }

// readCatalogue is each row of the table between file's catalogue markers.
func readCatalogue(t *testing.T, file string) []catalogueRow {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	begin, end := strings.Index(text, "<!-- envoyload:catalogue:begin -->"), strings.Index(text, "<!-- envoyload:catalogue:end -->")
	if begin < 0 || end < begin {
		t.Fatalf("%s has no catalogue between its two markers", file)
	}
	var rows []catalogueRow
	for line := range strings.Lines(text[begin:end]) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) < 3 {
			t.Errorf("%s: a catalogue row of %d cells: %s", file, len(cells), line)
			continue
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		rows = append(rows, catalogueRow{file, strings.Trim(cells[0], "`"), cells[1], strings.Trim(cells[len(cells)-1], "`")})
	}
	return rows
}

func TestEveryEventOfTheCatalogueHasAMakerAndARecord(t *testing.T) {
	t.Parallel()
	rows := readCatalogue(t, "README.md")
	switch _, err := os.Stat("COUNTERS.md"); {
	case err == nil:
		rows = append(rows, readCatalogue(t, "COUNTERS.md")...)
	case !errors.Is(err, fs.ErrNotExist):
		t.Fatal(err)
	}
	schema := loadResultsSchema(t)
	makers := RegisteredEventMakers()
	sections := map[string]string{"event": "events", "fault": "faults", "drive": "drives"}
	judged := map[string]int{}
	for _, row := range rows {
		section, ok := sections[row.kind]
		if !ok {
			t.Errorf("%s: %s has kind %q, not event, fault or drive", row.file, row.name, row.kind)
			continue
		}
		if row.record != section+"."+row.name {
			t.Errorf("%s: %s's record is %q, want %s.%s", row.file, row.name, row.record, section, row.name)
		}
		judged[row.kind]++
		if _, ok := schemaAt(t, schema, "$defs", section, "properties")[row.name]; !ok {
			t.Errorf("%s: %s has no record field %s in results-v1.schema.json", row.file, row.name, row.record)
		}
		switch kind, ok := makers[row.name]; {
		case !ok:
			t.Errorf("%s: %s %s has no maker", row.file, row.kind, row.name)
		case kind != row.kind:
			t.Errorf("%s: %s's maker is registered as a %s, the catalogue says %s", row.file, row.name, kind, row.kind)
		}
	}
	if judged["event"] < 13 || judged["fault"] < 6 || judged["drive"] < 10 {
		t.Errorf("the catalogues name %d events, %d faults and %d drives, want side A's 13, 6 and 10 at least", judged["event"], judged["fault"], judged["drive"])
	}
	for name, kind := range makers {
		if _, ok := sections[kind]; !ok {
			continue
		}
		if !slices.ContainsFunc(rows, func(r catalogueRow) bool { return r.name == name && r.kind == kind }) {
			t.Errorf("the %s maker %s is in no catalogue", kind, name)
		}
	}
}

// patchSources is each file a patch changes that exists before it applies.
func patchSources(patch []byte) []string {
	var files []string
	for line := range strings.Lines(string(patch)) {
		if name, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "--- a/"); ok {
			files = append(files, name)
		}
	}
	return files
}

func TestEveryCoreControlPatchAppliesAtTheHead(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git checks the control patches: %v", err)
	}
	patches, err := filepath.Glob("controls/*.patch")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"controls/h-v-api-audit-busiest-twice.patch", "controls/h-v-api-audit-close-after-10s.patch", "controls/h-v-api-audit-hold-30s.patch",
		"controls/h-v-api-audit-hold-3s.patch", "controls/h-v-api-audit-nojs-counted.patch", "controls/h-v-api-audit-tenth-left-out.patch",
		"controls/h-v-memory-cut-memstats.patch", "controls/h-v-memory-gcsys.patch", "controls/h-v-profiles-coupled-axes.patch",
		"controls/h-v-job-drop-listener-series.patch", "controls/h-v-job-not-run-from-scrape.patch",
	} {
		if !slices.Contains(patches, want) {
			t.Errorf("%s is not committed", want)
		}
	}
	for _, p := range patches {
		t.Run(filepath.Base(p), func(t *testing.T) {
			t.Parallel()
			patch, err := filepath.Abs(p)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(patch)
			if err != nil {
				t.Fatal(err)
			}
			// A repository of its own, which holds each file the patch changes as this module holds
			// it now, so the check needs no checkout and runs in a sandbox too. A harness control
			// changes the harness's files and a build control a program's, each a file of the envoy
			// module, read from this package's directory two levels below the module's.
			dir := t.TempDir()
			sources := patchSources(data)
			if len(sources) == 0 {
				t.Fatalf("%s changes no file", p)
			}
			for _, name := range sources {
				rel, ok := strings.CutPrefix(name, "packages/envoy/")
				if !ok || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(rel)) {
					t.Fatalf("%s changes %s, outside packages/envoy: a control changes the harness or a build of the envoy module alone", p, name)
				}
				content, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
				if err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, content, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, args := range [][]string{{"init", "--quiet"}, {"apply", "--check", patch}} {
				cmd := exec.Command(git, append([]string{"-C", dir}, args...)...)
				cmd.Env = gitFixtureEnv()
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
				}
			}
		})
	}
}

// gitFixtureEnv is the process's environment without the variables that point git at another
// repository, so a test's git acts on its own repository alone
// (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md).
func gitFixtureEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"}, key)
	})
}

func TestEarlyExternalFailuresKeepTheDescriptorAndStopOwnedChildren(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"observer", "build", "setup"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			spec := ExternalTestSpec{
				SourceCommit: testHarnessCommit, Argv: []string{"/bin/sh", "-c", "exit 99"},
				Env: map[string]string{"OUT": "$RUN/proof.txt"}, MaxDurationS: 60,
				ExpectedArtifacts: []string{"proof.txt"}, Mode: "capture",
			}
			eff := &EffectiveRun{Executor: ExecutorExternalTest, ExternalTest: &spec, Observers: []string{ObserverCore}}
			if phase == "observer" {
				eff.Observers = []string{"missing-observer"}
			}
			if phase == "build" {
				eff.Builds = []BuildSpec{{Program: "listener", Digest: runTestDigest}}
			}
			store := newMemoryStore()
			rec := testRecorder(store, "external-"+phase, "pod-1", time.Now().UTC(), ExecutorExternalTest)
			var child *ProcessSpool
			attempt := &runAttempt{eff: eff, rec: rec, workDir: t.TempDir(),
				fetch: func(context.Context, string, string, string) error {
					return errors.New("build failed before execution")
				},
				external: func(context.Context, []BuildResult) (ExternalTestConfig, error) {
					child = startHelperChild(t, rec, "setup-owned", "exec sleep 60")
					return ExternalTestConfig{}, errors.New("setup failed after starting an owned child")
				},
			}
			end, err := attempt.run(ctx)
			if err != nil || end.Status != StatusFailed {
				t.Fatalf("early %s failure: status=%s error=%v", phase, end.Status, err)
			}
			requireStoredRecordSchema(t, store, startedObject)
			requireStoredRecordSchema(t, store, failedObject)
			if end.Execution.ExternalTest == nil || !reflect.DeepEqual(*end.Execution.ExternalTest, spec) ||
				end.Execution.InstanceID != nil || end.Execution.Exit != nil {
				t.Fatalf("early failure lost the original descriptor or invented execution: %+v", end.Execution)
			}
			if child != nil {
				select {
				case <-child.Done():
				default:
					t.Fatal("failed setup did not finalize its owned child")
				}
				if p := child.Output().Problems(); len(p) != 0 {
					t.Errorf("failed setup left incomplete output: %v", p)
				}
			}
		})
	}
}
