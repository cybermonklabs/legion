package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The values of testdata/results-v1.schema.json the harness writes and reads.
const (
	ResultsSchema = 1

	ExecutorLoad         = "load"
	ExecutorExternalTest = "external_test"

	StatusStarted    = "started"
	StatusComplete   = "complete"
	StatusCutShort   = "cut_short"
	StatusIncomplete = "incomplete"
	StatusFailed     = "failed"

	VerdictPass       = "pass"
	VerdictFail       = "fail"
	VerdictIncomplete = "incomplete"
)

// The attempt's end. DefaultFinalizationBound is the one bound of a run's finalization;
// DeadlineReserve is the part of an attempt's deadline kept for its end, the finalization bound
// among it.
const (
	DefaultFinalizationBound = 120 * time.Second
	DeadlineReserve          = 300 * time.Second
	// killGrace is how long the finalization waits for a child it killed after the bound, and
	// again after it closed the pipes another process held open.
	killGrace = 5 * time.Second
)

// The objects of an attempt's folder that ReadAttemptState classifies.
const (
	startedObject = "started.json"
	resultsObject = "results.json"
	failedObject  = "failed.json"
)

var (
	eventPartPattern   = regexp.MustCompile(`^events-(0|[1-9][0-9]*)\.jsonl$`)
	envNamePattern     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	externalTestEnvRef = regexp.MustCompile(`\$(?:\{(RUN|LEGION_TEST_PG_DSN)\}|(RUN|LEGION_TEST_PG_DSN)\b)`)
	externalTestModes  = []string{"normal", "capture", "native_control", "input_copy"}
	sha256Pattern      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// FailureRecord is one reason an attempt is not complete.
type FailureRecord struct {
	Kind   string     `json:"kind"`
	Detail string     `json:"detail"`
	At     *time.Time `json:"at,omitempty"`
}

// AttemptRecord is the end record's attempt: one pod of the run's Job.
type AttemptRecord struct {
	PodUID     string    `json:"pod_uid"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
	DeadlineAt time.Time `json:"deadline_at"`
}

// StartedAttempt is started.json's attempt.
type StartedAttempt struct {
	PodUID     string    `json:"pod_uid"`
	DeadlineAt time.Time `json:"deadline_at"`
}

// JobRecord names the run's Job and the attempt's pod, as the saved Job record does.
type JobRecord struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	PodName   string `json:"pod_name"`
}

// RunMeta is the run file as the driver applied it.
type RunMeta struct {
	File              string         `json:"file"`
	FileSHA256        string         `json:"file_sha256"`
	Checks            []string       `json:"checks"`
	Variant           string         `json:"variant"`
	Effective         map[string]any `json:"effective"`
	Observers         []string       `json:"observers"`
	ObserversOverride []string       `json:"observers_override"`
	ExpectFail        []string       `json:"expect_fail"`
	MustPass          bool           `json:"must_pass"`
	Knobs             map[string]any `json:"knobs"`
}

func (m RunMeta) normalized() RunMeta {
	m.Checks, m.ExpectFail = nonNilSlice(m.Checks), nonNilSlice(m.ExpectFail)
	m.Effective, m.Knobs = nonNilMap(m.Effective), nonNilMap(m.Knobs)
	m.Variant = cmp.Or(m.Variant, "normal")
	return m
}

// HarnessMeta is the harness's own build: its commit and controls, the driver's SHA-256 and Go.
type HarnessMeta struct {
	Commit        string             `json:"commit"`
	Controls      []PatchRef         `json:"controls"`
	LoadgenSHA256 string             `json:"loadgen_sha256"`
	GoVersion     string             `json:"go_version"`
	Rules         *HarnessRules      `json:"rules,omitempty"`
	Prometheus    *HarnessPrometheus `json:"prometheus,omitempty"`
}

// HarnessRules is the alert rules file the evaluator ran, as written and as rendered.
type HarnessRules struct {
	Source         string `json:"source"`
	Rendered       string `json:"rendered"`
	RenderedSHA256 string `json:"rendered_sha256"`
}

// HarnessPrometheus is the Prometheus release the evaluator ran.
type HarnessPrometheus struct {
	Version       string `json:"version"`
	ArchiveSHA256 string `json:"archive_sha256"`
}

// ExternalTestSpec is the external_test descriptor as the record keeps it: each env value as
// written, never expanded.
type ExternalTestSpec struct {
	SourceCommit      string            `json:"source_commit"`
	Argv              []string          `json:"argv"`
	Env               map[string]string `json:"env"`
	MaxDurationS      float64           `json:"max_duration_s"`
	ExpectedArtifacts []string          `json:"expected_artifacts"`
	Mode              string            `json:"mode"`
}

func (s ExternalTestSpec) clone() ExternalTestSpec {
	s.Argv = slices.Clone(s.Argv)
	s.Env = nonNilMap(maps.Clone(s.Env))
	s.ExpectedArtifacts = slices.Clone(s.ExpectedArtifacts)
	return s
}

// Validate refuses a descriptor the schema refuses, an env name that is not a name, and an
// artifact path that leaves $RUN.
func (s ExternalTestSpec) Validate() error {
	var errs []error
	if !commitPattern.MatchString(s.SourceCommit) {
		errs = append(errs, fmt.Errorf("source_commit %q is not a full commit", s.SourceCommit))
	}
	if len(s.Argv) == 0 || s.Argv[0] == "" {
		errs = append(errs, errors.New("argv names no command"))
	}
	if !(s.MaxDurationS > 0) {
		errs = append(errs, fmt.Errorf("max_duration_s %v is not above 0", s.MaxDurationS))
	}
	if !slices.Contains(externalTestModes, s.Mode) {
		errs = append(errs, fmt.Errorf("mode %q is not one of %s", s.Mode, strings.Join(externalTestModes, ", ")))
	}
	for name := range s.Env {
		if !envNamePattern.MatchString(name) {
			errs = append(errs, fmt.Errorf("env name %q is not a name", name))
		}
	}
	if len(s.ExpectedArtifacts) == 0 {
		errs = append(errs, errors.New("expected_artifacts is empty"))
	}
	for i, p := range s.ExpectedArtifacts {
		if p == "" || path.Clean(p) != p || !filepath.IsLocal(p) || strings.Contains(p, `\`) {
			errs = append(errs, fmt.Errorf("expected artifact %q is not a clean path under $RUN", p))
		} else if slices.Contains(s.ExpectedArtifacts[:i], p) {
			errs = append(errs, fmt.Errorf("expected artifact %q is named twice", p))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("external_test: %w", err)
	}
	return nil
}

// ChildExit is an executor's child's actual end: its exit code or the signal that ended it.
type ChildExit struct {
	Code      *int       `json:"code"`
	Signal    *string    `json:"signal"`
	TimedOut  bool       `json:"timed_out"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

// ArtifactRef is one stored artifact: its path under $RUN and its object artifacts/<path>.
type ArtifactRef struct {
	Path string `json:"path"`
	ObjectRef
}

// BinaryRef is one binary an executor ran, by its SHA-256.
type BinaryRef struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// ExtensionObject is an object another side's schema defines; its "schema" is that schema's
// version number.
type ExtensionObject map[string]any

// ExecutionRecord is the attempt's executor. For any executor but load, instance_id, exit,
// artifacts, missing_artifacts and binaries are always written, null or empty where nothing ran.
type ExecutionRecord struct {
	Executor         string            `json:"executor"`
	ExternalTest     *ExternalTestSpec `json:"external_test,omitempty"`
	InstanceID       *string           `json:"instance_id,omitempty"`
	Exit             *ChildExit        `json:"exit,omitempty"`
	Artifacts        []ArtifactRef     `json:"artifacts,omitempty"`
	MissingArtifacts []string          `json:"missing_artifacts,omitempty"`
	Binaries         []BinaryRef       `json:"binaries,omitempty"`
	Extension        ExtensionObject   `json:"extension,omitempty"`
}

// MarshalJSON writes the fields the schema requires of an executor other than load.
func (e ExecutionRecord) MarshalJSON() ([]byte, error) {
	type plain ExecutionRecord
	if e.Executor == ExecutorLoad {
		return json.Marshal(plain(e))
	}
	return json.Marshal(struct {
		plain
		InstanceID       *string       `json:"instance_id"`
		Exit             *ChildExit    `json:"exit"`
		Artifacts        []ArtifactRef `json:"artifacts"`
		MissingArtifacts []string      `json:"missing_artifacts"`
		Binaries         []BinaryRef   `json:"binaries"`
	}{plain(e), e.InstanceID, e.Exit, nonNilSlice(e.Artifacts), nonNilSlice(e.MissingArtifacts), nonNilSlice(e.Binaries)})
}

// OutputPart is one part of a child's stream: bytes Offset to Offset+Length.
type OutputPart struct {
	Index            int    `json:"index"`
	Offset           int64  `json:"offset"`
	Length           int64  `json:"length"`
	Object           string `json:"object"`
	ObjectGeneration string `json:"object_generation"`
	SHA256           string `json:"sha256"`
}

// StreamError is one failed read, write or flush of a stream's spool.
type StreamError struct {
	At     time.Time `json:"at"`
	Op     string    `json:"op"`
	Detail string    `json:"detail"`
}

// OutputStream is a child's stdout or stderr: its parts, the bytes read, whether it reached EOF
// and whether every byte read was stored.
type OutputStream struct {
	Stream  string        `json:"stream"`
	Parts   []OutputPart  `json:"parts"`
	Bytes   int64         `json:"bytes"`
	EOF     bool          `json:"eof"`
	Flushed bool          `json:"flushed"`
	Errors  []StreamError `json:"errors"`
}

// ProcessOutput is the whole output of one child process; WaitResult is nil until its Wait
// returns.
type ProcessOutput struct {
	Program    string         `json:"program"`
	InstanceID string         `json:"instance_id"`
	PID        *int           `json:"pid"`
	StartedAt  time.Time      `json:"started_at"`
	Streams    []OutputStream `json:"streams"`
	WaitResult *WaitResult    `json:"wait_result"`
}

// FinalizationStep is one step of the finalization and when it began.
type FinalizationStep struct {
	Step string    `json:"step"`
	At   time.Time `json:"at"`
}

// FinalizationRecord is the run's finalization under its bound.
type FinalizationRecord struct {
	WorkloadCutAt *time.Time         `json:"workload_cut_at"`
	StopStartedAt *time.Time         `json:"stop_started_at"`
	BoundS        float64            `json:"bound_s"`
	CompletedAt   *time.Time         `json:"completed_at"`
	TimedOut      bool               `json:"timed_out"`
	Order         []FinalizationStep `json:"order"`
}

// FinalizerResult is one finalizer's verdict record. Comparison, where a finalizer sets it, is the
// record's comparison object (README "Other parts of the record"): a JSON object whose schema is
// its schema's version, a whole number of 1 or more. At most one finalizer of a run sets it; a
// second, or one that is no such object, is a failure of the finalization that names it.
type FinalizerResult struct {
	Name       string          `json:"name"`
	Observer   string          `json:"observer"`
	Verdict    string          `json:"verdict"`
	Record     map[string]any  `json:"record"`
	Comparison json.RawMessage `json:"-"`
}

// LoadSections are the end record's fields of the load executor, each the JSON its maker wrote.
// Setup is there only in a run with a setup hook (RegisterSetupHook), and Margin only in a run
// whose phase climbed a raise_partition ladder (MarginRecord).
type LoadSections struct {
	Cluster        json.RawMessage `json:"cluster,omitempty"`
	Programs       json.RawMessage `json:"programs,omitempty"`
	ProgramsNotRun json.RawMessage `json:"programs_not_run,omitempty"`
	Setup          json.RawMessage `json:"setup,omitempty"`
	Routes         json.RawMessage `json:"routes,omitempty"`
	NotRun         json.RawMessage `json:"not_run,omitempty"`
	Phases         json.RawMessage `json:"phases,omitempty"`
	Steps          json.RawMessage `json:"steps,omitempty"`
	ConsumerReads  json.RawMessage `json:"consumer_reads,omitempty"`
	Processes      json.RawMessage `json:"processes,omitempty"`
	Events         json.RawMessage `json:"events,omitempty"`
	Faults         json.RawMessage `json:"faults,omitempty"`
	Drives         json.RawMessage `json:"drives,omitempty"`
	Replay         json.RawMessage `json:"replay"`
	Evaluator      json.RawMessage `json:"evaluator"`
	Audit          json.RawMessage `json:"audit"`
	Margin         json.RawMessage `json:"margin,omitempty"`
}

// StartedRecord is started.json.
type StartedRecord struct {
	Schema    int            `json:"schema"`
	RunID     string         `json:"run_id"`
	Status    string         `json:"status"`
	StartedAt time.Time      `json:"started_at"`
	Attempt   StartedAttempt `json:"attempt"`
	Job       JobRecord      `json:"job"`
	Run       RunMeta        `json:"run"`
	Harness   HarnessMeta    `json:"harness"`
}

// EndRecord is results.json or failed.json, the one end record of an attempt.
type EndRecord struct {
	Schema      int             `json:"schema"`
	RunID       string          `json:"run_id"`
	Status      string          `json:"status"`
	Failures    []FailureRecord `json:"failures"`
	Attempt     AttemptRecord   `json:"attempt"`
	Job         JobRecord       `json:"job"`
	Run         RunMeta         `json:"run"`
	Harness     HarnessMeta     `json:"harness"`
	Builds      []BuildResult   `json:"builds"`
	Execution   ExecutionRecord `json:"execution"`
	LoadOffered bool            `json:"load_offered"`
	*LoadSections
	EventParts    []ObjectRef         `json:"event_parts"`
	ProcessOutput []ProcessOutput     `json:"process_output"`
	Finalization  *FinalizationRecord `json:"finalization,omitempty"`
	Finalizers    []FinalizerResult   `json:"finalizers"`
	Comparison    ExtensionObject     `json:"comparison,omitempty"`
}

// Succeeded is whether an executor other than load succeeded: a complete attempt whose child
// exited 0 of itself within its bound, with every expected artifact stored and every finalizer
// passing. A load run's verdict is the judge's, never this.
func (e EndRecord) Succeeded() bool {
	x := e.Execution
	if e.Status != StatusComplete || x.Executor == ExecutorLoad || x.ExternalTest == nil || x.Exit == nil {
		return false
	}
	if x.Exit.TimedOut || x.Exit.Signal != nil || x.Exit.Code == nil || *x.Exit.Code != 0 {
		return false
	}
	if len(x.MissingArtifacts) > 0 || len(x.Artifacts) != len(x.ExternalTest.ExpectedArtifacts) {
		return false
	}
	for _, f := range e.Finalizers {
		if f.Verdict != VerdictPass {
			return false
		}
	}
	return true
}

// FinalizationInput is the completed evidence a finalizer judges. WorkloadCutAt is the cut the
// record holds (FinalizationRecord.WorkloadCutAt): the load workload's cut, or the external test
// command's end. Load is the record's load sections, a copy the finalizer may keep, and nil for a
// run with no load workload.
type FinalizationInput struct {
	RunID         string
	PodUID        string
	Builds        []BuildResult
	Execution     ExecutionRecord
	EventParts    []ObjectRef
	Outputs       []ProcessOutput
	Store         ObjectStore
	WorkloadCutAt time.Time
	Load          *LoadSections
}

// Finalizer is an observer's hook at the end of a run. Run gets the completed evidence and returns
// its verdict record; it runs only when every child's output is complete.
type Finalizer struct {
	Name, Observer string
	Run            func(context.Context, *FinalizationInput) (FinalizerResult, error)
}

// LoadOutcome hands the finalization its load record and shutdown evidence so a workload error
// cannot bypass artifact collection.
type LoadOutcome struct {
	Sections      LoadSections
	LoadOffered   bool
	WorkloadCutAt time.Time
	CutShort      bool
	// Stalled is whether the run's progress watch ended it (watchProgress): the attempt ends
	// failed, and its driver exits non-zero, as for any failed attempt (RunCommand).
	Stalled          bool
	Failures         []FailureRecord
	ShutdownEvidence func(context.Context, []ProcessOutput, *ExecutionRecord, *LoadSections) []FailureRecord
}

// LoadWorkload runs the phases of a load run under the recorder: it starts each program it
// measures with StartChild and writes the event parts.
type LoadWorkload interface {
	Run(ctx context.Context, rec *AttemptRecorder) (LoadOutcome, error)
}

// ExecutorInput is what the driver hands an executor once the builds are done. ExternalTest is the
// command of external_test, and of a registered executor that runs one through RunExternalTest.
type ExecutorInput struct {
	Recorder     *AttemptRecorder
	Workload     LoadWorkload
	ExternalTest ExternalTestConfig
	Bound        time.Duration
}

// ExecutorFunc runs an attempt's execution and publishes its one end record.
type ExecutorFunc func(ctx context.Context, in ExecutorInput) (EndRecord, error)

var executors = struct {
	sync.RWMutex
	m map[string]ExecutorFunc
}{m: map[string]ExecutorFunc{
	ExecutorLoad:         runLoadExecutor,
	ExecutorExternalTest: runExternalTestExecutor,
}}

// RegisterExecutor adds an executor a run file may name. It panics on an empty or taken name, as
// a registration at init does.
func RegisterExecutor(name string, fn ExecutorFunc) {
	executors.Lock()
	defer executors.Unlock()
	if name == "" || fn == nil {
		panic("envoyload: RegisterExecutor needs a name and a function")
	}
	if _, ok := executors.m[name]; ok {
		panic("envoyload: executor " + name + " is registered twice")
	}
	executors.m[name] = fn
}

// LookupExecutor returns the executor of name.
func LookupExecutor(name string) (ExecutorFunc, bool) {
	executors.RLock()
	defer executors.RUnlock()
	fn, ok := executors.m[name]
	return fn, ok
}

func runLoadExecutor(ctx context.Context, in ExecutorInput) (EndRecord, error) {
	if in.Workload == nil {
		return EndRecord{}, errors.New("executor load: no workload to run")
	}
	out, err := in.Workload.Run(ctx, in.Recorder)
	failures := slices.Clone(out.Failures)
	if err != nil {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: err.Error(), At: new(time.Now().UTC())})
	}
	rec, _, err := in.Recorder.FinalizeAndPublish(context.WithoutCancel(ctx), FinalizeConfig{
		Bound:            in.Bound,
		WorkloadCutAt:    out.WorkloadCutAt,
		CutShort:         out.CutShort,
		Failed:           out.Stalled,
		Failures:         failures,
		LoadOffered:      out.LoadOffered,
		Load:             &out.Sections,
		ShutdownEvidence: out.ShutdownEvidence,
	})
	return rec, err
}

func runExternalTestExecutor(ctx context.Context, in ExecutorInput) (EndRecord, error) {
	cfg := in.ExternalTest
	cfg.Bound = cmp.Or(cfg.Bound, in.Bound)
	return in.Recorder.RunExternalTest(ctx, cfg)
}

// AttemptRecorder writes one attempt's objects: started.json, the event parts, each child's
// output, and the one end record, once. Execution holds the executor and, for an executor but
// load, its descriptor; Finalizers run in order at the end.
type AttemptRecorder struct {
	Store      ObjectStore
	RunID      string
	PodUID     string
	StartedAt  time.Time
	DeadlineAt time.Time
	Job        JobRecord
	Run        RunMeta
	Harness    HarnessMeta
	Execution  ExecutionRecord
	PartSize   int
	Finalizers []Finalizer

	mu         sync.Mutex
	started    bool
	ending     bool
	builds     []BuildResult
	eventParts []ObjectRef
	children   []*ProcessSpool
}

func (r *AttemptRecorder) validate() error {
	var errs []error
	if r.Store == nil {
		errs = append(errs, errors.New("no store"))
	}
	if r.RunID == "" || r.PodUID == "" {
		errs = append(errs, errors.New("no run id or pod uid"))
	}
	if r.StartedAt.IsZero() || r.DeadlineAt.IsZero() {
		errs = append(errs, errors.New("no start or deadline"))
	}
	if r.Job.Namespace != "builds" || r.Job.Name == "" || r.Job.UID == "" || r.Job.PodName == "" {
		errs = append(errs, fmt.Errorf("job %+v is not a Job of namespace builds", r.Job))
	}
	if r.Run.File == "" || !sha256Pattern.MatchString(r.Run.FileSHA256) || len(r.Run.Observers) == 0 {
		errs = append(errs, errors.New("the run needs its file, its SHA-256 and its observers"))
	}
	if !commitPattern.MatchString(r.Harness.Commit) {
		errs = append(errs, fmt.Errorf("harness commit %q is not a full commit", r.Harness.Commit))
	}
	if r.Execution.Executor == "" {
		errs = append(errs, errors.New("no executor"))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("attempt recorder: %w", err)
	}
	return nil
}

// WriteStarted writes started.json, once, before any build.
func (r *AttemptRecorder) WriteStarted(ctx context.Context) (ObjectRef, error) {
	if err := r.validate(); err != nil {
		return ObjectRef{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return ObjectRef{}, errors.New("attempt recorder: started.json is written")
	}
	data, err := json.Marshal(StartedRecord{
		Schema:    ResultsSchema,
		RunID:     r.RunID,
		Status:    StatusStarted,
		StartedAt: r.StartedAt.UTC(),
		Attempt:   StartedAttempt{PodUID: r.PodUID, DeadlineAt: r.DeadlineAt.UTC()},
		Job:       r.Job,
		Run:       r.Run.normalized(),
		Harness:   r.harness(),
	})
	if err != nil {
		return ObjectRef{}, err
	}
	ref, err := r.Store.InsertOnce(ctx, startedObject, "application/json", data)
	if err != nil {
		return ObjectRef{}, fmt.Errorf("attempt recorder: %w", err)
	}
	r.started = true
	return ref, nil
}

func (r *AttemptRecorder) harness() HarnessMeta {
	h := r.Harness
	h.Controls = nonNilSlice(h.Controls)
	return h
}

// open checks that started.json is written and the end has not begun; the caller holds mu.
func (r *AttemptRecorder) open(what string) error {
	switch {
	case !r.started:
		return fmt.Errorf("attempt recorder: %s before started.json", what)
	case r.ending:
		return fmt.Errorf("attempt recorder: %s after the attempt's end began", what)
	}
	return nil
}

// WriteEventPart writes events-<index>.jsonl, the next part from events-0.jsonl, one line each
// JSON object of lines; each line carries at and kind.
func (r *AttemptRecorder) WriteEventPart(ctx context.Context, index int, lines []json.RawMessage) (ObjectRef, error) {
	var data bytes.Buffer
	for i, line := range lines {
		var head struct {
			At   *time.Time `json:"at"`
			Kind string     `json:"kind"`
		}
		if err := json.Unmarshal(line, &head); err != nil || head.At == nil || head.Kind == "" {
			return ObjectRef{}, fmt.Errorf("event part %d line %d: not an object with at and kind (%v)", index, i, err)
		}
		if err := json.Compact(&data, line); err != nil {
			return ObjectRef{}, fmt.Errorf("event part %d line %d: %w", index, i, err)
		}
		data.WriteByte('\n')
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.open("an event part"); err != nil {
		return ObjectRef{}, err
	}
	if index != len(r.eventParts) {
		return ObjectRef{}, fmt.Errorf("attempt recorder: event part %d, the next is %d", index, len(r.eventParts))
	}
	ref, err := r.Store.InsertOnce(ctx, "events-"+strconv.Itoa(index)+".jsonl", "application/x-ndjson", data.Bytes())
	if err != nil {
		return ObjectRef{}, fmt.Errorf("attempt recorder: %w", err)
	}
	r.eventParts = append(r.eventParts, ref)
	return ref, nil
}

// RecordBuilds keeps the builds for the end record.
func (r *AttemptRecorder) RecordBuilds(builds []BuildResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.builds = slices.Clone(builds)
}

// StartChild starts cmd as a child whose output the attempt spools and whose end the
// finalization awaits.
func (r *AttemptRecorder) StartChild(ctx context.Context, program, instanceID string, cmd *exec.Cmd) (*ProcessSpool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.open("a child start"); err != nil {
		return nil, err
	}
	for _, c := range r.children {
		if c.InstanceID == instanceID {
			return nil, fmt.Errorf("attempt recorder: instance id %s is taken", instanceID)
		}
	}
	s := &ProcessSpool{Store: r.Store, Program: program, InstanceID: instanceID, PartSize: r.PartSize}
	if err := s.Start(ctx, cmd); err != nil {
		return nil, err
	}
	r.children = append(r.children, s)
	return s, nil
}

// claimEnd makes this call the attempt's one end.
func (r *AttemptRecorder) claimEnd() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.open("an end record"); err != nil {
		return err
	}
	r.ending = true
	return nil
}

// WriteFailedBuild writes failed.json for builds of which one at least could not be fetched or
// built: status failed, no load offered, a failure for each build's error and each of failures.
func (r *AttemptRecorder) WriteFailedBuild(ctx context.Context, builds []BuildResult, failures []FailureRecord) (EndRecord, ObjectRef, error) {
	all := slices.Clone(failures)
	for _, b := range builds {
		if b.Error != nil {
			all = append(all, FailureRecord{Kind: "build", Detail: b.Program + ": " + *b.Error})
		}
	}
	if len(all) == len(failures) {
		return EndRecord{}, ObjectRef{}, errors.New("attempt recorder: no build failed")
	}
	if err := r.claimEnd(); err != nil {
		return EndRecord{}, ObjectRef{}, err
	}
	r.RecordBuilds(builds)
	rec := r.endRecord(StatusFailed, all, r.Execution, nil)
	ref, err := r.publish(ctx, rec)
	return rec, ref, err
}

// FinalizeConfig is one finalization. Bound is DefaultFinalizationBound where 0; WorkloadCutAt
// is the start of FinalizeAndPublish where zero. CutShort marks an attempt its deadline reserve
// cut; Failed an execution that failed before it ran its work. Failures are the executor's own
// reasons the attempt is not complete. ShutdownEvidence runs once every child's output is final,
// before the finalizers: it completes the execution and load records and returns its own failures.
// The record's comparison object is a finalizer's (FinalizerResult.Comparison).
type FinalizeConfig struct {
	Bound            time.Duration
	WorkloadCutAt    time.Time
	CutShort         bool
	Failed           bool
	Failures         []FailureRecord
	LoadOffered      bool
	Load             *LoadSections
	ShutdownEvidence func(ctx context.Context, outputs []ProcessOutput, execution *ExecutionRecord, load *LoadSections) []FailureRecord
}

// FinalizeAndPublish ends the attempt inside one bound and writes its one end record. It sends
// SIGTERM to each child still running and awaits every child's Wait, both EOFs and its spool's
// flush; after the bound it kills each child left by its exact process id. It finalizes every
// process_output, completes the shutdown evidence, and runs the finalizers in order only on
// complete evidence, the recorded workload cut and a copy of the load sections among it; the one
// finalizer that sets a comparison sets the record's. The record reads complete only when every
// output is complete, the bound held, no failure was found and every finalizer passed; otherwise it
// is cut_short (the deadline reserve cut the attempt), incomplete, or failed (written as
// failed.json).
func (r *AttemptRecorder) FinalizeAndPublish(ctx context.Context, cfg FinalizeConfig) (EndRecord, ObjectRef, error) {
	if err := r.claimEnd(); err != nil {
		return EndRecord{}, ObjectRef{}, err
	}
	cut := cmp.Or(cfg.WorkloadCutAt, time.Now()).UTC()
	r.mu.Lock()
	children := slices.Clone(r.children)
	in := FinalizationInput{RunID: r.RunID, PodUID: r.PodUID, Builds: slices.Clone(r.builds), EventParts: slices.Clone(r.eventParts), Store: r.Store,
		WorkloadCutAt: cut}
	execution := r.Execution
	r.mu.Unlock()

	bound := cmp.Or(cfg.Bound, DefaultFinalizationBound)
	steps := []FinalizationStep{{Step: "workload_cut", At: cut}}
	step := func(name string) time.Time {
		at := time.Now().UTC()
		steps = append(steps, FinalizationStep{Step: name, At: at})
		return at
	}
	failures := slices.Clone(cfg.Failures)

	stopAt := step("stop")
	deadline := stopAt.Add(bound)
	finCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for _, c := range children {
		_ = c.Signal(syscall.SIGTERM)
	}
	timedOut := !awaitChildren(children, deadline)
	if timedOut {
		left := running(children)
		failures = append(failures, FailureRecord{Kind: "finalization_timeout", Detail: fmt.Sprintf("%d child processes had not ended, with their output, %s after the stop; each was killed", len(left), bound), At: new(time.Now().UTC())})
		for _, c := range left {
			_ = c.Signal(syscall.SIGKILL)
		}
		if !awaitChildren(left, time.Now().Add(killGrace)) {
			for _, c := range running(left) {
				c.Abandon()
			}
			awaitChildren(left, time.Now().Add(killGrace))
		}
	}
	step("collect")

	in.Outputs = make([]ProcessOutput, len(children))
	for i, c := range children {
		in.Outputs[i] = c.Output()
		for _, p := range in.Outputs[i].Problems() {
			failures = append(failures, FailureRecord{Kind: "process_output", Detail: p})
		}
	}
	step("finalize_output")

	if cfg.ShutdownEvidence != nil {
		failures = append(failures, cfg.ShutdownEvidence(finCtx, in.Outputs, &execution, cfg.Load)...)
		step("shutdown_evidence")
	}
	in.Execution = execution
	in.Load = cfg.Load.clone()

	admitted := len(failures) == 0 && !timedOut && finCtx.Err() == nil && !cfg.Failed
	verdicts := runFinalizers(finCtx, r.Finalizers, admitted, &in)
	for _, v := range verdicts {
		if admitted && v.Verdict != VerdictPass {
			failures = append(failures, FailureRecord{Kind: "finalizer", Detail: fmt.Sprintf("%s (%s): %s", v.Name, v.Observer, v.Verdict)})
		}
	}
	comparison, comparisonFailures := finalizersComparison(verdicts)
	failures = append(failures, comparisonFailures...)
	step("finalizers")

	completedAt := time.Now().UTC()
	if (finCtx.Err() != nil || completedAt.After(deadline)) && !timedOut {
		timedOut = true
		failures = append(failures, FailureRecord{Kind: "finalization_timeout", Detail: fmt.Sprintf("the finalization passed its bound of %s", bound), At: new(completedAt)})
	}
	status := StatusComplete
	switch {
	case cfg.Failed:
		status = StatusFailed
		if len(failures) == 0 {
			failures = append(failures, FailureRecord{Kind: "execution", Detail: "the executor failed"})
		}
	case cfg.CutShort:
		status = StatusCutShort
		failures = append(failures, FailureRecord{Kind: "cut_short", Detail: fmt.Sprintf("the attempt reached its %s deadline reserve and ended its work", DeadlineReserve)})
	case len(failures) > 0:
		status = StatusIncomplete
	}
	steps = append(steps, FinalizationStep{Step: "write_results", At: completedAt})

	r.mu.Lock()
	r.Execution = execution
	r.mu.Unlock()
	rec := r.endRecord(status, failures, execution, in.Outputs)
	rec.LoadOffered = cfg.LoadOffered
	rec.LoadSections = cfg.Load
	rec.Comparison = comparison
	rec.Finalizers = nonNilSlice(verdicts)
	rec.Finalization = &FinalizationRecord{
		WorkloadCutAt: &cut,
		StopStartedAt: &stopAt,
		BoundS:        bound.Seconds(),
		CompletedAt:   &completedAt,
		TimedOut:      timedOut,
		Order:         steps,
	}
	publishCtx := finCtx
	if timedOut {
		// A timed-out finalization can report its failure, but never gets another successful
		// finalization budget. Cleanup and this one write share the attempt's existing reserve.
		failureDeadline := stopAt.Add(DeadlineReserve)
		if r.DeadlineAt.Before(failureDeadline) {
			failureDeadline = r.DeadlineAt
		}
		var cancelFailure context.CancelFunc
		publishCtx, cancelFailure = context.WithDeadline(context.WithoutCancel(ctx), failureDeadline)
		defer cancelFailure()
	}
	ref, err := r.publish(publishCtx, rec)
	if !timedOut && (finCtx.Err() != nil || time.Now().After(deadline)) {
		if err == nil {
			err = finCtx.Err()
			if err == nil {
				err = context.DeadlineExceeded
			}
		}
		// The write may have reached the store: do not retry an ambiguous publication.
		rec.Finalization.TimedOut = true
		if rec.Status == StatusComplete {
			rec.Status = StatusIncomplete
		}
		rec.Failures = append(rec.Failures, FailureRecord{Kind: "finalization_timeout", Detail: "the end publication did not finish within the finalization bound", At: new(time.Now().UTC())})
	}
	return rec, ref, err
}

// running is each child whose output or Wait has not ended.
func running(children []*ProcessSpool) []*ProcessSpool {
	var left []*ProcessSpool
	for _, c := range children {
		select {
		case <-c.Done():
		default:
			left = append(left, c)
		}
	}
	return left
}

// awaitChildren waits until every child has ended or deadline passes; it reports whether every
// child ended.
func awaitChildren(children []*ProcessSpool, deadline time.Time) bool {
	left := running(children)
	if len(left) == 0 {
		return true
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for _, c := range left {
		select {
		case <-c.Done():
		case <-timer.C:
			return len(running(left)) == 0
		}
	}
	return true
}

// runFinalizers runs each finalizer in order where the evidence is complete; otherwise each reads
// incomplete and none runs. A finalizer's error or unknown verdict reads incomplete. A finalizer
// that ran and gave a verdict keeps the comparison it set.
func runFinalizers(ctx context.Context, finalizers []Finalizer, admitted bool, in *FinalizationInput) []FinalizerResult {
	results := make([]FinalizerResult, 0, len(finalizers))
	for _, f := range finalizers {
		res := FinalizerResult{Name: f.Name, Observer: f.Observer, Verdict: VerdictIncomplete}
		switch {
		case !admitted:
			res.Record = map[string]any{"reason": "the evidence is incomplete, so the finalizer did not run"}
		case f.Run == nil:
			res.Record = map[string]any{"error": "the finalizer has no function"}
		default:
			got, err := f.Run(ctx, in)
			switch {
			case err != nil:
				res.Record = map[string]any{"error": err.Error()}
			case got.Verdict == VerdictPass || got.Verdict == VerdictFail || got.Verdict == VerdictIncomplete:
				res.Verdict, res.Record, res.Comparison = got.Verdict, nonNilMap(got.Record), got.Comparison
			default:
				res.Record = map[string]any{"error": fmt.Sprintf("verdict %q is not pass, fail or incomplete", got.Verdict)}
			}
		}
		results = append(results, res)
	}
	return results
}

// finalizersComparison is the record's comparison object: the one that a finalizer of verdicts set,
// nil where none set one. At most one finalizer sets it: a second finalizer's is a failure that
// names both, and the record keeps the first's. A comparison that is no JSON object whose schema is
// a whole number of 1 or more is a failure naming its finalizer, and the record keeps none.
func finalizersComparison(verdicts []FinalizerResult) (ExtensionObject, []FailureRecord) {
	var comparison ExtensionObject
	var setBy string
	var failures []FailureRecord
	for _, v := range verdicts {
		if v.Comparison == nil {
			continue
		}
		name := fmt.Sprintf("%s (%s)", v.Name, v.Observer)
		if setBy != "" {
			failures = append(failures, FailureRecord{Kind: "finalizer", Detail: fmt.Sprintf("finalizers %s and %s both set the comparison; at most one finalizer of a run sets it", setBy, name)})
			continue
		}
		setBy = name
		var head struct {
			Schema *int64 `json:"schema"`
		}
		var object ExtensionObject
		err := json.Unmarshal(v.Comparison, &head)
		if err == nil {
			err = json.Unmarshal(v.Comparison, &object)
		}
		if err != nil || head.Schema == nil || *head.Schema < 1 {
			detail := fmt.Sprintf("finalizer %s set a comparison that is no JSON object whose schema is a whole number of 1 or more", name)
			if err != nil {
				detail += " (" + err.Error() + ")"
			}
			failures = append(failures, FailureRecord{Kind: "finalizer", Detail: detail})
			continue
		}
		comparison = object
	}
	return comparison, failures
}

// clone is a copy of s whose sections share no bytes with s's, nil for nil.
func (s *LoadSections) clone() *LoadSections {
	if s == nil {
		return nil
	}
	c := *s
	for _, section := range []*json.RawMessage{&c.Cluster, &c.Programs, &c.ProgramsNotRun, &c.Setup, &c.Routes, &c.NotRun, &c.Phases,
		&c.Steps, &c.ConsumerReads, &c.Processes, &c.Events, &c.Faults, &c.Drives, &c.Replay, &c.Evaluator, &c.Audit} {
		*section = bytes.Clone(*section)
	}
	return &c
}

func (r *AttemptRecorder) endRecord(status string, failures []FailureRecord, execution ExecutionRecord, outputs []ProcessOutput) EndRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return EndRecord{
		Schema:        ResultsSchema,
		RunID:         r.RunID,
		Status:        status,
		Failures:      nonNilSlice(failures),
		Attempt:       AttemptRecord{PodUID: r.PodUID, StartedAt: r.StartedAt.UTC(), EndedAt: time.Now().UTC(), DeadlineAt: r.DeadlineAt.UTC()},
		Job:           r.Job,
		Run:           r.Run.normalized(),
		Harness:       r.harness(),
		Builds:        nonNilSlice(slices.Clone(r.builds)),
		Execution:     execution,
		EventParts:    nonNilSlice(slices.Clone(r.eventParts)),
		ProcessOutput: nonNilSlice(outputs),
		Finalizers:    []FinalizerResult{},
	}
}

// publish writes the end record: failed.json for status failed, else results.json.
func (r *AttemptRecorder) publish(ctx context.Context, rec EndRecord) (ObjectRef, error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return ObjectRef{}, err
	}
	name := resultsObject
	if rec.Status == StatusFailed {
		name = failedObject
	}
	ref, err := r.Store.InsertOnce(ctx, name, "application/json", data)
	if err != nil {
		return ObjectRef{}, fmt.Errorf("attempt recorder: %w", err)
	}
	return ref, nil
}

// ExternalTestConfig is one run of RunExternalTest. The command runs in Dir with BaseEnv
// (os.Environ() where nil) and the descriptor's env, $RUN as RunDir and $LEGION_TEST_PG_DSN as
// PostgresDSN. InstanceID is external-test where empty. Binaries are the paths of the programs
// the record cites by SHA-256. Extension is the registering side's object.
type ExternalTestConfig struct {
	Spec        ExternalTestSpec
	InstanceID  string
	Dir         string
	RunDir      string
	PostgresDSN string
	BaseEnv     []string
	Binaries    []string
	Bound       time.Duration
	Extension   ExtensionObject
}

// ExpandExternalTestEnv is the child's environment of env: $RUN (or ${RUN}) and
// $LEGION_TEST_PG_DSN expanded, every other text as written, sorted by name.
func ExpandExternalTestEnv(env map[string]string, runDir, dsn string) []string {
	out := make([]string, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		value := externalTestEnvRef.ReplaceAllStringFunc(env[name], func(ref string) string {
			if strings.Trim(ref, "${}") == "RUN" {
				return runDir
			}
			return dsn
		})
		out = append(out, name+"="+value)
	}
	return out
}

// RunExternalTest runs the descriptor's command as a child of the attempt and publishes the end
// record. The record keeps the child's actual exit, never rewritten; each expected artifact
// stored as artifacts/<path>, or named in missing_artifacts; each binary's SHA-256. A command that
// cannot start writes failed.json with no instance and no exit. A missing artifact or a command
// past its max_duration leaves the attempt incomplete; the deadline reserve makes it cut_short.
func (r *AttemptRecorder) RunExternalTest(ctx context.Context, cfg ExternalTestConfig) (EndRecord, error) {
	spec := cfg.Spec
	if err := spec.Validate(); err != nil {
		return EndRecord{}, err
	}
	if cfg.RunDir == "" {
		return EndRecord{}, errors.New("external_test: no $RUN directory")
	}
	spec = spec.clone()
	r.mu.Lock()
	r.Execution.Executor = cmp.Or(r.Execution.Executor, ExecutorExternalTest)
	r.Execution.ExternalTest = &spec
	if cfg.Extension != nil {
		r.Execution.Extension = cfg.Extension
	}
	r.mu.Unlock()

	binaries, failures := binaryRefs(cfg.Binaries)
	base := cfg.BaseEnv
	if base == nil {
		base = os.Environ()
	}
	base = append(slices.Clone(base), "LEGION_TEST_PG_DSN="+cfg.PostgresDSN)
	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = cfg.Dir
	cmd.Env = append(base, ExpandExternalTestEnv(spec.Env, cfg.RunDir, cfg.PostgresDSN)...)
	instance := cmp.Or(cfg.InstanceID, "external-test")
	finalCtx := context.WithoutCancel(ctx)

	spool, err := r.StartChild(ctx, ExecutorExternalTest, instance, cmd)
	if err != nil {
		failures = append(failures, FailureRecord{Kind: "setup", Detail: err.Error(), At: new(time.Now().UTC())})
		rec, _, perr := r.FinalizeAndPublish(finalCtx, FinalizeConfig{
			Bound:    cfg.Bound,
			Failed:   true,
			Failures: failures,
			ShutdownEvidence: func(_ context.Context, _ []ProcessOutput, x *ExecutionRecord, _ *LoadSections) []FailureRecord {
				x.Binaries = binaries
				return nil
			},
		})
		return rec, perr
	}

	// The command's bound is its max_duration, cut at the attempt's deadline reserve.
	childDeadline := spool.Output().StartedAt.Add(time.Duration(spec.MaxDurationS * float64(time.Second)))
	reserveAt := r.DeadlineAt.Add(-DeadlineReserve)
	atReserve := reserveAt.Before(childDeadline)
	if atReserve {
		childDeadline = reserveAt
	}
	timer := time.NewTimer(time.Until(childDeadline))
	timedOut, cutShort := false, false
	select {
	case <-spool.Done():
	case <-timer.C:
		timedOut, cutShort = true, atReserve
	case <-ctx.Done():
		failures = append(failures, FailureRecord{Kind: "execution", Detail: "the driver ended the command: " + ctx.Err().Error(), At: new(time.Now().UTC())})
	}
	timer.Stop()
	cut := time.Now().UTC()
	if timedOut && !cutShort {
		failures = append(failures, FailureRecord{Kind: "external_test_timeout", Detail: fmt.Sprintf("the command ran past its max_duration of %gs", spec.MaxDurationS), At: new(cut)})
	}

	evidence := func(ectx context.Context, outputs []ProcessOutput, x *ExecutionRecord, _ *LoadSections) []FailureRecord {
		x.InstanceID = new(instance)
		x.Binaries = binaries
		exit := ChildExit{TimedOut: timedOut}
		for _, o := range outputs {
			if o.InstanceID != instance {
				continue
			}
			exit.StartedAt = o.StartedAt
			if w := o.WaitResult; w != nil {
				exit.Code, exit.Signal, exit.EndedAt = w.ExitCode, w.Signal, new(w.At)
			}
		}
		x.Exit = &exit
		artifacts, missing, found := r.storeArtifacts(ectx, cfg.RunDir, spec.ExpectedArtifacts)
		x.Artifacts, x.MissingArtifacts = artifacts, missing
		for _, p := range missing {
			found = append(found, FailureRecord{Kind: "missing_artifact", Detail: p})
		}
		return found
	}
	rec, _, err := r.FinalizeAndPublish(finalCtx, FinalizeConfig{
		Bound:            cfg.Bound,
		WorkloadCutAt:    cut,
		CutShort:         cutShort,
		Failures:         failures,
		ShutdownEvidence: evidence,
	})
	return rec, err
}

// storeArtifacts stores each expected artifact under artifacts/<path>. An artifact that is absent,
// unreadable or not stored is missing; a read or store error is also a failure.
func (r *AttemptRecorder) storeArtifacts(ctx context.Context, runDir string, paths []string) ([]ArtifactRef, []string, []FailureRecord) {
	artifacts, missing := []ArtifactRef{}, []string{}
	var failures []FailureRecord
	for _, p := range paths {
		data, err := os.ReadFile(filepath.Join(runDir, filepath.FromSlash(p)))
		if err == nil {
			var ref ObjectRef
			if ref, err = r.Store.InsertOnce(ctx, "artifacts/"+p, octetStream, data); err == nil {
				artifacts = append(artifacts, ArtifactRef{Path: p, ObjectRef: ref})
				continue
			}
		}
		missing = append(missing, p)
		if !errors.Is(err, fs.ErrNotExist) {
			failures = append(failures, FailureRecord{Kind: "artifact", Detail: p + ": " + err.Error()})
		}
	}
	return artifacts, missing, failures
}

// binaryRefs cites each binary by its base name and SHA-256; one that cannot be read is a failure.
func binaryRefs(paths []string) ([]BinaryRef, []FailureRecord) {
	refs := make([]BinaryRef, 0, len(paths))
	var failures []FailureRecord
	for _, p := range paths {
		sum, err := fileSHA256(p)
		if err != nil {
			failures = append(failures, FailureRecord{Kind: "binary", Detail: err.Error()})
			continue
		}
		refs = append(refs, BinaryRef{Name: filepath.Base(p), SHA256: sum})
	}
	return refs, failures
}

// AttemptState is one attempt of a run as its folder holds it. Row is its row of README "Attempt
// states": A1 started, A2 started with event parts, A3 failed, A4 complete or incomplete, A5
// killed (no end object once the Job ended), A7 cut_short; empty for a pod that wrote nothing.
// State is none, started, killed, or the end record's status.
type AttemptState struct {
	PodUID     string
	Row        string
	State      string
	StartedAt  time.Time
	Started    *StartedRecord
	EventParts []string
	End        *EndRecord
	EndObject  string
}

// RunState is every attempt of a run: the newest, which the judge reads, and each earlier one.
// Retried is row A6, a retry under a new pod UID.
type RunState struct {
	Newest  AttemptState
	Earlier []AttemptState
	Retried bool
}

// ReadAttemptState reads each attempt under runPrefix (RunPrefix's folder, relative to store)
// and classifies it. jobEnded is whether the Job's conditions read Complete or Failed, which
// makes an attempt with no end object killed. Attempts are ordered by their started_at, or by
// their first object where started.json is absent.
func ReadAttemptState(ctx context.Context, store ObjectReader, runPrefix string, jobEnded bool) (RunState, error) {
	if !strings.HasSuffix(runPrefix, "/") {
		return RunState{}, fmt.Errorf("run prefix %q does not end in /", runPrefix)
	}
	infos, err := store.ListObjects(ctx, runPrefix)
	if err != nil {
		return RunState{}, err
	}
	type pod struct {
		objects map[string]ObjectInfo
		first   time.Time
	}
	pods := map[string]*pod{}
	for _, info := range infos {
		uid, name, ok := strings.Cut(strings.TrimPrefix(info.Object, runPrefix), "/")
		if uid == clusterFolder {
			// A native run's NATS pods and launcher write here (ClusterPrefix), never an attempt.
			continue
		}
		if !ok || uid == "" || name == "" {
			return RunState{}, fmt.Errorf("object %s is not in an attempt's folder", info.Object)
		}
		p := pods[uid]
		if p == nil {
			p = &pod{objects: map[string]ObjectInfo{}, first: info.Created}
			pods[uid] = p
		}
		p.objects[name] = info
		if info.Created.Before(p.first) {
			p.first = info.Created
		}
	}
	if len(pods) == 0 {
		return RunState{}, fmt.Errorf("%w under %s", errNoAttempt, runPrefix)
	}
	attempts := make([]AttemptState, 0, len(pods))
	for uid, p := range pods {
		st, err := readAttempt(ctx, store, runPrefix+uid+"/", uid, p.objects, jobEnded)
		if err != nil {
			return RunState{}, err
		}
		if st.StartedAt.IsZero() {
			st.StartedAt = p.first
		}
		attempts = append(attempts, st)
	}
	slices.SortFunc(attempts, func(a, b AttemptState) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), strings.Compare(a.PodUID, b.PodUID))
	})
	last := len(attempts) - 1
	return RunState{Newest: attempts[last], Earlier: attempts[:last], Retried: last > 0}, nil
}

func readAttempt(ctx context.Context, store ObjectReader, folder, uid string, objects map[string]ObjectInfo, jobEnded bool) (AttemptState, error) {
	st := AttemptState{PodUID: uid, State: "none"}
	if info, ok := objects[startedObject]; ok {
		var started StartedRecord
		if err := readJSON(ctx, store, folder+startedObject, info.Generation, &started); err != nil {
			return st, err
		}
		if started.Schema != ResultsSchema || started.Status != StatusStarted || started.Attempt.PodUID != uid {
			return st, fmt.Errorf("%s%s is not the started.json of pod %s", folder, startedObject, uid)
		}
		st.Started, st.StartedAt, st.State, st.Row = &started, started.StartedAt, StatusStarted, "A1"
	}
	for name := range objects {
		if eventPartPattern.MatchString(name) {
			st.EventParts = append(st.EventParts, name)
		}
	}
	slices.SortFunc(st.EventParts, func(a, b string) int { return cmp.Compare(eventPartIndex(a), eventPartIndex(b)) })
	if st.Started != nil && len(st.EventParts) > 0 {
		st.Row = "A2"
	}
	_, hasResults := objects[resultsObject]
	_, hasFailed := objects[failedObject]
	switch {
	case hasResults && hasFailed:
		return st, fmt.Errorf("%s holds both results.json and failed.json", folder)
	case hasResults || hasFailed:
		name := resultsObject
		if hasFailed {
			name = failedObject
		}
		var end EndRecord
		if err := readJSON(ctx, store, folder+name, objects[name].Generation, &end); err != nil {
			return st, err
		}
		if end.Schema != ResultsSchema || end.Attempt.PodUID != uid || hasFailed != (end.Status == StatusFailed) {
			return st, fmt.Errorf("%s%s (status %q, pod %s) is not an end record of pod %s", folder, name, end.Status, end.Attempt.PodUID, uid)
		}
		rows := map[string]string{StatusComplete: "A4", StatusIncomplete: "A4", StatusCutShort: "A7", StatusFailed: "A3"}
		row, ok := rows[end.Status]
		if !ok {
			return st, fmt.Errorf("%s%s: status %q is not an end status", folder, name, end.Status)
		}
		st.End, st.EndObject, st.State, st.Row = &end, name, end.Status, row
	case jobEnded:
		st.State, st.Row = "killed", "A5"
	}
	return st, nil
}

func eventPartIndex(name string) int {
	n, _ := strconv.Atoi(eventPartPattern.FindStringSubmatch(name)[1])
	return n
}

func readJSON(ctx context.Context, store ObjectReader, object, generation string, v any) error {
	data, err := store.ReadObject(ctx, object, generation)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", object, err)
	}
	return nil
}

// apiProofObject is an attempt's API proof, which an executor stores among the attempt's artifacts
// (side B's api_accounting, COUNTERS.md).
const apiProofObject = "artifacts/api-proof.tgz"

// ResultsFolder reads one results folder of a bucket, results/<folder>/envoy-harness/, and nothing
// else: it lists the folder's runs and reads a run's newest attempt's results.json and API proof.
// It has no write and no delete, and it refuses every name outside the folder.
type ResultsFolder struct {
	folder string
	reader folderReader
}

// NewResultsFolder is the reader of the results folder folder of the bucket that root reads, whose
// names are relative to the bucket's root. A folder that is not one plain folder name is refused.
func NewResultsFolder(root ObjectReader, folder string) (*ResultsFolder, error) {
	if root == nil || !folderPattern.MatchString(folder) {
		return nil, fmt.Errorf("results folder: %q is not one plain folder name of a bucket", folder)
	}
	return &ResultsFolder{folder: folder, reader: folderReader{root: root, prefix: resultsFolderPrefix(folder)}}, nil
}

// Prefix is the folder's prefix in its bucket, results/<folder>/envoy-harness/.
func (f *ResultsFolder) Prefix() string { return f.reader.prefix }

// Runs is the id of each run that has an object in the folder, sorted.
func (f *ResultsFolder) Runs(ctx context.Context) ([]string, error) {
	infos, err := f.reader.ListObjects(ctx, f.reader.prefix)
	if err != nil {
		return nil, err
	}
	runs := []string{}
	for _, info := range infos {
		run, _, ok := strings.Cut(strings.TrimPrefix(info.Object, f.reader.prefix), "/")
		if ok && run != "" {
			runs = append(runs, run)
		}
	}
	slices.Sort(runs)
	return slices.Compact(runs), nil
}

// FolderObject is one object a ResultsFolder read: its name in the bucket, the generation read,
// its size, its SHA-256 and its bytes.
type FolderObject struct {
	Object     string
	Generation string
	Bytes      uint64
	SHA256     string
	Data       []byte
}

// FolderResults is a run's newest attempt as a ResultsFolder read it: the run, the attempt's pod,
// its state (ReadAttemptState), its results.json, and its API proof, nil where the attempt stored
// none.
type FolderResults struct {
	Run      string
	PodUID   string
	State    string
	Results  FolderObject
	APIProof *FolderObject
}

// ErrNoResults is NewestResults' error for a run whose newest attempt holds no results.json, an
// attempt still running, failed or killed, and for a run with no attempt. Every other error it
// answers is a read that failed or a name it refuses.
var ErrNoResults = errors.New("results folder: the newest attempt holds no results.json")

// errNoAttempt is ReadAttemptState's error for a run prefix that holds no attempt.
var errNoAttempt = errors.New("no attempt")

// NewestResults reads run's newest attempt, the one ReadAttemptState finds, and its results.json
// and artifacts/api-proof.tgz, each at the generation the folder lists. Its generations and its
// results.json are those of ReadAttemptState's own listing and read; only the API proof is read
// again. A run id that is not one run id is an error; a run with no attempt and a newest attempt
// with no results.json are errors that wrap ErrNoResults.
func (f *ResultsFolder) NewestResults(ctx context.Context, run string) (FolderResults, error) {
	if !runIDPattern.MatchString(run) {
		return FolderResults{}, fmt.Errorf("results folder: %q is no run id", run)
	}
	kept := &keptAttemptReader{folderReader: f.reader, results: map[string][]byte{}}
	state, err := ReadAttemptState(ctx, kept, RunPrefix(f.folder, run), false)
	switch {
	case errors.Is(err, errNoAttempt):
		return FolderResults{}, fmt.Errorf("%w: %w", ErrNoResults, err)
	case err != nil:
		return FolderResults{}, err
	}
	newest := state.Newest
	if newest.EndObject != resultsObject {
		return FolderResults{}, fmt.Errorf("%w: the newest attempt of run %s, pod %s, is %s", ErrNoResults, run, newest.PodUID, newest.State)
	}
	attempt := AttemptPrefix(f.folder, run, newest.PodUID)
	listed := map[string]ObjectInfo{}
	for _, info := range kept.listed {
		if name, ok := strings.CutPrefix(info.Object, attempt); ok {
			listed[name] = info
		}
	}
	object := func(info ObjectInfo, data []byte) FolderObject {
		return FolderObject{Object: info.Object, Generation: info.Generation, Bytes: uint64(len(data)), SHA256: sha256Hex(data), Data: data}
	}
	info, listedResults := listed[resultsObject]
	data, readResults := kept.results[attempt+resultsObject]
	if !listedResults || !readResults {
		return FolderResults{}, fmt.Errorf("results folder: %s%s is not listed", attempt, resultsObject)
	}
	results := FolderResults{Run: run, PodUID: newest.PodUID, State: newest.State, Results: object(info, data)}
	if info, ok := listed[apiProofObject]; ok {
		data, err := f.reader.ReadObject(ctx, info.Object, info.Generation)
		if err != nil {
			return FolderResults{}, err
		}
		results.APIProof = new(object(info, data))
	}
	return results, nil
}

// keptAttemptReader is the folder reader NewestResults hands ReadAttemptState: it keeps the one
// listing ReadAttemptState takes and the bytes of each results.json it reads, so the newest
// attempt's generations and results.json are those of the read that found it. Every list and read
// passes the folder reader's refusals.
type keptAttemptReader struct {
	folderReader
	listed  []ObjectInfo
	results map[string][]byte
}

func (r *keptAttemptReader) ListObjects(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	infos, err := r.folderReader.ListObjects(ctx, prefix)
	r.listed = infos
	return infos, err
}

func (r *keptAttemptReader) ReadObject(ctx context.Context, object, generation string) ([]byte, error) {
	data, err := r.folderReader.ReadObject(ctx, object, generation)
	if err == nil && path.Base(object) == resultsObject {
		r.results[object] = data
	}
	return data, err
}

// folderReader is the ObjectReader of root's objects under prefix alone: it refuses a read or a
// list of any other name, and lists nothing outside prefix.
type folderReader struct {
	root   ObjectReader
	prefix string
}

// inside refuses name unless it lies under r's prefix, with no "." or ".." segment.
func (r folderReader) inside(name string) error {
	rest, ok := strings.CutPrefix(name, r.prefix)
	if ok {
		for segment := range strings.SplitSeq(rest, "/") {
			if segment == "." || segment == ".." {
				ok = false
				break
			}
		}
	}
	if !ok {
		return fmt.Errorf("results folder: %q lies outside %s, the one folder it reads", name, r.prefix)
	}
	return nil
}

func (r folderReader) ReadObject(ctx context.Context, object, generation string) ([]byte, error) {
	if err := r.inside(object); err != nil {
		return nil, err
	}
	return r.root.ReadObject(ctx, object, generation)
}

func (r folderReader) ListObjects(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	if err := r.inside(prefix); err != nil {
		return nil, err
	}
	infos, err := r.root.ListObjects(ctx, prefix)
	return slices.DeleteFunc(infos, func(info ObjectInfo) bool { return r.inside(info.Object) != nil }), err
}

// bucketReader is an attempt's store that reads its whole bucket too: bucketRoot reads names
// relative to the bucket's root (DriverView.ResultsFolder).
type bucketReader interface {
	bucketRoot() ObjectReader
}

func (s GCSAttemptStore) bucketRoot() ObjectReader {
	return GCSAttemptStore{Client: s.Client, Bucket: s.Bucket}
}
