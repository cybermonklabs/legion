package storeaudit

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/storesites"
)

// PeriodCap is the value the rig gives each program's timing setting (TimingSettings): the longest
// time between two passes of a periodic loop, or two tries of a retry, in the audit's runs.
const PeriodCap = 3 * time.Second

// PassMargin is how long past a period a start is given for the pass that ends it.
const PassMargin = 3 * time.Second

// LogPeriod is the longest time between two lines in which a serving process names a store that is
// missing and is no copied bucket, under PeriodCap.
const LogPeriod = min(time.Minute, PeriodCap)

const startRetry = 2 * time.Second

var loopRetry = map[string]time.Duration{
	"merge-state-open":        2 * time.Second,
	"intake-takeover":         min(30*time.Second, PeriodCap),
	"ci-intake-bind":          2 * time.Second,
	"ci-record-revisions":     min(30*time.Second, PeriodCap),
	"merge-state-reader":      min(5*time.Second, PeriodCap),
	"ci-verify":               min(5*time.Second, PeriodCap),
	"private-projects-writer": min(5*time.Second, PeriodCap),
	"ci-reconcile":            min(5*time.Minute, PeriodCap),
	"redelivery-sweep":        min(10*time.Second, PeriodCap),
}

var startNeeds = []string{"ENVOY_NOTIFICATIONS", "ENVOY_CI_EVENTS", "KV_envoy_dpop_proofs"}

// RetryKind is how a driven event's open of a missing store comes again, which decides the proof a
// start shows of it (RetryProgress).
type RetryKind int

const (
	// NoRetry is of an event that opens the store once.
	NoRetry RetryKind = iota
	// OutboxRetry is of an event whose persisted row Dispatch's outbox attempts again.
	OutboxRetry
	// RedeliveryRetry is of a reference the notification stream delivers to the relay again.
	RedeliveryRetry
)

var eventRetries = map[string]RetryKind{
	"role-routed-outbox":   OutboxRetry,
	"ci-copy-reference":    RedeliveryRetry,
	"ci-verification-read": NoRetry,
	"ci-state-recreated":   NoRetry,
	"reconnect":            NoRetry,
}

// EventRetry is how event's open of a missing store comes again, and whether the audit knows event.
func EventRetry(event string) (RetryKind, bool) {
	kind, known := eventRetries[event]
	return kind, known
}

// RunRequirements is what a run's selection and the register require of each of its starts,
// whatever its report claims. The rig observes the starts by it, and CompareReports holds each
// report to it.
type RunRequirements struct {
	// Serves is whether each start must reach its serving point.
	Serves bool
	// Read is whether the rig reads the readiness of each start that serves. Such a start may not
	// end by itself.
	Read bool
	// Events are the events the first start drives where it serves, sorted.
	Events []string
	// Window is how long a start runs on at least from its barrier, where that is no naming line.
	Window time.Duration
	// Named is whether each start must name the store its hub lacks, so that its window follows the
	// naming line, even where an event the start drives completes after it.
	Named bool
	// Hold is how long a start runs on at least from its naming line, 0 where no open of the store
	// comes again by a period.
	Hold time.Duration
	// Serving is how long a start that serves runs on at least from its serving point, for two lines
	// that name the store its hub lacks.
	Serving time.Duration
	// RetryEvents are the driven events whose open of the store comes again, sorted. Each start runs
	// on until two retries of them after its naming line, and shows one proof of each, in this order.
	RetryEvents []string
}

// Requirements are the requirements of run, a run of p.
func Requirements(list storesites.List, p storesites.Process, run RunSelection) (RunRequirements, error) {
	required := RunRequirements{Serves: true, Read: true, Events: drivenEvents(list, run), Window: ObservationWindow(list, p.Name, run.Settings)}
	switch run.Scenario {
	case ScenarioEmpty, ScenarioControl:
		required.Serves, required.Read = false, false
	case ScenarioMissing:
		hold, _, err := NamingHold(list, p, run.Settings, run.Variant)
		if err != nil {
			return RunRequirements{}, err
		}
		if required.RetryEvents, err = RepeatedEventsReaching(list, p.Name, run.Settings, run.Variant); err != nil {
			return RunRequirements{}, err
		}
		maker, _ := MakerOf(list, run.Variant)
		copied := maker.Kind == storesites.MakerBucketsCreate
		required.Read = !openedAtStart(list, p.Name, run.Settings, run.Variant)
		required.Serves = required.Read || !copied && !slices.Contains(startNeeds, run.Variant)
		required.Named, required.Hold = true, hold
		if !copied {
			required.Serving = 2 * LogPeriod
		}
	}
	return required, nil
}

// Plan is the least observation of one start: of its window after a naming line where named, else
// after any other barrier.
func (r RunRequirements) Plan(named bool) ObservationPlan {
	plan := ObservationPlan{Window: r.Window, Serving: r.Serving, Retries: len(r.RetryEvents) > 0}
	if named {
		plan.Window = r.Hold
	}
	return plan
}

// ObservationBarrier is the barrier that a start's window follows, by what the start reached: the
// line that names the store its hub lacks before any other, then the end of its driven events, then
// its serving point.
func ObservationBarrier(served, drove, named bool) string {
	switch {
	case named:
		return BarrierNamed
	case drove:
		return BarrierEvents
	case served:
		return BarrierServing
	}
	return BarrierStart
}

// ObservationWindow is how long a start of process under run is observed at least from a barrier
// that is no naming line: for a pass of each of its periodic tasks, where it has one.
func ObservationWindow(list storesites.List, process string, run storesites.Settings) time.Duration {
	if len(PeriodicTasks(list, process, run)) == 0 {
		return PassMargin
	}
	return PeriodCap + PassMargin
}

// PeriodicTasks are the periodic tasks the register names for the sites process reaches under run,
// sorted.
func PeriodicTasks(list storesites.List, process string, run storesites.Settings) []string {
	tasks := map[string]bool{}
	for _, site := range list.Sites {
		for _, reach := range site.Reached {
			if task, ok := strings.CutPrefix(reach.By, storesites.ByLoop); ok && reach.Process == process && reach.Settings.Satisfied(run) {
				tasks[task] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(tasks))
}

// NamingHold is how long a start of p under run runs on at least from the line that names store:
// two of the longest interval at which it opens the store again by a period. It returns each
// interval by the reach that has it, and refuses a periodic task whose period it does not know.
func NamingHold(list storesites.List, p storesites.Process, run storesites.Settings, store string) (time.Duration, map[string]time.Duration, error) {
	var longest time.Duration
	intervals := map[string]time.Duration{}
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range site.Reached {
			if reach.Process != p.Name || reach.Use != storesites.UseOpen || !reach.Settings.Satisfied(run) {
				continue
			}
			interval := startRetry
			if task, loop := strings.CutPrefix(reach.By, storesites.ByLoop); loop {
				var known bool
				if interval, known = loopRetry[task]; !known {
					return 0, nil, fmt.Errorf("the register names the periodic task %s of %s, which opens %s, and the audit knows no period of it", task, p.Name, store)
				}
			} else if reach.By != storesites.ByStart || p.Command[0] != "envoy-listener" {
				continue
			}
			intervals[reach.By] = interval
			longest = max(longest, interval)
		}
	}
	return 2 * longest, intervals, nil
}

// RepeatedEventsReaching are the events of the register whose open of store by process under run
// comes again until it finds the store, sorted. It refuses an event it does not know.
func RepeatedEventsReaching(list storesites.List, process string, run storesites.Settings, store string) ([]string, error) {
	var repeated []string
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range site.Reached {
			event, driven := strings.CutPrefix(reach.By, storesites.ByEvent)
			if !driven || reach.Process != process || reach.Use != storesites.UseOpen || !reach.Settings.Satisfied(run) {
				continue
			}
			kind, known := EventRetry(event)
			if !known {
				return nil, fmt.Errorf("the audit knows no retry behavior of the event %s of %s", event, process)
			}
			if kind != NoRetry && !slices.Contains(repeated, event) {
				repeated = append(repeated, event)
			}
		}
	}
	slices.Sort(repeated)
	return repeated, nil
}

func eventsReaching(list storesites.List, process string, run storesites.Settings, store string) map[string]bool {
	events := map[string]bool{}
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range site.Reached {
			if reach.Process != process || reach.Use != storesites.UseOpen || !reach.Settings.Satisfied(run) {
				continue
			}
			if reach.When == storesites.WhenStart {
				return map[string]bool{}
			}
			if event, ok := strings.CutPrefix(reach.By, storesites.ByEvent); ok {
				events[event] = true
			}
		}
	}
	return events
}

func opensOrProbesUnder(list storesites.List, event storesites.Event, run storesites.Settings) bool {
	probes := false
	for _, site := range list.Sites {
		for _, reach := range site.Reached {
			if reach.Process != event.Process || reach.By != storesites.ByEvent+event.Name {
				continue
			}
			if reach.Use == storesites.UseOpen || reach.Settings.Satisfied(run) {
				return true
			}
			probes = true
		}
	}
	return !probes
}

func drivenEvents(list storesites.List, run RunSelection) []string {
	drives := func(event storesites.Event) bool { return opensOrProbesUnder(list, event, run.Settings) }
	if run.Scenario == ScenarioMissing {
		reaching := eventsReaching(list, run.Process, run.Settings, run.Variant)
		drives = func(event storesites.Event) bool { return reaching[event.Name] }
	}
	var events []string
	for _, event := range list.Events {
		if event.Process == run.Process && drives(event) {
			events = append(events, event.Name)
		}
	}
	slices.Sort(events)
	return events
}

func openedAtStart(list storesites.List, process string, run storesites.Settings, store string) bool {
	return slices.ContainsFunc(list.Sites, func(site storesites.Site) bool {
		return site.Store == store && slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool {
			return r.Process == process && r.Settings.Satisfied(run) && r.When == storesites.WhenStart &&
				(r.Use == storesites.UseOpen || r.Use == storesites.UseProbe)
		})
	})
}
