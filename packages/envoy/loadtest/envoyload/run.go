package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/consumernames"
)

// The values of a run file that the driver gives a meaning (README "The run file").
const (
	DriverListener = "listener"
	DispatchOn     = "on"
	DispatchOff    = "off"
	ObserverCore   = "core"

	VariantNormal             = "normal"
	VariantInvalidBuild       = "invalid_build"
	VariantPreCounterBaseline = "pre_counter_baseline"

	// BaselineCommit is the commit a build names to be built at the baseline; the render resolves
	// it before submission, never the worker (README "Builds").
	BaselineCommit = "baseline"
	// MergeCommit is the commit a build names to be built at the merge commit that the render's
	// -merge-commit gives (README "Builds").
	MergeCommit = "merge"

	programListener                = "listener"
	programDispatch                = "dispatch"
	programProbe                   = "probe"
	dispatchModeServer             = "server"
	defaultObserverServer          = "nats-0"
	questionMapAxis                = "question_map_per_s"
	faultBuildTag                  = "envoyharnessfault"
	dropBuildTag                   = "envoyharnessdrop"
	observationBuildTag            = "envoy_observation_test"
	listenerObservationAddrSetting = "ENVOY_OBSERVATION_ADDR"
)

// RunFile is a run file as written (README "The run file"). ParseRunFile decodes it strictly: a
// field the README does not name is refused. Sessions is session_assignment.
type RunFile struct {
	Checks         []string         `yaml:"checks"`
	Variant        string           `yaml:"variant"`
	DriveCoverage  *[]string        `yaml:"drive_coverage,omitempty"`
	Driver         string           `yaml:"driver"`
	Executor       string           `yaml:"executor"`
	ExternalTest   *RunExternalTest `yaml:"external_test"`
	ResultsFolder  string           `yaml:"results_folder"`
	Harness        RunHarness       `yaml:"harness"`
	Observers      []string         `yaml:"observers"`
	Builds         []RunBuild       `yaml:"builds"`
	Programs       []RunProgram     `yaml:"programs"`
	Sessions       []SessionShare   `yaml:"session_assignment"`
	ObserverServer string           `yaml:"observer_server"`
	Seed           int64            `yaml:"seed"`
	Phases         []RunPhase       `yaml:"phases"`
	Dispatch       string           `yaml:"dispatch"`
	Corpus         *RunCorpus       `yaml:"corpus"`
	Audit          *RunAudit        `yaml:"audit"`
	RuleOverrides  []RuleOverride   `yaml:"rule_overrides"`
	Settle         RunSettle        `yaml:"settle"`
	Knobs          map[string]any   `yaml:"knobs"`
	NATS           RunNATS          `yaml:"nats"`
	ExpectFail     []string         `yaml:"expect_fail"`
	MustPass       bool             `yaml:"must_pass"`
}

// RunExternalTest is the external_test descriptor as written ("External tests").
type RunExternalTest struct {
	SourceCommit      string            `yaml:"source_commit"`
	Argv              []string          `yaml:"argv"`
	Env               map[string]string `yaml:"env"`
	MaxDuration       string            `yaml:"max_duration"`
	ExpectedArtifacts []string          `yaml:"expected_artifacts"`
	Mode              string            `yaml:"mode"`
}

// RunHarness is the harness's own build: its commit, which the render's -harness-commit sets, and
// the patches applied to its checkout before its programs are built.
type RunHarness struct {
	Commit   string   `yaml:"commit"`
	Controls []string `yaml:"controls"`
}

// RunNATS is the NATS containers' memory and store volumes (README "Top-level fields", nats):
// Memory is each container's request and limit, a whole number of Mi or Gi, SizedFrom names the run
// whose cgroup peak sized a Memory above DefaultNATSMemory, and StoreGiB is the size of each
// server's store volume, which sets the volume's rates. StoreBelowProduction admits a volume whose
// disk is slower than production's, for a run whose numbers nobody compares.
type RunNATS struct {
	Memory    string         `yaml:"memory"`
	SizedFrom *NATSSizedFrom `yaml:"sized_from"`
	StoreGiB  int            `yaml:"store_gib"`

	StoreBelowProduction bool `yaml:"store_below_production,omitempty"`
}

// NATSSizedFrom is the run that a NATS memory above production's is sized from, and the cgroup
// peak in bytes that its record gives a NATS server (processes[].peak_memory_bytes).
type NATSSizedFrom struct {
	Run             string `yaml:"run"`
	CgroupPeakBytes uint64 `yaml:"cgroup_peak_bytes"`
}

// RunBuild is one entry of builds ("Builds"). An entry with a Drive is started by that drive alone,
// and the run's own programs run the entry of their name without one.
type RunBuild struct {
	Program        string            `yaml:"program"`
	Drive          string            `yaml:"drive,omitempty"`
	Commit         string            `yaml:"commit"`
	Digest         string            `yaml:"digest"`
	Baseline       bool              `yaml:"baseline,omitempty"`
	Settings       map[string]string `yaml:"settings"`
	Tags           []string          `yaml:"tags"`
	LDFlags        []string          `yaml:"ldflags"`
	Flags          map[string]string `yaml:"flags"`
	Controls       []string          `yaml:"controls"`
	BeforeCounters bool              `yaml:"before_counters"`
}

// Spec is the build as BuildProgram takes it. `commit: baseline` is a Baseline spec whose Commit
// is empty until the render resolves it.
func (b RunBuild) Spec() BuildSpec {
	s := BuildSpec{
		Program:        b.Program,
		Drive:          b.Drive,
		Commit:         b.Commit,
		Digest:         b.Digest,
		Baseline:       b.Baseline,
		Tags:           slices.Clone(b.Tags),
		LDFlags:        slices.Clone(b.LDFlags),
		Flags:          maps.Clone(b.Flags),
		Controls:       slices.Clone(b.Controls),
		Settings:       maps.Clone(b.Settings),
		BeforeCounters: b.BeforeCounters,
	}
	if b.Commit == BaselineCommit {
		s.Commit, s.Baseline = "", true
	}
	return s
}

// RunProgram is one entry of programs: one program the run starts and each of its process
// generations ("Programs and their identities").
type RunProgram struct {
	Program     string          `yaml:"program"`
	Mode        string          `yaml:"mode"`
	MachineID   string          `yaml:"machine_id"`
	Edge        bool            `yaml:"edge"`
	Generations []RunGeneration `yaml:"generations"`
}

// RunGeneration is one process generation's own identities.
type RunGeneration struct {
	InstanceID  string `yaml:"instance_id"`
	Address     string `yaml:"address"`
	InboxPrefix string `yaml:"inbox_prefix"`
	NATSUser    string `yaml:"nats_user"`
}

// SessionShare is the share of the profile's simulated sessions that registers with the listener
// replica of MachineID.
type SessionShare struct {
	MachineID string  `yaml:"machine_id"`
	Share     float64 `yaml:"share"`
}

// RunPhase is one entry of phases ("Phases").
type RunPhase struct {
	Name           string             `yaml:"name"`
	Profile        string             `yaml:"profile"`
	Scale          string             `yaml:"scale"`
	Steps          []float64          `yaml:"steps"`
	StepDuration   string             `yaml:"step_duration"`
	Axes           map[string]float64 `yaml:"axes"`
	Ramp           string             `yaml:"ramp"`
	Duration       string             `yaml:"duration"`
	ReplayRatePerS *float64           `yaml:"replay_rate_per_s"`
	Events         []PhaseEvent       `yaml:"events"`
	Fault          *PhaseFault        `yaml:"fault"`
}

// PhaseEvent is one entry of a phase's events: {event: <name>, at: <time from the phase's start>,
// <parameters>}.
type PhaseEvent struct {
	Event  string
	At     string
	Params map[string]any
}

// UnmarshalYAML reads the event's name and time, and keeps every other key as a parameter.
func (e *PhaseEvent) UnmarshalYAML(node *yaml.Node) error {
	params, err := decodeNamedEntry(node, "event", &e.Event)
	if err != nil {
		return err
	}
	if at, ok := params["at"]; ok {
		s, isString := at.(string)
		if !isString {
			return fmt.Errorf("line %d: event %s: at %v is not a duration", node.Line, e.Event, at)
		}
		e.At = s
		delete(params, "at")
	}
	e.Params = params
	return nil
}

// MarshalYAML writes the event as the run file does.
func (e PhaseEvent) MarshalYAML() (any, error) {
	m := make(map[string]any, len(e.Params)+2)
	maps.Copy(m, e.Params)
	m["event"], m["at"] = e.Event, e.At
	return m, nil
}

// PhaseFault is a phase's one planted fault: {fault: <name>, <parameters>}.
type PhaseFault struct {
	Fault  string
	Params map[string]any
}

// UnmarshalYAML reads the fault's name and keeps every other key as a parameter.
func (f *PhaseFault) UnmarshalYAML(node *yaml.Node) error {
	params, err := decodeNamedEntry(node, "fault", &f.Fault)
	if err != nil {
		return err
	}
	f.Params = params
	return nil
}

// MarshalYAML writes the fault as the run file does.
func (f PhaseFault) MarshalYAML() (any, error) {
	m := make(map[string]any, len(f.Params)+1)
	maps.Copy(m, f.Params)
	m["fault"] = f.Fault
	return m, nil
}

func decodeNamedEntry(node *yaml.Node, key string, name *string) (map[string]any, error) {
	var m map[string]any
	if err := node.Decode(&m); err != nil {
		return nil, err
	}
	s, ok := m[key].(string)
	if !ok || s == "" {
		return nil, fmt.Errorf("line %d: the entry names no %s", node.Line, key)
	}
	*name = s
	delete(m, key)
	return m, nil
}

// RunCorpus is the corpus a replay sends.
type RunCorpus struct {
	Name           string `yaml:"name"`
	ManifestSHA256 string `yaml:"manifest_sha256"`
}

// RunAudit is the audit connections of the API audit tally.
type RunAudit struct {
	PendingLimits *AuditPendingLimits `yaml:"pending_limits"`
	NoJS          bool                `yaml:"nojs"`
}

// AuditPendingLimits are each audit subscription's pending limits.
type AuditPendingLimits struct {
	Msgs  int `yaml:"msgs"`
	Bytes int `yaml:"bytes"`
}

// RuleOverride replaces one alert rule's expression, its `for`, or both, for one run.
type RuleOverride struct {
	Alert string `yaml:"alert"`
	Expr  string `yaml:"expr"`
	For   string `yaml:"for"`
}

// RunSettle is the longest the run waits, after a phase or an event, for the work it waits on.
type RunSettle struct {
	Bound string `yaml:"bound"`
}

// ParseRunFile decodes one run file, refusing a field the README does not name and a second
// document.
func ParseRunFile(data []byte) (*RunFile, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var rf RunFile
	if err := dec.Decode(&rf); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("run file: empty")
		}
		return nil, fmt.Errorf("run file: %w", err)
	}
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, errors.New("run file: more than one YAML document")
	}
	return &rf, nil
}

// EffectiveRun is a run file as the driver applies it. Run is the file with each default
// applied, the render's flags and the -observers override among them; the record keeps it as
// run.effective. Observers is the effective observer list and ObserversOverride the -observers
// list, nil where none was given.
type EffectiveRun struct {
	Run               RunFile
	Executor          string
	Observers         []string
	ObserversOverride []string
	Dispatch          bool
	Builds            []BuildSpec
	ExternalTest      *ExternalTestSpec
	Phases            []EffectivePhase
	Settle            time.Duration
	Duration          time.Duration
	NATSMemory        int64
}

// EffectivePhase is one phase as the driver runs it. Profiles holds the resolved profile of its
// scale, or of each of its steps; QuestionMapPerS is the highest question-map rate among them.
// Each event's At is its time from the phase's start, as the run file writes it. Length is the
// phase's ramp and duration, or each step's ramp and step duration.
type EffectivePhase struct {
	Name            string
	Profiles        []ResolvedProfile
	Ramp            time.Duration
	Duration        time.Duration
	StepDuration    time.Duration
	Length          time.Duration
	QuestionMapPerS float64
	Events          []ScheduledEvent
	Fault           *ScheduledEvent
}

// Meta is the record's run: the file's name and SHA-256, and the run as the driver applies it.
func (e *EffectiveRun) Meta(file string, data []byte) (RunMeta, error) {
	if err := validateDriveCoverage(e.Run.DriveCoverage); err != nil {
		return RunMeta{}, fmt.Errorf("run file: %w", err)
	}
	encoded, err := yaml.Marshal(e.Run)
	if err != nil {
		return RunMeta{}, fmt.Errorf("run file: %w", err)
	}
	var effective map[string]any
	if err := yaml.Unmarshal(encoded, &effective); err != nil {
		return RunMeta{}, fmt.Errorf("run file: %w", err)
	}
	return RunMeta{
		File:              file,
		FileSHA256:        sha256Hex(data),
		Checks:            slices.Clone(e.Run.Checks),
		Variant:           e.Run.Variant,
		Effective:         effective,
		Observers:         slices.Clone(e.Observers),
		ObserversOverride: slices.Clone(e.ObserversOverride),
		ExpectFail:        slices.Clone(e.Run.ExpectFail),
		MustPass:          e.Run.MustPass,
		Knobs:             maps.Clone(e.Run.Knobs),
	}, nil
}

func (e *EffectiveRun) watched() bool {
	return slices.ContainsFunc(e.Observers, func(name string) bool { return name != ObserverCore })
}

// Observer is one observer a run starts (README "observers"). Prepare runs once started.json is
// written, before the builds, on a context that ends at the attempt's work deadline
// (runAttempt.run): what it starts that must run past that deadline takes a lifetime of its own.
// In a load run, Prepare registers the observer's hooks on the running driver
// (ObserverContext.Driver); a hook registered outside Prepare is refused. Each of Finalizers then
// runs, in the run's observer order, on the completed evidence of the attempt's end. Side A
// registers core; another side registers its own with RegisterObserverImpl.
type Observer interface {
	Name() string
	Prepare(ctx context.Context, oc *ObserverContext) error
	Finalizers() []Finalizer
}

// ObserverContext is what an observer is given: the run, the attempt's recorder, the attempt's
// working directory and, for a run of executor load, its driver, which is nil for every other
// executor. The driver is made with the context, before the builds, and the load workload made
// from the context runs its hooks (loadWorkload.driver). FinalizationBound is the bound of the
// attempt's end, which counts from the workload cut; DefaultFinalizationBound where 0.
type ObserverContext struct {
	Run               *EffectiveRun
	Recorder          *AttemptRecorder
	WorkDir           string
	Driver            *LoadDriver
	FinalizationBound time.Duration
}

var observerRegistry = struct {
	sync.RWMutex
	m map[string]Observer
}{m: map[string]Observer{ObserverCore: coreObserver{}}}

// RegisterObserverImpl adds an observer a run file or -observers may name. It panics on a nil
// observer, an empty name or a taken name, as a registration at init does.
func RegisterObserverImpl(o Observer) {
	if o == nil || o.Name() == "" {
		panic("envoyload: RegisterObserverImpl needs an observer with a name")
	}
	observerRegistry.Lock()
	defer observerRegistry.Unlock()
	if _, ok := observerRegistry.m[o.Name()]; ok {
		panic("envoyload: observer " + o.Name() + " is registered twice")
	}
	observerRegistry.m[o.Name()] = o
}

func lookupObserver(name string) (Observer, bool) {
	observerRegistry.RLock()
	defer observerRegistry.RUnlock()
	o, ok := observerRegistry.m[name]
	return o, ok
}

func attachObservers(ctx context.Context, oc *ObserverContext) error {
	for _, name := range oc.Run.Observers {
		o, ok := lookupObserver(name)
		if !ok {
			return fmt.Errorf("observer %q is not registered", name)
		}
		if err := notStarted(ctx, "observer "+name); err != nil {
			return err
		}
		oc.Driver.prepare(name)
		err := o.Prepare(ctx, oc)
		err = errors.Join(err, oc.Driver.prepared())
		if err != nil {
			return fmt.Errorf("observer %s: %w", name, err)
		}
		for _, f := range o.Finalizers() {
			f.Observer = cmp.Or(f.Observer, name)
			if f.Name == "" || f.Run == nil || f.Observer != name {
				return fmt.Errorf("observer %s: finalizer %q needs a name, a function and its own observer's name", name, f.Name)
			}
			oc.Recorder.Finalizers = append(oc.Recorder.Finalizers, f)
		}
	}
	return nil
}

type coreObserver struct{}

func (coreObserver) Name() string { return ObserverCore }

func (coreObserver) Prepare(context.Context, *ObserverContext) error { return nil }

func (coreObserver) Finalizers() []Finalizer {
	return []Finalizer{{Name: "core.evidence", Observer: ObserverCore, Run: coreEvidence}}
}

func coreEvidence(_ context.Context, in *FinalizationInput) (FinalizerResult, error) {
	var problems []string
	for _, o := range in.Outputs {
		problems = append(problems, o.Problems()...)
	}
	for _, b := range in.Builds {
		if b.Error != nil || b.BinarySHA256 == nil {
			problems = append(problems, b.Program+": no binary")
		}
	}
	verdict := VerdictPass
	if len(problems) > 0 {
		verdict = VerdictFail
	}
	return FinalizerResult{Verdict: verdict, Record: map[string]any{
		"process_outputs": len(in.Outputs),
		"event_parts":     len(in.EventParts),
		"builds":          len(in.Builds),
		"problems":        nonNilSlice(problems),
	}}, nil
}

type runRule struct {
	name     string
	applies  func(*RunFile) bool
	validate func(*RunFile) error
}

var runRules = struct {
	sync.RWMutex
	rules []runRule
}{}

// RegisterRunRule adds a rule ValidateRunFile applies to each run file for which applies is true,
// and to no other; both get the run file with its defaults applied and must not change it. It
// panics on an empty or taken name or a nil function, as a registration at init does.
func RegisterRunRule(name string, applies func(*RunFile) bool, validate func(*RunFile) error) {
	if name == "" || applies == nil || validate == nil {
		panic("envoyload: RegisterRunRule needs a name and both functions")
	}
	runRules.Lock()
	defer runRules.Unlock()
	if slices.ContainsFunc(runRules.rules, func(r runRule) bool { return r.name == name }) {
		panic("envoyload: run rule " + name + " is registered twice")
	}
	runRules.rules = append(runRules.rules, runRule{name, applies, validate})
}

func registeredRunRules() []runRule {
	runRules.RLock()
	defer runRules.RUnlock()
	return slices.Clone(runRules.rules)
}

var committedProfiles = sync.OnceValues(CommittedProfiles)

type runCheck struct{ errs []error }

func (c *runCheck) add(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf(format, args...))
}

func (c *runCheck) join(err error) {
	if err != nil {
		c.errs = append(c.errs, err)
	}
}

type programIndex struct {
	listeners map[string]*RunProgram
	programs  map[string]bool
}

// ValidateRunFile applies a run file's defaults and refuses it where it breaks a rule of README
// "The run file": each program generation's own identities, each session's listener replica, each
// phase's profile, events and fault, the question-map rate that needs Dispatch, and the NATS
// containers' memory. observersOverride, where not nil, replaces the file's observers. Each rule
// registered with RegisterRunRule then judges the run files it applies to. The error names every
// refusal.
func ValidateRunFile(rf *RunFile, observersOverride []string) (*EffectiveRun, error) {
	if rf == nil {
		return nil, errors.New("run file: none")
	}
	eff := &EffectiveRun{Run: rf.withDefaults()}
	run := &eff.Run
	var c runCheck

	if len(run.Checks) == 0 {
		c.add("checks is required")
	}
	for i, id := range run.Checks {
		if id == "" || slices.Contains(run.Checks[:i], id) {
			c.add("checks[%d] %q is empty or named twice", i, id)
		} else if _, ok := CheckClauseManifest(id); !ok {
			c.add("checks[%d] %q is no check of the clause manifest", i, id)
		}
	}
	switch run.Variant {
	case VariantNormal:
	case VariantPreCounterBaseline:
		if !slices.ContainsFunc(run.Builds, func(b RunBuild) bool { return b.Drive == "" && b.BeforeCounters }) {
			c.add("variant pre_counter_baseline needs a build with before_counters: true")
		}
	default:
		if _, ok := variantKinds[run.Variant]; !ok {
			c.add("variant %q is not normal, pre_counter_baseline or a variant of the clause manifest (%s)",
				run.Variant, strings.Join(slices.Sorted(maps.Keys(variantKinds)), ", "))
			break
		}
		for _, id := range run.Checks {
			if m, ok := CheckClauseManifest(id); !ok || !m.hasVariant(run.Variant) {
				c.add("variant %s is refused for check %q: the clause manifest gives it no clause of that variant", run.Variant, id)
			}
		}
	}
	if run.Driver != DriverListener {
		c.add("driver %q is refused: only listener is a session driver", run.Driver)
	}
	eff.Executor = run.Executor
	if _, ok := LookupExecutor(run.Executor); !ok {
		c.add("executor %q is not registered", run.Executor)
	}
	eff.Observers, eff.ObserversOverride = c.observers(run.Observers, observersOverride)
	run.Observers = slices.Clone(eff.Observers)

	if run.Harness.Commit != "" && !commitPattern.MatchString(run.Harness.Commit) {
		c.add("harness.commit %q is not a full commit", run.Harness.Commit)
	}
	for _, p := range run.Harness.Controls {
		if !controlPath(p) {
			c.add("harness.controls %q is not a patch under controls/", p)
		}
	}
	if run.ResultsFolder != "" && !folderPattern.MatchString(run.ResultsFolder) {
		c.add("results_folder %q is not one plain folder name", run.ResultsFolder)
	}
	eff.Builds = c.builds(run.Builds)
	c.expectations(run)
	c.extras(run)
	c.join(validateDriveCoverage(run.DriveCoverage))
	eff.NATSMemory = c.nats(run.NATS)

	if run.Executor == ExecutorLoad {
		c.loadRun(run, eff)
	} else {
		c.externalRun(run, eff)
	}

	if len(c.errs) == 0 {
		for _, r := range registeredRunRules() {
			if r.applies(run) {
				if err := r.validate(run); err != nil {
					c.add("run rule %s: %w", r.name, err)
				}
			}
		}
	}
	if err := errors.Join(c.errs...); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	return eff, nil
}

func (rf RunFile) withDefaults() RunFile {
	rf.Variant = cmp.Or(rf.Variant, VariantNormal)
	rf.Driver = cmp.Or(rf.Driver, DriverListener)
	rf.Executor = cmp.Or(rf.Executor, ExecutorLoad)
	rf.ObserverServer = cmp.Or(rf.ObserverServer, defaultObserverServer)
	rf.Dispatch = cmp.Or(rf.Dispatch, DispatchOn)
	rf.Harness.Controls = nonNilSlice(slices.Clone(rf.Harness.Controls))
	rf.Knobs = nonNilMap(maps.Clone(rf.Knobs))
	rf.NATS.Memory = cmp.Or(rf.NATS.Memory, DefaultNATSMemory)
	rf.NATS.StoreGiB = cmp.Or(rf.NATS.StoreGiB, DefaultNATSStoreGiB)
	rf.ExpectFail = nonNilSlice(slices.Clone(rf.ExpectFail))
	if rf.DriveCoverage != nil {
		rf.DriveCoverage = new(slices.Clone(*rf.DriveCoverage))
	}
	rf.RuleOverrides = nonNilSlice(slices.Clone(rf.RuleOverrides))
	rf.Phases = slices.Clone(rf.Phases)
	for i := range rf.Phases {
		if len(rf.Phases[i].Steps) == 0 {
			rf.Phases[i].Scale = cmp.Or(rf.Phases[i].Scale, "1")
		}
	}
	return rf
}

func (c *runCheck) observers(file, override []string) (effective, saved []string) {
	list := file
	if override != nil {
		if len(override) == 0 {
			c.add("-observers names no observer")
		}
		list, saved = override, slices.Clone(override)
	}
	if len(list) == 0 {
		list = []string{ObserverCore}
	}
	for i, o := range list {
		if _, ok := lookupObserver(o); !ok {
			c.add("observer %q is not registered: an unknown observer is refused, never left out", o)
		} else if slices.Contains(list[:i], o) {
			c.add("observer %q is named twice", o)
		}
	}
	return slices.Clone(list), saved
}

func validateDriveCoverage(drives *[]string) error {
	if drives == nil {
		return nil
	}
	if len(*drives) == 0 {
		return errors.New("drive_coverage must name at least one catalogue drive")
	}
	eventMakers.RLock()
	defer eventMakers.RUnlock()
	for i, name := range *drives {
		if eventMakers.kinds[name] != "drive" {
			return fmt.Errorf("drive_coverage[%d] %q is not a catalogue drive", i, name)
		}
		if slices.Contains((*drives)[:i], name) {
			return fmt.Errorf("drive_coverage[%d] %q is named twice", i, name)
		}
	}
	return nil
}

func (c *runCheck) builds(builds []RunBuild) []BuildSpec {
	specs := make([]BuildSpec, 0, len(builds))
	for i, b := range builds {
		spec := b.Spec()
		check := spec
		if check.Baseline {
			check.Baseline, check.Commit = false, strings.Repeat("0", 40)
		}
		if err := check.Validate(); err != nil {
			c.add("builds[%d]: %w", i, err)
		}
		settings := c.buildSettings(i, b)
		if b.Program == programProbe {
			c.probeBuildSettings(i, settings)
		}
		c.buildFlags(i, b)
		for _, p := range b.Controls {
			if !controlPath(p) {
				c.add("builds[%d] (%s): control %q is not a patch under controls/", i, b.Program, p)
			}
		}
		if slices.ContainsFunc(builds[:i], func(o RunBuild) bool { return o.Program == b.Program && o.Drive == b.Drive }) {
			c.add("builds[%d]: program %s has a build already", i, buildName(b.Program, b.Drive))
		}
		specs = append(specs, spec)
	}
	return specs
}

var runFileSettings = map[string][]string{
	programListener: {
		consumernames.ModeEnvVar, oidcAudienceSetting, oidcIssuerSetting,
		"ENVOY_SESSION_GONE_HORIZON", "ENVOY_SESSION_REAP_INTERVAL",
	},
	programProbe: probeTimingSettings,
}

func (c *runCheck) buildSettings(i int, b RunBuild) map[string]string {
	listed, owned := runFileSettings[b.Program], driverOwnedSettings()
	if b.Program == programProbe {
		owned = probeResourceSettings
	}
	kept := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(b.Settings)) {
		switch value := b.Settings[name]; {
		case !envNamePattern.MatchString(name):
			c.add("builds[%d] (%s): setting %q is not an environment name", i, b.Program, name)
		case !slices.Contains(listed, name) && slices.Contains(owned, name):
			c.add("builds[%d] (%s): setting %s names a resource of the run, which the driver sets", i, b.Program, name)
		case !slices.Contains(listed, name):
			c.add("builds[%d] (%s): setting %s is not one that a run file may set for this program (%s)", i, b.Program, name, cmp.Or(strings.Join(listed, ", "), "none"))
		case carriesCredential(name, value):
			c.add("builds[%d] (%s): setting %s carries a credential, which the Job's text and the stored record would hold", i, b.Program, name)
		default:
			kept[name] = value
		}
	}
	return kept
}

func (c *runCheck) settingsReach(builds []RunBuild, programs []RunProgram, phases []EffectivePhase) {
	identified := schedules(phases, mentionDrive)
	for i, b := range builds {
		for _, name := range slices.Sorted(maps.Keys(b.Settings)) {
			if identified && b.Program == programListener && slices.Contains(identitySettings, name) {
				c.add("builds[%d] (%s): setting %s names the identity that the driver makes for %s", i, b.Program, name, mentionDrive)
			}
			if b.Drive == "" && !slices.ContainsFunc(programs, func(p RunProgram) bool {
				return p.Program == b.Program && !(p.Edge && edgeRefuses(name))
			}) {
				c.add("builds[%d] (%s): setting %s reaches no generation of the build", i, b.Program, name)
			}
		}
	}
}

func schedules(phases []EffectivePhase, event string) bool {
	return slices.ContainsFunc(phases, func(p EffectivePhase) bool {
		return slices.ContainsFunc(p.Events, func(e ScheduledEvent) bool { return e.Name == event })
	})
}

func (c *runCheck) buildFlags(i int, b RunBuild) {
	for _, name := range slices.Sorted(maps.Keys(b.Flags)) {
		if carriesCredential(name, b.Flags[name]) {
			c.add("builds[%d] (%s): flag %s carries a credential, which the Job's text and the stored record would hold", i, b.Program, name)
		}
	}
}

var credentialNamePattern = regexp.MustCompile(`^` + credentialEntry + `$`)

func namesCredential(name string) bool {
	return credentialNamePattern.MatchString(strings.ToUpper(strings.ReplaceAll(name, "-", "_")))
}

func carriesCredential(name, value string) bool {
	if value == "" {
		return false
	}
	_, credentials := removeCredentials([]byte(name + "=" + value))
	return credentials > 0 || namesCredential(name)
}

func argumentCarriesCredential(before, argument string) bool {
	if argument == "" {
		return false
	}
	_, credentials := removeCredentials([]byte(argument))
	flag := strings.TrimLeft(before, "-")
	return credentials > 0 || flag != before && namesCredential(flag)
}

func (c *runCheck) probeBuildSettings(i int, settings map[string]string) {
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		if d, err := time.ParseDuration(strings.TrimSpace(settings[name])); err != nil || d <= 0 {
			c.add("builds[%d] (probe): setting %s=%q is no positive duration", i, name, settings[name])
		}
	}
}

func (c *runCheck) expectations(rf *RunFile) {
	var required []string
	for _, check := range rf.Checks {
		if m, ok := CheckClauseManifest(check); ok {
			ids, _ := m.RequiredClauses(rf.Variant)
			required = append(required, ids...)
		}
	}
	for i, id := range rf.ExpectFail {
		if id == "" || slices.Contains(rf.ExpectFail[:i], id) {
			c.add("expect_fail[%d] %q is empty or named twice", i, id)
		} else if !slices.Contains(required, id) {
			c.add("expect_fail[%d] %q is no clause that variant %s requires of the run's checks (%s)", i, id, rf.Variant, strings.Join(rf.Checks, ", "))
		}
	}
	if rf.MustPass && len(rf.ExpectFail) > 0 {
		c.add("must_pass is refused beside a non-empty expect_fail")
	}
	for i, o := range rf.RuleOverrides {
		switch {
		case o.Alert == "":
			c.add("rule_overrides[%d] names no alert", i)
		case o.Expr == "" && o.For == "":
			c.add("rule_overrides[%d] (%s) gives neither expr nor for", i, o.Alert)
		case slices.ContainsFunc(rf.RuleOverrides[:i], func(p RuleOverride) bool { return p.Alert == o.Alert }):
			c.add("rule_overrides[%d]: alert %s is overridden twice", i, o.Alert)
		}
	}
}

var sideAKnobs = map[string]func(any) error{
	sessionPluginsKnob: func(v any) error {
		_, err := sessionPlugins(v)
		return err
	},
	"reads_skew":           durationKnob,
	"reads_response_delay": durationKnob,
	"audit_pending_limit":  countKnob,
	"foreign_secret":       countKnob,
	"audit_skip_readiness": func(v any) error {
		if v != true {
			return fmt.Errorf("%v is not true", v)
		}
		return nil
	},
	"handback_proxy": func(v any) error {
		if v != "stalling" && v != "reading" {
			return fmt.Errorf("%v is not stalling or reading", v)
		}
		return nil
	},
	"drop_concurrency": func(v any) error {
		_, err := dropConcurrency(map[string]any{"drop_concurrency": v})
		return err
	},
}

func durationKnob(v any) error {
	s, _ := v.(string)
	if d, err := time.ParseDuration(s); err != nil || d <= 0 {
		return fmt.Errorf("%v is not a positive duration", v)
	}
	return nil
}

func knobCount(v any) (int, error) { return eventCount(map[string]any{"value": v}, "value", 0) }

func countKnob(v any) error {
	if n, err := knobCount(v); err != nil || n == 0 {
		return fmt.Errorf("%v is not a count above 0", v)
	}
	return nil
}

func (c *runCheck) extras(rf *RunFile) {
	switch {
	case rf.Corpus == nil:
	case !folderPattern.MatchString(rf.Corpus.Name) || !sha256Pattern.MatchString(rf.Corpus.ManifestSHA256):
		c.add("corpus needs a plain name and the manifest's SHA-256 (got %q, %q)", rf.Corpus.Name, rf.Corpus.ManifestSHA256)
	default:
		c.join(checkCommittedCorpus(rf.Corpus.ManifestSHA256))
	}
	if rf.Audit != nil && rf.Audit.PendingLimits != nil && (rf.Audit.PendingLimits.Msgs <= 0 || rf.Audit.PendingLimits.Bytes <= 0) {
		c.add("audit.pending_limits needs msgs and bytes above 0")
	}
	for _, name := range slices.Sorted(maps.Keys(rf.Knobs)) {
		if check, ok := sideAKnobs[name]; !ok {
			c.add("knobs.%s is no knob: nothing reads it (the knobs are %s)", name, strings.Join(slices.Sorted(maps.Keys(sideAKnobs)), ", "))
		} else if err := check(rf.Knobs[name]); err != nil {
			c.add("knobs.%s: %w", name, err)
		}
		if strings.HasPrefix(name, "audit_") && rf.Audit == nil {
			c.add("knobs.%s needs the audit run: a run with audit", name)
		}
	}
}

func (c *runCheck) nats(n RunNATS) int64 {
	switch {
	case n.StoreGiB < 1:
		c.add("nats.store_gib %d is no size", n.StoreGiB)
	case n.StoreBelowProduction && n.StoreGiB >= DefaultNATSStoreGiB:
		c.add("nats.store_below_production is set beside store_gib %d, whose disk does production's %d operations a second", n.StoreGiB, productionDiskIOPerS)
	case !n.StoreBelowProduction && n.StoreGiB < DefaultNATSStoreGiB:
		c.add("nats.store_gib %d is below %d, the size whose disk does production's %d operations a second: no NATS server's disk is slower than production's", n.StoreGiB, DefaultNATSStoreGiB, productionDiskIOPerS)
	}
	memory, err := natsMemoryBytes(n.Memory)
	if err != nil {
		c.join(err)
		return 0
	}
	production, _ := natsMemoryBytes(DefaultNATSMemory)
	sized := n.SizedFrom != nil && runIDPattern.MatchString(n.SizedFrom.Run) && n.SizedFrom.CgroupPeakBytes > 0
	switch {
	case memory < production:
		c.add("nats.memory %s is below production's %s: no NATS server runs below production's memory", n.Memory, DefaultNATSMemory)
	case memory > production && !sized:
		c.add("nats.memory %s is above production's %s and needs sized_from: the run whose cgroup peak it is sized from (run) and that peak (cgroup_peak_bytes)", n.Memory, DefaultNATSMemory)
	case memory == production && n.SizedFrom != nil:
		c.add("nats.sized_from is refused beside production's memory %s: it names the run that sized a memory above it", DefaultNATSMemory)
	}
	return memory
}

func (c *runCheck) externalRun(rf *RunFile, eff *EffectiveRun) {
	if len(rf.Phases) > 0 {
		c.add("phases need executor load; executor %s runs its external_test", rf.Executor)
	}
	for i, b := range rf.Builds {
		if b.Drive != "" {
			c.add("builds[%d]: a build for drive %s needs executor load, whose phases name the drive", i, b.Drive)
		}
	}
	c.settingsReach(rf.Builds, nil, nil)
	et := rf.ExternalTest
	if et == nil {
		c.add("external_test is required for an executor other than load")
		return
	}
	d, err := positiveDuration("external_test.max_duration", et.MaxDuration)
	if err != nil {
		c.join(err)
		return
	}
	for _, name := range slices.Sorted(maps.Keys(et.Env)) {
		switch {
		case name == externalTestDSN:
			c.add("external_test.env %s names a resource of the run, which the driver sets", name)
		case carriesCredential(name, et.Env[name]):
			c.add("external_test.env %s carries a credential, which the Job's text and the stored record would hold", name)
		}
	}
	before := ""
	for i, argument := range et.Argv {
		if argumentCarriesCredential(before, argument) {
			c.add("external_test.argv[%d] carries a credential, which the Job's text and the stored record would hold", i)
		}
		before = argument
	}
	commit := et.SourceCommit
	if commit == "head" {
		if commit = rf.Harness.Commit; commit == "" {
			c.add("external_test.source_commit head needs harness.commit, the render's -harness-commit")
			return
		}
	}
	spec := ExternalTestSpec{SourceCommit: commit, Argv: et.Argv, Env: et.Env, MaxDurationS: d.Seconds(), ExpectedArtifacts: et.ExpectedArtifacts, Mode: et.Mode}
	if err := spec.Validate(); err != nil {
		c.join(err)
		return
	}
	eff.ExternalTest, eff.Duration = &spec, d
}

func (c *runCheck) loadRun(rf *RunFile, eff *EffectiveRun) {
	if rf.ExternalTest != nil {
		c.add("external_test is refused beside executor load")
	}
	if rf.Seed == 0 {
		c.add("seed is required for executor load: a run with no seed is refused")
	}
	if len(rf.Builds) == 0 {
		c.add("builds is required for executor load")
	}
	if !slices.Contains(jobServers, rf.ObserverServer) {
		c.add("observer_server %q is not a server of the cluster (%s)", rf.ObserverServer, strings.Join(jobServers, ", "))
	}
	idx := c.programs(rf)
	for i, b := range rf.Builds {
		if !idx.programs[b.Program] {
			c.add("builds[%d]: unknown program %q: no entry of programs runs it", i, b.Program)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(idx.programs)) {
		if !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return b.Program == name && b.Drive == "" }) {
			c.add("program %s has no build: the build of the same name runs it", name)
		}
	}
	if idx.programs[programProbe] && !slices.ContainsFunc(rf.Programs, func(p RunProgram) bool { return p.Program == programListener && !p.Edge }) {
		c.add("program probe needs a listener that is not the edge's: the probe registers and sends through the first such listener's first generation (%s)", probe.ListenerURLSetting)
	}
	c.sessions(rf, idx)
	settle, err := positiveDuration("settle.bound", rf.Settle.Bound)
	c.join(err)
	eff.Settle = settle
	eff.Phases = c.phases(rf, idx)
	for i, b := range rf.Builds {
		switch {
		case b.Drive == "":
		case !slices.Contains(driveStarts[b.Drive], b.Program):
			c.add("builds[%d]: drive %s starts no %s of its own", i, b.Drive, b.Program)
		case !schedules(eff.Phases, b.Drive):
			c.add("builds[%d]: no phase names drive %s, which alone starts this build", i, b.Drive)
		}
	}
	c.settingsReach(rf.Builds, rf.Programs, eff.Phases)
	for _, build := range rf.Builds {
		if slices.Contains(build.Tags, dropBuildTag) && (build.Program != programListener || len(eff.Phases) != 1 ||
			eff.Phases[0].Fault == nil || eff.Phases[0].Fault.Name != "drop_after_storage") {
			c.add("%s is reserved for the dedicated drop_after_storage listener run", dropBuildTag)
		}
		if slices.Contains(build.Tags, faultBuildTag) && (build.Program != programListener ||
			!slices.ContainsFunc(eff.Phases, func(p EffectivePhase) bool { return p.Fault != nil && p.Fault.Name == "count_at_send" })) {
			c.add("%s is reserved for the listener of a count_at_send run", faultBuildTag)
		}
	}
	eff.Duration = DefaultLoadBuildAllowance + startAllowance(eff.Phases, listenerStarts{})
	waits := EventRun{Settle: settle, Listeners: len(idx.listeners)}
	for _, p := range eff.Phases {
		eff.Duration += p.Length + time.Duration(len(p.Profiles))*(loadDrainBound+settle)
		for _, event := range p.Events {
			eff.Duration += eventWaitTime(event, waits)
		}
		if p.Fault != nil {
			eff.Duration += eventWaitTime(*p.Fault, waits)
		}
	}

	switch rf.Dispatch {
	case DispatchOn, DispatchOff:
	default:
		c.add("dispatch %q is not on or off", rf.Dispatch)
	}
	eff.Dispatch = rf.Dispatch != DispatchOff
	for _, p := range eff.Phases {
		if p.QuestionMapPerS > 0 && !eff.Dispatch {
			c.add("dispatch: off is refused: phase %s has a question-map rate of %g/s, which Dispatch serves", p.Name, p.QuestionMapPerS)
		}
	}
	built := slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return b.Program == programDispatch && b.Drive == "" })
	switch {
	case eff.Dispatch && (!built || !idx.programs[programDispatch]):
		c.add("dispatch: on runs Dispatch, which builds and programs must both list as program dispatch")
	case !eff.Dispatch && (built || idx.programs[programDispatch]):
		c.add("dispatch: off runs no Dispatch, yet builds or programs list it")
	}
}

type sessionStarter interface {
	stepStarts(previous *ResolvedProfile, p ResolvedProfile) int
	startsPerSecond() float64
	clockWait() time.Duration
}

func startAllowance(phases []EffectivePhase, s sessionStarter) time.Duration {
	var allowance time.Duration
	var previous *ResolvedProfile
	for _, phase := range phases {
		for i := range phase.Profiles {
			starts := float64(s.stepStarts(previous, phase.Profiles[i]))
			allowance += time.Duration(math.Ceil(starts/s.startsPerSecond()))*time.Second + s.clockWait()
			previous = &phase.Profiles[i]
		}
	}
	return allowance
}

const listenerStartsPerSecond = 15

type listenerStarts struct{}

func (listenerStarts) stepStarts(previous *ResolvedProfile, p ResolvedProfile) int {
	live := int(math.Round(p.Axes.LiveSessions.Value))
	if previous == nil {
		return live
	}
	return max(live-int(math.Round(previous.Axes.LiveSessions.Value)), 0)
}

func (listenerStarts) startsPerSecond() float64 { return listenerStartsPerSecond }

func (listenerStarts) clockWait() time.Duration { return 0 }

func (c *runCheck) programs(rf *RunFile) programIndex {
	idx := programIndex{listeners: map[string]*RunProgram{}, programs: map[string]bool{}}
	if len(rf.Programs) == 0 {
		c.add("programs is required for executor load")
	}
	instances, addresses, prefixes, users := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	for i := range rf.Programs {
		p := &rf.Programs[i]
		where := fmt.Sprintf("programs[%d] (%s)", i, p.Program)
		switch p.Program {
		case programListener:
			switch {
			case p.MachineID == "":
				c.add("%s: a listener needs its machine_id", where)
			case !instanceIDPattern.MatchString(p.MachineID):
				c.add("%s: machine_id %q is not a plain name", where, p.MachineID)
			case idx.listeners[p.MachineID] != nil:
				c.add("%s: machine_id %s is another listener's", where, p.MachineID)
			default:
				idx.listeners[p.MachineID] = p
			}
			if p.Mode != "" {
				c.add("%s: a listener has one mode, so mode is refused", where)
			}
		case programDispatch:
			if p.MachineID != "" || p.Edge {
				c.add("%s: machine_id and edge are a listener's", where)
			}
			if p.Mode != "" && p.Mode != dispatchModeServer {
				c.add("%s: mode %q is not run: a run starts Dispatch's server mode", where, p.Mode)
			}
		case programProbe:
			if p.MachineID != "" || p.Edge || p.Mode != "" {
				c.add("%s: machine_id, mode and edge are refused: the probe has one mode and no machine id", where)
			}
			if idx.programs[programProbe] {
				c.add("%s: a run starts one probe, and another entry of programs runs it", where)
			}
		default:
			c.add("%s: program %q is not one the driver starts (listener, dispatch, probe)", where, p.Program)
		}
		idx.programs[p.Program] = true
		if len(p.Generations) == 0 {
			c.add("%s: no generations: a program needs its first process generation", where)
		}
		for j, g := range p.Generations {
			gw := fmt.Sprintf("%s generations[%d]", where, j)
			switch {
			case g.InstanceID == "":
				c.add("%s: a generation needs its instance_id", gw)
			case !instanceIDPattern.MatchString(g.InstanceID):
				c.add("%s: instance_id %q holds whitespace or is not a plain name", gw, g.InstanceID)
			default:
				c.ownIdentity(instances, "instance_id", g.InstanceID, gw)
				if p.Program == programProbe && !probeSessionsValid(g.InstanceID) {
					c.add("%s: instance_id %q names the probe's sessions %s and %s, and a session id holds no %q", gw, g.InstanceID, probeSessionID(g.InstanceID), probeSenderID(g.InstanceID), ".")
				}
			}
			c.ownIdentity(addresses, "address", g.Address, gw)
			if g.Address != "" && !loopbackAddress(g.Address) {
				c.add("%s: address %q is not a loopback host and port", gw, g.Address)
			}
			for prefix, owner := range prefixes {
				if prefix != g.InboxPrefix && inboxPrefixesOverlap(prefix, g.InboxPrefix) {
					c.add("%s: inbox_prefix %q overlaps inbox_prefix %q of %s", gw, g.InboxPrefix, prefix, owner)
				}
			}
			c.ownIdentity(prefixes, "inbox_prefix", g.InboxPrefix, gw)
			if observerInbox(g.InboxPrefix) {
				c.add("%s: inbox_prefix %q lies inside the harness observer's own, %s", gw, g.InboxPrefix, observerInboxPrefix)
			}
			if inboxPrefixesOverlap(g.InboxPrefix, harnessAdminInboxPrefix) {
				c.add("%s: inbox_prefix %q overlaps the harness inbox %q", gw, g.InboxPrefix, harnessAdminInboxPrefix)
			}
			c.ownIdentity(users, "nats_user", g.NATSUser, gw)
		}
	}
	return idx
}

func (c *runCheck) ownIdentity(seen map[string]string, field, value, where string) {
	switch {
	case strings.TrimSpace(value) == "":
		c.add("%s: no %s of its own", where, field)
	case seen[value] != "":
		c.add("%s: %s %q is a duplicate of %s's: each generation has its own", where, field, value, seen[value])
	default:
		seen[value] = where
	}
}

func loopbackAddress(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func controlPath(p string) bool {
	return strings.HasPrefix(p, "controls/") && strings.HasSuffix(p, ".patch") && path.Clean(p) == p && filepath.IsLocal(p)
}

func (c *runCheck) sessions(rf *RunFile, idx programIndex) {
	if len(rf.Sessions) == 0 {
		c.add("session_assignment is required for executor load: a session with no assigned listener replica is refused")
		return
	}
	var sum float64
	for i, s := range rf.Sessions {
		where := fmt.Sprintf("session_assignment[%d] (%s)", i, s.MachineID)
		l := idx.listeners[s.MachineID]
		switch {
		case l == nil:
			c.add("%s: names no listener replica of programs, so its sessions have no assigned listener", where)
		case l.Edge:
			c.add("%s: names the edge listener, with which no consumer-delivery session registers", where)
		case slices.ContainsFunc(rf.Sessions[:i], func(o SessionShare) bool { return o.MachineID == s.MachineID }):
			c.add("%s: the machine has a share already", where)
		}
		if !positiveProfileNumber(s.Share) || s.Share > 1 {
			c.add("%s: share %v is not above 0 and at most 1", where, s.Share)
			continue
		}
		sum += s.Share
	}
	if math.Abs(sum-1) > 1e-9 {
		c.add("session_assignment: the shares add up to %g, not 1, so a session would have no assigned listener replica", sum)
	}
}

func (c *runCheck) phases(rf *RunFile, idx programIndex) []EffectivePhase {
	if len(rf.Phases) == 0 {
		c.add("phases is required for executor load")
		return nil
	}
	pf, err := committedProfiles()
	if err != nil {
		c.add("the committed profiles file: %w", err)
		return nil
	}
	kinds := RegisteredEventMakers()
	out := make([]EffectivePhase, 0, len(rf.Phases))
	for i, p := range rf.Phases {
		where := fmt.Sprintf("phases[%d] (%s)", i, p.Name)
		ep := EffectivePhase{Name: p.Name}
		if p.Name == "" || slices.ContainsFunc(rf.Phases[:i], func(o RunPhase) bool { return o.Name == p.Name }) {
			c.add("%s: a phase needs a name of its own", where)
		}
		if p.Profile == "" {
			c.add("%s: profile is required", where)
		}
		ramp, err := time.ParseDuration(cmp.Or(p.Ramp, "0s"))
		if err != nil || ramp < 0 {
			c.add("%s: ramp %q is not a duration", where, p.Ramp)
		}
		ep.Ramp = ramp
		scales := []string{p.Scale}
		if len(p.Steps) > 0 {
			if p.Scale != "" {
				c.add("%s: scale is refused beside steps", where)
			}
			if p.Duration != "" {
				c.add("%s: duration is refused beside steps: step_duration sets each step", where)
			}
			d, err := positiveDuration(where+": step_duration", p.StepDuration)
			c.join(err)
			ep.StepDuration = d
			ep.Length = time.Duration(len(p.Steps)) * (ramp + d)
			scales = scales[:0]
			for _, step := range p.Steps {
				scales = append(scales, strconv.FormatFloat(step, 'g', -1, 64))
			}
		} else {
			if p.StepDuration != "" {
				c.add("%s: step_duration needs steps", where)
			}
			d, err := positiveDuration(where+": duration", p.Duration)
			c.join(err)
			ep.Duration = d
			ep.Length = ramp + d
		}
		multipliers := maps.Clone(p.Axes)
		zeroQuestionMap := false
		if m, ok := multipliers[questionMapAxis]; ok && m == 0 {
			zeroQuestionMap = true
			delete(multipliers, questionMapAxis)
		}
		if p.Profile != "" {
			for _, scale := range scales {
				resolved, err := ResolveProfile(pf, p.Profile, scale, multipliers)
				if err != nil {
					c.add("%s: %w", where, err)
					continue
				}
				if zeroQuestionMap {
					resolved.Axes.QuestionMapPerS.Value = 0
				}
				ep.QuestionMapPerS = max(ep.QuestionMapPerS, resolved.Axes.QuestionMapPerS.Value)
				ep.Profiles = append(ep.Profiles, resolved)
			}
		}
		if p.ReplayRatePerS != nil && (!positiveProfileNumber(*p.ReplayRatePerS) || rf.Corpus == nil) {
			c.add("%s: replay_rate_per_s needs a rate above 0 and the run's corpus", where)
		}
		for j, e := range p.Events {
			ep.Events = append(ep.Events, c.event(rf, idx, kinds, p.Name, ep.Length, fmt.Sprintf("%s events[%d] (%s)", where, j, e.Event), e))
		}
		if p.Fault != nil {
			ep.Fault = c.fault(rf, kinds, p.Name, where+" fault ("+p.Fault.Fault+")", p.Fault)
		}
		if inside := eventsInsideFault(ep.Fault, ep.Ramp, ep.Events); len(inside) > 0 {
			c.add("%s: %s would begin while the fault %s holds its session, which it gives back %s after the ramp", where, strings.Join(inside, " and "), ep.Fault.Name, faultExpiryWait)
		}
		out = append(out, ep)
	}
	return out
}

func (c *runCheck) event(rf *RunFile, idx programIndex, kinds map[string]string, phase string, length time.Duration, where string, e PhaseEvent) ScheduledEvent {
	switch kind := kinds[e.Event]; {
	case e.Event == "run_end_stop":
		c.add("%s: run_end_stop is the driver's own end of every run, never an event of a run file", where)
	case kind != "event" && kind != "drive":
		c.add("%s: event %q is not in the catalogues: it has no maker", where, e.Event)
	}
	at, err := time.ParseDuration(e.At)
	if err != nil || at < 0 || at >= length {
		c.add("%s: at %q is not a time inside the phase's %s", where, e.At, length)
	}
	params := e.Params
	switch e.Event {
	case "kill_delivering_replica", "rolling_restart":
		machine := eventString(params, "machine_id")
		l := idx.listeners[machine]
		if l == nil {
			c.add("%s: machine_id %q names no listener of programs", where, machine)
			break
		}
		next := eventString(params, "new_instance_id")
		if e.Event == "rolling_restart" && (len(l.Generations) < 2 || !slices.ContainsFunc(l.Generations[1:], func(g RunGeneration) bool { return g.InstanceID == next })) {
			c.add("%s: new_instance_id %q is not a later generation of machine %s", where, next, machine)
		}
	case "kill_nats_server":
		server := eventString(params, "server")
		switch {
		case !slices.Contains(jobServers, server):
			c.add("%s: server %q is not a server of the cluster (%s)", where, server, strings.Join(jobServers, ", "))
		case server == rf.ObserverServer:
			c.add("%s: a kill of %s, the observer_server, is refused", where, server)
		}
		if durationKnob(params["down_for"]) != nil {
			c.add("%s: down_for %v is not a positive duration", where, params["down_for"])
		}
	case "nojs_requests":
		if rf.Audit == nil || !rf.Audit.NoJS {
			c.add("%s: nojs_requests needs audit.nojs: true", where)
		}
		if share, err := eventNumber(params, "share", 0); err == nil && share <= 0 {
			c.add("%s: nojs_requests needs a share above 0 of the step's calls", where)
		}
	}
	c.counts(where, params, "sessions", "messages_after_move")
	c.share(where, params, "share")
	return ScheduledEvent{Name: e.Event, Phase: phase, At: at, Params: maps.Clone(params)}
}

func (c *runCheck) fault(rf *RunFile, kinds map[string]string, phase, where string, f *PhaseFault) *ScheduledEvent {
	if kinds[f.Fault] != "fault" {
		c.add("%s: fault %q has no maker", where, f.Fault)
	}
	if f.Fault == "count_at_send" && !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool {
		return b.Program == programListener && b.Drive == "" && slices.Contains(b.Tags, faultBuildTag)
	}) {
		c.add("%s: count_at_send needs a listener build with tags: [%s]", where, faultBuildTag)
	}
	if f.Fault == "drop_after_storage" {
		every, err := eventCount(f.Params, "every", 100)
		if err != nil || every < 1 {
			c.add("%s: every must be a positive integer", where)
		}
		if len(rf.Phases) != 1 || len(rf.Phases[0].Steps) != 0 {
			c.add("%s: drop_after_storage needs a dedicated single-phase run without steps", where)
		}
		for _, program := range rf.Programs {
			if program.Program == programListener && len(program.Generations) != 1 {
				c.add("%s: drop_after_storage keeps one listener process generation per machine", where)
			}
		}
		for _, phase := range rf.Phases {
			if len(phase.Events) != 0 {
				c.add("%s: drop_after_storage permits no events that move sessions or reset process-lifetime selections", where)
			}
		}
		found := false
		for _, build := range rf.Builds {
			if build.Program != programListener {
				continue
			}
			found = true
			if err := validateDropBuild(build.Tags, build.Flags, build.LDFlags, every); err != nil {
				c.add("%s: %w", where, err)
			}
		}
		if !found {
			c.add("%s: drop_after_storage needs a listener build with tags: [%s]", where, dropBuildTag)
		}
	}
	if every, ok := f.Params["every"]; ok && countKnob(every) != nil {
		c.add("%s: every %v is not a count above 0", where, every)
	}
	c.share(where, f.Params, "absent_share")
	return &ScheduledEvent{Name: f.Fault, Phase: phase, Params: maps.Clone(f.Params)}
}

func (c *runCheck) counts(where string, params map[string]any, keys ...string) {
	for _, key := range keys {
		if _, ok := params[key]; ok {
			if _, err := eventCount(params, key, 0); err != nil {
				c.add("%s: %w", where, err)
			}
		}
	}
}

func (c *runCheck) share(where string, params map[string]any, key string) {
	if _, ok := params[key]; !ok {
		return
	}
	if v, err := eventNumber(params, key, 0); err != nil || v < 0 || v > 1 {
		c.add("%s: %s %v is not a share from 0 to 1", where, key, params[key])
	}
}

func positiveDuration(field, value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s %q is not a positive duration", field, value)
	}
	return d, nil
}

// AnswerSummary is the answer times of one kind of request and its answers by outcome: an HTTP
// status, or transport_error for a request that got no HTTP answer; and for a native publish
// pub_ack, flushed or publish_error, never an HTTP status (results-v1.schema.json,
// answer_summary). FromSchedule counts each answer from the time its action was due, so a stall
// that delays the sends themselves shows in it and not in the times from the send; it is nil where
// no schedule made the requests.
type AnswerSummary struct {
	LatencySummary
	ByStatus     map[string]int  `json:"by_status"`
	FromSchedule *LatencySummary `json:"from_schedule,omitempty"`
}

// R3Answers is a phase's answer times by kind of request. Publish holds the listener's topic
// publishes and the harness's own native publishes, each with its own transport's outcome.
type R3Answers struct {
	SendDirect AnswerSummary `json:"send_direct"`
	SendRole   AnswerSummary `json:"send_role"`
	Publish    AnswerSummary `json:"publish"`
	Webhook    AnswerSummary `json:"webhook"`
}

// R3ReconnectAll is a reconnect_all event's time until each session was current again: until it had
// the message that waited for it. MessagesWaiting counts the sessions that one waited for, stored
// after AllClosedAt and before ReconnectAt.
type R3ReconnectAll struct {
	Sessions           int               `json:"sessions"`
	AllClosedAt        *time.Time        `json:"all_closed_at"`
	ReconnectAt        *time.Time        `json:"reconnect_at"`
	MessagesWaiting    int               `json:"messages_waiting"`
	MostInFlight       int               `json:"most_registrations_in_flight"`
	RegisteredAgain    LatencySummary    `json:"registered_again"`
	CurrentAgain       LatencySummary    `json:"current_again"`
	NotCurrent         int               `json:"not_current"`
	TimingObservations *ObservationParts `json:"timing_observations,omitempty"`
}

// R3ReplicaKill is a kill_delivering_replica event's time from the kill to each moved session's
// next delivery, the message stored for it right after the kill. MessagesWaiting counts the sessions
// that one waited for, and StoredAfterKill is the time from the kill to the storage of each.
type R3ReplicaKill struct {
	MachineID               string            `json:"machine_id"`
	InstanceID              string            `json:"instance_id"`
	KilledAt                *time.Time        `json:"killed_at"`
	MovedSessions           int               `json:"moved_sessions"`
	MessagesWaiting         int               `json:"messages_waiting"`
	StoredAfterKill         LatencySummary    `json:"stored_after_kill"`
	MostInFlight            int               `json:"most_registrations_in_flight"`
	MessagesAfterMove       int               `json:"messages_after_move"`
	NextDelivery            LatencySummary    `json:"next_delivery"`
	NoDelivery              int               `json:"no_delivery"`
	TimingObservations      *ObservationParts `json:"timing_observations,omitempty"`
	TimingObservedThroughAt *time.Time        `json:"timing_observed_through_at,omitempty"`
}

// R3ServerKill is a kill_nats_server event's times from the kill until the stream accepted a publish
// and until the killed server served again, and the servers that led the notification stream before
// the event moved its leadership, at the kill and after it. LedMetaGroup says whether the killed
// server led the cluster's meta group too.
type R3ServerKill struct {
	Server               string     `json:"server"`
	StreamLeaderBefore   *string    `json:"stream_leader_before"`
	StreamLeaderAtKill   *string    `json:"stream_leader_at_kill"`
	StreamLeaderAfter    *string    `json:"stream_leader_after"`
	LedMetaGroup         *bool      `json:"led_meta_group"`
	KilledAt             *time.Time `json:"killed_at"`
	RestartedAt          *time.Time `json:"restarted_at"`
	StreamAcceptsAgainMS *float64   `json:"stream_accepts_again_ms"`
	ServerServesAgainMS  *float64   `json:"server_serves_again_ms"`
}

// R3RevokeCredential is a revoke_credential event's revoked sessions, and how many sessions it left
// out of its choice since no listener need relay their messages yet.
type R3RevokeCredential struct {
	Sessions        []R3RevokedSession `json:"sessions"`
	SessionsLeftOut int                `json:"sessions_left_out"`
}

// R3RevokedSession is one revoked session's last message on each path after its revocation, and when
// the stream stored the first message on each path that the session never had.
type R3RevokedSession struct {
	SessionID         string         `json:"session_id"`
	RevokedAt         time.Time      `json:"revoked_at"`
	LastMessageByPath R3LastMessages `json:"last_message_by_path"`
	FirstMissedByPath R3LastMessages `json:"first_missed_by_path"`
}

// R3LastMessages is one time for each of a session's direct, role and topic paths.
type R3LastMessages struct {
	Direct *time.Time `json:"direct"`
	Role   *time.Time `json:"role"`
	Topic  *time.Time `json:"topic"`
}

// R3ConsumerReads is the reads of the JetStream consumers, every interval_s. MaxGapS is the
// longest time between the starts of two consecutive reads on one step's cadence, over its
// schedule's span; 0 where no step made two. Streams is what the reads that were not missed read of
// each stream, by its name.
type R3ConsumerReads struct {
	IntervalS float64                  `json:"interval_s"`
	Reads     int                      `json:"reads"`
	Missed    int                      `json:"missed"`
	FirstAt   *time.Time               `json:"first_at"`
	LastAt    *time.Time               `json:"last_at"`
	MaxGapS   *float64                 `json:"max_gap_s"`
	Streams   map[string]R3StreamReads `json:"streams"`
}

func (r *R3ConsumerReads) count(at time.Time, named map[string]int) {
	for stream, consumers := range named {
		reads := r.Streams[stream]
		reads.Reads++
		if reads.FirstAt == nil {
			reads.FirstAt = &at
		}
		reads.MostConsumers = max(reads.MostConsumers, consumers)
		r.Streams[stream] = reads
	}
}

// R3StreamReads is what the complete consumer reads named of one stream's consumers: how many of
// them read the stream, when the first of those ended, and the most consumers one of them named.
type R3StreamReads struct {
	Reads         int        `json:"reads"`
	FirstAt       *time.Time `json:"first_at"`
	MostConsumers int        `json:"most_consumers"`
}

// R3Process is one process's peak and end memory and CPU (results-v1.schema.json,
// process_resources). TreeProcesses is the most processes one sample held of a process that is
// measured as its whole process tree, 0 for every process measured alone. Container is a NATS
// server's container, nil for every other process and for an in-process server.
type R3Process struct {
	Name          string         `json:"name"`
	Kind          string         `json:"kind"`
	InstanceID    *string        `json:"instance_id"`
	MemorySource  string         `json:"memory_source"`
	TreeProcesses int            `json:"tree_processes,omitempty"`
	Container     *NATSContainer `json:"container,omitempty"`
	ProcessResourceSummary
}

// NATSContainer is a NATS server's container as its node's last read-cgroup answer read it
// (results-v1.schema.json, nats_container): its cgroup's memory.current, memory.max (max for no
// limit), memory.events, io.stat and io.pressure, and the GOMEMLIMIT of its server process's
// environment ("" where it holds none), each nil where that answer did not read it. Disk is the disk
// that holds its server's store. LostAt is when its node answered no
// read within WorkloadRuntimeOptions.NodeLostAfter; the values stay the last answer's.
type NATSContainer struct {
	ReadAt        *time.Time          `json:"read_at"`
	MemoryCurrent *uint64             `json:"memory_current"`
	MemoryMax     *string             `json:"memory_max"`
	MemoryEvents  map[string]uint64   `json:"memory_events"`
	IOStat        []IOStatEntry       `json:"io_stat"`
	IOPressure    map[string]Pressure `json:"io_pressure"`
	Disk          *DiskStat           `json:"disk"`
	GoMemLimit    *string             `json:"gomemlimit"`
	LostAt        *time.Time          `json:"lost_at"`
}

func (c NATSContainer) state() string {
	current, limit, events, goMemLimit := "not read", "not read", "not read", "not read"
	if c.MemoryCurrent != nil {
		current = strconv.FormatUint(*c.MemoryCurrent, 10)
	}
	if c.MemoryMax != nil {
		limit = *c.MemoryMax
	}
	if c.MemoryEvents != nil {
		var counts []string
		for _, name := range slices.Sorted(maps.Keys(c.MemoryEvents)) {
			counts = append(counts, fmt.Sprintf("%s=%d", name, c.MemoryEvents[name]))
		}
		events = strings.Join(counts, " ")
	}
	if c.GoMemLimit != nil {
		goMemLimit = cmp.Or(*c.GoMemLimit, "unset")
	}
	return fmt.Sprintf("read at %s: memory.current %s, memory.max %s, memory.events %s, GOMEMLIMIT %s",
		c.ReadAt.Format(time.RFC3339Nano), current, limit, events, goMemLimit)
}

// R3Summary is every count and time R3 asks of a load run, read from its end record: each phase's
// offered load, counts, storage-to-receipt and answer times, key-value write rates and stream bytes
// per delivered message; each event's current-again, kill-to-next-delivery, stream-accepts-again
// and revoked-last-message times; the consumer reads; and each process's peak and end memory and
// CPU. Each JSON name is the one results-v1.schema.json gives the same value.
type R3Summary struct {
	Phases                []PhaseMeasures      `json:"phases"`
	ReconnectAll          []R3ReconnectAll     `json:"reconnect_all"`
	KillDeliveringReplica []R3ReplicaKill      `json:"kill_delivering_replica"`
	KillNATSServer        []R3ServerKill       `json:"kill_nats_server"`
	RevokeCredential      []R3RevokeCredential `json:"revoke_credential"`
	ConsumerReads         *R3ConsumerReads     `json:"consumer_reads"`
	Processes             []R3Process          `json:"processes"`
}

// SummarizeR3 reads R3's counts and times from a load run's end record.
func SummarizeR3(rec EndRecord) (R3Summary, error) {
	var s R3Summary
	if rec.LoadSections == nil {
		return s, errors.New("r3: the record has no load sections")
	}
	l := rec.LoadSections
	decode := func(name string, raw json.RawMessage, v any) error {
		if !presentJSON(raw) {
			return nil
		}
		if err := json.Unmarshal(raw, v); err != nil {
			return fmt.Errorf("r3: %s: %w", name, err)
		}
		return nil
	}
	var events map[string]json.RawMessage
	err := errors.Join(
		decode("phases", l.Phases, &s.Phases),
		decode("consumer_reads", l.ConsumerReads, &s.ConsumerReads),
		decode("processes", l.Processes, &s.Processes),
		decode("events", l.Events, &events),
	)
	if err != nil {
		return R3Summary{}, err
	}
	err = errors.Join(
		decode("events.reconnect_all", events["reconnect_all"], &s.ReconnectAll),
		decode("events.kill_delivering_replica", events["kill_delivering_replica"], &s.KillDeliveringReplica),
		decode("events.kill_nats_server", events["kill_nats_server"], &s.KillNATSServer),
		decode("events.revoke_credential", events["revoke_credential"], &s.RevokeCredential),
	)
	if err != nil {
		return R3Summary{}, err
	}
	return s, nil
}

type runAttempt struct {
	eff         *EffectiveRun
	rec         *AttemptRecorder
	workDir     string
	controlsDir string
	bound       time.Duration
	fetch       DigestFetcher
	build       CommitBuilder
	workload    func(context.Context, *ObserverContext) (LoadWorkload, error)
	external    func(context.Context, []BuildResult) (ExternalTestConfig, error)
}

func (a *runAttempt) run(ctx context.Context) (EndRecord, error) {
	a.rec.Execution = ExecutionRecord{Executor: a.eff.Executor}
	if a.eff.ExternalTest != nil {
		a.rec.Execution.ExternalTest = new(a.eff.ExternalTest.clone())
	}
	if err := a.upload(ctx, func(ctx context.Context) error {
		_, err := a.rec.WriteStarted(ctx)
		return err
	}); err != nil {
		return EndRecord{}, err
	}
	work, cancel := context.WithDeadline(ctx, a.rec.DeadlineAt.Add(-DeadlineReserve))
	defer cancel()
	oc := &ObserverContext{Run: a.eff, Recorder: a.rec, WorkDir: a.workDir, FinalizationBound: a.bound}
	if a.eff.Executor == ExecutorLoad {
		oc.Driver = newLoadDriver(a.eff)
	}
	if err := attachObservers(work, oc); err != nil {
		return a.fail(ctx, reserveCut(ctx, work), "observer", err)
	}
	builds, err := a.buildAll(work)
	failures := buildFailures(builds)
	if err == nil && len(failures) > 0 && !reserveCut(ctx, work) {
		var rec EndRecord
		err := a.upload(ctx, func(ctx context.Context) (err error) {
			rec, _, err = a.rec.WriteFailedBuild(ctx, builds, nil)
			return err
		})
		return rec, err
	}
	a.rec.RecordBuilds(builds)
	if err != nil || len(failures) > 0 {
		return a.fail(ctx, reserveCut(ctx, work), "build", err, failures...)
	}
	execute, ok := LookupExecutor(a.eff.Executor)
	if !ok {
		return a.fail(ctx, false, "execution", fmt.Errorf("executor %q is not registered", a.eff.Executor))
	}
	in := ExecutorInput{Recorder: a.rec, Bound: a.bound}
	switch {
	case a.eff.Executor == ExecutorLoad && a.workload == nil:
		return a.fail(ctx, false, "workload", errors.New("no load workload is linked into this driver"))
	case a.eff.Executor == ExecutorLoad:
		if err = notStarted(work, "load workload"); err == nil {
			in.Workload, err = a.workload(work, oc)
		}
		if err != nil {
			return a.fail(ctx, reserveCut(ctx, work), "workload", err)
		}
	case a.eff.ExternalTest != nil && a.external == nil:
		return a.fail(ctx, false, "setup", errors.New("no external test setup is linked into this driver"))
	case a.eff.ExternalTest != nil:
		if err = notStarted(work, "external test setup"); err == nil {
			in.ExternalTest, err = a.external(work, builds)
		}
		if err != nil {
			return a.fail(ctx, reserveCut(ctx, work), "setup", err)
		}
	}
	if err := notStarted(work, "executor "+a.eff.Executor); err != nil {
		return a.fail(ctx, reserveCut(ctx, work), "execution", err)
	}
	end, err := execute(ctx, in)
	if end.Status == "" {
		if err == nil {
			err = fmt.Errorf("executor %s wrote no end record", a.eff.Executor)
		}
		return a.fail(ctx, false, "execution", err)
	}
	return end, err
}

func (a *runAttempt) upload(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(a.bound, DefaultFinalizationBound))
	defer cancel()
	return write(ctx)
}

func (a *runAttempt) buildAll(ctx context.Context) ([]BuildResult, error) {
	dir := filepath.Join(a.workDir, "builds")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	results := make([]BuildResult, 0, len(a.eff.Builds))
	for _, spec := range a.eff.Builds {
		if spec.Baseline && spec.Commit == "" {
			return nil, fmt.Errorf("build %s: commit baseline is resolved by the render before submission, and this run file still names it", buildName(spec.Program, spec.Drive))
		}
		if err := notStarted(ctx, "build "+buildName(spec.Program, spec.Drive)); err != nil {
			return results, err
		}
		spec.Controls = slices.Clone(spec.Controls)
		for i, c := range spec.Controls {
			spec.Controls[i] = filepath.Join(a.controlsDir, c)
		}
		r, err := BuildProgram(ctx, spec, filepath.Join(dir, spec.binaryFile()), a.fetch, a.build)
		if err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, nil
}

func buildFailures(builds []BuildResult) []FailureRecord {
	var failures []FailureRecord
	for _, b := range builds {
		if b.Error != nil {
			failures = append(failures, FailureRecord{Kind: "build", Detail: buildName(b.Program, b.Drive) + ": " + *b.Error})
		}
	}
	return failures
}

func notStarted(ctx context.Context, step string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s not started: %w", step, err)
	}
	return nil
}

func reserveCut(ctx, work context.Context) bool {
	return errors.Is(work.Err(), context.DeadlineExceeded) && ctx.Err() == nil
}

func (a *runAttempt) fail(ctx context.Context, cut bool, kind string, cause error, failures ...FailureRecord) (EndRecord, error) {
	if cause != nil {
		failures = append(failures, FailureRecord{Kind: kind, Detail: cause.Error(), At: new(time.Now().UTC())})
	}
	cfg := FinalizeConfig{Bound: a.bound, CutShort: cut, Failed: !cut, Failures: failures}
	if cut && a.eff.Executor == ExecutorLoad {
		cfg.Load = new(loadSectionsBeforeWork(ctx))
	}
	rec, _, err := a.rec.FinalizeAndPublish(context.WithoutCancel(ctx), cfg)
	if err != nil {
		return rec, errors.Join(cause, err)
	}
	return rec, nil
}

const runUsage = `usage: loadgen envoy-run -run <run file> [-dry-run] [-bucket <bucket>] [-results-folder <folder>]
  [-run-id <id>] [-pod-uid <uid>] [-pod-name <name>] [-job-name <name>] [-job-uid <uid>]
  [-harness-commit <commit>] [-observers <a,b>] [-store-class <class>] [-work-dir <dir>]
Each flag but -run, -dry-run and -work-dir defaults to the variable the Job sets: BUCKET,
RESULTS_FOLDER, RUN_ID, POD_UID, POD_NAME, JOB_NAME, JOB_UID, HARNESS_COMMIT, OBSERVERS and
NATS_STORE_CLASS.
The record names the run file $RUN_FILE, or -run where that is unset. The driver runs from the
harness checkout's packages/envoy.`

type runOptions struct {
	RunPath       string
	Bucket        string
	ResultsFolder string
	RunID         string
	PodUID        string
	PodName       string
	JobName       string
	JobUID        string
	HarnessCommit string
	Observers     string
	WorkDir       string
	StoreClass    string
	DryRun        bool
}

// RunCommand is `loadgen envoy-run`, the driver of one attempt of a run in its Job: it reads and
// checks the run file, writes started.json, prepares the observers and registers their
// finalizers, fetches or builds each program, runs the run's executor and writes the one end
// record. -dry-run prints the run as the driver would apply it and writes nothing. It fails when
// the attempt ends failed, so the Job retries it under a new pod.
func RunCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-run", flag.ContinueOnError)
	var o runOptions
	fs.StringVar(&o.RunPath, "run", "", "the run file (required)")
	for _, f := range []struct {
		value       *string
		name, env   string
		description string
	}{
		{&o.Bucket, "bucket", "BUCKET", "the bucket of the results"},
		{&o.ResultsFolder, "results-folder", "RESULTS_FOLDER", "the <folder> of results/<folder>/envoy-harness/"},
		{&o.RunID, "run-id", "RUN_ID", "the run id"},
		{&o.PodUID, "pod-uid", "POD_UID", "the attempt's pod UID"},
		{&o.PodName, "pod-name", "POD_NAME", "the attempt's pod name"},
		{&o.JobName, "job-name", "JOB_NAME", "the run's Job name"},
		{&o.JobUID, "job-uid", "JOB_UID", "the run's Job UID"},
		{&o.HarnessCommit, "harness-commit", "HARNESS_COMMIT", "the commit of the harness's own programs"},
		{&o.Observers, "observers", "OBSERVERS", "a comma-separated list that overrides the run file's observers"},
		{&o.StoreClass, "store-class", "NATS_STORE_CLASS", "the storage class of the NATS servers' store volumes, which the record keeps"},
	} {
		fs.StringVar(f.value, f.name, os.Getenv(f.env), f.description+" ($"+f.env+")")
	}
	fs.StringVar(&o.WorkDir, "work-dir", "/work", "the attempt's working directory")
	fs.BoolVar(&o.DryRun, "dry-run", false, "print the run as the driver applies it, and write nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 || o.RunPath == "" {
		return errors.New(runUsage)
	}
	data, err := os.ReadFile(o.RunPath)
	if err != nil {
		return fmt.Errorf("envoy-run: %w", err)
	}
	rf, err := ParseRunFile(data)
	if err != nil {
		return fmt.Errorf("envoy-run: %s: %w", o.RunPath, err)
	}
	if o.HarnessCommit != "" {
		rf.Harness.Commit = o.HarnessCommit
	}
	if o.ResultsFolder != "" {
		rf.ResultsFolder = o.ResultsFolder
	}
	var override []string
	if o.Observers != "" {
		override = strings.Split(o.Observers, ",")
	}
	eff, err := ValidateRunFile(rf, override)
	if err != nil {
		return fmt.Errorf("envoy-run: %s: %w", o.RunPath, err)
	}
	meta, err := eff.Meta(cmp.Or(os.Getenv("RUN_FILE"), o.RunPath), data)
	if err != nil {
		return fmt.Errorf("envoy-run: %w", err)
	}
	if o.DryRun {
		out, err := json.MarshalIndent(struct {
			Run       RunMeta     `json:"run"`
			Executor  string      `json:"executor"`
			Builds    []BuildSpec `json:"builds"`
			DurationS float64     `json:"duration_s"`
		}{meta, eff.Executor, eff.Builds, eff.Duration.Seconds()}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(out))
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	a, err := newDriverAttempt(ctx, o, eff, meta)
	if err != nil {
		return fmt.Errorf("envoy-run: %w", err)
	}
	end, err := a.run(ctx)
	if err != nil {
		return fmt.Errorf("envoy-run: %w", err)
	}
	fmt.Printf("envoy-run %s: attempt %s ended %s\n", o.RunID, o.PodUID, end.Status)
	if end.Status == StatusFailed {
		return fmt.Errorf("envoy-run: the attempt failed: %d failures in failed.json", len(end.Failures))
	}
	return nil
}

func newDriverAttempt(ctx context.Context, o runOptions, eff *EffectiveRun, meta RunMeta) (*runAttempt, error) {
	var errs []error
	for _, r := range []struct{ flag, value string }{
		{"-bucket", o.Bucket}, {"-results-folder", o.ResultsFolder}, {"-run-id", o.RunID}, {"-pod-uid", o.PodUID},
		{"-pod-name", o.PodName}, {"-job-name", o.JobName}, {"-job-uid", o.JobUID}, {"-harness-commit", o.HarnessCommit},
		{"-store-class", o.StoreClass},
	} {
		if r.value == "" {
			errs = append(errs, fmt.Errorf("%s is required", r.flag))
		}
	}
	deadline, err := strconv.Atoi(os.Getenv("POD_DEADLINE_SECONDS"))
	if err != nil || deadline <= 0 {
		errs = append(errs, fmt.Errorf("$POD_DEADLINE_SECONDS %q is not a deadline in seconds", os.Getenv("POD_DEADLINE_SECONDS")))
	}
	bound := DefaultFinalizationBound
	if s := os.Getenv("FINALIZATION_BOUND_SECONDS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Errorf("$FINALIZATION_BOUND_SECONDS %q is not a bound in seconds", s))
		}
		bound = time.Duration(n) * time.Second
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	harnessDir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	startedAt := time.Now().UTC()
	containerStart, err := containerStartedAt()
	if err != nil {
		return nil, fmt.Errorf("the container's start, which the attempt's deadline counts from: %w", err)
	}
	harness, err := harnessMeta(ctx, harnessDir, o.HarnessCommit, eff.Run.Harness.Controls)
	if err != nil {
		return nil, err
	}
	rec := &AttemptRecorder{
		Store:      GCSAttemptStore{Client: &StorageClient{Tokens: MetadataTokenSource{}}, Bucket: o.Bucket, Prefix: AttemptPrefix(o.ResultsFolder, o.RunID, o.PodUID)},
		RunID:      o.RunID,
		PodUID:     o.PodUID,
		StartedAt:  startedAt,
		DeadlineAt: containerStart.Add(time.Duration(deadline)*time.Second - PodStartMargin),
		Job:        JobRecord{Namespace: "builds", Name: o.JobName, UID: o.JobUID, PodName: o.PodName},
		Run:        meta,
		Harness:    harness,
	}
	a := &runAttempt{
		eff:         eff,
		rec:         rec,
		workDir:     o.WorkDir,
		controlsDir: controlsRoot(harnessDir),
		bound:       bound,
		fetch:       CraneExport{}.Fetch,
		build:       GitBuild{Repo: harnessDir, WorkDir: filepath.Join(o.WorkDir, "builds"), ServedSeries: eff.watched()}.Build,
		workload: func(ctx context.Context, oc *ObserverContext) (LoadWorkload, error) {
			return buildLoadWorkload(WithWorkloadRuntimeOptions(ctx, WorkloadRuntimeOptions{NATSStoreClass: o.StoreClass}), oc)
		},
	}
	a.external = func(ctx context.Context, builds []BuildResult) (ExternalTestConfig, error) {
		dir, err := sourceDir(ctx, harnessDir, o.HarnessCommit, eff.ExternalTest.SourceCommit, o.WorkDir)
		if err != nil {
			return ExternalTestConfig{}, err
		}
		runDir := filepath.Join(o.WorkDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return ExternalTestConfig{}, err
		}
		dsn, err := startRecordedPostgres(ctx, rec, o.WorkDir, nil, 90*time.Second)
		if err != nil {
			return ExternalTestConfig{}, err
		}
		binaries := make([]string, 0, len(builds))
		for _, b := range builds {
			binaries = append(binaries, filepath.Join(o.WorkDir, "builds", b.Program))
		}
		return ExternalTestConfig{Spec: *eff.ExternalTest, Dir: dir, RunDir: runDir, PostgresDSN: dsn, Binaries: binaries, Bound: bound}, nil
	}
	return a, nil
}

func sourceDir(ctx context.Context, harnessDir, harnessCommit, commit, workDir string) (string, error) {
	if commit == harnessCommit {
		return harnessDir, nil
	}
	dir := filepath.Join(workDir, "src", commit)
	if err := ExecRunner(ctx, harnessDir, "git", "worktree", "add", "--detach", dir, commit); err != nil {
		return "", err
	}
	return filepath.Join(dir, "packages", "envoy"), nil
}

func controlsRoot(repo string) string { return filepath.Join(repo, "loadtest", "envoyload") }

func harnessMeta(ctx context.Context, harnessDir, commit string, controls []string) (HarnessMeta, error) {
	exe, err := os.Executable()
	if err != nil {
		return HarnessMeta{}, err
	}
	sum, err := fileSHA256(exe)
	if err != nil {
		return HarnessMeta{}, err
	}
	refs := make([]PatchRef, 0, len(controls))
	if len(controls) > 0 {
		top, err := exec.CommandContext(ctx, "git", "-C", harnessDir, "rev-parse", "--show-toplevel").Output()
		if err != nil {
			return HarnessMeta{}, fmt.Errorf("the harness checkout: %w", err)
		}
		for _, c := range controls {
			patch := filepath.Join(controlsRoot(harnessDir), c)
			if err := ExecRunner(ctx, strings.TrimSpace(string(top)), "git", "apply", "--check", "--reverse", patch); err != nil {
				return HarnessMeta{}, fmt.Errorf("harness control %s is not applied to the harness checkout: %w", c, err)
			}
			patchSum, err := fileSHA256(patch)
			if err != nil {
				return HarnessMeta{}, err
			}
			refs = append(refs, PatchRef{Path: c, SHA256: patchSum})
		}
	}
	return HarnessMeta{Commit: commit, Controls: refs, LoadgenSHA256: sum, GoVersion: runtime.Version()}, nil
}

func containerStartedAt() (time.Time, error) {
	data, err := os.ReadFile("/proc/1/stat")
	if err != nil {
		return time.Time{}, err
	}
	stat, err := ParseProcStat(data)
	if err != nil {
		return time.Time{}, fmt.Errorf("/proc/1/stat start time: %w", err)
	}
	sys, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	for line := range strings.SplitSeq(string(sys), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			boot, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("/proc/stat btime: %w", err)
			}
			return time.Unix(boot, 0).Add(time.Duration(stat.StartTime) * time.Second / 100).UTC(), nil
		}
	}
	return time.Time{}, errors.New("/proc/stat has no btime")
}

func presentJSON(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }
