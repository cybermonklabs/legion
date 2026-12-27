package storeaudit

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// OperatorMade is the setting the switch reads.
const OperatorMade = "ENVOY_STREAMS_OPERATOR_MADE"

// Switched are the processes the variable switches: those that may run with it, in the order of the
// audit's targets.
var Switched = []string{storesites.WebhookListener, storesites.DispatchListener, storesites.Dispatch}

// The hubs a run's account holds.
const (
	FirstHub   = "first"
	EmptyHub   = "empty"
	AppliedHub = "applied"
	ControlHub = "control"
	// OwnHub is the hub of a process's own runs: R's start set for the run, and no other store.
	OwnHub = "own"
	// NeededHub holds the stores a process needs and each it probes without needing as
	// production's hub holds it.
	NeededHub = "needed"
)

// The two grants of a run: the release's grant of the process's identity, and that grant less every
// subject on a store the run's hub lacks, but the stores R lists as needed by the process under the
// run's settings.
const (
	GrantRelease    = "release"
	GrantLessAbsent = "less-absent"
)

// Grants are the grants under which the runs on every hub but the needed one go.
var Grants = []string{GrantRelease, GrantLessAbsent}

// The scenarios of the audit's runs.
const (
	ScenarioFirst   = FirstHub
	ScenarioEmpty   = EmptyHub
	ScenarioApplied = AppliedHub
	ScenarioControl = ControlHub
	ScenarioOwn     = OwnHub
	// ScenarioMissing is a run on a hub that lacks one needed store.
	ScenarioMissing = "missing"
	// ScenarioWithoutAdded is a first-hub run without the added settings a run can go without.
	ScenarioWithoutAdded = "without-added"
	// ScenarioBesideWithoutAdded is the untagged first-hub run that goes beside the run without the
	// added settings, in the target that holds one to the other. It is the first-hub run again, so
	// that run's storeaudit pass answers for it.
	ScenarioBesideWithoutAdded = "beside-without-added"
)

// RunSelection is one run of the register's inventory, without the build that makes it.
type RunSelection struct {
	// ID names the run: its scenario, process, variant and grant.
	ID       string              `json:"id"`
	Scenario string              `json:"scenario"`
	Process  string              `json:"process"`
	Hub      string              `json:"hub"`
	Grant    string              `json:"grant"`
	Settings storesites.Settings `json:"settings"`
	// Variant is an own-hub run's name (OwnHubRun), or the store a missing-alone run's hub lacks.
	Variant string `json:"variant,omitempty"`
}

func runID(scenario, process, variant, grant string) string {
	parts := slices.DeleteFunc([]string{scenario, process, variant, grant}, func(part string) bool { return part == "" })
	return strings.Join(parts, "/")
}

// RunPair is a run of the untagged build and the storeaudit build's run it is compared with.
type RunPair struct {
	Untagged, Tagged RunSelection
}

// ProcessOf is the register's process of that name.
func ProcessOf(list storesites.List, name string) (storesites.Process, error) {
	i := slices.IndexFunc(list.Processes, func(p storesites.Process) bool { return p.Name == name })
	if i < 0 {
		return storesites.Process{}, fmt.Errorf("the register lists no process %s", name)
	}
	return list.Processes[i], nil
}

// OwnHubFloor is the combined serving and planned observation duration required by the registered
// readiness probe for an own-hub run. Other run selections have no probe floor.
func OwnHubFloor(p storesites.Process, run RunSelection) (time.Duration, error) {
	if run.Scenario != ScenarioOwn {
		return 0, nil
	}
	if p.Readiness == nil {
		return 0, fmt.Errorf("the register gives %s no readiness probe", p.Name)
	}
	period, err := time.ParseDuration(p.Readiness.Period)
	if err != nil {
		return 0, fmt.Errorf("the register's readiness period of %s, %q: %w", p.Name, p.Readiness.Period, err)
	}
	return period * time.Duration(p.Readiness.FailureThreshold), nil
}

// ProductionSettings are p's production settings, with the switch on or unset.
func ProductionSettings(p storesites.Process, switched bool) storesites.Settings {
	value := ""
	if switched {
		value = "1"
	}
	return p.Settings.With(storesites.Settings{OperatorMade: value})
}

// Runs are the audit's runs, in the order of its targets: each switched process's run on the first
// hub, the empty hub, the applied hub and its control hub under each grant; where it drops an added
// setting, its run without its added settings; its own-hub runs under each grant; its run of each
// store missing alone; and, where it drops an added setting, the first-hub run beside its run
// without them.
func Runs(list storesites.List) ([]RunSelection, error) {
	var processes []storesites.Process
	for _, name := range Switched {
		p, err := ProcessOf(list, name)
		if err != nil {
			return nil, err
		}
		processes = append(processes, p)
	}
	var runs []RunSelection
	add := func(scenario string, p storesites.Process, variant, hub, grant string, settings storesites.Settings) {
		runs = append(runs, RunSelection{ID: runID(scenario, p.Name, variant, grant), Scenario: scenario, Process: p.Name,
			Hub: hub, Grant: grant, Settings: settings, Variant: variant})
	}
	for _, scenario := range []string{ScenarioFirst, ScenarioEmpty, ScenarioApplied, ScenarioControl} {
		for _, p := range processes {
			for _, grant := range Grants {
				add(scenario, p, "", scenario, grant, ProductionSettings(p, scenario != ScenarioControl))
			}
		}
	}
	for _, p := range processes {
		if len(DroppedSettings(p)) > 0 {
			add(ScenarioWithoutAdded, p, "", FirstHub+" without its added settings", GrantRelease, ProductionSettings(p, true))
		}
	}
	for _, p := range processes {
		for _, own := range OwnHubRuns(list, p) {
			for _, grant := range Grants {
				add(ScenarioOwn, p, own.Name, OwnHub, grant, own.Settings)
			}
		}
	}
	for _, p := range processes {
		for _, store := range MissingAloneStores(list, p) {
			add(ScenarioMissing, p, store, NeededHub+" less "+store, GrantRelease, ProductionSettings(p, true))
		}
	}
	for _, p := range processes {
		if len(DroppedSettings(p)) > 0 {
			add(ScenarioBesideWithoutAdded, p, "", FirstHub, GrantRelease, ProductionSettings(p, true))
		}
	}
	return runs, nil
}

// SelectRun is the run of Runs of that scenario, process, variant and grant.
func SelectRun(list storesites.List, scenario, process, variant, grant string) (RunSelection, error) {
	runs, err := Runs(list)
	if err != nil {
		return RunSelection{}, err
	}
	id := runID(scenario, process, variant, grant)
	i := slices.IndexFunc(runs, func(run RunSelection) bool { return run.ID == id })
	if i < 0 {
		return RunSelection{}, fmt.Errorf("the register calls for no run %s", id)
	}
	return runs[i], nil
}

// ExpectedPairs are the comparisons the register calls for: each of Runs in the untagged build, with
// its storeaudit pass.
func ExpectedPairs(list storesites.List) ([]RunPair, error) {
	runs, err := Runs(list)
	if err != nil {
		return nil, err
	}
	pairs := make([]RunPair, len(runs))
	for i, run := range runs {
		pairs[i] = RunPair{Untagged: run, Tagged: run}
		if run.Scenario == ScenarioBesideWithoutAdded {
			if pairs[i].Tagged, err = SelectRun(list, ScenarioFirst, run.Process, "", GrantRelease); err != nil {
				return nil, err
			}
		}
	}
	return pairs, nil
}

// ProductionRunName names the own-hub run under the process's production settings, which changes no
// setting.
const ProductionRunName = "production"

// OwnHubRun is one of a process's runs on its own hub: its settings, and its name, the one setting
// whose value differs from production's as <setting>=<value>.
type OwnHubRun struct {
	Name     string
	Settings storesites.Settings
}

// OwnHubRuns are p's runs on its own hub: one under its production settings, then one for each
// other value of each setting a reach of p names, in the order of the setting and the value, less
// each value the register excludes. ENVOY_STREAMS_OPERATOR_MADE is 1 in every run, though reaches
// name it unset: only the control hubs run it unset.
func OwnHubRuns(list storesites.List, p storesites.Process) []OwnHubRun {
	production := ProductionSettings(p, true)
	others := map[[2]string]bool{}
	for _, site := range list.Sites {
		for _, reach := range site.Reached {
			if reach.Process != p.Name {
				continue
			}
			for key, value := range reach.Settings {
				if key == OperatorMade || production[key] == value {
					continue
				}
				if slices.ContainsFunc(p.Excluded, func(e storesites.Excluded) bool { return e.Setting == key && e.Value == value }) {
					continue
				}
				others[[2]string{key, value}] = true
			}
		}
	}
	runs := []OwnHubRun{{Name: ProductionRunName, Settings: production}}
	for _, other := range slices.SortedFunc(maps.Keys(others), func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	}) {
		runs = append(runs, OwnHubRun{Name: other[0] + "=" + other[1], Settings: production.With(storesites.Settings{other[0]: other[1]})})
	}
	return runs
}

// NeededStores are the stores of the register that process needs under run.
func NeededStores(list storesites.List, process string, run storesites.Settings) []string {
	var stores []string
	for _, s := range list.Stores {
		if slices.ContainsFunc(s.NeededBy, func(n storesites.Need) bool { return n.Process == process && n.Settings.Satisfied(run) }) {
			stores = append(stores, s.Name)
		}
	}
	return stores
}

// MakerOf is the register's maker of store.
func MakerOf(list storesites.List, store string) (storesites.Maker, bool) {
	for _, s := range list.Stores {
		if s.Name == store {
			return s.Maker, true
		}
	}
	return storesites.Maker{}, false
}

// MissingAloneStores are the stores p needs under its production settings that a process names with
// their maker's repair when they are missing, in the register's order: each the store of a run of it
// missing alone. A store an operator step makes keeps the message of its own code, which names no
// repair.
func MissingAloneStores(list storesites.List, p storesites.Process) []string {
	return slices.DeleteFunc(NeededStores(list, p.Name, ProductionSettings(p, true)), func(store string) bool {
		maker, _ := MakerOf(list, store)
		return maker.Kind == storesites.MakerOperatorStep
	})
}

// EventsReaching are the events of the register that reach process's open of store under run, where
// no open of it comes at the start: the events a run drives for process to reach the store. Where an
// open comes at the start, it is none.
func EventsReaching(list storesites.List, process string, run storesites.Settings, store string) map[string]bool {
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

func drivenEvents(list storesites.List, run RunSelection) []string {
	reaching := map[string]bool{}
	if run.Scenario == ScenarioMissing {
		reaching = EventsReaching(list, run.Process, run.Settings, run.Variant)
	}
	var events []string
	for _, event := range list.Events {
		if event.Process == run.Process && (run.Scenario != ScenarioMissing || reaching[event.Name]) {
			events = append(events, event.Name)
		}
	}
	slices.Sort(events)
	return events
}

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
	"intake-takeover":         2 * time.Second,
	"ci-intake-bind":          2 * time.Second,
	"merge-state-reader":      min(5*time.Second, PeriodCap),
	"ci-verify":               min(5*time.Second, PeriodCap),
	"private-projects-writer": min(5*time.Second, PeriodCap),
	"ci-reconcile":            min(5*time.Minute, PeriodCap),
	"redelivery-sweep":        min(10*time.Second, PeriodCap),
}

var eventRetried = map[string]bool{
	"role-routed-outbox":   true,
	"ci-copy-reference":    true,
	"ci-verification-read": false,
	"ci-state-recreated":   false,
	"reconnect":            false,
}

var startNeeds = []string{"ENVOY_NOTIFICATIONS", "ENVOY_CI_EVENTS", "KV_envoy_dpop_proofs"}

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
	// on until two retries of them after its naming line.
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
			retried, known := eventRetried[event]
			if !known {
				return nil, fmt.Errorf("the audit knows no retry behavior of the event %s of %s", event, process)
			}
			if retried && !slices.Contains(repeated, event) {
				repeated = append(repeated, event)
			}
		}
	}
	slices.Sort(repeated)
	return repeated, nil
}

func openedAtStart(list storesites.List, process string, run storesites.Settings, store string) bool {
	return slices.ContainsFunc(list.Sites, func(site storesites.Site) bool {
		return site.Store == store && slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool {
			return r.Process == process && r.Settings.Satisfied(run) && r.When == storesites.WhenStart &&
				(r.Use == storesites.UseOpen || r.Use == storesites.UseProbe)
		})
	})
}

// TimingSettings are the settings by which each program takes the rig's cap on its periods. Each
// changes when a loop runs, never which store it touches, so a run under it is still a run under
// production's settings: the register adds it, with no value, for each process whose program reads
// it, and a run without the added settings keeps it (KeptSetting).
var TimingSettings = map[string]string{
	"envoy-listener": "ENVOY_PERIOD_CAP",
	"envoy-dispatch": "DISPATCH_PERIOD_CAP",
}

// TimingSetting is whether key is a program's timing setting (TimingSettings).
func TimingSetting(key string) bool {
	for _, setting := range TimingSettings {
		if setting == key {
			return true
		}
	}
	return false
}

// KeptSetting is an added setting that a run without the added settings keeps: a setting of the
// rig's connection, or the rig's timing setting.
func KeptSetting(key string) bool {
	return connectionSetting(key) || TimingSetting(key)
}

func connectionSetting(key string) bool {
	switch key {
	case "NATS_URLS", "NATS_SERVICE_TOKEN_FILE", "PORT", "ENVOY_LISTEN_FD", "ENVOY_API_TOKEN", "ENVOY_STOREAUDIT_SITES",
		"DATABASE_URL", "DISPATCH_GITHUB_API_BASE", "DISPATCH_LISTEN_FD", "DISPATCH_PORT", "DISPATCH_LISTEN_HOST",
		"DISPATCH_IDENTITY", "DISPATCH_IDENTITY_HEADER_TRUSTED":
		return true
	}
	return false
}

// DroppedSettings are the added settings of p that a run without its added settings leaves out:
// each that such a run does not keep (KeptSetting).
func DroppedSettings(p storesites.Process) []string {
	var dropped []string
	for _, a := range p.Added {
		if !KeptSetting(a.Setting) {
			dropped = append(dropped, a.Setting)
		}
	}
	return dropped
}

// GatedWrites are the creates and updates that the sites the register lists for process under run
// send, sorted. A control whose process has none has no write to see.
func GatedWrites(list storesites.List, process string, run storesites.Settings) []StoreOperation {
	writes := map[StoreOperation]bool{}
	for _, site := range list.Sites {
		if !slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool { return r.Process == process && r.Settings.Satisfied(run) }) {
			continue
		}
		for _, verb := range site.Verbs {
			if verb == storesites.VerbCreate || verb == storesites.VerbUpdate {
				writes[StoreOperation{Store: site.Store, Verb: verb}] = true
			}
		}
	}
	return slices.SortedFunc(maps.Keys(writes), StoreOperation.Compare)
}

// MachineID is the machine id with which p's identity connects under run: its ENVOY_MACHINE_ID,
// else the name of the workload production runs it in.
func MachineID(p storesites.Process, run storesites.Settings) string {
	if id := run["ENVOY_MACHINE_ID"]; id != "" && id != storesites.Set {
		return id
	}
	_, name, _ := strings.Cut(p.Machine, "/")
	return name
}

// ReleaseGrant is the grant the release's auth callout answers p's identity with under run
// (natscallout's serviceGrant): the kind's grant, with Dispatch's writes of the private-projects
// bucket and each listener's reads of it.
func ReleaseGrant(p storesites.Process, run storesites.Settings) (natsgrant.Permissions, error) {
	var grant natsgrant.Permissions
	var private []string
	switch machineID := MachineID(p, run); p.Identity {
	case "dispatch":
		grant, private = natsgrant.Dispatch(machineID), natsgrant.PrivateProjectsWrite()
	case "listener":
		grant, private = natsgrant.Listener(machineID), natsgrant.PrivateProjectsRead()
	case "webhook-listener":
		grant, private = natsgrant.WebhookListener(machineID), natsgrant.PrivateProjectsRead()
	default:
		return natsgrant.Permissions{}, fmt.Errorf("no grant is rendered of the identity %s", p.Identity)
	}
	grant.Publish = append(grant.Publish, private...)
	return grant, nil
}

// ReducedGrant is p's release grant under run less every subject on a store the hub lacks (held are
// the stores it holds), but the stores R lists as needed by p under run, and each subject it took
// out. A subject is on a store when a token names it: the stream's name, or a bucket's own after
// $KV.
func ReducedGrant(list storesites.List, release storesites.Release, p storesites.Process, run storesites.Settings, held []string) (natsgrant.Permissions, []string, error) {
	kept := append(slices.Clone(held), release.Needed(p.Name, run)...)
	named := map[string]bool{}
	for _, s := range list.Stores {
		named[s.Name] = true
	}
	for _, s := range topology.Declared() {
		named[s.Name()] = true
	}
	absent := func(subject string) (string, bool) {
		tokens := strings.Split(subject, ".")
		for i, token := range tokens {
			store := ""
			switch {
			case token == "*" || token == ">":
			case i == 1 && tokens[0] == "$KV":
				store = "KV_" + token
			case named[token] || strings.HasPrefix(token, "KV_"):
				store = token
			}
			if store != "" && !slices.Contains(kept, store) {
				return store, true
			}
		}
		return "", false
	}
	grant, err := ReleaseGrant(p, run)
	if err != nil {
		return natsgrant.Permissions{}, nil, err
	}
	var removed []string
	for _, side := range []struct {
		direction string
		subjects  *[]string
	}{{"publish", &grant.Publish}, {"subscribe", &grant.Subscribe}} {
		all := *side.subjects
		*side.subjects = slices.DeleteFunc(slices.Clone(all), func(subject string) bool {
			store, ok := absent(subject)
			if ok {
				removed = append(removed, fmt.Sprintf("%s %s (%s)", side.direction, subject, store))
			}
			return ok
		})
		if len(*side.subjects) == 0 && len(all) > 0 {
			return natsgrant.Permissions{}, nil, fmt.Errorf("%s's grant less the absent stores allows no %s subject", p.Identity, side.direction)
		}
	}
	return grant, removed, nil
}

// CommandRoot is the main package of the program a register command names.
func CommandRoot(command []string) (string, error) {
	if len(command) > 0 {
		switch command[0] {
		case "envoy-listener":
			return "github.com/sjawhar/envoy/cmd/listener", nil
		case "envoy-dispatch":
			return "github.com/sjawhar/envoy/cmd/dispatch", nil
		}
	}
	return "", fmt.Errorf("the register names the program %q, which the audit does not build", command)
}
