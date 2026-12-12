package envoyload

// run_rules_counters.go is side B's run rules (COUNTERS.md, "Run rules of side B"), registered
// with run.go's registry, so the render and the driver refuse a run file that breaks one before
// any load. Side A's own checks, which run before any run rule, already refuse a share of the
// sessions on the edge listener and a kill of the server the taps use (observer_server), so the
// edge rule here refuses side B's own makers' sessions there, and no rule repeats the kill's
// refusal. run_end_stop is the driver's own end of a run, no event of a run file, and no rule
// refuses it.
//
// The never-relayed control is the run of the variant unrelayed_plant, which side B registers
// through side A's variant registry (VariantRegistry); the gate relay-before-first-start is armed
// by plant_unrelayed_at_bind alone, so the rule that keeps that maker to its variant keeps the gate
// there too.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The checks side B's rules name.
const (
	ruleCheckEvents     = "h-v-events"
	ruleCheckCounters   = "h-v-counters"
	ruleCheckRecipients = "h-v-recipients"
	ruleCheckTraffic    = "h-v-traffic"
	ruleCheckProbe      = "h-v-probe"
)

// observationBuildTag is the build tag of the listener's observation control.
const observationBuildTag = "envoy_observation_test"

// exactLoadChecks are the checks whose runs compare the counters exactly over an ordinary load
// window, and compare the census.
var exactLoadChecks = []string{ruleCheckCounters, ruleCheckRecipients, ruleCheckTraffic, ruleCheckProbe}

// moveEvents are the events that move a session from one listener to another.
var moveEvents = []string{"kill_delivering_replica", "rolling_restart", "reconnect_all", plantUnrelayedAtBindEvent}

// unscopedChangeEvents are the events that change a listener process or the servers outside the
// named census and freshness cases: a kill or a restart of a listener, a kill of a server, a
// reload of every server's authorization, and the never-relayed plant's replacement.
var unscopedChangeEvents = []string{"kill_delivering_replica", "rolling_restart", "kill_nats_server", "revoke_credential", plantUnrelayedAtBindEvent}

// floorlessRemovalFaults are the faults that remove stored messages with no wait for the census
// floor: the stream's lowered MaxAge removes every message older than it at once.
var floorlessRemovalFaults = []string{"expired_or_restored_stream"}

// sessionMachineEvents are side B's events that place a consumer-delivery session on the listener
// of their machine_id.
var sessionMachineEvents = []string{forgetThenCompleteEvent, plantUnrelayedAtBindEvent}

// unrelayedPlantVariant is the variant of runs/controls/events-binding-unrelayed.yaml, the one run
// of plant_unrelayed_at_bind.
const unrelayedPlantVariant = "unrelayed_plant"

// VariantRegistry is side A's registry of a run file's variants beside its own, as side B
// registers unrelayed_plant through it.
type VariantRegistry interface {
	RegisterVariant(name string)
}

// variantRegistry is side A's variant registry, nil while side A has none: no run file can then
// name unrelayed_plant, and the plant's rule refuses plant_unrelayed_at_bind, naming the registry.
var variantRegistry VariantRegistry

func init() {
	RegisterRunRule("counters-unrelayed-plant-only-in-its-control", unrelayedPlantApplies, unrelayedPlantRule(variantRegistry))
	RegisterRunRule("counters-no-consumer-session-on-the-edge", namesEvent(sessionMachineEvents...), noSessionOnTheEdge)
	RegisterRunRule("counters-no-move-in-h-v-counters", runsCheck(ruleCheckCounters), refuseEvents("h-v-counters moves no session", moveEvents))
	RegisterRunRule("counters-silenced-sessions-stay-silent", runsCheck(ruleCheckCounters), silencedStaySilent)
	RegisterRunRule("counters-no-unscoped-change-in-exact-load", runsCheck(exactLoadChecks...),
		refuseEvents("an ordinary exact-load window keeps every listener, server, consumer and bucket unchanged", unscopedChangeEvents))
	RegisterRunRule("counters-barriers-need-observed-listeners", namesEvent(repairAtConfirmEvent, uncountedWindowEvent), observedListeners)
	RegisterRunRule("counters-census-removals-wait-for-the-floor", runsCheck(exactLoadChecks...), floorlessRemovals)
}

// runsCheck applies a rule to a run of any of checks.
func runsCheck(checks ...string) func(*RunFile) bool {
	return func(rf *RunFile) bool {
		return slices.ContainsFunc(rf.Checks, func(c string) bool { return slices.Contains(checks, c) })
	}
}

// namesEvent applies a rule to a run with a phase that names any of events.
func namesEvent(events ...string) func(*RunFile) bool {
	return func(rf *RunFile) bool { return len(phaseEvents(rf, events)) > 0 }
}

// phaseEvents is each event of rf's phases that is one of names, with where it is.
func phaseEvents(rf *RunFile, names []string) []placedEvent {
	var out []placedEvent
	for i, phase := range rf.Phases {
		for j, event := range phase.Events {
			if slices.Contains(names, event.Event) {
				out = append(out, placedEvent{fmt.Sprintf("phases[%d] (%s) events[%d] (%s)", i, phase.Name, j, event.Event), event})
			}
		}
	}
	return out
}

// placedEvent is an event of a phase and where it is.
type placedEvent struct {
	where string
	event PhaseEvent
}

// refuseEvents is a rule that refuses each event of names, for why.
func refuseEvents(why string, names []string) func(*RunFile) error {
	return func(rf *RunFile) error {
		var errs []error
		for _, p := range phaseEvents(rf, names) {
			errs = append(errs, fmt.Errorf("%s: %s", p.where, why))
		}
		return errors.Join(errs...)
	}
}

// listenerBuild is rf's build of the listener, and whether it has one.
func listenerBuild(rf *RunFile) (RunBuild, bool) {
	i := slices.IndexFunc(rf.Builds, func(b RunBuild) bool { return b.Program == programListener })
	if i < 0 {
		return RunBuild{}, false
	}
	return rf.Builds[i], true
}

// observedListeners refuses a run whose listener build lacks envoy_observation_test: the
// barriers repair_at_confirm and uncounted_window hold exist in that build alone, and a normal
// build answers 404 on its control.
func observedListeners(rf *RunFile) error {
	if build, ok := listenerBuild(rf); ok && slices.Contains(build.Tags, observationBuildTag) {
		return nil
	}
	names := []string{}
	for _, p := range phaseEvents(rf, []string{repairAtConfirmEvent, uncountedWindowEvent}) {
		names = append(names, p.where)
	}
	return fmt.Errorf("%s need a listener build with tags: [%s]", strings.Join(names, ", "), observationBuildTag)
}

// edgeMachines is the machine ids of rf's edge listeners.
func edgeMachines(rf *RunFile) []string {
	var out []string
	for _, p := range rf.Programs {
		if p.Program == programListener && p.Edge {
			out = append(out, p.MachineID)
		}
	}
	return out
}

// noSessionOnTheEdge refuses a side B event that places a consumer-delivery session on the edge
// listener, which keeps its refusal-only workload.
func noSessionOnTheEdge(rf *RunFile) error {
	edges := edgeMachines(rf)
	var errs []error
	for _, p := range phaseEvents(rf, sessionMachineEvents) {
		if machine := eventString(p.event.Params, "machine_id"); slices.Contains(edges, machine) {
			errs = append(errs, fmt.Errorf("%s: machine_id %s is the edge listener, with which no consumer-delivery session registers", p.where, machine))
		}
	}
	return errors.Join(errs...)
}

// silencedStaySilent refuses, in a run of h-v-counters, a phase that tells a silenced session to
// answer again: pause_relays with answer_again_after. The one exception, forget_then_complete's
// session, answers again inside its own maker, on a replica of its own.
func silencedStaySilent(rf *RunFile) error {
	var errs []error
	for _, p := range phaseEvents(rf, []string{pauseRelaysEvent}) {
		if _, ok := p.event.Params["answer_again_after"]; ok {
			errs = append(errs, fmt.Errorf("%s: answer_again_after tells its silenced sessions to answer again, and every session h-v-counters silences stays silent until the settle", p.where))
		}
	}
	return errors.Join(errs...)
}

// floorlessRemovals refuses, in a run that compares the census, a fault that removes stored
// messages with no wait for the census floor. A maker's purge or message delete waits for the
// floor itself (awaitCensusFloor); uncounted_window, whose purge is the window's own count of
// uncounted messages under its holds, and the named census cases are the declared exceptions.
func floorlessRemovals(rf *RunFile) error {
	var errs []error
	for i, phase := range rf.Phases {
		if phase.Fault != nil && slices.Contains(floorlessRemovalFaults, phase.Fault.Fault) {
			errs = append(errs, fmt.Errorf("phases[%d] (%s) fault (%s) removes stored messages with no wait for the census floor, in a run that compares the census", i, phase.Name, phase.Fault.Fault))
		}
	}
	return errors.Join(errs...)
}

// unrelayedPlantApplies applies the plant's rule to a run that names plant_unrelayed_at_bind or the
// variant unrelayed_plant.
func unrelayedPlantApplies(rf *RunFile) bool {
	return rf.Variant == unrelayedPlantVariant || namesEvent(plantUnrelayedAtBindEvent)(rf)
}

// unrelayedPlantRule registers the variant unrelayed_plant with registry, and is the rule that
// keeps plant_unrelayed_at_bind to it (unrelayedPlantControl). With no registry, no run can be of
// that variant, and the rule refuses every run that names the plant, naming the missing registry.
func unrelayedPlantRule(registry VariantRegistry) func(*RunFile) error {
	if registry == nil {
		return func(*RunFile) error {
			return fmt.Errorf("plant_unrelayed_at_bind runs only in a run of the variant %s, which side B registers through side A's variant registry, and side A has none", unrelayedPlantVariant)
		}
	}
	registry.RegisterVariant(unrelayedPlantVariant)
	return unrelayedPlantControl
}

// unrelayedPlantControl keeps plant_unrelayed_at_bind to the variant unrelayed_plant, and that
// variant to it: a must_pass run of h-v-events with one plant at least, whose listener build is the
// observation build with the relay log on for every generation, whose every listener runs an
// ordinary session for the arm to be shown beside, which makes no rolling restart beside the plant
// it makes in its place, and whose plant names a listener machine and a later generation of it.
func unrelayedPlantControl(rf *RunFile) error {
	var errs []error
	if rf.Variant != unrelayedPlantVariant {
		errs = append(errs, fmt.Errorf("plant_unrelayed_at_bind runs only in a run of the variant %s, not %s", unrelayedPlantVariant, rf.Variant))
	}
	if !slices.Contains(rf.Checks, ruleCheckEvents) || !rf.MustPass {
		errs = append(errs, fmt.Errorf("the variant %s is a must_pass control of h-v-events", unrelayedPlantVariant))
	}
	if len(phaseEvents(rf, []string{plantUnrelayedAtBindEvent})) == 0 {
		errs = append(errs, fmt.Errorf("the variant %s makes plant_unrelayed_at_bind, and no phase names it", unrelayedPlantVariant))
	}
	build, ok := listenerBuild(rf)
	switch {
	case !ok:
		errs = append(errs, errors.New("plant_unrelayed_at_bind needs a listener build"))
	case !slices.Contains(build.Tags, observationBuildTag):
		errs = append(errs, fmt.Errorf("plant_unrelayed_at_bind needs every listener generation built with tags: [%s]", observationBuildTag))
	case build.BeforeCounters:
		errs = append(errs, errors.New("plant_unrelayed_at_bind needs the relay log, which a build with before_counters: true does not write"))
	}
	shared := map[string]bool{}
	for _, s := range rf.Sessions {
		shared[s.MachineID] = s.Share > 0
	}
	listeners := map[string]*RunProgram{}
	for i := range rf.Programs {
		p := &rf.Programs[i]
		if p.Program != programListener || p.Edge {
			continue
		}
		listeners[p.MachineID] = p
		if !shared[p.MachineID] {
			errs = append(errs, fmt.Errorf("listener %s has no share of the sessions, so no ordinary session shows its arm of relay-before-first-start", p.MachineID))
		}
	}
	for _, p := range phaseEvents(rf, []string{"rolling_restart"}) {
		errs = append(errs, fmt.Errorf("%s: plant_unrelayed_at_bind makes its control's restart in place of rolling_restart", p.where))
	}
	for _, p := range phaseEvents(rf, []string{plantUnrelayedAtBindEvent}) {
		machine, next := eventString(p.event.Params, "machine_id"), eventString(p.event.Params, "new_instance_id")
		l := listeners[machine]
		switch {
		case l == nil:
			errs = append(errs, fmt.Errorf("%s: machine_id %q names no listener replica", p.where, machine))
		case len(l.Generations) < 2 || !slices.ContainsFunc(l.Generations[1:], func(g RunGeneration) bool { return g.InstanceID == next }):
			errs = append(errs, fmt.Errorf("%s: new_instance_id %q is not a later generation of machine %s", p.where, next, machine))
		}
		if n, err := eventCount(p.event.Params, "planted", 0); err != nil || n == 0 {
			errs = append(errs, fmt.Errorf("%s: planted %v is not a count above 0", p.where, p.event.Params["planted"]))
		}
	}
	return errors.Join(errs...)
}
