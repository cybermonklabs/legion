package envoyload

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const runTestDigest = "registry.example/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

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

const (
	runTestObserver    = "test_counters"
	runTestPreparation = "test_preparation"
	runTestRule        = "test-run-rule"
	runTestRuleCheck   = "h-v-api-accounting"
	runTestRuleKnob    = "test_run_rule_marker"
)

var runTestRuleJudged struct {
	sync.Mutex
	checks [][]string
}

func init() {
	RegisterObserverImpl(testCountersObserver{})
	RegisterObserverImpl(testPreparationObserver{})
	sideAKnobs[runTestRuleKnob] = func(any) error { return nil }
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

var preparationStages sync.Map

type testPreparationObserver struct{}

func (testPreparationObserver) Name() string { return runTestPreparation }

func (testPreparationObserver) Prepare(ctx context.Context, oc *ObserverContext) error {
	stage, ok := preparationStages.Load(oc.Recorder)
	if !ok {
		return errors.New("no preparation stage is registered for this attempt")
	}
	return stage.(func(context.Context) error)(ctx)
}

func (testPreparationObserver) Finalizers() []Finalizer { return nil }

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

type shutdownWorkload struct{ open int }

func (w shutdownWorkload) Run(ctx context.Context, rec *AttemptRecorder) (LoadOutcome, error) {
	script := fmt.Sprintf(`trap 'printf "relay_end open_receipts=%d bound=2\n"; exit 0' TERM
printf 'ready\n'
while :; do sleep 0.05; done`, w.open)
	spool, err := rec.StartChild(ctx, programListener, "machine-0-a", exec.Command("/bin/sh", "-c", script))
	if err != nil {
		return LoadOutcome{}, err
	}
	if err := testwait.InHelper("shutdownWorkload.Run", "the listener stand-in to write its ready line", func() bool {
		return spool.Output().Streams[0].Bytes > 0
	}); err != nil {
		return LoadOutcome{}, err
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

	t.Run("an invalid drive coverage declaration is refused before rendering", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			declaration, refusal string
		}{
			{"[]", "drive_coverage"},
			{"[no_such_drive]", "drive_coverage"},
			{"[register]", "drive_coverage"},
			{"[drop_after_storage]", "drive_coverage"},
			{"[interest_registration, interest_registration]", "drive_coverage"},
			{"interest_registration", "cannot unmarshal"},
		} {
			t.Run(row.declaration, func(t *testing.T) {
				declaration := row.declaration
				text := runTestLoadRun + "drive_coverage: " + declaration + "\n"
				rf, err := ParseRunFile([]byte(text))
				if err == nil {
					_, err = ValidateRunFile(rf, nil)
				}
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("coverage %s was accepted: %v", declaration, err)
				}
				if _, err := RenderJobManifest(jobTestOptions(text)); err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("coverage %s was rendered: %v", declaration, err)
				}
				var constructed EffectiveRun
				if err := yaml.Unmarshal([]byte(text), &constructed.Run); err == nil {
					if _, err := constructed.Meta("runs/coverage.yaml", []byte(text)); err == nil || !strings.Contains(err.Error(), "drive_coverage") {
						t.Fatalf("constructed coverage %s was recorded: %v", declaration, err)
					}
				}
				var coverage any
				if err := yaml.Unmarshal([]byte(declaration), &coverage); err != nil {
					t.Fatal(err)
				}
				if err := resultsSchema(t, "#/$defs/run/properties/effective").Validate(map[string]any{"drive_coverage": coverage}); err == nil {
					t.Fatalf("the results schema accepts coverage %s", declaration)
				}
			})
		}
		t.Run("duplicate declaration keys", func(t *testing.T) {
			text := runTestLoadRun + "drive_coverage: [interest_registration]\ndrive_coverage: [role_holder_kill]\n"
			if _, err := ParseRunFile([]byte(text)); err == nil {
				t.Fatal("duplicate drive_coverage keys were accepted")
			}
			if _, err := RenderJobManifest(jobTestOptions(text)); err == nil {
				t.Fatal("duplicate drive_coverage keys were rendered")
			}
		})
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
			{"a generation in the admin inbox", "overlaps the harness inbox", func(rf *RunFile) {
				rf.Programs[0].Generations[0].InboxPrefix = "_INBOX.harness-admin.child"
			}},
			{"a generation containing the harness inbox", "overlaps the harness inbox", func(rf *RunFile) {
				rf.Programs[0].Generations[0].InboxPrefix = "_INBOX"
			}},
			{"a generation containing another generation inbox", "overlaps inbox_prefix", func(rf *RunFile) {
				rf.Programs[1].Generations[0].InboxPrefix = rf.Programs[0].Generations[0].InboxPrefix + ".child"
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
			{"a kill of a server the cluster lacks", `server "nats-9" is not a server of the cluster`, func(rf *RunFile) {
				rf.Phases[0].Events = append(rf.Phases[0].Events, PhaseEvent{Event: "kill_nats_server", At: "15m", Params: map[string]any{"server": "nats-9", "down_for": "30s"}})
			}},
			{"a kill that names no time down", "down_for <nil> is not a positive duration", func(rf *RunFile) {
				rf.Phases[0].Events = append(rf.Phases[0].Events, PhaseEvent{Event: "kill_nats_server", At: "15m", Params: map[string]any{"server": "nats-1"}})
			}},
			{"requests to the account with no JetStream outside its audit run", "nojs_requests needs audit.nojs: true", func(rf *RunFile) {
				rf.Phases[0].Events = append(rf.Phases[0].Events, PhaseEvent{Event: "nojs_requests", At: "15m", Params: map[string]any{"share": 0.1}})
			}},
			{"no requests to the account with no JetStream", "nojs_requests needs a share above 0", func(rf *RunFile) {
				rf.Audit = &RunAudit{NoJS: true}
				rf.Phases[0].Events = append(rf.Phases[0].Events, PhaseEvent{Event: "nojs_requests", At: "15m", Params: map[string]any{"share": 0}})
			}},
			{"an edge listener's share of the sessions", "names the edge listener", func(rf *RunFile) {
				rf.Programs[1].Edge = true
			}},
			{"two phases of one name", "phases[1] (one-times): a phase needs a name of its own", func(rf *RunFile) {
				rf.Phases = append(rf.Phases, rf.Phases[0])
			}},
			{"an audit knob without the audit", "knobs.audit_pending_limit needs the audit run", func(rf *RunFile) {
				rf.Knobs = map[string]any{"audit_pending_limit": 5}
			}},
			{"a replay with no corpus", "replay_rate_per_s needs a rate above 0 and the run's corpus", func(rf *RunFile) {
				rf.Phases[0].ReplayRatePerS = new(30.0)
			}},
			{"an unknown fault", `fault "no_such_fault" has no maker`, func(rf *RunFile) {
				rf.Phases[0].Fault = &PhaseFault{Fault: "no_such_fault", Params: map[string]any{}}
			}},
			{"a fault whose build lacks its tag", "count_at_send needs a listener build with tags: [envoyharnessfault]", func(rf *RunFile) {
				rf.Phases[0].Fault = &PhaseFault{Fault: "count_at_send", Params: map[string]any{"absent_share": 0.1}}
			}},
			{"a drop whose build lacks its own tag", "envoyharnessdrop", func(rf *RunFile) {
				rf.Phases[0].Fault = &PhaseFault{Fault: "drop_after_storage"}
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
			{"an expected failure of a check the run does not serve", `expect_fail[1] "memory.points"`, func(rf *RunFile) {
				rf.ExpectFail = []string{"job.cluster", "memory.points"}
			}},
			{"an expected failure of a side B clause that side A's check does not hold", `expect_fail[0] "events.receipts"`, func(rf *RunFile) {
				rf.Checks, rf.ExpectFail = []string{"h-v-event-faults"}, []string{"events.receipts"}
			}},
			{"an expected failure of a clause its variant does not require", `expect_fail[0] "job.invalid-build"`, func(rf *RunFile) {
				rf.ExpectFail = []string{"job.invalid-build"}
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

	t.Run("a drop run keeps the tagged listener process and configured period", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			change func(*RunFile)
			want   string
		}{
			{"dedicated tagged run", nil, ""},
			{"zero selection period", func(r *RunFile) { r.Phases[0].Fault.Params["every"] = 0 }, "positive integer"},
			{"count-at-send tag", func(r *RunFile) { r.Builds[0].Tags = append(r.Builds[0].Tags, faultBuildTag) }, "without envoyharnessfault"},
			{"different selection period", func(r *RunFile) { r.Phases[0].Fault.Params["every"] = 5 }, "must equal every=5"},
			{"raw linker override", func(r *RunFile) { r.Builds[0].LDFlags = []string{"-X", "main.harnessDropEveryBuild=1"} }, "through flags"},
			{"another phase", func(r *RunFile) { r.Phases = append(r.Phases, r.Phases[0]) }, "dedicated single-phase"},
			{"a process restart", func(r *RunFile) {
				r.Programs[0].Generations = append(r.Programs[0].Generations, RunGeneration{InstanceID: "other", Address: "127.0.0.1:18200", InboxPrefix: "_INBOX.other", NATSUser: "other"})
			}, "one listener process generation"},
			{"session moves", func(r *RunFile) { r.Phases[0].Events = []PhaseEvent{{Event: "reconnect_all", At: "1m"}} }, "permits no events"},
			{"configured selection period", func(r *RunFile) {
				r.Phases[0].Fault.Params["every"] = 5
				r.Builds[0].Flags = map[string]string{"harnessDropEveryBuild": "5"}
			}, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				data, err := os.ReadFile("runs/h-v-events-drop.yaml")
				if err != nil {
					t.Fatal(err)
				}
				r := runTestFile(t, string(data))
				for i := range r.Builds {
					r.Builds[i].Commit = testHarnessCommit
				}
				if row.change != nil {
					row.change(r)
				}
				_, err = ValidateRunFile(r, nil)
				if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
					t.Fatalf("validate = %v, want %q", err, row.want)
				}
			})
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
						return testexec.WriteFile(out, []byte("the binary of "+program), 0o755)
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
		{"tags", func(b *RunBuild) { b.Tags = []string{observationBuildTag} }},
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

// A run file of variant unrelayed_plant, the never-relayed plant control, passes the driver's and
// the render's checks for h-v-events, whose manifest holds events.unrelayed-population for that
// variant alone, and its record keeps the variant. The same file is refused, naming the check,
// where a check whose manifest has no clause of the variant stands beside h-v-events or in its
// place; an unknown variant is refused with every variant named.
func TestAnUnrelayedPlantRunServesOnlyTheChecksWhoseManifestNamesIt(t *testing.T) {
	t.Parallel()
	plantRun := func(checks string) string {
		return strings.Replace(runTestLoadRun, "checks: [h-v-job]\n", "checks: "+checks+"\nvariant: "+VariantUnrelayedPlant+"\n", 1)
	}
	plant := plantRun("[h-v-events]")
	eff, err := ValidateRunFile(runTestFile(t, plant), nil)
	if err != nil {
		t.Fatalf("a run of variant %s for h-v-events: %v", VariantUnrelayedPlant, err)
	}
	meta, err := eff.Meta("loadtest/envoyload/runs/controls/unrelayed-plant.yaml", []byte(plant))
	if err != nil {
		t.Fatal(err)
	}
	if eff.Run.Variant != VariantUnrelayedPlant || meta.Variant != VariantUnrelayedPlant || meta.Effective["variant"] != VariantUnrelayedPlant {
		t.Errorf("the run's variant %q, the record's %q and its effective run's %v; want %s in each", eff.Run.Variant, meta.Variant, meta.Effective["variant"], VariantUnrelayedPlant)
	}
	if _, err := RenderJobManifest(jobTestOptions(plant)); err != nil {
		t.Errorf("the render of a run of variant %s for h-v-events: %v", VariantUnrelayedPlant, err)
	}

	for _, row := range []struct {
		checks  string
		refused string
	}{
		{"[h-v-events, h-v-memory]", "h-v-memory"},
		{"[h-v-job]", "h-v-job"},
	} {
		text := plantRun(row.checks)
		want := fmt.Sprintf("variant %s is refused for check %q", VariantUnrelayedPlant, row.refused)
		switch _, err := ValidateRunFile(runTestFile(t, text), nil); {
		case err == nil || !strings.Contains(err.Error(), want):
			t.Errorf("checks %s: %v, want a refusal naming %s", row.checks, err, row.refused)
		case strings.Contains(err.Error(), `check "h-v-events"`):
			t.Errorf("checks %s: %v, which names h-v-events, whose manifest names the variant", row.checks, err)
		}
		if _, err := RenderJobManifest(jobTestOptions(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the render of checks %s: %v, want a refusal naming %s", row.checks, err, row.refused)
		}
	}

	unknown := runTestFile(t, runTestLoadRun)
	unknown.Variant = "no_such_variant"
	if _, err := ValidateRunFile(unknown, nil); err == nil || !strings.Contains(err.Error(), `variant "no_such_variant" is not normal, pre_counter_baseline or a variant of the clause manifest (gauge_binding_expiry, gauge_two_process, hold_each_advisory, hold_last_advisories, invalid_build, repair_window, unrelayed_plant)`) {
		t.Errorf("an unknown variant: %v, want a refusal naming every variant", err)
	}
}

// A run file of each case variant, invalid_build among them, passes the driver's and the render's
// checks for the check whose manifest names the variant, and is refused, naming the check, where a
// check whose manifest names no clause of it stands beside that check or in its place.
func TestACaseRunServesOnlyTheChecksWhoseManifestNamesItsVariant(t *testing.T) {
	t.Parallel()
	caseRun := func(checks, variant string) string {
		head, rest, _ := strings.Cut(runTestLoadRun, "    events:\n")
		_, tail, _ := strings.Cut(rest, "settle:\n")
		return strings.Replace(head+"settle:\n"+tail, "checks: [h-v-job]\n", "checks: "+checks+"\nvariant: "+variant+"\n", 1)
	}
	for _, row := range []struct{ variant, check, lacking string }{
		{VariantRepairWindow, "h-v-counters", "h-v-recipients"},
		{VariantGaugeTwoProcess, "h-v-traffic", "h-v-recipients"},
		{VariantGaugeBindingExpiry, "h-v-traffic", "h-v-counters"},
		{VariantInvalidBuild, "h-v-job", "h-v-events"},
	} {
		text := caseRun("["+row.check+"]", row.variant)
		if eff, err := ValidateRunFile(runTestFile(t, text), nil); err != nil || eff.Run.Variant != row.variant {
			t.Errorf("a run of variant %s for %s: %v", row.variant, row.check, err)
		}
		if _, err := RenderJobManifest(jobTestOptions(text)); err != nil {
			t.Errorf("the render of a run of variant %s for %s: %v", row.variant, row.check, err)
		}
		want := fmt.Sprintf("variant %s is refused for check %q", row.variant, row.lacking)
		for _, checks := range []string{"[" + row.check + ", " + row.lacking + "]", "[" + row.lacking + "]"} {
			text := caseRun(checks, row.variant)
			switch _, err := ValidateRunFile(runTestFile(t, text), nil); {
			case err == nil || !strings.Contains(err.Error(), want):
				t.Errorf("variant %s, checks %s: %v, want a refusal naming %s", row.variant, checks, err, row.lacking)
			case strings.Contains(err.Error(), fmt.Sprintf("check %q", row.check)):
				t.Errorf("variant %s, checks %s: %v, which names %s, whose manifest names the variant", row.variant, checks, err, row.check)
			}
			if _, err := RenderJobManifest(jobTestOptions(text)); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the render of variant %s, checks %s: %v, want a refusal naming %s", row.variant, checks, err, row.lacking)
			}
		}
	}
	if eff, err := ValidateRunFile(readCommittedRun(t, filepath.Join("runs", "controls", "h-v-job-no-such-digest.yaml")), nil); err != nil || eff.Run.Variant != VariantInvalidBuild {
		t.Errorf("h-v-job's invalid_build control: %v, want it accepted", err)
	}
}

const runTestProbeRun = `checks: [h-v-job]
driver: listener
executor: load
seed: 20261201
observers: [core]
dispatch: off
builds:
  - program: listener
    digest: ` + runTestDigest + `
    before_counters: true
  - program: probe
    commit: 0123456789abcdef0123456789abcdef01234567
    tags: [envoy_observation_test]
    settings:
      ENVOY_PROBE_INTERVAL: 15s
      ENVOY_PROBE_RECEIPT_BOUND: 60s
programs:
  - program: listener
    machine_id: machine-0
    generations:
      - instance_id: machine-0-a
        address: 127.0.0.1:18080
        inbox_prefix: _INBOX.machine-0-a
        nats_user: listener-machine-0-a
  - program: probe
    generations:
      - instance_id: probe-a
        address: 127.0.0.1:19100
        inbox_prefix: _INBOX.probe-a
        nats_user: probe-a
      - instance_id: probe-b
        address: 127.0.0.1:19101
        inbox_prefix: _INBOX.probe-b
        nats_user: probe-b
session_assignment:
  - machine_id: machine-0
    share: 1
phases:
  - name: one-times
    profile: provisional-measure-2026-12-01
    scale: "1"
    axes: {question_map_per_s: 0}
    duration: 10m
settle:
  bound: 2m
`

// A run file names the probe as a program with its generations and a build of it, which the run
// file's parser and the render accept; the build's settings are the probe's timing alone. A probe
// build that sets a setting naming a resource of the run is refused naming it, and so is a probe
// with no listener to send through, a second probe, a probe with no build, a probe generation
// whose instance id cannot name its sessions, a listener's field on the probe, and a program the
// driver does not start, named beside the three it starts.
func TestARunFileStartsTheProbeBesideAListener(t *testing.T) {
	t.Parallel()
	eff, err := ValidateRunFile(runTestFile(t, runTestProbeRun), nil)
	if err != nil {
		t.Fatal(err)
	}
	builds := slices.IndexFunc(eff.Builds, func(b BuildSpec) bool { return b.Program == programProbe })
	if builds < 0 || eff.Builds[builds].Commit != "0123456789abcdef0123456789abcdef01234567" || !slices.Equal(eff.Builds[builds].Tags, []string{observationBuildTag}) ||
		!reflect.DeepEqual(eff.Builds[builds].Settings, map[string]string{"ENVOY_PROBE_INTERVAL": "15s", "ENVOY_PROBE_RECEIPT_BOUND": "60s"}) {
		t.Errorf("builds %+v, want the probe's observation build with its timing", eff.Builds)
	}
	programs := slices.IndexFunc(eff.Run.Programs, func(p RunProgram) bool { return p.Program == programProbe })
	if programs < 0 || len(eff.Run.Programs[programs].Generations) != 2 || eff.Run.Programs[programs].Generations[1].Address != "127.0.0.1:19101" {
		t.Errorf("programs %+v, want the probe with its two generations", eff.Run.Programs)
	}
	if _, err := RenderJobManifest(jobTestOptions(runTestProbeRun)); err != nil {
		t.Errorf("the render of a run with a probe: %v", err)
	}

	probeAt := func(rf *RunFile) *RunProgram { return &rf.Programs[1] }
	probeBuild := func(rf *RunFile) *RunBuild { return &rf.Builds[1] }
	type refusal struct {
		name, want string
		mutate     func(*RunFile)
	}
	rows := []refusal{
		{"a setting of the probe's own that is no duration", `setting ENVOY_PROBE_INTERVAL="fast" is no positive duration`, func(rf *RunFile) {
			probeBuild(rf).Settings["ENVOY_PROBE_INTERVAL"] = "fast"
		}},
		{"a setting that is not the probe's", "setting ENVOY_EXAMPLE is not one that a run file may set", func(rf *RunFile) {
			probeBuild(rf).Settings["ENVOY_EXAMPLE"] = "on"
		}},
		{"a probe with only an edge listener", "program probe needs a listener that is not the edge's", func(rf *RunFile) {
			rf.Programs[0].Edge = true
		}},
		{"a probe with no listener", "program probe needs a listener that is not the edge's", func(rf *RunFile) {
			rf.Programs, rf.Builds, rf.Sessions = rf.Programs[1:], rf.Builds[1:], nil
		}},
		{"a second probe", "a run starts one probe, and another entry of programs runs it", func(rf *RunFile) {
			rf.Programs = append(rf.Programs, RunProgram{Program: programProbe, Generations: []RunGeneration{
				{InstanceID: "probe-c", Address: "127.0.0.1:19102", InboxPrefix: "_INBOX.probe-c", NATSUser: "probe-c"},
			}})
		}},
		{"a probe with no build", "program probe has no build", func(rf *RunFile) {
			rf.Builds = rf.Builds[:1]
		}},
		{"a probe instance id that names no session", `instance_id "probe.a" names the probe's sessions probe-probe.a and probe-probe.a-sender, and a session id holds no "."`, func(rf *RunFile) {
			probeAt(rf).Generations[0].InstanceID = "probe.a"
		}},
		{"a machine id on the probe", "machine_id, mode and edge are refused: the probe has one mode and no machine id", func(rf *RunFile) {
			probeAt(rf).MachineID = "machine-9"
		}},
		{"a probe generation sharing the listener's address", `address "127.0.0.1:18080" is a duplicate`, func(rf *RunFile) {
			probeAt(rf).Generations[1].Address = "127.0.0.1:18080"
		}},
		{"an unknown program", `program "relay" is not one the driver starts (listener, dispatch, probe)`, func(rf *RunFile) {
			probeAt(rf).Program = "relay"
		}},
	}
	for _, setting := range []string{
		probe.ListenerURLSetting, probe.NATSURLsSetting, probe.MetricsAddrSetting, probe.ControlAddrSetting,
		probe.TokenFileSetting, probe.SessionSetting, probe.SenderSetting, probe.RoleSetting,
	} {
		rows = append(rows, refusal{"the resource setting " + setting, "builds[1] (probe): setting " + setting + " names a resource of the run, which the driver sets", func(rf *RunFile) {
			probeBuild(rf).Settings[setting] = "127.0.0.1:1"
		}})
	}
	for _, row := range rows {
		rf := runTestFile(t, runTestProbeRun)
		row.mutate(rf)
		if _, err := ValidateRunFile(rf, nil); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: %v, want a refusal naming %q", row.name, err, row.want)
		}
	}
}

// A listener build whose settings name the observation build's control address, which the driver
// sets, is refused at the run-file check, naming the setting, whatever its value and whatever the
// build's tags; a listener build with another setting is taken.
func TestAListenerBuildThatNamesTheObservationAddressIsRefused(t *testing.T) {
	t.Parallel()
	const refusal = "builds[0] (listener): setting ENVOY_OBSERVATION_ADDR names a resource of the run, which the driver sets"
	for _, row := range []struct {
		name     string
		settings map[string]string
		refused  bool
	}{
		{"the address", map[string]string{listenerObservationAddrSetting: "127.0.0.1:0"}, true},
		{"an empty address", map[string]string{listenerObservationAddrSetting: ""}, true},
		{"another setting", map[string]string{"ENVOY_OBSERVATION_CLOCK": "native"}, false},
	} {
		for _, tags := range [][]string{nil, {observationBuildTag}} {
			rf := runTestFile(t, runTestLoadRun)
			rf.Builds[0].Digest, rf.Builds[0].Commit = "", "0123456789abcdef0123456789abcdef01234567"
			rf.Builds[0].Settings, rf.Builds[0].Tags = row.settings, tags
			_, err := ValidateRunFile(rf, nil)
			if refused := err != nil && strings.Contains(err.Error(), refusal); refused != row.refused || (!row.refused && err != nil) {
				t.Errorf("a listener build with tags %v that sets %s: %v, want refused %t", tags, row.name, err, row.refused)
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
		switch name := strings.Split(f.Tag.Get("json"), ",")[0]; name {
		case "-":
		case "":
			names = append(names, f.Name)
		default:
			names = append(names, name)
		}
	}
	return names
}

func (s R3Summary) Missing() []string {
	var missing []string
	need := func(ok bool, format string, args ...any) {
		if !ok {
			missing = append(missing, fmt.Sprintf(format, args...))
		}
	}
	need(len(s.Phases) > 0, "phases")
	for _, p := range s.Phases {
		at := "phases[" + p.Name + "]"
		need(p.Offered != nil, "%s.offered", at)
		need(p.Counts != nil && p.Counts.StorageToReceipt.sampled(), "%s.counts.storage_to_receipt", at)
		if p.Answers == nil {
			need(false, "%s.answers", at)
		} else {
			need(p.Answers.SendDirect.sampled(), "%s.answers.send_direct", at)
			need(p.Answers.SendRole.sampled(), "%s.answers.send_role", at)
			need(p.Answers.Publish.sampled(), "%s.answers.publish", at)
			need(p.Answers.Webhook.sampled(), "%s.answers.webhook", at)
		}
		need(p.RequestAnswers != nil && p.RequestAnswers.Count > 0 && len(p.RequestAnswers.Parts) > 0, "%s.request_answers", at)
		need(len(p.KVWritesPerS) > 0, "%s.kv_writes_per_s", at)
		need(p.StreamBytesRead != nil, "%s.stream_bytes_read", at)
		need(p.StreamBytesPerDelivered != nil, "%s.stream_bytes_per_delivered", at)
		need(len(p.StreamReads) > 0, "%s.stream_reads", at)
	}
	need(len(s.ReconnectAll) > 0, "events.reconnect_all")
	for i, e := range s.ReconnectAll {
		need(e.CurrentAgain.sampled(), "events.reconnect_all[%d].current_again", i)
		need(e.TimingObservations != nil && e.TimingObservations.Count == e.Sessions && len(e.TimingObservations.Parts) > 0,
			"events.reconnect_all[%d].timing_observations", i)
	}
	need(len(s.KillDeliveringReplica) > 0, "events.kill_delivering_replica")
	for i, e := range s.KillDeliveringReplica {
		need(e.KilledAt != nil, "events.kill_delivering_replica[%d].killed_at", i)
		need(e.NextDelivery.sampled(), "events.kill_delivering_replica[%d].next_delivery", i)
		need(e.TimingObservations != nil && e.TimingObservations.Count == e.MovedSessions && len(e.TimingObservations.Parts) > 0,
			"events.kill_delivering_replica[%d].timing_observations", i)
	}
	need(len(s.KillNATSServer) > 0, "events.kill_nats_server")
	for i, e := range s.KillNATSServer {
		need(e.KilledAt != nil && e.RestartedAt != nil, "events.kill_nats_server[%d].killed_at and restarted_at", i)
		need(e.StreamAcceptsAgainMS != nil, "events.kill_nats_server[%d].stream_accepts_again_ms", i)
		need(e.ServerServesAgainMS != nil, "events.kill_nats_server[%d].server_serves_again_ms", i)
	}
	need(len(s.RevokeCredential) > 0, "events.revoke_credential")
	for i, e := range s.RevokeCredential {
		need(len(e.Sessions) > 0, "events.revoke_credential[%d].sessions", i)
		for _, r := range e.Sessions {
			m := r.LastMessageByPath
			need(m.Direct != nil && m.Role != nil && m.Topic != nil, "events.revoke_credential[%d] %s: last_message_by_path", i, r.SessionID)
		}
	}
	need(s.ConsumerReads != nil && s.ConsumerReads.Reads > 0, "consumer_reads")
	need(len(s.Processes) > 0, "processes")
	for _, p := range s.Processes {
		r := p.ProcessResourceSummary
		need(r.PeakMemoryBytes != nil && r.EndMemoryBytes != nil, "processes[%s]: peak and end memory", p.Name)
		need(r.PeakCPUCores != nil && r.EndCPUCores != nil, "processes[%s]: peak and end CPU", p.Name)
	}
	return missing
}

func TestR3SummaryNamesMissingAndNullValues(t *testing.T) {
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
		Phases: []PhaseMeasures{{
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
			StreamReads:             map[string]StreamReads{StreamReadSession: {Consumers: 400, Deliveries: 4790, Bytes: streamBytes}},
			RequestAnswers:          &ObservationParts{Parts: []string{"events-0.jsonl"}, Count: 2040},
		}},
		ReconnectAll: []R3ReconnectAll{{Sessions: 400, ReconnectAt: at(10 * time.Minute), MostInFlight: 380, RegisteredAgain: latency(400, 700, 2100, 2800), CurrentAgain: latency(400, 900, 2400, 3100), NotCurrent: 0,
			TimingObservations: &ObservationParts{Parts: []string{"events-1.jsonl"}, Count: 400}}},
		KillDeliveringReplica: []R3ReplicaKill{{MachineID: "machine-1", InstanceID: "machine-1-a", KilledAt: at(20 * time.Minute),
			MovedSessions: 200, MostInFlight: 190, MessagesAfterMove: 200, NextDelivery: latency(200, 1100, 2900, 3300), NoDelivery: 0,
			TimingObservations: &ObservationParts{Parts: []string{"events-2.jsonl"}, Count: 200}}},
		KillNATSServer: []R3ServerKill{{Server: "nats-2", KilledAt: at(25 * time.Minute), RestartedAt: at(25*time.Minute + 30*time.Second), StreamAcceptsAgainMS: num(1800), ServerServesAgainMS: num(31500)}},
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
	encoded := runTestJSON(t, want)
	if missing := want.Missing(); len(missing) > 0 {
		t.Errorf("the validation fixture lacks %v", missing)
	}

	schema := loadResultsSchema(t)
	for _, row := range []struct {
		value any
		path  []string
		whole bool
	}{
		{PhaseRecord{}, []string{"$defs", "phase"}, true},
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
		{R3StreamReads{}, []string{"$defs", "consumer_reads", "properties", "streams", "additionalProperties"}, true},
		{R3Process{}, []string{"$defs", "process_resources"}, true},
		{NATSContainer{}, []string{"$defs", "nats_container"}, true},
		{StopTranscript{}, []string{"$defs", "session_stop"}, true},
		{RegistrationTranscript{}, []string{"$defs", "registration_transcript"}, true},
		{ObservationParts{}, []string{"$defs", "observation_parts"}, true},
		{SessionTiming{}, []string{"$defs", "session_timing"}, true},
		{RoleHandBack{}, []string{"$defs", "session_stop", "properties", "role_hand_backs", "items"}, true},
		{StopAnswer{}, []string{"$defs", "session_stop", "properties", "delete"}, true},
		{OfferedLabel{}, []string{"$defs", "offered_label"}, true},
		{StoredMessage{}, []string{"$defs", "stored_message"}, true},
		{RoleFrameForward{}, []string{"$defs", "role_frame_forward"}, true},
		{RecipientChanges{}, []string{"$defs", "recipient_changes"}, true},
		{FollowChange{}, []string{"$defs", "recipient_changes", "properties", "follows", "items"}, true},
		{RoleClaim{}, []string{"$defs", "recipient_changes", "properties", "role_claims", "items"}, true},
		{SessionAbsence{}, []string{"$defs", "recipient_changes", "properties", "absences", "items"}, true},
		{ConnectionGap{}, []string{"$defs", "connection_gap"}, true},
		{SubscriptionDrop{}, []string{"$defs", "subscription_drop"}, true},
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
		{"events.kill_nats_server[0].server_serves_again_ms", func(s *R3Summary) { s.KillNATSServer[0].ServerServesAgainMS = nil }},
		{"phases[one-times].answers.webhook", func(s *R3Summary) { s.Phases[0].Answers.Webhook = AnswerSummary{} }},
		{"phases[one-times].counts.storage_to_receipt", func(s *R3Summary) { s.Phases[0].Counts = nil }},
		{"phases[one-times].stream_bytes_per_delivered", func(s *R3Summary) { s.Phases[0].StreamBytesPerDelivered = nil }},
		{"phases[one-times].kv_writes_per_s", func(s *R3Summary) { s.Phases[0].KVWritesPerS = nil }},
		{"events.reconnect_all[0].current_again", func(s *R3Summary) { s.ReconnectAll[0].CurrentAgain = LatencySummary{} }},
		{"events.kill_delivering_replica[0].next_delivery", func(s *R3Summary) { s.KillDeliveringReplica[0].NextDelivery.P99MS = nil }},
		{"last_message_by_path", func(s *R3Summary) { s.RevokeCredential[0].Sessions[0].LastMessageByPath.Topic = nil }},
		{"phases[one-times].request_answers", func(s *R3Summary) { s.Phases[0].RequestAnswers = nil }},
		{"events.reconnect_all[0].timing_observations", func(s *R3Summary) { s.ReconnectAll[0].TimingObservations = nil }},
		{"events.kill_delivering_replica[0].timing_observations", func(s *R3Summary) { s.KillDeliveringReplica[0].TimingObservations = nil }},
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

// The record of a real run against the baseline build holds every count and time that R3 asks of a
// run with no event. Its four event times are the only ones missing, since no phase names an event.
func TestTheRunRecordHoldsEveryCountAndTimeOfR3(t *testing.T) {
	t.Parallel()
	records, err := filepath.Glob("testdata/captured/run-9c715778-*/results.json.gz")
	if err != nil || len(records) != 1 {
		t.Fatalf("the captured records of a run against 9c715778 are %q (%v), want one", records, err)
	}
	packed, err := os.ReadFile(records[0])
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "").Validate(value); err != nil {
		t.Fatalf("the record violates its schema: %v", err)
	}
	var record EndRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.Status != StatusComplete || !record.LoadOffered {
		t.Fatalf("the record's status is %s with load offered %t, want a complete load run", record.Status, record.LoadOffered)
	}
	summary, err := SummarizeR3(record)
	if err != nil {
		t.Fatal(err)
	}
	events := []string{"reconnect_all", "kill_delivering_replica", "kill_nats_server", "revoke_credential"}
	want := make([]string, len(events))
	for i, event := range events {
		want[i] = "events." + event
	}
	if missing := summary.Missing(); !slices.Equal(missing, want) {
		t.Errorf("the record lacks %q, want only the times of the events it did not make, %q", missing, want)
	}
	var phases []struct {
		Name   string    `json:"name"`
		Events *[]string `json:"events"`
	}
	var made map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(record.Phases, &phases), json.Unmarshal(record.Events, &made)); err != nil {
		t.Fatal(err)
	}
	for _, phase := range phases {
		if phase.Events == nil || len(*phase.Events) != 0 {
			t.Errorf("phase %s names the events %v, want an empty list", phase.Name, phase.Events)
		}
	}
	for _, event := range events {
		if raw, ok := made[event]; ok {
			t.Errorf("the record of a run with no event holds events.%s: %.200s", event, raw)
		}
	}
}

type catalogueRow struct{ file, name, kind, record string }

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

// An event maker registers with the bounded waits it can make (RegisterEventMaker), which a run's
// deadline holds for each event it schedules. A maker that declares no waits, nil, is refused and
// left unregistered, so no scheduled event can wait past a deadline that knows nothing of it. Its
// control, a registration that takes nil waits, registers the maker and the test fails.
func TestAnEventMakerThatDeclaresNoBoundedWaitsIsRefused(t *testing.T) {
	t.Parallel()
	const name = "test_undeclared_waits"
	maker := func(context.Context, *EventContext, ScheduledEvent) (EventRecord, error) { return EventRecord{}, nil }
	refused := func() (refusal any) {
		defer func() { refusal = recover() }()
		RegisterEventMaker(name, "event", nil, maker)
		return nil
	}()
	if refused == nil {
		t.Errorf("RegisterEventMaker took %s with no declared waits", name)
	}
	if _, ok := LookupEventMaker(name); ok {
		t.Errorf("%s is registered although it declares no waits", name)
	}
}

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
	applyPatches := func(t *testing.T, group []string) {
		t.Helper()
		dir := t.TempDir()
		copied := map[string]bool{}
		abs := make([]string, 0, len(group))
		for _, p := range group {
			patch, err := filepath.Abs(p)
			if err != nil {
				t.Fatal(err)
			}
			abs = append(abs, patch)
			data, err := os.ReadFile(patch)
			if err != nil {
				t.Fatal(err)
			}
			sources := patchSources(data)
			if len(sources) == 0 {
				t.Fatalf("%s changes no file", p)
			}
			for _, name := range sources {
				rel, ok := strings.CutPrefix(name, "packages/envoy/")
				if !ok || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(rel)) {
					t.Fatalf("%s changes %s, outside packages/envoy: a control changes the harness or a build of the envoy module alone", p, name)
				}
				if copied[name] {
					continue
				}
				copied[name] = true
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
		}
		runGit := func(args ...string) {
			t.Helper()
			cmd := exec.Command(git, append([]string{"-C", dir}, args...)...)
			cmd.Env = gitFixtureEnv()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
			}
		}
		runGit("init", "--quiet")
		for _, patch := range abs {
			runGit("apply", patch)
		}
		for i := len(abs) - 1; i >= 0; i-- {
			runGit("apply", "--check", "--reverse", abs[i])
		}
	}
	for _, p := range patches {
		t.Run(filepath.Base(p), func(t *testing.T) {
			t.Parallel()
			applyPatches(t, []string{p})
		})
	}
	for _, pattern := range []string{"runs/*.yaml", "runs/controls/*.yaml"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			rf, err := ParseRunFile(data)
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			if len(rf.Harness.Controls) > 1 {
				t.Run("stack/"+filepath.Base(file), func(t *testing.T) {
					t.Parallel()
					applyPatches(t, rf.Harness.Controls)
				})
			}
		}
	}
}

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

type preparationRun struct {
	spec      ExternalTestSpec
	store     memoryStore
	rec       *AttemptRecorder
	attempt   *runAttempt
	started   []string
	held      context.Context
	heldUntil time.Time
}

func newPreparationRun(t *testing.T, run string, deadline time.Time, hold string, during func()) *preparationRun {
	t.Helper()
	r := &preparationRun{
		spec: ExternalTestSpec{
			SourceCommit: testHarnessCommit, Argv: []string{"/bin/sh", "-c", `printf ran > "$OUT"`},
			Env: map[string]string{"OUT": "$RUN/proof.txt"}, MaxDurationS: 60,
			ExpectedArtifacts: []string{"proof.txt"}, Mode: "normal",
		},
		store: newMemoryStore(),
	}
	r.rec = testRecorder(r.store, run, "pod-1", time.Now().UTC(), ExecutorExternalTest)
	r.rec.DeadlineAt = deadline
	step := func(ctx context.Context, name string) error {
		r.started = append(r.started, name)
		if name != hold {
			return nil
		}
		r.held = ctx
		if during != nil {
			during()
		}
		<-ctx.Done()
		r.heldUntil = time.Now()
		return ctx.Err()
	}
	preparationStages.Store(r.rec, func(ctx context.Context) error { return step(ctx, "observer") })
	t.Cleanup(func() { preparationStages.Delete(r.rec) })
	runDir := t.TempDir()
	r.attempt = &runAttempt{
		eff: &EffectiveRun{Executor: ExecutorExternalTest, ExternalTest: &r.spec, Observers: []string{runTestPreparation},
			Builds: []BuildSpec{{Program: "listener", Digest: runTestDigest}, {Program: "dispatch", Digest: runTestDigest}}},
		rec:     r.rec,
		workDir: t.TempDir(),
		fetch: func(ctx context.Context, program, _, out string) error {
			if err := step(ctx, "build "+program); err != nil {
				return err
			}
			return testexec.WriteFile(out, []byte("the binary of "+program), 0o755)
		},
		external: func(ctx context.Context, _ []BuildResult) (ExternalTestConfig, error) {
			if err := step(ctx, "setup"); err != nil {
				return ExternalTestConfig{}, err
			}
			return ExternalTestConfig{Spec: r.spec, Dir: runDir, RunDir: runDir}, nil
		},
	}
	return r
}

func (r *preparationRun) requireEnd(t *testing.T, end EndRecord, status string, kinds []string, builds int) {
	t.Helper()
	object, other := resultsObject, failedObject
	if status == StatusFailed {
		object, other = failedObject, resultsObject
	}
	if end.Status != status || !slices.Equal(failureKinds(end.Failures), kinds) || len(end.Builds) != builds {
		t.Fatalf("status=%s failures=%+v builds=%d, want %s with failures %v and %d builds", end.Status, end.Failures, len(end.Builds), status, kinds, builds)
	}
	requireStoredRecordSchema(t, r.store, startedObject)
	requireStoredRecordSchema(t, r.store, object)
	if stored := storedEnd(t, r.store, object); stored.Status != status {
		t.Errorf("%s reads status %s, want %s", object, stored.Status, status)
	}
	if _, err := r.store.ReadObject(context.Background(), other, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("%s beside %s: %v", other, object, err)
	}
	x := end.Execution
	if x.ExternalTest == nil || !reflect.DeepEqual(*x.ExternalTest, r.spec) || x.InstanceID != nil || x.Exit != nil || len(end.ProcessOutput) != 0 || end.LoadOffered {
		t.Errorf("the end lost the descriptor, started a command or offered load: execution=%+v outputs=%d load_offered=%t", x, len(end.ProcessOutput), end.LoadOffered)
	}
	if end.Finalization == nil || end.Finalization.TimedOut {
		t.Errorf("the end's finalization did not hold its bound: %+v", end.Finalization)
	}
}

// The deadline reserve began before the driver did, as for a pod that started late in its
// deadline: the attempt prepares no observer, makes no build, runs no setup and starts no command.
// Its one end is results.json cut_short, with the descriptor as written and no load offered.
func TestAnAttemptPastItsWorkDeadlineStartsNoWork(t *testing.T) {
	t.Parallel()
	r := newPreparationRun(t, "spent-work", time.Now().Add(DeadlineReserve-time.Second), "", nil)
	end, err := r.attempt.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.started) != 0 {
		t.Fatalf("an attempt past its work deadline started %v", r.started)
	}
	r.requireEnd(t, end, StatusCutShort, []string{"observer", "cut_short"}, 0)
	if !strings.Contains(end.Failures[0].Detail, "not started") {
		t.Errorf("the observer's failure %q does not say that it did not start", end.Failures[0].Detail)
	}
}

// The load executor's form of TestAnAttemptPastItsWorkDeadlineStartsNoWork: the attempt prepares
// no observer, makes no build and builds no workload, so it offers no load. Its one end is
// results.json cut_short with every load section, cluster null and each collection empty, and
// both records it wrote keep the results-v1 schema.
func TestALoadAttemptPastItsWorkDeadlineStartsNoWork(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	rec := testRecorder(store, "spent-load-work", "pod-1", time.Now().UTC(), ExecutorLoad)
	rec.DeadlineAt = time.Now().Add(DeadlineReserve - time.Second)
	var started []string
	preparationStages.Store(rec, func(context.Context) error {
		started = append(started, "observer")
		return nil
	})
	t.Cleanup(func() { preparationStages.Delete(rec) })
	attempt := &runAttempt{
		eff: &EffectiveRun{Executor: ExecutorLoad, Observers: []string{runTestPreparation},
			Builds: []BuildSpec{{Program: "listener", Digest: runTestDigest}, {Program: "dispatch", Digest: runTestDigest}}},
		rec:     rec,
		workDir: t.TempDir(),
		fetch: func(_ context.Context, program, _, out string) error {
			started = append(started, "build "+program)
			return testexec.WriteFile(out, []byte("the binary of "+program), 0o755)
		},
		workload: func(context.Context, *ObserverContext) (LoadWorkload, error) {
			started = append(started, "workload")
			return shutdownWorkload{}, nil
		},
	}
	end, err := attempt.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(started) != 0 {
		t.Fatalf("a load attempt past its work deadline started %v", started)
	}
	if end.Status != StatusCutShort || !slices.Equal(failureKinds(end.Failures), []string{"observer", "cut_short"}) ||
		end.LoadOffered || len(end.ProcessOutput) != 0 || len(end.Builds) != 0 {
		t.Fatalf("status=%s failures=%+v load_offered=%t outputs=%d builds=%d, want cut_short with failures [observer cut_short], no load, output or build",
			end.Status, end.Failures, end.LoadOffered, len(end.ProcessOutput), len(end.Builds))
	}
	if !strings.Contains(end.Failures[0].Detail, "not started") {
		t.Errorf("the observer's failure %q does not say that it did not start", end.Failures[0].Detail)
	}
	if stored := storedEnd(t, store, resultsObject); stored.Status != StatusCutShort || stored.LoadOffered {
		t.Errorf("results.json reads status %s load_offered %t, want cut_short and no load", stored.Status, stored.LoadOffered)
	}
	if _, err := store.ReadObject(context.Background(), failedObject, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("failed.json beside results.json: %v", err)
	}
	requireLoadSectionsBeforeWork(t, store)
	requireStoredRecordSchema(t, store, startedObject)
	requireStoredRecordSchema(t, store, resultsObject)
}

func requireLoadSectionsBeforeWork(t *testing.T, store ObjectReader) {
	t.Helper()
	data, err := store.ReadObject(context.Background(), resultsObject, "")
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"cluster": "null", "programs": "[]", "routes": "[]", "not_run": "[]", "phases": "[]", "steps": "[]",
		"processes": "[]", "events": "{}", "faults": "{}", "drives": "{}", "replay": "null", "evaluator": "null", "audit": "null",
	} {
		if got, ok := record[key]; !ok || string(got) != want {
			t.Errorf("results.json %s is %s (present %t), want %s", key, got, ok, want)
		}
	}
	if _, ok := record["programs_not_run"]; !ok {
		t.Error("results.json has no programs_not_run")
	}
	var reads R3ConsumerReads
	if err := json.Unmarshal(record["consumer_reads"], &reads); err != nil || reads.Reads != 0 || reads.Missed != 0 || reads.FirstAt != nil || reads.LastAt != nil {
		t.Errorf("results.json consumer_reads %s (%v), want no read", record["consumer_reads"], err)
	}
}

// Each preparation step runs on the attempt's work context, whose deadline is the start of the
// deadline reserve: the step sees that context end there, and no later step starts. The attempt
// ends cut_short with the cut step's failures, the descriptor as written and no load offered. A
// caller that cancels during a step fails the attempt instead. Each row runs in a synctest
// bubble, whose clock moves to the deadline once the held step waits and nothing else can run.
func TestTheWorkDeadlineEndsEachPreparationStep(t *testing.T) {
	t.Parallel()
	steps := []string{"observer", "build listener", "build dispatch", "setup"}
	for _, row := range []struct {
		run, hold string
		cancel    bool
		started   []string
		status    string
		kinds     []string
		builds    int
	}{
		{"cut-observer", "observer", false, steps[:1], StatusCutShort, []string{"observer", "cut_short"}, 0},
		{"cut-build", "build listener", false, steps[:2], StatusCutShort, []string{"build", "build", "cut_short"}, 1},
		{"cut-setup", "setup", false, steps, StatusCutShort, []string{"setup", "cut_short"}, 2},
		{"cancelled-setup", "setup", true, steps, StatusFailed, []string{"setup"}, 2},
	} {
		t.Run(row.run, func(t *testing.T) {
			t.Parallel()
			var r *preparationRun
			var end EndRecord
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var during func()
				if row.cancel {
					during = cancel
				}
				r = newPreparationRun(t, row.run, time.Now().Add(DeadlineReserve+time.Hour), row.hold, during)
				var err error
				if end, err = r.attempt.run(ctx); err != nil {
					t.Fatal(err)
				}
				if r.held == nil {
					t.Fatalf("the %s step never started; the steps started were %v", row.hold, r.started)
				}
				reserveAt := r.rec.DeadlineAt.Add(-DeadlineReserve)
				if deadline, ok := r.held.Deadline(); !ok || !deadline.Equal(reserveAt) {
					t.Errorf("the %s step's context has the deadline %v (%t), want the reserve's start %v", row.hold, deadline, ok, reserveAt)
				}
				switch err := r.held.Err(); {
				case row.cancel && (!errors.Is(err, context.Canceled) || !r.heldUntil.Before(reserveAt)):
					t.Errorf("the %s step's context ended at %v with %v, want the caller's cancellation before %v", row.hold, r.heldUntil, err, reserveAt)
				case !row.cancel && (!errors.Is(err, context.DeadlineExceeded) || r.heldUntil.Before(reserveAt)):
					t.Errorf("the %s step's context ended at %v with %v, want its deadline at %v", row.hold, r.heldUntil, err, reserveAt)
				}
			})
			if t.Failed() {
				return
			}
			if !slices.Equal(r.started, row.started) {
				t.Fatalf("the steps started were %v, want %v", r.started, row.started)
			}
			r.requireEnd(t, end, row.status, row.kinds, row.builds)
		})
	}
}

func TestARunValidatesItsSessionPluginOffer(t *testing.T) {
	t.Parallel()
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprintf("duplicate-%t", duplicate), func(t *testing.T) {
			t.Parallel()
			rf := runTestFile(t, runTestLoadRun)
			offer := []any{
				map[string]any{"plugin": "@sjawhar/pi-envoy", "plugin_version": "16.12.1"},
				map[string]any{"plugin": "@sjawhar/claude-envoy", "plugin_version": "1.0.0"},
			}
			if duplicate {
				offer[1] = offer[0]
			}
			rf.Knobs = map[string]any{"session_plugins": offer}
			_, err := ValidateRunFile(rf, nil)
			_, renderErr := RenderJobManifest(jobTestOptions(runTestYAML(t, rf)))
			if duplicate {
				for _, got := range []error{err, renderErr} {
					if got == nil || !strings.Contains(got.Error(), "knobs.session_plugins") {
						t.Errorf("a duplicate session plugin pair answered %v, want validation to name its knob", got)
					}
				}
			} else if err != nil || renderErr != nil {
				t.Errorf("a valid session plugin offer failed validation (%v) or rendering (%v)", err, renderErr)
			}
		})
	}
}

// A load run's deadline holds the session starts before each step's clock (startAllowance) and
// each step's drain and settle. On the listener a step starts only the sessions it adds to the step before,
// across phases too, at listenerStartsPerSecond: a stepped run of 1, 2 and 4 times starts 2,169,
// 2,169 and 4,338 sessions, a one-times phase after it starts none, and a ten-times phase after
// that starts 19,521. Each of those five steps then waits for its last answers and settles, and a
// driver's wait before the clock counts once for each step. Its controls drop the allowance from
// loadRun, count each step's every session, or count one drain or settle for the run, and the test fails.
func TestALoadRunsDeadlineHoldsEachStepsStartsAndSettle(t *testing.T) {
	t.Parallel()
	rf := runTestFile(t, runTestLoadRun)
	rf.Phases = []RunPhase{
		{Name: "stepped", Profile: "provisional-measure-2026-12-01", Steps: []float64{1, 2, 4}, Ramp: "1m", StepDuration: "5m"},
		{Name: "one-times", Profile: "provisional-measure-2026-12-01", Scale: "1", Duration: "5m"},
		{Name: "ten-times", Profile: "provisional-measure-2026-12-01", Scale: "10", Duration: "5m"},
	}
	eff, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatal(err)
	}
	var allowance time.Duration
	for _, starts := range []float64{2169, 2169, 4338, 0, 19521} {
		allowance += time.Duration(math.Ceil(starts/listenerStartsPerSecond)) * time.Second
	}
	const phases = 3*(time.Minute+5*time.Minute) + 5*time.Minute + 5*time.Minute
	if want := DefaultLoadBuildAllowance + 5*(loadDrainBound+eff.Settle) + phases + allowance; eff.Duration != want {
		t.Errorf("the run's duration is %s, want %s: its build allowance, five steps' drains and settles, phases and %s of session starts", eff.Duration, want, allowance)
	}
	waiting := waitingStarter{listenerStarts{}, 10 * time.Minute}
	if got, want := startAllowance(eff.Phases, waiting), allowance+5*waiting.wait; got != want {
		t.Errorf("a driver that waits %s before each of five steps' clocks is allowed %s, want %s", waiting.wait, got, want)
	}
}

// A step runs its events one after another, so each event's waits push back the step's end. Here a
// kill_delivering_replica event's moved sessions answer their registrations, and the messages
// stored after the move reach their new listener, each 1 ms inside the settle bound: the event runs
// for two settle bounds. Scheduling that event lengthens the run's deadline by at least that time.
// Its controls count no event's waits in loadRun, or declare one settle wait for the kind, and the
// test fails.
func TestALoadRunsDeadlineHoldsAMoveEventsWaitsRunToTheirBounds(t *testing.T) {
	t.Parallel()
	rf := runTestFile(t, runTestLoadRun)
	kill := slices.IndexFunc(rf.Phases[0].Events, func(e PhaseEvent) bool { return e.Event == "kill_delivering_replica" })
	if kill < 0 {
		t.Fatal("the run test file schedules no kill_delivering_replica")
	}
	rf.Phases[0].Events = rf.Phases[0].Events[kill : kill+1]
	with, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatal(err)
	}
	rf.Phases[0].Events = nil
	without, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatal(err)
	}

	e, s, _ := newEventTestContext(t, 6)
	e.SettleBound = with.Settle
	lag := with.Settle - time.Millisecond
	now := e.Now
	s.now = func() time.Time { return now().Add(lag) }
	e.Sessions = lateEventSessions{s, now}
	registered := now().Add(lag)
	e.StoreMessages = func(_ context.Context, via, ids []string, count int) ([]MovedMessage, error) {
		s.awaitMoved(ids, via)
		testwait.Until(t, "the moved sessions' registrations to fall due", func() (time.Time, bool) {
			at := now()
			return at, !at.Before(registered)
		})
		s.mu.Lock()
		defer s.mu.Unlock()
		stored := make([]MovedMessage, count)
		for i := range count {
			id := ids[i%len(ids)]
			listener := s.specs[id].Listener
			stored[i] = MovedMessage{SessionID: id, Stored: StoredMessage{StreamSeq: uint64(i + 1), Subject: "notifications.agent." + id, StoredAt: now()}}
			s.frames = append(s.frames, FrameTranscript{SessionID: id, ListenerInstance: listener, StreamSeq: uint64(i + 1), StoredAt: now(),
				ReceivedAt: now().Add(lag), ReplyInbox: "inbox." + listener, AnswerWord: "received"})
		}
		return stored, nil
	}
	start := now()
	record, err := RunEvent(context.Background(), e, ScheduledEvent{Name: "kill_delivering_replica", Params: map[string]any{"machine_id": "m0", "messages_after_move": 4}})
	if err != nil || record.Outcome != "made" {
		t.Fatalf("the event answered %v with outcome %q, want it made", err, record.Outcome)
	}
	took := now().Sub(start)
	if took < 2*lag {
		t.Fatalf("the event ran %s, want its two waits to run to within 1 ms of their %s bound", took, with.Settle)
	}
	if grew := with.Duration - without.Duration; grew < took {
		t.Errorf("scheduling the event lengthens the run's deadline by %s, less than the %s its waits ran", grew, took)
	}
}

type lateEventSessions struct {
	*eventTestSessions
	now func() time.Time
}

func (s lateEventSessions) Registrations() []RegistrationTranscript {
	return slices.DeleteFunc(s.eventTestSessions.Registrations(), func(r RegistrationTranscript) bool { return r.At.After(s.now()) })
}

func (s lateEventSessions) Transcripts() []FrameTranscript {
	return slices.DeleteFunc(s.eventTestSessions.Transcripts(), func(f FrameTranscript) bool { return f.ReceivedAt.After(s.now()) })
}

type waitingStarter struct {
	sessionStarter
	wait time.Duration
}

func (s waitingStarter) clockWait() time.Duration { return s.wait }

// A run file never points a program at another database, another NATS or another secret than the
// run's own, and never turns the relay log off: the render refuses each setting the driver decides,
// for a listener and for Dispatch alike, and names it.
func TestTheRenderRefusesEachSettingTheDriverOwns(t *testing.T) {
	t.Parallel()
	for build, program := range map[int]string{0: programListener, 1: programDispatch} {
		for _, name := range []string{
			"DATABASE_URL", "NATS_URLS", "ENVOY_NATS_URLS", "ENVOY_ALLOW_REMOTE_NATS", "ENVOY_NATS_SOCKS5_PROXY",
			"ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET", "ENVOY_MACHINE_ID", "DISPATCH_IDENTITY",
			"ENVOY_AGENT_SECRETS_URL", "DISPATCH_AGENT_SECRETS_URL", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", "ENVOY_URL", "HOME", DefaultRelayLogSetting,
		} {
			rf := runTestFile(t, jobTestLoadRun)
			rf.Builds[build].Settings = map[string]string{name: "1"}
			want := fmt.Sprintf("builds[%d] (%s): setting %s names a resource of the run, which the driver sets", build, program, name)
			if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the render of %s's setting %s: %v, want %q", program, name, err, want)
			}
		}
	}
	external := runTestFile(t, jobTestExternalRun)
	external.ExternalTest.Env["LEGION_TEST_PG_DSN"] = "postgres://database.example/shared"
	if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, external))); err == nil || !strings.Contains(err.Error(), "external_test.env LEGION_TEST_PG_DSN names a resource of the run, which the driver sets") {
		t.Errorf("the render of an external test that names another database: %v, want a refusal naming LEGION_TEST_PG_DSN", err)
	}
	if _, err := RenderJobManifest(jobTestOptions(strings.Replace(jobTestLoadRun, "  - program: dispatch\n", "    relay_log_setting: OTHER\n  - program: dispatch\n", 1))); err == nil || !strings.Contains(err.Error(), "relay_log_setting") {
		t.Errorf("the render of a relay_log_setting: %v, want a refusal naming it", err)
	}
}

// The pod's deadline counts from the pod's start, which the driver cannot read, so an attempt's
// deadline leaves PodStartMargin for the time its container took to start.
func TestAnAttemptsDeadlineLeavesTheTimeItsContainerTookToStart(t *testing.T) {
	// Not parallel: t.Setenv gives the process the pod's deadline.
	const pod = 2 * time.Hour
	t.Setenv("POD_DEADLINE_SECONDS", strconv.Itoa(int(pod.Seconds())))
	started, err := containerStartedAt()
	if err != nil {
		t.Fatal(err)
	}
	o := runOptions{Bucket: "example-bucket", ResultsFolder: "folder", RunID: "run", PodUID: "pod", PodName: "pod-name",
		JobName: "job", JobUID: "job-uid", HarnessCommit: testHarnessCommit, WorkDir: t.TempDir(), StoreClass: "example-storage"}
	a, err := newDriverAttempt(t.Context(), o, &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore}}, RunMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if want := started.Add(pod - PodStartMargin); !a.rec.DeadlineAt.Equal(want) {
		t.Errorf("a container started at %v has the attempt deadline %v, want %v: %s before the pod's limit counted from it", started, a.rec.DeadlineAt, want, PodStartMargin)
	}
	work, err := a.workload(t.Context(), &ObserverContext{Run: a.eff, Recorder: a.rec, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if got := work.(*loadWorkload).opts.NATSStoreClass; got != "example-storage" {
		t.Errorf("the workload records the store volumes' class as %q, want the render's", got)
	}
	o.StoreClass = ""
	if _, err := newDriverAttempt(t.Context(), o, a.eff, RunMeta{}); err == nil || !strings.Contains(err.Error(), "-store-class is required") {
		t.Errorf("an attempt that knows no store class: %v, want a refusal naming -store-class", err)
	}
}

// No upload of an attempt waits on storage without a limit: started.json, which an attempt past its
// work deadline writes too, and the failed.json of a build that failed each have the finalization's
// bound of their own.
func TestAnAttemptsFirstAndFailedUploadsHaveADeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newPreparationRun(t, "upload-deadlines", time.Now().Add(DeadlineReserve+time.Hour), "", nil)
		r.attempt.fetch = func(context.Context, string, string, string) error { return errors.New("no such image") }
		deadlines := map[string]time.Time{}
		r.rec.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
			deadlines[object], _ = ctx.Deadline()
			return r.store.InsertOnce(ctx, object, contentType, data)
		})
		if end, err := r.attempt.run(context.Background()); err != nil || end.Status != StatusFailed {
			t.Fatalf("status %s (%v), want failed", end.Status, err)
		}
		for _, object := range []string{startedObject, failedObject} {
			if want := time.Now().Add(DefaultFinalizationBound); !deadlines[object].Equal(want) {
				t.Errorf("%s's upload has the deadline %v, want %v", object, deadlines[object], want)
			}
		}
	})
}

func TestARunFileSetsOnlyTheListedSettings(t *testing.T) {
	t.Parallel()
	listed := map[string]map[string]string{
		programListener: {
			"ENVOY_OBSERVATION_CLOCK": "native", "ENVOY_OIDC_AUDIENCE": "envoyload", "ENVOY_OIDC_ISSUER": "http://127.0.0.1:9",
			"ENVOY_SESSION_GONE_HORIZON": "14m30s", "ENVOY_SESSION_REAP_INTERVAL": "10s", "ENVOY_CONSUMER_NAMES": string(consumernames.ModeFixed),
		},
		programProbe: {"ENVOY_PROBE_INTERVAL": "15s", "ENVOY_PROBE_RECEIPT_BOUND": "60s"},
	}
	settings := map[string]string{
		"PGPASSWORD": "", "APIKEY": "", "AUTHTOKEN": "", "DBPASS": "", "NATS_NKEY_SEED": "", "ENVOY_EXAMPLE": "on",
		"PATH": "/work", "LD_PRELOAD": "/work/example.so", "GODEBUG": "madvdontneed=1",
	}
	for _, own := range listed {
		maps.Copy(settings, own)
	}
	for _, row := range []struct {
		text, program string
		build         int
	}{
		{jobTestLoadRun, programListener, 0},
		{jobTestLoadRun, programDispatch, 1},
		{runTestProbeRun, programProbe, 1},
	} {
		for _, name := range slices.Sorted(maps.Keys(settings)) {
			rf := runTestFile(t, row.text)
			rf.Builds[row.build].Settings = map[string]string{name: settings[name]}
			_, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf)))
			if _, ok := listed[row.program][name]; ok {
				if err != nil {
					t.Errorf("the %s's listed setting %s: %v", row.program, name, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "setting "+name+" ") {
				t.Errorf("the %s's setting %s: %v, want a refusal naming it", row.program, name, err)
			}
		}
	}
}

func TestASettingThatReachesNoGenerationIsRefused(t *testing.T) {
	t.Parallel()
	onEdge := func(rf *RunFile) { rf.Programs[0].Edge = true }
	for _, row := range []struct {
		name, text, setting string
		mutate              func(*RunFile)
		refused             bool
	}{
		{"an identity setting of a build that only an edge listener runs", jobTestLoadRun, "ENVOY_OIDC_ISSUER", onEdge, true},
		{"another setting of that build", jobTestLoadRun, "ENVOY_SESSION_REAP_INTERVAL", onEdge, false},
		{"an identity setting of a build that another listener runs too", runTestLoadRun, "ENVOY_OIDC_ISSUER", onEdge, false},
		{"a setting of an external test's build", jobTestExternalRun, "ENVOY_OBSERVATION_CLOCK", func(rf *RunFile) {
			rf.Builds = []RunBuild{{Program: programListener, Commit: testHarnessCommit}}
		}, true},
	} {
		rf := runTestFile(t, row.text)
		row.mutate(rf)
		rf.Builds[0].Settings = map[string]string{row.setting: "10s"}
		_, err := ValidateRunFile(rf, nil)
		if refused := err != nil && strings.Contains(err.Error(), "setting "+row.setting+" reaches no generation"); refused != row.refused {
			t.Errorf("%s: %v, want it refused as one that reaches no generation: %t", row.name, err, row.refused)
		}
	}
}

func TestARunNamesOnlyACommittedCorpus(t *testing.T) {
	t.Parallel()
	for name, committed := range committedCorpora {
		rf := runTestFile(t, jobTestLoadRun)
		rf.Corpus = &RunCorpus{Name: name, ManifestSHA256: committed.manifestSHA256}
		if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err != nil {
			t.Errorf("the committed corpus %s: %v", name, err)
		}
		rf.Corpus.ManifestSHA256 = strings.Repeat("a", 64)
		if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err == nil || !strings.Contains(err.Error(), "the manifest of no corpus this repository commits") {
			t.Errorf("%s with another manifest: %v, want a refusal", name, err)
		}
	}
}

func TestTheCountAtSendBuildRunsOnlyUnderItsFault(t *testing.T) {
	t.Parallel()
	const file = "runs/h-v-events-count-at-send.yaml"
	for name, mutate := range map[string]func(*RunFile){
		"with no fault": func(rf *RunFile) { rf.Phases[0].Fault = nil },
		"for Dispatch": func(rf *RunFile) {
			i := slices.IndexFunc(rf.Builds, func(b RunBuild) bool { return b.Program == programDispatch })
			rf.Builds[i].Tags = append(rf.Builds[i].Tags, faultBuildTag)
		},
	} {
		rf := readCommittedRun(t, file)
		mutate(rf)
		if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err == nil || !strings.Contains(err.Error(), faultBuildTag+" is reserved") {
			t.Errorf("the count-at-send build %s: %v, want the reserved-tag refusal", name, err)
		}
	}
}
