package envoyload

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// counterRunOptions is what a row changes in counterTestRun's run file: its checks, the listener
// build's tags and before_counters, must_pass, the session shares, its one phase's events and
// fault, and its knobs, a YAML flow mapping.
type counterRunOptions struct {
	checks         string
	tags           string
	beforeCounters bool
	mustPass       bool
	shares         string
	events         string
	fault          string
	knobs          string
	settings       string
}

// counterTestRun is a load run of four listener machines, machine-0 with a second generation, the
// edge listener edge-0, and Dispatch, in one 15-minute phase, as o changes it. machine-2 has no
// share of the profile's sessions unless o.shares gives it one.
func counterTestRun(t *testing.T, o counterRunOptions) *RunFile {
	t.Helper()
	tags := o.tags
	if tags == "" {
		tags = "[]"
	}
	shares := o.shares
	if shares == "" {
		shares = "  - machine_id: machine-0\n    share: 0.5\n  - machine_id: machine-1\n    share: 0.5\n"
	}
	events := "[]"
	if o.events != "" {
		events = "\n" + o.events
	}
	fault := ""
	if o.fault != "" {
		fault = "    fault:\n      " + o.fault + "\n"
	}
	knobs := o.knobs
	if knobs == "" {
		knobs = "{}"
	}
	settings := o.settings
	if settings == "" {
		settings = "{}"
	}
	return runTestFile(t, fmt.Sprintf(`checks: %s
driver: listener
executor: load
seed: 20261201
must_pass: %t
builds:
  - program: listener
    commit: 0123456789abcdef0123456789abcdef01234567
    tags: %s
    before_counters: %t
    settings: %s
  - program: dispatch
    digest: %s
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
  - program: listener
    machine_id: machine-2
    generations:
      - instance_id: machine-2-a
        address: 127.0.0.1:18083
        inbox_prefix: _INBOX.machine-2-a
        nats_user: listener-machine-2-a
  - program: listener
    machine_id: edge-0
    edge: true
    generations:
      - instance_id: edge-0-a
        address: 127.0.0.1:18084
        inbox_prefix: _INBOX.edge-0-a
        nats_user: listener-edge-0-a
  - program: dispatch
    generations:
      - instance_id: dispatch-a
        address: 127.0.0.1:18090
        inbox_prefix: _INBOX.dispatch-a
        nats_user: dispatch-a
session_assignment:
%sphases:
  - name: one
    profile: provisional-measure-2026-12-01
    scale: "1"
    ramp: 0s
    duration: 15m
    events: %s
%ssettle:
  bound: 2m
knobs: %s
`, o.checks, o.mustPass, tags, o.beforeCounters, settings, runTestDigest, shares, events, fault, knobs))
}

// counterTestEvent is one entry of a phase's events: name at at, with each of params a "key:
// value" line.
func counterTestEvent(name, at string, params ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "      - event: %s\n        at: %s\n", name, at)
	for _, p := range params {
		fmt.Fprintf(&b, "        %s\n", p)
	}
	return b.String()
}

// requireRuleRefusal holds that ValidateRunFile refuses rf by the run rule rule.
func requireRuleRefusal(t *testing.T, rf *RunFile, rule string) {
	t.Helper()
	_, err := ValidateRunFile(rf, nil)
	if err == nil || !strings.Contains(err.Error(), "run rule "+rule+":") {
		t.Fatalf("want the run file refused by the run rule %s, got %v", rule, err)
	}
}

// unrelayedControl is runs/controls/events-binding-unrelayed.yaml's shape: a must_pass run of
// h-v-events whose listeners are observed builds with the relay log on, every listener with an
// ordinary session, and plant_unrelayed_at_bind in place of the rolling restart.
func unrelayedControl() counterRunOptions {
	return counterRunOptions{
		checks: "[h-v-events]", tags: "[envoy_observation_test]", mustPass: true,
		shares: "  - machine_id: machine-0\n    share: 0.4\n  - machine_id: machine-1\n    share: 0.3\n  - machine_id: machine-2\n    share: 0.3\n",
		events: counterTestEvent("plant_unrelayed_at_bind", "10m", "machine_id: machine-0", "new_instance_id: machine-0-b", "planted: 20"),
	}
}

// applyRegisteredRule is the run rule name as run.go's registry holds it, applied to rf with its
// defaults, as ValidateRunFile applies it: whether the rule applies to rf, and its refusal.
func applyRegisteredRule(t *testing.T, name string, rf *RunFile) (bool, error) {
	t.Helper()
	rules := registeredRunRules()
	i := slices.IndexFunc(rules, func(r runRule) bool { return r.name == name })
	if i < 0 {
		t.Fatalf("no run rule %s is registered", name)
	}
	run := rf.withDefaults()
	return rules[i].applies(&run), rules[i].validate(&run)
}

// requireRegisteredRefusal holds that the registered run rule name applies to rf and refuses it,
// naming wants.
func requireRegisteredRefusal(t *testing.T, name string, rf *RunFile, wants string) {
	t.Helper()
	applies, err := applyRegisteredRule(t, name, rf)
	if !applies || err == nil || !strings.Contains(err.Error(), wants) {
		t.Fatalf("want the run rule %s to apply and refuse the run naming %q, got applies %v, %v", name, wants, applies, err)
	}
}

// requireRegisteredAcceptance holds that the registered run rule name applies to rf and accepts it.
func requireRegisteredAcceptance(t *testing.T, name string, rf *RunFile) {
	t.Helper()
	if applies, err := applyRegisteredRule(t, name, rf); !applies || err != nil {
		t.Fatalf("want the run rule %s to apply and accept the run, got applies %v, %v", name, applies, err)
	}
}

// unrelayedPlantRuleCases holds the plant's rule as registered: a run that makes
// plant_unrelayed_at_bind, the one maker that arms relay-before-first-start, is a run of clauses.go's
// variant VariantUnrelayedPlant shaped as its control; a run of that variant with no plant passes
// the rule, which the plant alone triggers.
func unrelayedPlantRuleCases(t *testing.T) {
	const rule = "counters-unrelayed-plant-only-in-its-control"
	control := func(t *testing.T, o counterRunOptions, variant string) *RunFile {
		rf := counterTestRun(t, o)
		rf.Variant = variant
		return rf
	}
	t.Run("the control of the variant is accepted", func(t *testing.T) {
		t.Parallel()
		requireRegisteredAcceptance(t, rule, control(t, unrelayedControl(), VariantUnrelayedPlant))
	})
	t.Run("the variant with no plant passes the rule", func(t *testing.T) {
		t.Parallel()
		bare := counterRunOptions{checks: "[h-v-events]"}
		if applies, err := applyRegisteredRule(t, rule, control(t, bare, VariantUnrelayedPlant)); applies {
			t.Fatalf("the rule applies to a run of the variant %s with no plant, answering %v; want the plant alone to trigger it", VariantUnrelayedPlant, err)
		}
	})
	plantElsewhere := unrelayedControl()
	plantElsewhere.mustPass = false
	untagged := unrelayedControl()
	untagged.tags = "[]"
	relayLogOff := unrelayedControl()
	relayLogOff.beforeCounters = true
	unsharedListener := unrelayedControl()
	unsharedListener.shares = ""
	besideRollingRestart := unrelayedControl()
	besideRollingRestart.events += counterTestEvent("rolling_restart", "12m", "machine_id: machine-0", "new_instance_id: machine-0-b")
	for _, row := range []struct {
		name    string
		o       counterRunOptions
		variant string
		wants   string
	}{
		{"the plant in a run of another variant", unrelayedControl(), VariantNormal, "variant unrelayed_plant, not normal"},
		{"the plant in a run that is not a must_pass control", plantElsewhere, VariantUnrelayedPlant, "must_pass control"},
		{"the plant beside a listener build without the observation tag", untagged, VariantUnrelayedPlant, "envoy_observation_test"},
		{"the plant beside a build whose relay log is off", relayLogOff, VariantUnrelayedPlant, "relay log"},
		{"the plant beside a listener with no ordinary session to arm", unsharedListener, VariantUnrelayedPlant, "machine-2 has no share"},
		{"the plant beside a rolling restart", besideRollingRestart, VariantUnrelayedPlant, "in place of rolling_restart"},
	} {
		t.Run(row.name+" is refused", func(t *testing.T) {
			t.Parallel()
			requireRegisteredRefusal(t, rule, control(t, row.o, row.variant), row.wants)
		})
	}
}

// censusCaseRuleCases holds the rule of the knob census_case: its value is one of the census
// cases of census_cases.go; every case but C0 runs on listeners built with envoy_observation_test,
// on two listener replicas at least, and the record-loss and erasure cases restart each replica
// as a later generation of its own.
func censusCaseRuleCases(t *testing.T) {
	const rule = "counters-census-case-knob"
	run := func(t *testing.T, tags, value string) *RunFile {
		return counterTestRun(t, counterRunOptions{checks: "[h-v-recipients]", tags: tags, knobs: "{census_case: " + value + "}"})
	}
	t.Run("C0 on a normal build is accepted", func(t *testing.T) {
		t.Parallel()
		requireRegisteredAcceptance(t, rule, run(t, "[]", CensusCaseStableProfile))
	})
	t.Run("C1 on observed listeners is accepted", func(t *testing.T) {
		t.Parallel()
		requireRegisteredAcceptance(t, rule, run(t, "[envoy_observation_test]", CensusCaseStoredRowEligibility))
	})
	t.Run("a value that is no census case is refused", func(t *testing.T) {
		t.Parallel()
		requireRegisteredRefusal(t, rule, run(t, "[envoy_observation_test]", "awaited_evidence"), "is not one of")
	})
	t.Run("a tagged case on a normal build is refused", func(t *testing.T) {
		t.Parallel()
		requireRegisteredRefusal(t, rule, run(t, "[]", CensusCaseStoredRowEligibility), "envoy_observation_test")
	})
	t.Run("a tagged case on one listener replica is refused", func(t *testing.T) {
		t.Parallel()
		rf := run(t, "[envoy_observation_test]", CensusCaseStoredRowEligibility)
		rf.Programs = slices.DeleteFunc(rf.Programs, func(p RunProgram) bool { return p.MachineID == "machine-1" || p.MachineID == "machine-2" })
		requireRegisteredRefusal(t, rule, rf, "two listener replicas")
	})
	t.Run("an erasure case whose replica has no later generation is refused", func(t *testing.T) {
		t.Parallel()
		requireRegisteredRefusal(t, rule, run(t, "[envoy_observation_test]", CensusCaseFullErasure), "machine-1 has no later generation")
	})
}

// gaugeCaseRuleCases holds the rule of the knob gauge_case: its value is one of the binding
// freshness cases of binding_gauge_cases.go, run on listeners built with envoy_observation_test,
// with A2 a later generation of A's machine.
func gaugeCaseRuleCases(t *testing.T) {
	const rule = "counters-gauge-case-knob"
	run := func(t *testing.T, tags, value string) *RunFile {
		return counterTestRun(t, counterRunOptions{checks: "[h-v-traffic]", tags: tags, knobs: "{gauge_case: " + value + "}"})
	}
	t.Run("G2 on observed listeners is accepted", func(t *testing.T) {
		t.Parallel()
		requireRegisteredAcceptance(t, rule, run(t, "[envoy_observation_test]", GaugeCaseBindingEvidenceExpiry))
	})
	t.Run("a value that is no binding freshness case is refused", func(t *testing.T) {
		t.Parallel()
		requireRegisteredRefusal(t, rule, run(t, "[envoy_observation_test]", "machine_only"), "is not one of")
	})
	t.Run("a case on a normal build is refused", func(t *testing.T) {
		t.Parallel()
		requireRegisteredRefusal(t, rule, run(t, "[]", GaugeCaseTwoProcessBinding), "envoy_observation_test")
	})
	t.Run("a case with no machine of a second generation is refused", func(t *testing.T) {
		t.Parallel()
		rf := run(t, "[envoy_observation_test]", GaugeCaseTwoProcessBinding)
		rf.Programs[0].Generations = rf.Programs[0].Generations[:1]
		requireRegisteredRefusal(t, rule, rf, "second generation")
	})
}

// probeStopsRun is a run of h-v-probe shaped as runs/h-v-probe.yaml: counterTestRun with the
// probe's observation build and its program of four generations, the run's first, two for P5's
// starts and one for P4's, and after its first phase one phase for each stop, which the knob
// probe_stops names.
func probeStopsRun(t *testing.T) *RunFile {
	rf := counterTestRun(t, counterRunOptions{checks: "[h-v-probe]"})
	rf.Builds = append(rf.Builds, RunBuild{Program: programProbe, Commit: rf.Builds[0].Commit, Tags: []string{observationBuildTag}})
	rf.Programs = append(rf.Programs, RunProgram{Program: programProbe, Generations: []RunGeneration{
		{InstanceID: "probe-a", Address: "127.0.0.1:18095", InboxPrefix: "_INBOX.probe-a", NATSUser: "probe-a"},
		{InstanceID: "probe-b", Address: "127.0.0.1:18097", InboxPrefix: "_INBOX.probe-b", NATSUser: "probe-b"},
		{InstanceID: "probe-c", Address: "127.0.0.1:18098", InboxPrefix: "_INBOX.probe-c", NATSUser: "probe-c"},
		{InstanceID: "probe-d", Address: "127.0.0.1:18099", InboxPrefix: "_INBOX.probe-d", NATSUser: "probe-d"},
	}})
	stops := map[string]any{}
	for _, s := range []struct{ phase, stop string }{{"late", "P5"}, {"role", "P1"}, {"both", "P2"}, {"sends", "P3"}, {"end", "P4"}} {
		phase := rf.Phases[0]
		phase.Name = s.phase
		rf.Phases = append(rf.Phases, phase)
		stops[s.phase] = s.stop
	}
	rf.Knobs = map[string]any{"probe_stops": stops}
	return rf
}

// probeStopsRuleCases holds the rule of the knob probe_stops: in a run of h-v-probe, a mapping from
// a phase of the run other than its first to the stop it runs, each of P1 to P5 once, with the
// probe's observation build and a later generation of the probe for each start P4 and P5 make:
// two for P5 and one for P4.
func probeStopsRuleCases(t *testing.T) {
	const rule = "counters-probe-stops-knob"
	t.Run("the stops of runs/h-v-probe.yaml's shape are accepted", func(t *testing.T) {
		t.Parallel()
		requireRegisteredAcceptance(t, rule, probeStopsRun(t))
	})
	for _, row := range []struct {
		name   string
		change func(rf *RunFile)
		wants  string
	}{
		{"the stops in a run of another check", func(rf *RunFile) { rf.Checks = []string{"h-v-counters"} }, "only in a run of h-v-probe"},
		{"a stop list that is no mapping", func(rf *RunFile) { rf.Knobs["probe_stops"] = []any{"P1", "P2", "P3", "P4", "P5"} }, "mapping"},
		{"a stop of a phase the run lacks", func(rf *RunFile) { rf.Knobs["probe_stops"].(map[string]any)["absent"] = "P1" }, "names no phase"},
		{"a stop in the first phase", func(rf *RunFile) { rf.Knobs["probe_stops"].(map[string]any)["one"] = "P3" }, "first phase"},
		{"a stop that is none of P1 to P5", func(rf *RunFile) { rf.Knobs["probe_stops"].(map[string]any)["end"] = "P6" }, "P6"},
		{"a stop run twice and another not at all", func(rf *RunFile) { rf.Knobs["probe_stops"].(map[string]any)["both"] = "P1" }, "P2"},
		{"a probe without its observation build", func(rf *RunFile) { rf.Builds[len(rf.Builds)-1].Tags = nil }, "envoy_observation_test"},
		{"P4 with no later generation of the probe", func(rf *RunFile) {
			p := &rf.Programs[len(rf.Programs)-1]
			p.Generations = p.Generations[:1]
		}, "later generation"},
		{"P4 and P5 with two later generations of the probe between them", func(rf *RunFile) {
			p := &rf.Programs[len(rf.Programs)-1]
			p.Generations = p.Generations[:3]
		}, "need 4"},
	} {
		t.Run(row.name+" is refused", func(t *testing.T) {
			t.Parallel()
			rf := probeStopsRun(t)
			row.change(rf)
			requireRegisteredRefusal(t, rule, rf, row.wants)
		})
	}
}

func TestACountersRunFileRefusesWhatItsChecksForbid(t *testing.T) {
	t.Parallel()
	type row struct {
		name     string
		refused  counterRunOptions
		rule     string
		accepted counterRunOptions
	}
	rows := []row{
		{"plant_unrelayed_at_bind, which no run of side A's variants may name", unrelayedControl(), "counters-unrelayed-plant-only-in-its-control", func() counterRunOptions {
			o := unrelayedControl()
			o.events = counterTestEvent("rolling_restart", "10m", "machine_id: machine-0", "new_instance_id: machine-0-b")
			return o
		}()},
		{
			"a consumer-delivery session placed on the edge listener",
			counterRunOptions{checks: "[h-v-events]", events: counterTestEvent("forget_then_complete", "5m", "machine_id: edge-0")},
			"counters-no-consumer-session-on-the-edge",
			counterRunOptions{checks: "[h-v-events]", events: counterTestEvent("forget_then_complete", "5m", "machine_id: machine-2")},
		},
		{
			"a move event in a run of h-v-counters",
			counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("rolling_restart", "5m", "machine_id: machine-0", "new_instance_id: machine-0-b")},
			"counters-no-move-in-h-v-counters",
			counterRunOptions{checks: "[h-v-events]", events: counterTestEvent("rolling_restart", "5m", "machine_id: machine-0", "new_instance_id: machine-0-b")},
		},
		{
			"a phase that tells a silenced session to answer again in a run of h-v-counters",
			counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("pause_relays", "5m", "share: 0.1", "answer_again_after: 2m")},
			"counters-silenced-sessions-stay-silent",
			counterRunOptions{checks: "[h-v-events]", events: counterTestEvent("pause_relays", "5m", "share: 0.1", "answer_again_after: 2m")},
		},
		{
			"an unscoped server change inside an exact-load window",
			counterRunOptions{checks: "[h-v-traffic]", events: counterTestEvent("kill_nats_server", "5m", "server: nats-1", "down_for: 30s")},
			"counters-no-unscoped-change-in-exact-load",
			counterRunOptions{checks: "[h-v-events]", events: counterTestEvent("kill_nats_server", "5m", "server: nats-1", "down_for: 30s")},
		},
		{
			"an unscoped listener change inside an exact-load window",
			counterRunOptions{checks: "[h-v-recipients]", events: counterTestEvent("kill_delivering_replica", "5m", "machine_id: machine-1")},
			"counters-no-unscoped-change-in-exact-load",
			counterRunOptions{checks: "[h-v-events]", events: counterTestEvent("kill_delivering_replica", "5m", "machine_id: machine-1")},
		},
		{
			"repair_at_confirm beside listeners without envoy_observation_test",
			counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("repair_at_confirm", "1m", "count: 51")},
			"counters-barriers-need-observed-listeners",
			counterRunOptions{checks: "[h-v-counters]", tags: "[envoy_observation_test]", events: counterTestEvent("repair_at_confirm", "1m", "count: 51")},
		},
		{
			"uncounted_window beside listeners without envoy_observation_test",
			counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("uncounted_window", "11m", "messages: 3")},
			"counters-barriers-need-observed-listeners",
			counterRunOptions{checks: "[h-v-counters]", tags: "[envoy_observation_test]", events: counterTestEvent("uncounted_window", "11m", "messages: 3")},
		},
		{
			"a removal with no wait for the census floor in a run that compares the census",
			counterRunOptions{checks: "[h-v-recipients]", fault: "fault: expired_or_restored_stream"},
			"counters-census-removals-wait-for-the-floor",
			counterRunOptions{checks: "[h-v-event-faults]", fault: "fault: expired_or_restored_stream"},
		},
		{
			"census_case in a run of another check than h-v-recipients",
			counterRunOptions{checks: "[h-v-counters]", tags: "[envoy_observation_test]", knobs: "{census_case: stored_row_eligibility}"},
			"counters-census-case-knob",
			counterRunOptions{checks: "[h-v-recipients]", tags: "[envoy_observation_test]", knobs: "{census_case: stored_row_eligibility}"},
		},
		{
			"gauge_case in a run of another check than h-v-traffic",
			counterRunOptions{checks: "[h-v-recipients]", tags: "[envoy_observation_test]", knobs: "{gauge_case: two_process_binding}"},
			"counters-gauge-case-knob",
			counterRunOptions{checks: "[h-v-traffic]", tags: "[envoy_observation_test]", knobs: "{gauge_case: two_process_binding}"},
		},
		{
			"a refusal fault cause at a listener without the refusal build",
			counterRunOptions{checks: "[h-v-counters]", tags: "[envoyharnessfault]", events: counterTestEvent("registration_refusal", "5m", "cause: consumer_error", "listener: machine-2-a")},
			"counters-refusal-faults-need-the-refusal-build",
			counterRunOptions{checks: "[h-v-counters]", tags: "[envoyharnessrefusal]", events: counterTestEvent("registration_refusal", "5m", "cause: consumer_error", "listener: machine-2-a")},
		},
		{
			"identity_issuer_unavailable at a listener with no identity issuer",
			counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("registration_refusal", "5m", "cause: identity_issuer_unavailable", "listener: machine-2-a")},
			"counters-issuer-refusal-needs-an-issuer",
			counterRunOptions{checks: "[h-v-counters]", settings: "{ENVOY_OIDC_ISSUER: 'http://127.0.0.1:9', ENVOY_OIDC_AUDIENCE: envoyload}",
				events: counterTestEvent("registration_refusal", "5m", "cause: identity_issuer_unavailable", "listener: machine-2-a")},
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			requireRuleRefusal(t, counterTestRun(t, r.refused), r.rule)
			if _, err := ValidateRunFile(counterTestRun(t, r.accepted), nil); err != nil {
				t.Fatalf("the same event is refused where the rule does not forbid it: %v", err)
			}
		})
	}
	t.Run("plant_unrelayed_at_bind runs only in a run of the variant unrelayed_plant shaped as its control", func(t *testing.T) {
		t.Parallel()
		unrelayedPlantRuleCases(t)
	})
	t.Run("census_case names a census case and the builds it needs", func(t *testing.T) {
		t.Parallel()
		censusCaseRuleCases(t)
	})
	t.Run("gauge_case names a binding freshness case and the builds it needs", func(t *testing.T) {
		t.Parallel()
		gaugeCaseRuleCases(t)
	})
	t.Run("probe_stops runs each probe stop once in a phase of its own", func(t *testing.T) {
		t.Parallel()
		probeStopsRuleCases(t)
	})
	// Side A's own check refuses a kill of the server the taps use before any run rule runs, so
	// the counters' run file holds that refusal without a rule of its own.
	t.Run("a kill of the server the taps use", func(t *testing.T) {
		t.Parallel()
		_, err := ValidateRunFile(counterTestRun(t, counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("kill_nats_server", "5m", "server: nats-0", "down_for: 30s")}), nil)
		if err == nil || !strings.Contains(err.Error(), "observer_server") {
			t.Fatalf("a kill of the observer server is not refused: %v", err)
		}
		if _, err := ValidateRunFile(counterTestRun(t, counterRunOptions{checks: "[h-v-events]", events: counterTestEvent("kill_nats_server", "5m", "server: nats-1", "down_for: 30s")}), nil); err != nil {
			t.Fatalf("a kill of another server is refused: %v", err)
		}
	})
}
