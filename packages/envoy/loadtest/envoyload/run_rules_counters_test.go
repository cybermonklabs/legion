package envoyload

import (
	"fmt"
	"strings"
	"testing"
)

// counterRunOptions is what a row changes in counterTestRun's run file: its checks, the listener
// build's tags and before_counters, must_pass, the session shares, and its one phase's events and
// fault.
type counterRunOptions struct {
	checks         string
	tags           string
	beforeCounters bool
	mustPass       bool
	shares         string
	events         string
	fault          string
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
`, o.checks, o.mustPass, tags, o.beforeCounters, runTestDigest, shares, events, fault))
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

// counterVariants is a fake of side A's variant registry: it keeps each variant registered.
type counterVariants []string

func (v *counterVariants) RegisterVariant(name string) { *v = append(*v, name) }

// unrelayedPlantRuleCases holds the plant's rule: with no variant registry of side A's, every run
// that names plant_unrelayed_at_bind is refused, naming the registry; with one, the rule registers
// unrelayed_plant and keeps the plant to a run of that variant shaped as its control.
func unrelayedPlantRuleCases(t *testing.T) {
	t.Run("with no variant registry, the control itself is refused, naming the registry", func(t *testing.T) {
		t.Parallel()
		if _, err := ValidateRunFile(counterTestRun(t, unrelayedControl()), nil); err == nil || !strings.Contains(err.Error(), "variant registry") {
			t.Fatalf("the refusal does not name the missing variant registry: %v", err)
		}
	})
	var variants counterVariants
	rule := unrelayedPlantRule(&variants)
	if len(variants) != 1 || variants[0] != unrelayedPlantVariant {
		t.Fatalf("the rule registered the variants %v, want [%s]", variants, unrelayedPlantVariant)
	}
	control := func(t *testing.T, o counterRunOptions, variant string) *RunFile {
		rf := counterTestRun(t, o)
		rf.Variant = variant
		return rf
	}
	t.Run("with a variant registry, the control of the variant is accepted", func(t *testing.T) {
		t.Parallel()
		if err := rule(control(t, unrelayedControl(), unrelayedPlantVariant)); err != nil {
			t.Fatalf("the control is refused: %v", err)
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
	noPlant := unrelayedControl()
	noPlant.events = ""
	for _, row := range []struct {
		name    string
		o       counterRunOptions
		variant string
		wants   string
	}{
		{"the plant in a run of another variant", unrelayedControl(), VariantNormal, "variant unrelayed_plant, not normal"},
		{"the variant in a run that is not a must_pass control", plantElsewhere, unrelayedPlantVariant, "must_pass control"},
		{"the variant with no plant", noPlant, unrelayedPlantVariant, "no phase names it"},
		{"the plant beside a listener build without the observation tag", untagged, unrelayedPlantVariant, "envoy_observation_test"},
		{"the plant beside a build whose relay log is off", relayLogOff, unrelayedPlantVariant, "relay log"},
		{"the plant beside a listener with no ordinary session to arm", unsharedListener, unrelayedPlantVariant, "machine-2 has no share"},
		{"the plant beside a rolling restart", besideRollingRestart, unrelayedPlantVariant, "in place of rolling_restart"},
	} {
		t.Run("with a variant registry, "+row.name+" is refused", func(t *testing.T) {
			t.Parallel()
			if err := rule(control(t, row.o, row.variant)); err == nil || !strings.Contains(err.Error(), row.wants) {
				t.Fatalf("want a refusal naming %q, got %v", row.wants, err)
			}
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
	t.Run("plant_unrelayed_at_bind is keyed on the variant unrelayed_plant", func(t *testing.T) {
		t.Parallel()
		unrelayedPlantRuleCases(t)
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
