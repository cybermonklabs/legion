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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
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

	programListener       = "listener"
	programDispatch       = "dispatch"
	programProbe          = "probe"
	programFanout         = "fanoutproto"
	programNATSServer     = "nats-server"
	dispatchModeServer    = "server"
	defaultObserverServer = "nats-0"
	questionMapAxis       = "question_map_per_s"
	faultBuildTag         = "envoyharnessfault"
	// observationBuildTag is the tag of a program's observation build, which only tests build: the
	// probe's serves its control on ENVOY_PROBE_CONTROL_ADDR (cmd/envoy-probe/clock_observation.go),
	// the listener's on listenerObservationAddrSetting (cmd/listener/observation_hooks_control.go).
	observationBuildTag = "envoy_observation_test"
	// listenerObservationAddrSetting is the address the listener's observation build serves its
	// control on, which every other listener build refuses at its start (cmd/listener's
	// observationAddrSetting). The driver sets it (loadWorkload.startProgram), so a listener build's
	// settings never name it (runCheck.builds).
	listenerObservationAddrSetting = "ENVOY_OBSERVATION_ADDR"
)

// RunFile is a run file as written (README "The run file"). ParseRunFile decodes it strictly: a
// field the README does not name is refused. Sessions is session_assignment.
type RunFile struct {
	Checks         []string         `yaml:"checks"`
	Variant        string           `yaml:"variant"`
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
	// Native is a native run's fan-out arm and its stopped replicas (driver: native).
	Native *RunNative `yaml:"native,omitempty"`
	// MeasuredProfiles is the measured profiles file a native run's phases read, which the render
	// stages from its -profiles: no committed run file holds it.
	MeasuredProfiles *RunMeasuredProfiles `yaml:"measured_profiles,omitempty"`
}

// RunNative is a native run's arm: its layout and partition count, and how many of fan-out's
// replicas it stops once they are all ready, before its first phase. Deciding marks a run of the
// deciding benchmark, whose pod shares its node with no other pod of its namespace and whose
// record the judge refuses where one did. GateOnly, which only the render stages (-gate-only),
// stops the run once every NATS server serves and is reached, before any phase. RouteRoundTrip,
// which only the render stages, is production's route round trip, which the run adds on each route
// of its cluster. Snapshots, which only the render stages, are the snapshots its warm phases
// restore; SnapshotBuild, which only the render stages (-snapshot-build), makes the run the build
// of one phase's snapshot (README "Warm starts").
type RunNative struct {
	NativeSetup     `yaml:",inline"`
	StoppedReplicas int                 `yaml:"stopped_replicas"`
	Deciding        bool                `yaml:"deciding,omitempty"`
	GateOnly        bool                `yaml:"gate_only,omitempty"`
	RouteRoundTrip  *ProductionRouteRTT `yaml:"route_round_trip,omitempty"`
	Snapshots       []RunSnapshot       `yaml:"snapshots,omitempty"`
	SnapshotBuild   *RunSnapshotBuild   `yaml:"snapshot_build,omitempty"`
}

// RunMeasuredProfiles is a measured profiles file as the render staged it: the name it was given,
// its SHA-256 and its whole content.
type RunMeasuredProfiles struct {
	Source  string `yaml:"source"`
	SHA256  string `yaml:"sha256"`
	Content string `yaml:"content"`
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

// RunNATS is the NATS containers' memory (README "Top-level fields", nats): Memory is each
// container's request and limit, a whole number of Mi or Gi, and SizedFrom names the run whose
// cgroup peak sized a Memory above DefaultNATSMemory.
type RunNATS struct {
	Memory    string         `yaml:"memory"`
	SizedFrom *NATSSizedFrom `yaml:"sized_from"`
}

// NATSSizedFrom is the run that a NATS memory above production's is sized from, and the cgroup
// peak in bytes that its record gives a NATS server (processes[].peak_memory_bytes).
type NATSSizedFrom struct {
	Run             string `yaml:"run"`
	CgroupPeakBytes uint64 `yaml:"cgroup_peak_bytes"`
}

// RunBuild is one entry of builds ("Builds").
type RunBuild struct {
	Program         string            `yaml:"program"`
	Commit          string            `yaml:"commit"`
	Digest          string            `yaml:"digest"`
	Baseline        bool              `yaml:"baseline,omitempty"`
	Settings        map[string]string `yaml:"settings"`
	Tags            []string          `yaml:"tags"`
	LDFlags         []string          `yaml:"ldflags"`
	Flags           map[string]string `yaml:"flags"`
	Controls        []string          `yaml:"controls"`
	BeforeCounters  bool              `yaml:"before_counters"`
	RelayLogSetting string            `yaml:"relay_log_setting"`
	// Version is the version a nats-server build's binary must report, which the render's
	// -nats-version sets.
	Version string `yaml:"version,omitempty"`
}

// Spec is the build as BuildProgram takes it. `commit: baseline` is a Baseline spec whose Commit
// is empty until the render resolves it.
func (b RunBuild) Spec() BuildSpec {
	s := BuildSpec{
		Program:         b.Program,
		Commit:          b.Commit,
		Digest:          b.Digest,
		Baseline:        b.Baseline,
		Tags:            slices.Clone(b.Tags),
		LDFlags:         slices.Clone(b.LDFlags),
		Flags:           maps.Clone(b.Flags),
		Controls:        slices.Clone(b.Controls),
		Settings:        maps.Clone(b.Settings),
		BeforeCounters:  b.BeforeCounters,
		RelayLogSetting: b.RelayLogSetting,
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
	// DecisionTrace is a native phase's fanoutproto decision trace, on or off; the defaults make it
	// on where the file leaves it out.
	DecisionTrace string `yaml:"decision_trace,omitempty"`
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

// decodeNamedEntry decodes a mapping whose key names it into name, and returns its other keys.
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
	// Duration is what the run's deadline holds before its reserve: for executor load the build
	// allowance, each phase and the settle bound, and on a native run each step's read of the
	// stored kinds; for another executor its max_duration.
	Duration time.Duration
	// NATSMemory is each NATS container's memory request and limit in bytes.
	NATSMemory int64
	// Native is a native run's arm, fan-out's settings from its measured version, and the version
	// its nats-server build must report; nil for a run on the listener.
	Native *EffectiveNative
}

// EffectiveNative is what a native run takes from its run file and its measured version.
// BodyBytes is the body each native source of a family carries (nativeBodyBytes). Warm is, for each
// phase, whether it starts warm (nativeWarmPhases), Snapshots the snapshot each warm phase
// restores by its name, and SnapshotBuild the phase whose snapshot the run builds, "" for a run
// that builds none.
type EffectiveNative struct {
	Setup           NativeSetup
	StoppedReplicas int
	Settings        NativeSettings
	BodyBytes       map[string]int
	NATSVersion     string
	Deciding        bool
	GateOnly        bool
	RouteRTT        *ProductionRouteRTT
	Warm            []bool
	Snapshots       map[string]RunSnapshot
	SnapshotBuild   string
}

// EffectivePhase is one phase as the driver runs it. Profiles holds the resolved profile of its
// scale, or of each of its steps; QuestionMapPerS is the highest question-map rate among them.
// Each event's At is its time from the phase's start, as the run file writes it. Length is the
// phase's ramp and duration, or each step's ramp and step duration. DecisionTrace is whether a
// native phase runs with fanoutproto's decision trace on. Margin is the ladder of a phase whose
// event is raise_partition, nil for any other: such a phase is one step, whose Duration is every
// rung up to its ceiling and which its ladder's stop ends sooner, and its Length adds the drain bound.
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
	DecisionTrace   bool
	Margin          *marginSpec
}

// Meta is the record's run: the file's name and SHA-256, and the run as the driver applies it.
func (e *EffectiveRun) Meta(file string, data []byte) (RunMeta, error) {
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

// watched is whether the run selects an observer other than core: only such a run makes the
// observer user and keeps the records only its observers read.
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
// from the context runs its hooks (loadWorkload.driver).
type ObserverContext struct {
	Run      *EffectiveRun
	Recorder *AttemptRecorder
	WorkDir  string
	Driver   *LoadDriver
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

// attachObservers prepares each of the run's observers in order and appends its finalizers to the
// recorder's, so FinalizeAndPublish runs them in the run's observer order. Each finalizer carries
// its own observer's name. It prepares no observer once ctx has ended. While an observer prepares,
// the run's driver, where it has one, takes that observer's hooks (LoadDriver.On); a hook it
// refused fails that observer's preparation, naming why.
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

// coreObserver is side A's observer. Its stream reader, taps and reads are the load workload's
// own, so it prepares nothing; its finalizer judges the attempt's evidence.
type coreObserver struct{}

func (coreObserver) Name() string { return ObserverCore }

func (coreObserver) Prepare(context.Context, *ObserverContext) error { return nil }

func (coreObserver) Finalizers() []Finalizer {
	return []Finalizer{{Name: "core.evidence", Observer: ObserverCore, Run: coreEvidence}}
}

// coreEvidence passes when every child's output is complete evidence and every build has its
// binary.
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

// committedProfiles is the embedded profiles file, read once.
var committedProfiles = sync.OnceValues(CommittedProfiles)

// runCheck gathers every refusal of a run file, so one render names them all.
type runCheck struct {
	errs []error
	// measured is a native run's measured profiles file once profilesOf read it.
	measured *ProfilesFile
}

func (c *runCheck) add(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf(format, args...))
}

func (c *runCheck) join(err error) {
	if err != nil {
		c.errs = append(c.errs, err)
	}
}

// programIndex is what the checks of sessions and events read from programs.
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
		}
	}
	switch run.Variant {
	case VariantNormal:
	case VariantPreCounterBaseline:
		if !slices.ContainsFunc(run.Builds, func(b RunBuild) bool { return b.BeforeCounters }) {
			c.add("variant pre_counter_baseline needs a build with before_counters: true")
		}
	default:
		if _, ok := variantKinds[run.Variant]; !ok {
			c.add("variant %q is not normal, pre_counter_baseline or a variant of the clause manifest (%s)",
				run.Variant, strings.Join(slices.Sorted(maps.Keys(variantKinds)), ", "))
			break
		}
		// The judge refuses a variant that a check's manifest names no clause of
		// (RequiredClauses), so such a run could never be judged: it is refused before it runs.
		for _, id := range run.Checks {
			if m, ok := CheckClauseManifest(id); !ok || !m.hasVariant(run.Variant) {
				c.add("variant %s is refused for check %q: the clause manifest gives it no clause of that variant", run.Variant, id)
			}
		}
	}
	switch run.Driver {
	case DriverListener:
		if run.Native != nil || run.MeasuredProfiles != nil {
			c.add("native and measured_profiles belong to driver native")
		}
	case DriverNative:
		if rf.Dispatch != "" && rf.Dispatch != DispatchOff {
			c.add("dispatch %q is refused on a native run: it starts no Dispatch", rf.Dispatch)
		}
		if run.Executor != ExecutorLoad {
			c.add("driver native needs executor load")
		}
	default:
		c.add("driver %q is refused: the session drivers are listener and native", run.Driver)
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
	eff.NATSMemory = c.nats(run.NATS, run.Driver == DriverNative)

	switch {
	case run.Executor == ExecutorLoad && run.Driver == DriverNative:
		c.nativeRun(run, eff)
	case run.Executor == ExecutorLoad:
		c.loadRun(run, eff)
	default:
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

// withDefaults is the run file with each default of README "Top-level fields" applied.
func (rf RunFile) withDefaults() RunFile {
	rf.Variant = cmp.Or(rf.Variant, VariantNormal)
	rf.Driver = cmp.Or(rf.Driver, DriverListener)
	rf.Executor = cmp.Or(rf.Executor, ExecutorLoad)
	rf.ObserverServer = cmp.Or(rf.ObserverServer, defaultObserverServer)
	rf.Dispatch = cmp.Or(rf.Dispatch, DispatchOn)
	if rf.Driver == DriverNative {
		rf.Dispatch = DispatchOff
		rf.NATS.Memory = cmp.Or(rf.NATS.Memory, nativeNATSMemory)
	}
	rf.Harness.Controls = nonNilSlice(slices.Clone(rf.Harness.Controls))
	rf.Knobs = nonNilMap(maps.Clone(rf.Knobs))
	rf.NATS.Memory = cmp.Or(rf.NATS.Memory, DefaultNATSMemory)
	rf.ExpectFail = nonNilSlice(slices.Clone(rf.ExpectFail))
	rf.RuleOverrides = nonNilSlice(slices.Clone(rf.RuleOverrides))
	rf.Phases = slices.Clone(rf.Phases)
	for i := range rf.Phases {
		if len(rf.Phases[i].Steps) == 0 {
			rf.Phases[i].Scale = cmp.Or(rf.Phases[i].Scale, "1")
		}
		if rf.Driver == DriverNative {
			rf.Phases[i].DecisionTrace = cmp.Or(rf.Phases[i].DecisionTrace, decisionTraceOn)
		}
	}
	return rf
}

// observers is the effective observer list: the override where given, else the file's, else
// core. An unknown observer is refused, never left out.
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

// builds checks each build as BuildProgram will take it. A baseline build keeps every rule of a
// build from a commit; only its commit waits for the render. A probe build's settings are its
// timing alone (probeBuildSettings), and a listener build's never name the observation build's
// control address, which the driver sets (listenerObservationAddrSetting).
func (c *runCheck) builds(builds []RunBuild) []BuildSpec {
	specs := make([]BuildSpec, 0, len(builds))
	for i, b := range builds {
		spec := b.Spec()
		check := spec
		if check.Baseline || (check.Program == programFanout && check.Commit == benchmarkCommitWord) {
			check.Baseline, check.Commit = false, strings.Repeat("0", 40)
		}
		if err := check.Validate(); err != nil {
			c.add("builds[%d]: %w", i, err)
		}
		for name := range b.Settings {
			if !envNamePattern.MatchString(name) {
				c.add("builds[%d] (%s): setting %q is not an environment name", i, b.Program, name)
			}
		}
		if b.Program == programProbe {
			c.probeBuildSettings(i, b.Settings)
		}
		if _, named := b.Settings[listenerObservationAddrSetting]; named && b.Program == programListener {
			c.add("builds[%d] (listener): setting %s names a resource of the run, which the driver sets", i, listenerObservationAddrSetting)
		}
		for _, p := range b.Controls {
			if !controlPath(p) {
				c.add("builds[%d] (%s): control %q is not a patch under controls/", i, b.Program, p)
			}
		}
		if slices.ContainsFunc(builds[:i], func(o RunBuild) bool { return o.Program == b.Program }) {
			c.add("builds[%d]: program %s has a build already", i, b.Program)
		}
		specs = append(specs, spec)
	}
	return specs
}

// probeBuildSettings checks the settings of builds[i], the probe's: each is one of the probe's own
// timing settings (probeTimingSettings), a positive duration. The driver sets every other setting
// the probe reads, each of which names a resource of the run (probeEnv), so a build that sets one
// is refused, naming it.
func (c *runCheck) probeBuildSettings(i int, settings map[string]string) {
	only := strings.Join(probeTimingSettings, " and ")
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		switch value := settings[name]; {
		case slices.Contains(probeResourceSettings, name):
			c.add("builds[%d] (probe): setting %s names a resource of the run, which the driver sets; a probe build sets only %s", i, name, only)
		case !slices.Contains(probeTimingSettings, name):
			c.add("builds[%d] (probe): setting %s is no timing setting of the probe; a probe build sets only %s", i, name, only)
		default:
			if d, err := time.ParseDuration(strings.TrimSpace(value)); err != nil || d <= 0 {
				c.add("builds[%d] (probe): setting %s=%q is no positive duration", i, name, value)
			}
		}
	}
}

// expectations checks expect_fail, must_pass and rule_overrides.
func (c *runCheck) expectations(rf *RunFile) {
	for i, id := range rf.ExpectFail {
		if id == "" || slices.Contains(rf.ExpectFail[:i], id) {
			c.add("expect_fail[%d] %q is empty or named twice", i, id)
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

// sideAKnobs are the knobs of README "Knobs", each with the check of its value. A knob of another
// side is that side's run rule's to check.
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
		_, err := dropConcurrency(map[string]any{"drop_concurrency": v}, workloadSessionConcurrency)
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

// knobCount reads a knob's value as a count, as eventCount reads an event's parameter.
func knobCount(v any) (int, error) { return eventCount(map[string]any{"value": v}, "value", 0) }

func countKnob(v any) error {
	if n, err := knobCount(v); err != nil || n == 0 {
		return fmt.Errorf("%v is not a count above 0", v)
	}
	return nil
}

// extras checks corpus, audit and knobs.
func (c *runCheck) extras(rf *RunFile) {
	if rf.Corpus != nil && (!folderPattern.MatchString(rf.Corpus.Name) || !sha256Pattern.MatchString(rf.Corpus.ManifestSHA256)) {
		c.add("corpus needs a plain name and the manifest's SHA-256 (got %q, %q)", rf.Corpus.Name, rf.Corpus.ManifestSHA256)
	}
	if rf.Audit != nil && rf.Audit.PendingLimits != nil && (rf.Audit.PendingLimits.Msgs <= 0 || rf.Audit.PendingLimits.Bytes <= 0) {
		c.add("audit.pending_limits needs msgs and bytes above 0")
	}
	for _, name := range slices.Sorted(maps.Keys(rf.Knobs)) {
		if check, ok := sideAKnobs[name]; ok {
			if err := check(rf.Knobs[name]); err != nil {
				c.add("knobs.%s: %w", name, err)
			}
		}
		if strings.HasPrefix(name, "audit_") && rf.Audit == nil {
			c.add("knobs.%s needs the audit run: a run with audit", name)
		}
	}
}

// nats checks the NATS containers' memory and answers it in bytes: never below production's, and
// above it only with the run whose cgroup peak sized it; on a native run, the deciding run's
// recorded NATS memory alone.
func (c *runCheck) nats(n RunNATS, native bool) int64 {
	memory, err := natsMemoryBytes(n.Memory)
	if err != nil {
		c.join(err)
		return 0
	}
	if recorded, _ := natsMemoryBytes(nativeNATSMemory); native {
		if memory != recorded || n.SizedFrom != nil {
			c.add("nats.memory %s is refused on a native run: its NATS containers run at the deciding run's recorded limits, %s CPU and %s each", n.Memory, nativeNATSCPU, nativeNATSMemory)
		}
		return memory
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

// externalRun checks a run of an executor other than load: its external_test descriptor, whose
// source_commit head is the harness commit, and its max_duration.
func (c *runCheck) externalRun(rf *RunFile, eff *EffectiveRun) {
	if len(rf.Phases) > 0 {
		c.add("phases need executor load; executor %s runs its external_test", rf.Executor)
	}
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

// loadRun checks a run of executor load: its seed, builds, programs, sessions, phases, settle
// bound and Dispatch, and the listener a probe sends through.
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
		if !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return b.Program == name }) {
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
	eff.Duration = DefaultLoadBuildAllowance + settle + startAllowance(eff.Phases, listenerStarts{})
	for _, p := range eff.Phases {
		eff.Duration += p.Length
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
	built := slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return b.Program == programDispatch })
	switch {
	case eff.Dispatch && (!built || !idx.programs[programDispatch]):
		c.add("dispatch: on runs Dispatch, which builds and programs must both list as program dispatch")
	case !eff.Dispatch && (built || idx.programs[programDispatch]):
		c.add("dispatch: off runs no Dispatch, yet builds or programs list it")
	}
}

// A sessionStarter is a session driver as a run's deadline reckons the starts it makes before
// each step's clock (startAllowance): how many sessions it starts or registers again for a step
// of profile p after a step of previous, nil before the run's first step; how many it starts a
// second; and the longest it then waits before the step's clock.
type sessionStarter interface {
	stepStarts(previous *ResolvedProfile, p ResolvedProfile) int
	startsPerSecond() float64
	clockWait() time.Duration
}

// startAllowance is the time a run's deadline holds for the session starts of phases' steps, in
// run order, as s makes them: each step's starts at s's rate, rounded up to the second, and s's
// wait before the step's clock.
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

// listenerStartsPerSecond is the rate at which the listener's driver starts a step's sessions, as
// a run's deadline reckons it: half of the 39 a second of run h-v-job-9c715778-261210-130254-c615,
// whose one-times step started its 2,169 sessions and bound its 2,008 roles in 55.2 s, from
// prepared_at to started_at, at workloadSessionConcurrency, so a busier cluster still fits.
const listenerStartsPerSecond = 20

// listenerStarts is the listener's driver as a run's deadline reckons its starts. The schedule
// numbers a step's sessions from 0, and a step carries each session the step before holds, so it
// starts only those it adds; it waits for nothing before its clock.
type listenerStarts struct{}

func (listenerStarts) stepStarts(previous *ResolvedProfile, p ResolvedProfile) int {
	live, _ := scheduleSessions(&p.Axes)
	if previous == nil {
		return live
	}
	before, _ := scheduleSessions(&previous.Axes)
	return max(live-before, 0)
}

func (listenerStarts) startsPerSecond() float64 { return listenerStartsPerSecond }

func (listenerStarts) clockWait() time.Duration { return 0 }

// programs checks each program and each of its generations' own identities: a listener's
// machine id, and each generation's instance id, loopback address, inbox prefix and NATS user. A
// run starts one probe at most, and a probe generation's instance id names its sessions
// (probeSessionID, probeSenderID).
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
			if operationInbox(g.InboxPrefix) {
				c.add("%s: inbox_prefix %q lies inside the operation clients' own, %s", gw, g.InboxPrefix, operationInboxPrefix)
			}
			for _, prefix := range []string{harnessAdminInboxPrefix, harnessCensusInboxPrefix} {
				if inboxPrefixesOverlap(g.InboxPrefix, prefix) {
					c.add("%s: inbox_prefix %q overlaps the harness inbox %q", gw, g.InboxPrefix, prefix)
				}
			}
			c.ownIdentity(users, "nats_user", g.NATSUser, gw)
		}
	}
	return idx
}

// ownIdentity refuses an identity a generation lacks or shares with another generation.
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

// sessions checks that every simulated session has a listener replica: the shares name listeners
// that are not the edge's, once each, and add up to 1.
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

// phases checks each phase's profile, scale or steps, axis multipliers, durations, events and
// fault, and resolves its profile.
func (c *runCheck) phases(rf *RunFile, idx programIndex) []EffectivePhase {
	if len(rf.Phases) == 0 {
		c.add("phases is required for executor load")
		return nil
	}
	pf, err := c.profilesOf(rf)
	if err != nil {
		c.join(err)
		return nil
	}
	kinds := RegisteredEventMakers()
	measuredVersion := ""
	if rf.Driver == DriverNative {
		if len(pf.Versions) != 1 {
			c.add("measured_profiles holds %d versions: a native run's phases read its one version", len(pf.Versions))
		} else {
			measuredVersion = pf.Versions[0].Name
		}
	}
	out := make([]EffectivePhase, 0, len(rf.Phases))
	for i, p := range rf.Phases {
		where := fmt.Sprintf("phases[%d] (%s)", i, p.Name)
		ep := EffectivePhase{Name: p.Name}
		if p.Name == "" || slices.ContainsFunc(rf.Phases[:i], func(o RunPhase) bool { return o.Name == p.Name }) {
			c.add("%s: a phase needs a name of its own", where)
		}
		switch {
		case rf.Driver == DriverNative && p.Profile != "":
			c.add("%s: profile is refused on a native run: its phases read the one version of the render's -profiles", where)
		case rf.Driver == DriverNative:
			p.Profile = measuredVersion
		case p.Profile == "":
			c.add("%s: profile is required", where)
		}
		ramp, err := time.ParseDuration(cmp.Or(p.Ramp, "0s"))
		if err != nil || ramp < 0 {
			c.add("%s: ramp %q is not a duration", where, p.Ramp)
		}
		ep.Ramp = ramp
		scales := []string{p.Scale}
		ladder := slices.IndexFunc(p.Events, func(e PhaseEvent) bool { return e.Event == raisePartition })
		switch {
		case ladder >= 0:
			if len(p.Steps) > 0 || p.StepDuration != "" || p.Duration != "" {
				c.add("%s: steps, step_duration and duration are refused beside raise_partition: its rungs set the phase's length", where)
			}
			// A refused ladder leaves the phase no length; the event's own check names why.
			if spec, err := marginParams(p.Events[ladder].Params); err == nil {
				ep.Margin = &spec
				ep.Duration = time.Duration(spec.Ceiling+1) * spec.Rung
				ep.Length = ramp + ep.Duration + spec.DrainBound
			}
		case len(p.Steps) > 0:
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
		default:
			if p.StepDuration != "" {
				c.add("%s: step_duration needs steps", where)
			}
			d, err := positiveDuration(where+": duration", p.Duration)
			c.join(err)
			ep.Duration = d
			ep.Length = ramp + d
		}
		// A question-map multiplier of 0 turns off the one axis that Dispatch serves, so that a run
		// with dispatch: off offers no question-map load; every other multiplier is the profile's.
		multipliers := maps.Clone(p.Axes)
		zeroQuestionMap := false
		if m, ok := multipliers[questionMapAxis]; ok && m == 0 && rf.Driver != DriverNative {
			zeroQuestionMap = true
			delete(multipliers, questionMapAxis)
		}
		if rf.Driver == DriverNative {
			for _, axis := range slices.Sorted(maps.Keys(multipliers)) {
				if reason, ok := nativeNotOffered[axis]; ok {
					c.add("%s: axes.%s is refused on a native run, which does not offer it: %s", where, axis, reason)
					delete(multipliers, axis)
				}
			}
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
		if slices.ContainsFunc(p.Events, func(e PhaseEvent) bool { return e.Event == fillMailboxes }) && (len(p.Events) > 1 || p.Fault != nil) {
			c.add("%s: fill_mailboxes is the one event of its phase, with no planted fault beside it: the full-store phase measures no fault", where)
		}
		if ladder >= 0 && (len(p.Events) > 1 || p.Fault != nil) {
			c.add("%s: raise_partition is the one event of its phase, with no planted fault beside it: each rung is read against the steady marks", where)
		}
		switch {
		case rf.Driver != DriverNative && p.DecisionTrace != "":
			c.add("%s: decision_trace is refused on a run on the listener: it switches fanoutproto's decision trace", where)
		case rf.Driver != DriverNative:
		case p.DecisionTrace == decisionTraceOn:
			ep.DecisionTrace = true
		case p.DecisionTrace != decisionTraceOff:
			c.add("%s: decision_trace %q is not on or off", where, p.DecisionTrace)
		}
		out = append(out, ep)
	}
	return out
}

// event checks one event: a maker of the catalogues, a time inside its phase, and the parameters
// the driver resolves against the run's programs and cluster.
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
	if rf.Driver == DriverNative && !slices.Contains(nativeEvents, e.Event) {
		c.add("%s: event %s is refused on a native run, whose events are %s", where, e.Event, strings.Join(nativeEvents, ", "))
	}
	switch {
	case e.Event == "kill_delivering_replica" && rf.Driver == DriverNative:
		if _, named := params["machine_id"]; named {
			c.add("%s: machine_id is refused on a native run: the kill takes its replica by the owner records", where)
		}
		switch owner := eventString(params, "owner"); {
		case owner == "" || owner == killOwnerPartitions:
		case owner == killOwnerRouter && rf.Native != nil && rf.Native.Layout == NativeLayoutRouter:
		default:
			c.add("%s: owner %q is not %s, or %s on the read-once arm", where, owner, killOwnerPartitions, killOwnerRouter)
		}
	case e.Event == "kill_delivering_replica", e.Event == "rolling_restart":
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
	case e.Event == "kill_nats_server":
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
	case e.Event == "nojs_requests":
		if rf.Audit == nil || !rf.Audit.NoJS {
			c.add("%s: nojs_requests needs audit.nojs: true", where)
		}
		if share, err := eventNumber(params, "share", 0); err == nil && share <= 0 {
			c.add("%s: nojs_requests needs a share above 0 of the step's calls", where)
		}
	case e.Event == fillMailboxes:
		if rf.Driver != DriverNative {
			c.add("%s: fill_mailboxes is a native run's event: it fills fan-out's ENVOY_MAILBOXES", where)
		}
		hold, holdErr := fullStoreDuration(params, "hold")
		bound, boundErr := fullStoreDuration(params, "drain_bound")
		switch {
		case holdErr != nil || boundErr != nil:
			c.join(errors.Join(holdErr, boundErr))
		case err == nil && at+hold+bound > length:
			c.add("%s: at %s, hold %s and drain_bound %s pass the phase's end at %s", where, at, hold, bound, length)
		}
	case e.Event == raisePartition:
		if rf.Driver != DriverNative {
			c.add("%s: raise_partition is a native run's event: it raises one partition of fan-out's", where)
		}
		if _, err := marginParams(params); err != nil {
			c.add("%s: %w", where, err)
		}
		if at != 0 {
			c.add("%s: raise_partition's ladder begins with its phase: at %s is not 0s", where, at)
		}
	}
	c.counts(where, params, "sessions", "messages_after_move")
	c.share(where, params, "share")
	return ScheduledEvent{Name: e.Event, Phase: phase, At: at, Params: maps.Clone(params)}
}

// fault checks a phase's planted fault: a maker of the catalogue and its parameters.
func (c *runCheck) fault(rf *RunFile, kinds map[string]string, phase, where string, f *PhaseFault) *ScheduledEvent {
	if kinds[f.Fault] != "fault" {
		c.add("%s: fault %q has no maker", where, f.Fault)
	}
	if rf.Driver == DriverNative && !slices.Contains(nativeFaults, f.Fault) {
		c.add("%s: fault %s is refused on a native run, whose faults are %s", where, f.Fault, strings.Join(nativeFaults, ", "))
	}
	if f.Fault == "count_at_send" && !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool {
		return b.Program == programListener && slices.Contains(b.Tags, faultBuildTag)
	}) {
		c.add("%s: count_at_send needs a listener build with tags: [%s]", where, faultBuildTag)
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
// answer_summary).
type AnswerSummary struct {
	LatencySummary
	ByStatus map[string]int `json:"by_status"`
}

// R3Answers is a phase's answer times by kind of request. Publish holds the listener's topic
// publishes and the harness's own native publishes, each with its own transport's outcome.
type R3Answers struct {
	SendDirect AnswerSummary `json:"send_direct"`
	SendRole   AnswerSummary `json:"send_role"`
	Publish    AnswerSummary `json:"publish"`
	Webhook    AnswerSummary `json:"webhook"`
}

// R3Phase is a phase's offered load, counts, answer times, key-value write rates and stream
// bytes, and on a native step each stream fan-out writes as its leader answered at the step's end,
// under the names of results-v1.schema.json's phase.
type R3Phase struct {
	Name                    string                      `json:"name"`
	Offered                 *OfferedMeasures            `json:"offered"`
	Counts                  *StorageToReceiptSummary    `json:"counts"`
	Answers                 *R3Answers                  `json:"answers"`
	Step                    *int                        `json:"step,omitempty"`
	StartedAt               *time.Time                  `json:"started_at,omitempty"`
	RampEndAt               *time.Time                  `json:"ramp_end_at,omitempty"`
	EndedAt                 *time.Time                  `json:"ended_at,omitempty"`
	RequestAnswers          *ObservationParts           `json:"request_answers,omitempty"`
	KVWritesPerS            map[string]float64          `json:"kv_writes_per_s"`
	StreamBytesRead         *uint64                     `json:"stream_bytes_read"`
	StreamBytesPerDelivered *float64                    `json:"stream_bytes_per_delivered"`
	FanoutStreams           map[string]FanoutStreamRead `json:"fanout_streams,omitempty"`
}

// R3ReconnectAll is a reconnect_all event's time until each session was current again.
type R3ReconnectAll struct {
	Sessions           int               `json:"sessions"`
	CurrentAgain       LatencySummary    `json:"current_again"`
	NotCurrent         int               `json:"not_current"`
	TimingObservations *ObservationParts `json:"timing_observations,omitempty"`
}

// R3ReplicaKill is a kill_delivering_replica event's time from the kill to each moved session's
// next delivery.
type R3ReplicaKill struct {
	MachineID               string            `json:"machine_id"`
	InstanceID              string            `json:"instance_id"`
	KilledAt                *time.Time        `json:"killed_at"`
	MovedSessions           int               `json:"moved_sessions"`
	MessagesAfterMove       int               `json:"messages_after_move"`
	NextDelivery            LatencySummary    `json:"next_delivery"`
	NoDelivery              int               `json:"no_delivery"`
	TimingObservations      *ObservationParts `json:"timing_observations,omitempty"`
	TimingObservedThroughAt *time.Time        `json:"timing_observed_through_at,omitempty"`
}

// R3ServerKill is a kill_nats_server event's time until the stream accepted a publish again.
type R3ServerKill struct {
	Server               string     `json:"server"`
	KilledAt             *time.Time `json:"killed_at"`
	RestartedAt          *time.Time `json:"restarted_at"`
	StreamAcceptsAgainMS *float64   `json:"stream_accepts_again_ms"`
}

// R3RevokeCredential is a revoke_credential event's revoked sessions.
type R3RevokeCredential struct {
	Sessions []R3RevokedSession `json:"sessions"`
}

// R3RevokedSession is one revoked session's last message on each path after its revocation.
type R3RevokedSession struct {
	SessionID         string         `json:"session_id"`
	RevokedAt         time.Time      `json:"revoked_at"`
	LastMessageByPath R3LastMessages `json:"last_message_by_path"`
}

// R3LastMessages is a revoked session's last message on its direct, role and topic paths.
type R3LastMessages struct {
	Direct *time.Time `json:"direct"`
	Role   *time.Time `json:"role"`
	Topic  *time.Time `json:"topic"`
}

// R3ConsumerReads is the reads of the JetStream consumers, every interval_s. MaxGapS is the
// longest time between the starts of two consecutive reads on one step's cadence, over its
// schedule's span; 0 where no step made two.
type R3ConsumerReads struct {
	IntervalS float64    `json:"interval_s"`
	Reads     int        `json:"reads"`
	Missed    int        `json:"missed"`
	FirstAt   *time.Time `json:"first_at"`
	LastAt    *time.Time `json:"last_at"`
	MaxGapS   *float64   `json:"max_gap_s"`
}

// R3Process is one process's peak and end memory and CPU (results-v1.schema.json,
// process_resources). Container is a NATS server's container, nil for every other process and for
// an in-process server; ReplicaContainer is a fan-out replica's, and ProxyContainer the
// route-proxies container's, of kind route_proxies, each nil for every other process.
type R3Process struct {
	Name             string            `json:"name"`
	Kind             string            `json:"kind"`
	InstanceID       *string           `json:"instance_id"`
	MemorySource     string            `json:"memory_source"`
	Container        *NATSContainer    `json:"container,omitempty"`
	ReplicaContainer *ReplicaContainer `json:"replica_container,omitempty"`
	ProxyContainer   *ProxyContainer   `json:"proxy_container,omitempty"`
	ProcessResourceSummary
}

// NATSContainer is a NATS server's container as its node's last read-cgroup answer read it
// (results-v1.schema.json, nats_container): its cgroup's memory.current, memory.max (max for no
// limit), memory.events and cpu.max, and the GOMEMLIMIT of its server process's environment (""
// where it holds none), each nil where that answer did not read it. CPUUsageUsec is its cgroup's
// cpu.stat usage_usec, the CPU of every process in it, among which no delay proxy runs
// (ProxyContainer). LostAt is when its node answered no read within
// WorkloadRuntimeOptions.NodeLostAfter; the values stay the last answer's. Windows are, on a native
// run, its steps' windows over its reads, as a replica container's (recordContainerWindows).
type NATSContainer struct {
	ReadAt        *time.Time        `json:"read_at"`
	MemoryCurrent *uint64           `json:"memory_current"`
	MemoryMax     *string           `json:"memory_max"`
	MemoryEvents  map[string]uint64 `json:"memory_events"`
	CPUMax        *CPUMax           `json:"cpu_max"`
	CPUUsageUsec  *uint64           `json:"cpu_usage_usec"`
	GoMemLimit    *string           `json:"gomemlimit"`
	LostAt        *time.Time        `json:"lost_at"`
	Windows       []ReplicaWindow   `json:"windows,omitempty"`
}

// state is the container's last read as a failure names it; ReadAt is set.
func (c NATSContainer) state() string {
	goMemLimit := "not read"
	if c.GoMemLimit != nil {
		goMemLimit = cmp.Or(*c.GoMemLimit, "unset")
	}
	return fmt.Sprintf("read at %s: %s, GOMEMLIMIT %s", c.ReadAt.Format(time.RFC3339Nano), memoryState(c.MemoryCurrent, c.MemoryMax, c.MemoryEvents), goMemLimit)
}

// memoryState is a container's memory.current, memory.max and memory.events as a failure names
// them, each "not read" where its read gave none.
func memoryState(current *uint64, limit *string, events map[string]uint64) string {
	currentText, limitText, eventsText := "not read", "not read", "not read"
	if current != nil {
		currentText = strconv.FormatUint(*current, 10)
	}
	if limit != nil {
		limitText = *limit
	}
	if events != nil {
		var counts []string
		for _, name := range slices.Sorted(maps.Keys(events)) {
			counts = append(counts, fmt.Sprintf("%s=%d", name, events[name]))
		}
		eventsText = strings.Join(counts, " ")
	}
	return fmt.Sprintf("memory.current %s, memory.max %s, memory.events %s", currentText, limitText, eventsText)
}

// ReplicaContainer is a fan-out replica's container as its supervisor's last read-cgroup answer
// read it (results-v1.schema.json, replica_container): its cgroup's memory.current, memory.max (max
// for no limit), memory.events and cpu.max, each nil where that answer did not read it, and the
// replica's windows, so far, of each step's samples. LostAt is when its supervisor answered no read
// within WorkloadRuntimeOptions.NodeLostAfter; the values stay the last answer's.
type ReplicaContainer struct {
	ReadAt        *time.Time        `json:"read_at"`
	MemoryCurrent *uint64           `json:"memory_current"`
	MemoryMax     *string           `json:"memory_max"`
	MemoryEvents  map[string]uint64 `json:"memory_events"`
	CPUMax        *CPUMax           `json:"cpu_max"`
	LostAt        *time.Time        `json:"lost_at"`
	Windows       []ReplicaWindow   `json:"windows"`
}

// state is the container's last read as a failure names it; ReadAt is set.
func (c ReplicaContainer) state() string {
	return containerState(c.ReadAt, c.MemoryCurrent, c.MemoryMax, c.MemoryEvents, c.CPUMax)
}

// containerState is a container's read at readAt, its memory and its cpu.max, as a failure names
// them.
func containerState(readAt *time.Time, current *uint64, memoryMax *string, events map[string]uint64, cpuMax *CPUMax) string {
	limit := "not read"
	if cpuMax != nil {
		quota := "max"
		if cpuMax.QuotaUsec != nil {
			quota = strconv.FormatUint(*cpuMax.QuotaUsec, 10)
		}
		limit = quota + "/" + strconv.FormatUint(cpuMax.PeriodUsec, 10)
	}
	return fmt.Sprintf("read at %s: %s, cpu.max %s", readAt.Format(time.RFC3339Nano), memoryState(current, memoryMax, events), limit)
}

// ProxyContainer is the route-proxies container, which runs every NATS server's route delay
// proxies on a native run, as its supervisor's last read-cgroup answer read it
// (results-v1.schema.json, proxy_container): its cgroup's memory.current, memory.max (max for no
// limit), memory.events, cpu.max and cpu.stat usage_usec, and how long its proxies had spun by then
// (DelayProxy.Spun), CPU in that usage, each nil where that answer did not read it, with the windows
// of each step's samples so far. OutsideServerLimits states that the proxies run outside every NATS
// container's limits, so no server's CPU holds their spin. LostAt is when its supervisor answered
// no read within WorkloadRuntimeOptions.NodeLostAfter; the values stay the last answer's.
type ProxyContainer struct {
	ReadAt              *time.Time        `json:"read_at"`
	MemoryCurrent       *uint64           `json:"memory_current"`
	MemoryMax           *string           `json:"memory_max"`
	MemoryEvents        map[string]uint64 `json:"memory_events"`
	CPUMax              *CPUMax           `json:"cpu_max"`
	CPUUsageUsec        *uint64           `json:"cpu_usage_usec"`
	ProxySpinNS         *uint64           `json:"proxy_spin_ns"`
	OutsideServerLimits bool              `json:"outside_server_limits"`
	LostAt              *time.Time        `json:"lost_at"`
	Windows             []ProxyWindow     `json:"windows"`
}

// state is the container's last read as a failure names it; ReadAt is set.
func (c ProxyContainer) state() string {
	return containerState(c.ReadAt, c.MemoryCurrent, c.MemoryMax, c.MemoryEvents, c.CPUMax)
}

// ProxyWindow is the route-proxies container over one window of a step (results-v1.schema.json,
// proxy_window), as ReplicaWindow reads a replica's, with the CPU its cgroup used and how long its
// proxies spun from its first sample in the window to its last, each nil where the window holds
// fewer than two.
type ProxyWindow struct {
	ReplicaWindow
	CPUUsageUsec *uint64 `json:"cpu_usage_usec"`
	ProxySpinNS  *uint64 `json:"proxy_spin_ns"`
}

// The kinds of a replica's window: a step's steady window, from its ramp's end to its end, and
// the rest of a step from the moment the harness killed or paused a replica (Fault the event or
// fault that did), over which the survivor serves alone.
const (
	replicaWindowSteady     = "steady"
	replicaWindowAfterFault = "after_fault"
)

// ReplicaWindow is a fan-out replica's container over one window of a step (results-v1.schema.json,
// replica_window), from its samples at or after From and at or before To: PeakMemoryBytes is the
// most memory.current any of them read, PeakCPUCores the most CPU, in cores, between two of them
// in turn, and MeanCPUCores the CPU from the first to the last; each nil where the samples give
// none.
type ReplicaWindow struct {
	Phase           string    `json:"phase"`
	Step            int       `json:"step"`
	Kind            string    `json:"kind"`
	Fault           *string   `json:"fault"`
	From            time.Time `json:"from"`
	To              time.Time `json:"to"`
	Samples         int       `json:"samples"`
	PeakMemoryBytes *uint64   `json:"peak_memory_bytes"`
	PeakCPUCores    *float64  `json:"peak_cpu_cores"`
	MeanCPUCores    *float64  `json:"mean_cpu_cores"`
}

// R3Summary is every count and time R3 asks of a load run, read from its end record: each phase's
// offered load, counts, storage-to-receipt and answer times, key-value write rates and stream bytes
// per delivered message; each event's current-again, kill-to-next-delivery, stream-accepts-again
// and revoked-last-message times; the consumer reads; and each process's peak and end memory and
// CPU. Each JSON name is the one results-v1.schema.json gives the same value.
type R3Summary struct {
	Phases                []R3Phase            `json:"phases"`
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

// Missing names absent R3 aggregate values and references to individual observation parts.
// It checks presence only; the timing verdict reads the parts and checks their observations.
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

// runAttempt is one attempt of a validated run: its recorder, its working directory, its
// finalization bound, and what fetches and builds its programs and makes its execution.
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

// run writes started.json, prepares each observer and registers its finalizers in the recorder,
// fetches or builds each program, and hands the attempt to its executor. Observer preparation,
// the builds and the setup run on one context, work, which ends DeadlineReserve before the
// attempt's deadline, where the executors end their own work: no step starts once work has
// ended, and a step still running sees it end. Every path after started.json ends in the
// attempt's one end record. A step that work's deadline cut while ctx still lives writes
// results.json cut_short with each of that step's failures; a build that fails writes failed.json
// with its error; and any other step that fails before the executor writes its end, ctx's
// cancellation among them, writes failed.json with that step's failure.
func (a *runAttempt) run(ctx context.Context) (EndRecord, error) {
	a.rec.Execution = ExecutionRecord{Executor: a.eff.Executor}
	if a.eff.ExternalTest != nil {
		a.rec.Execution.ExternalTest = new(a.eff.ExternalTest.clone())
	}
	if _, err := a.rec.WriteStarted(ctx); err != nil {
		return EndRecord{}, err
	}
	// RunExternalTest and loadWorkload.Run end the executor's work at this same moment.
	work, cancel := context.WithDeadline(ctx, a.rec.DeadlineAt.Add(-DeadlineReserve))
	defer cancel()
	oc := &ObserverContext{Run: a.eff, Recorder: a.rec, WorkDir: a.workDir}
	if a.eff.Executor == ExecutorLoad {
		oc.Driver = newLoadDriver(a.eff)
	}
	if err := attachObservers(work, oc); err != nil {
		return a.fail(ctx, reserveCut(ctx, work), "observer", err)
	}
	builds, err := a.buildAll(work)
	failures := buildFailures(builds)
	if err == nil && len(failures) > 0 && !reserveCut(ctx, work) {
		rec, _, err := a.rec.WriteFailedBuild(ctx, builds, nil)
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

// buildAll fetches or builds each program to <work dir>/builds/<program>. A refused spec is an
// error; a build that could not be fetched or built is a result with its error. Once ctx has
// ended it starts no build, and answers the results it has with the build it did not start.
func (a *runAttempt) buildAll(ctx context.Context) ([]BuildResult, error) {
	dir := filepath.Join(a.workDir, "builds")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	results := make([]BuildResult, 0, len(a.eff.Builds))
	for _, spec := range a.eff.Builds {
		if spec.Baseline && spec.Commit == "" {
			return nil, fmt.Errorf("build %s: commit baseline is resolved by the render before submission, and this run file still names it", spec.Program)
		}
		if err := notStarted(ctx, "build "+spec.Program); err != nil {
			return results, err
		}
		spec.Controls = slices.Clone(spec.Controls)
		for i, c := range spec.Controls {
			spec.Controls[i] = filepath.Join(a.controlsDir, c)
		}
		r, err := BuildProgram(ctx, spec, filepath.Join(dir, spec.Program), a.fetch, a.build)
		if err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, nil
}

// buildFailures is a failure of kind build for each build that could not be fetched or built, as
// WriteFailedBuild writes them.
func buildFailures(builds []BuildResult) []FailureRecord {
	var failures []FailureRecord
	for _, b := range builds {
		if b.Error != nil {
			failures = append(failures, FailureRecord{Kind: "build", Detail: b.Program + ": " + *b.Error})
		}
	}
	return failures
}

// notStarted refuses step once ctx has ended, and is nil while ctx lives.
func notStarted(ctx context.Context, step string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s not started: %w", step, err)
	}
	return nil
}

// reserveCut is whether work, the attempt's work, ended at its own deadline while ctx, the
// caller's context, lives: the deadline reserve ended it, not the caller.
func reserveCut(ctx, work context.Context) bool {
	return errors.Is(work.Err(), context.DeadlineExceeded) && ctx.Err() == nil
}

// fail writes the end of an attempt whose executor wrote none, with failures and cause, where not
// nil, as one more failure of kind: results.json cut_short where cut, else failed.json. A cut load
// attempt's record keeps every load section, as no workload work began (loadSectionsBeforeWork).
// Its finalization runs on ctx without ctx's cancellation, inside the attempt's bound, and stops
// each child the recorder owns.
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
  [-harness-commit <commit>] [-observers <a,b>] [-work-dir <dir>]
Each flag but -run, -dry-run and -work-dir defaults to the variable the Job sets: BUCKET,
RESULTS_FOLDER, RUN_ID, POD_UID, POD_NAME, JOB_NAME, JOB_UID, HARNESS_COMMIT and OBSERVERS.
The record names the run file $RUN_FILE, or -run where that is unset. The driver runs from the
harness checkout's packages/envoy.`

// runOptions are envoy-run's flags.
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
	} {
		fs.StringVar(f.value, f.name, os.Getenv(f.env), f.description+" ($"+f.env+")")
	}
	fs.StringVar(&o.WorkDir, "work-dir", jobWorkDir, "the attempt's working directory")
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

// newDriverAttempt is the attempt of the Job's pod: its store under the attempt's folder, its
// deadline from the pod's deadline, the harness's identity and the builds' fetchers.
func newDriverAttempt(ctx context.Context, o runOptions, eff *EffectiveRun, meta RunMeta) (*runAttempt, error) {
	var errs []error
	for _, r := range []struct{ flag, value string }{
		{"-bucket", o.Bucket}, {"-results-folder", o.ResultsFolder}, {"-run-id", o.RunID}, {"-pod-uid", o.PodUID},
		{"-pod-name", o.PodName}, {"-job-name", o.JobName}, {"-job-uid", o.JobUID}, {"-harness-commit", o.HarnessCommit},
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
	podStart, err := containerStartedAt()
	if err != nil {
		return nil, fmt.Errorf("the pod's start, which its deadline counts from: %w", err)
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
		DeadlineAt: podStart.Add(time.Duration(deadline) * time.Second),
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
		workload:    buildLoadWorkload,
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

// sourceDir is packages/envoy of the checkout at commit: the harness's own where commit is the
// harness commit, else a detached worktree of it under the work directory.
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

// controlsRoot is the directory that holds the harness controls in the checkout of packages/envoy
// at repo; a control's path is relative to it.
func controlsRoot(repo string) string { return filepath.Join(repo, "loadtest", "envoyload") }

// harnessMeta is the harness's identity: its commit, each of its controls with its SHA-256, the
// driver's SHA-256 and Go version. A control that the checkout does not hold applied is refused.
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

// containerStartedAt is when the container's first process started: /proc/1/stat's start time in
// clock ticks after /proc/stat's btime. The pod's deadline counts from the pod's start, which
// precedes this by the image's pull.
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
			// /proc counts in USER_HZ, 100 a second on Linux.
			return time.Unix(boot, 0).Add(time.Duration(stat.StartTime) * time.Second / 100).UTC(), nil
		}
	}
	return time.Time{}, errors.New("/proc/stat has no btime")
}
