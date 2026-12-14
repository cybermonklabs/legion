package envoyload

// run_rules_counters.go is side B's run rules (COUNTERS.md, "Run rules of side B"), registered
// with run.go's registry, so the render and the driver refuse a run file that breaks one before
// any load. Side A's own checks, which run before any run rule, already refuse a share of the
// sessions on the edge listener and a kill of the server the taps use (observer_server), so the
// edge rule here refuses side B's own makers' sessions there, and no rule repeats the kill's
// refusal. run_end_stop is the driver's own end of a run, no event of a run file, and no rule
// refuses it.
//
// The never-relayed control is the run of clauses.go's variant VariantUnrelayedPlant; the gate
// relay-before-first-start is armed by plant_unrelayed_at_bind alone, so the rule that keeps that
// maker to its variant keeps the gate there too. The knobs census_case, gauge_case and
// probe_stops name the census reader case, the binding freshness case and the probe stops a run
// makes, which side B's counters observer runs; run.go leaves a knob of another side to that
// side's rule.

import (
	"errors"
	"fmt"
	"maps"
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

// The knobs of side B's run files: census_case names one census reader case of census_cases.go,
// gauge_case one binding freshness case of binding_gauge_cases.go, and probe_stops maps a phase of
// the run to the probe stop of probe_control.go it makes.
const (
	censusCaseKnob = "census_case"
	gaugeCaseKnob  = "gauge_case"
	probeStopsKnob = "probe_stops"
)

// censusCases are census_case's values, the rows C0, C1, C3, C4 and C5; every case but the stable
// profile needs the listeners' observation build and two listener replicas at least,
// and the record-loss and erasure cases restart each replica as a later generation of its own.
var censusCases = []string{CensusCaseStableProfile, CensusCaseStoredRowEligibility, CensusCaseRecordOnlyLoss, CensusCaseFullErasure,
	CensusCaseSameSequenceNewTime}

// restartingCensusCases are the census cases that stop and start every listener replica.
var restartingCensusCases = []string{CensusCaseRecordOnlyLoss, CensusCaseFullErasure, CensusCaseSameSequenceNewTime}

// gaugeCases are gauge_case's values, the rows G1 and G2.
var gaugeCases = []string{GaugeCaseTwoProcessBinding, GaugeCaseBindingEvidenceExpiry}

// probeStops are probe_stops' values, the stops P1 to P5; P4 and P5 end the probe's process and
// start its next generation (probeStopStarts).
var probeStops = []string{stopRolePath, stopBothPaths, stopSends, stopProcess, stopLate}

// probeStopStarts is how many times each stop that ends the probe's process starts the run file's
// next generation of the probe through the run's probe control (ProbeControl.Kill and StartNext):
// P4 once, and P5 twice, a start timed for its first two phases and one for its third.
var probeStopStarts = map[string]int{stopProcess: 1, stopLate: 2}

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

func init() {
	RegisterRunRule("counters-unrelayed-plant-only-in-its-control", unrelayedPlantApplies, unrelayedPlantControl)
	RegisterRunRule("counters-no-consumer-session-on-the-edge", namesEvent(sessionMachineEvents...), noSessionOnTheEdge)
	RegisterRunRule("counters-no-move-in-h-v-counters", runsCheck(ruleCheckCounters), refuseEvents("h-v-counters moves no session", moveEvents))
	RegisterRunRule("counters-silenced-sessions-stay-silent", runsCheck(ruleCheckCounters), silencedStaySilent)
	RegisterRunRule("counters-no-unscoped-change-in-exact-load", runsCheck(exactLoadChecks...),
		refuseEvents("an ordinary exact-load window keeps every listener, server, consumer and bucket unchanged", unscopedChangeEvents))
	RegisterRunRule("counters-barriers-need-observed-listeners", namesEvent(repairAtConfirmEvent, uncountedWindowEvent), observedListeners)
	RegisterRunRule("counters-census-removals-wait-for-the-floor", runsCheck(exactLoadChecks...), floorlessRemovals)
	RegisterRunRule("counters-census-case-knob", namesKnob(censusCaseKnob), censusCaseRule)
	RegisterRunRule("counters-gauge-case-knob", namesKnob(gaugeCaseKnob), gaugeCaseRule)
	RegisterRunRule("counters-probe-stops-knob", namesKnob(probeStopsKnob), probeStopsRule)
	RegisterRunRule("counters-refusal-faults-need-the-refusal-build", namesEvent(registrationRefusalEvent), refusalFaultsBuild)
	RegisterRunRule("counters-issuer-refusal-needs-an-issuer", namesEvent(registrationRefusalEvent), issuerRefusalBuild)
	RegisterRunRule("counters-api-operation-needs-its-control", namesEvent(apiOperationEvent), apiOperationRunRule)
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
func listenerBuild(rf *RunFile) (RunBuild, bool) { return buildOf(rf, programListener) }

// buildOf is rf's build of program, and whether it has one.
func buildOf(rf *RunFile, program string) (RunBuild, bool) {
	i := slices.IndexFunc(rf.Builds, func(b RunBuild) bool { return b.Program == program })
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

// unrelayedPlantApplies applies the plant's rule to a run that makes plant_unrelayed_at_bind, the
// one maker that arms relay-before-first-start. A run of the variant VariantUnrelayedPlant with no
// plant is not the plant's: the judge reads its events.unrelayed-population incomplete.
func unrelayedPlantApplies(rf *RunFile) bool {
	return namesEvent(plantUnrelayedAtBindEvent)(rf)
}

// unrelayedPlantControl keeps plant_unrelayed_at_bind to its control: a must_pass run of h-v-events
// of the variant VariantUnrelayedPlant, whose listener build is the observation build with the
// relay log on for every generation, whose every listener runs an ordinary session for the arm to
// be shown beside, which makes no rolling restart beside the plant it makes in its place, and
// whose plant names a listener machine and a later generation of it.
func unrelayedPlantControl(rf *RunFile) error {
	var errs []error
	if rf.Variant != VariantUnrelayedPlant {
		errs = append(errs, fmt.Errorf("plant_unrelayed_at_bind runs only in a run of the variant %s, not %s", VariantUnrelayedPlant, rf.Variant))
	}
	if !slices.Contains(rf.Checks, ruleCheckEvents) || !rf.MustPass {
		errs = append(errs, fmt.Errorf("plant_unrelayed_at_bind runs only in the variant %s's must_pass control of h-v-events", VariantUnrelayedPlant))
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

// namesKnob applies a rule to a run that sets knob.
func namesKnob(knob string) func(*RunFile) bool {
	return func(rf *RunFile) bool {
		_, ok := rf.Knobs[knob]
		return ok
	}
}

// knobValue is rf's value of knob, refused where it is not one of values.
func knobValue(rf *RunFile, knob string, values []string) (string, error) {
	v, _ := rf.Knobs[knob].(string)
	if !slices.Contains(values, v) {
		return "", fmt.Errorf("knobs.%s %v is not one of %s", knob, rf.Knobs[knob], strings.Join(values, ", "))
	}
	return v, nil
}

// listenerReplicas is each listener of rf but an edge listener.
func listenerReplicas(rf *RunFile) []RunProgram {
	var out []RunProgram
	for _, p := range rf.Programs {
		if p.Program == programListener && !p.Edge {
			out = append(out, p)
		}
	}
	return out
}

// needsObservedListeners refuses, for what, a run whose listener build lacks
// envoy_observation_test, the build of the control the case reads.
func needsObservedListeners(rf *RunFile, what string) error {
	if build, ok := listenerBuild(rf); ok && slices.Contains(build.Tags, observationBuildTag) {
		return nil
	}
	return fmt.Errorf("%s needs a listener build with tags: [%s]", what, observationBuildTag)
}

// censusCaseRule keeps census_case to a run of h-v-recipients and to a census case of
// census_cases.go: every case but the stable profile reads the listeners' observation control on
// two listener replicas at least, and the record-loss and erasure cases start each replica again
// as a later generation of its own.
func censusCaseRule(rf *RunFile) error {
	var errs []error
	if !slices.Contains(rf.Checks, ruleCheckRecipients) {
		errs = append(errs, fmt.Errorf("knobs.%s runs only in a run of %s", censusCaseKnob, ruleCheckRecipients))
	}
	c, err := knobValue(rf, censusCaseKnob, censusCases)
	if err != nil || c == CensusCaseStableProfile {
		return errors.Join(append(errs, err)...)
	}
	what := "the census case " + c
	if err := needsObservedListeners(rf, what); err != nil {
		errs = append(errs, err)
	}
	replicas := listenerReplicas(rf)
	if len(replicas) < 2 {
		errs = append(errs, fmt.Errorf("%s runs on two listener replicas at least, and the run has %d", what, len(replicas)))
	}
	if slices.Contains(restartingCensusCases, c) {
		for _, p := range replicas {
			if len(p.Generations) < 2 {
				errs = append(errs, fmt.Errorf("%s restarts every listener replica, and %s has no later generation", what, p.MachineID))
			}
		}
	}
	return errors.Join(errs...)
}

// gaugeCaseRule keeps gauge_case to a run of h-v-traffic and to a binding freshness case of
// binding_gauge_cases.go, which reads the listeners' observation control and starts A2 as a second
// generation of A's machine.
func gaugeCaseRule(rf *RunFile) error {
	var errs []error
	if !slices.Contains(rf.Checks, ruleCheckTraffic) {
		errs = append(errs, fmt.Errorf("knobs.%s runs only in a run of %s", gaugeCaseKnob, ruleCheckTraffic))
	}
	c, err := knobValue(rf, gaugeCaseKnob, gaugeCases)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	what := "the binding freshness case " + c
	if err := needsObservedListeners(rf, what); err != nil {
		errs = append(errs, err)
	}
	if !slices.ContainsFunc(listenerReplicas(rf), func(p RunProgram) bool { return len(p.Generations) >= 2 }) {
		errs = append(errs, fmt.Errorf("%s starts A2 as a second generation of A's machine, and no listener replica has a second generation", what))
	}
	return errors.Join(errs...)
}

// probeStopsRule keeps probe_stops to a run of h-v-probe: a mapping from a phase of the run other
// than its first, the normal delivery every stop follows, to the stop that phase makes, each of P1
// to P5 once, with the probe's observation build, whose control the stops use, and a later
// generation of the probe for each start of the stops that end the probe's process and start the
// next (probeStopStarts).
func probeStopsRule(rf *RunFile) error {
	var errs []error
	if !slices.Contains(rf.Checks, ruleCheckProbe) {
		errs = append(errs, fmt.Errorf("knobs.%s runs only in a run of %s", probeStopsKnob, ruleCheckProbe))
	}
	stops, ok := rf.Knobs[probeStopsKnob].(map[string]any)
	if !ok {
		return errors.Join(append(errs, fmt.Errorf("knobs.%s %v is not a mapping of a phase to its stop", probeStopsKnob, rf.Knobs[probeStopsKnob]))...)
	}
	runs := map[string]int{}
	for _, phase := range slices.Sorted(maps.Keys(stops)) {
		stop, _ := stops[phase].(string)
		i := slices.IndexFunc(rf.Phases, func(p RunPhase) bool { return p.Name == phase })
		switch {
		case !slices.Contains(probeStops, stop):
			errs = append(errs, fmt.Errorf("knobs.%s.%s %v is none of %s", probeStopsKnob, phase, stops[phase], strings.Join(probeStops, ", ")))
		case i < 0:
			errs = append(errs, fmt.Errorf("knobs.%s.%s names no phase of the run", probeStopsKnob, phase))
		case i == 0:
			errs = append(errs, fmt.Errorf("knobs.%s.%s is the run's first phase, the normal delivery every stop follows", probeStopsKnob, phase))
		}
		runs[stop]++
	}
	for _, stop := range probeStops {
		if runs[stop] != 1 {
			errs = append(errs, fmt.Errorf("knobs.%s runs %s %d times, not once", probeStopsKnob, stop, runs[stop]))
		}
	}
	if build, ok := buildOf(rf, programProbe); !ok || !slices.Contains(build.Tags, observationBuildTag) {
		errs = append(errs, fmt.Errorf("the probe stops need the probe built with tags: [%s], whose control they use", observationBuildTag))
	}
	var restarting []string
	need := 1
	for _, stop := range probeStops {
		if n := probeStopStarts[stop]; n > 0 && runs[stop] > 0 {
			restarting, need = append(restarting, stop), need+n*runs[stop]
		}
	}
	generations := 0
	if i := slices.IndexFunc(rf.Programs, func(p RunProgram) bool { return p.Program == programProbe }); i >= 0 {
		generations = len(rf.Programs[i].Generations)
	}
	if len(restarting) > 0 && generations < need {
		errs = append(errs, fmt.Errorf("%s end the probe's process and start its later generations %d times: programs gives the probe %d generations, and the stops need %d",
			strings.Join(restarting, " and "), need-1, generations, need))
	}
	return errors.Join(errs...)
}

// refusalFaultsBuild refuses a run whose registration_refusal names a cause the fault route makes,
// unless its listener build carries envoyharnessrefusal, the one build that holds
// cmd/listener/fault_refusal_<cause>.go.
func refusalFaultsBuild(rf *RunFile) error {
	if build, ok := listenerBuild(rf); ok && slices.Contains(build.Tags, refusalBuildTag) {
		return nil
	}
	var errs []error
	for _, p := range phaseEvents(rf, []string{registrationRefusalEvent}) {
		if cause := eventString(p.event.Params, "cause"); refusalMakers[cause].route == refusalByFault {
			errs = append(errs, fmt.Errorf("%s: the cause %s is planted by cmd/listener/fault_refusal_%s.go, which only a listener build with tags: [%s] holds", p.where, cause, cause, refusalBuildTag))
		}
	}
	return errors.Join(errs...)
}

// issuerRefusalBuild refuses a run whose registration_refusal names identity_issuer_unavailable
// unless its listener build sets the identity issuer pair: a listener with no issuer answers an
// identity token as any unknown bearer, 401, and the cause's 503 needs an issuer it cannot read.
func issuerRefusalBuild(rf *RunFile) error {
	if build, ok := listenerBuild(rf); ok && build.Settings["ENVOY_OIDC_ISSUER"] != "" && build.Settings["ENVOY_OIDC_AUDIENCE"] != "" {
		return nil
	}
	var errs []error
	for _, p := range phaseEvents(rf, []string{registrationRefusalEvent}) {
		if eventString(p.event.Params, "cause") == "identity_issuer_unavailable" {
			errs = append(errs, fmt.Errorf("%s: identity_issuer_unavailable needs a listener build that sets ENVOY_OIDC_ISSUER and ENVOY_OIDC_AUDIENCE, the issuer one no server of the run serves", p.where))
		}
	}
	return errors.Join(errs...)
}

func apiOperationRunRule(rf *RunFile) error {
	if !slices.Contains(rf.Checks, ruleCheckTraffic) {
		return errors.New("api_operation needs h-v-traffic, which declares each listener generation's operation user")
	}
	if !slices.Contains(rf.Observers, countersObserverName) {
		return errors.New("api_operation needs the counters observer and its listener control")
	}
	if err := needsObservedListeners(rf, apiOperationEvent); err != nil {
		return err
	}
	if build, ok := listenerBuild(rf); ok && build.BeforeCounters {
		return errors.New("api_operation cannot run against a before-counters listener")
	}
	for _, placed := range phaseEvents(rf, []string{apiOperationEvent}) {
		if err := apiOperationParameters(placed.event.Params); err != nil {
			return fmt.Errorf("%s: %w", placed.where, err)
		}
		instance := eventString(placed.event.Params, "listener")
		first := false
		for _, program := range rf.Programs {
			if program.Program == programListener && len(program.Generations) > 0 && program.Generations[0].InstanceID == instance {
				first = true
				break
			}
		}
		if !first {
			return fmt.Errorf("%s: listener %s must be a running first generation", placed.where, instance)
		}
	}
	return nil
}
