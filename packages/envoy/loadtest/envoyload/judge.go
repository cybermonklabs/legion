package envoyload

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/listenerwire"
)

// ClauseStatus is one clause's verdict. not_available is a comparison a build before the delivery
// change cannot make; it is no pass.
type ClauseStatus string

const (
	ClausePass         ClauseStatus = "pass"
	ClauseFail         ClauseStatus = "fail"
	ClauseIncomplete   ClauseStatus = "incomplete"
	ClauseNotAvailable ClauseStatus = "not_available"
)

func (s ClauseStatus) valid() bool {
	switch s {
	case ClausePass, ClauseFail, ClauseIncomplete, ClauseNotAvailable:
		return true
	}
	return false
}

// ClauseVerdict is one clause's verdict: why, and the clauses an aggregate is blocked by.
type ClauseVerdict struct {
	ID        string       `json:"id"`
	Status    ClauseStatus `json:"status"`
	Detail    string       `json:"detail"`
	BlockedBy []string     `json:"blocked_by,omitempty"`
	issues    []string
}

// The statuses of a JudgeReport. not_available is a pre_counter_baseline record whose clauses hold
// as such a build's must; it is no pass of the check. killed is an attempt with no end object
// once its Job ended (row A5).
const (
	ReportPass         = "pass"
	ReportFail         = "fail"
	ReportIncomplete   = "incomplete"
	ReportNotAvailable = "not_available"
	ReportKilled       = "killed"
)

// JudgeReport is the judge's reading of one check from one record: a verdict for every required
// clause, the expanded expected failures, and whether the check passed.
type JudgeReport struct {
	Check      string          `json:"check"`
	Variant    string          `json:"variant"`
	RunID      string          `json:"run_id"`
	CopyKind   string          `json:"copy_kind,omitempty"`
	Passed     bool            `json:"passed"`
	Status     string          `json:"status"`
	ExpectFail []string        `json:"expect_fail"`
	MustPass   bool            `json:"must_pass"`
	Clauses    []ClauseVerdict `json:"clauses"`
	JobEnded   bool            `json:"job_ended"`
	Attempts   []string        `json:"attempts"`
	Error      string          `json:"error,omitempty"`
}

// JudgeInput is what a check's judge reads: the check, the run's variant and the clauses it
// requires, the end record (a registered copy's where -copy is given), the run that the record's
// committed run file states, which is all that a clause expects the record to hold, the saved Job
// record where one was given, a reader of the attempt's folder where the record was read from
// storage, the merge commit of a check that needs one, and the record that a made copy was
// changed from.
type JudgeInput struct {
	Check       string
	Variant     string
	Required    []string
	Record      *EndRecord
	Run         *EffectiveRun
	RunFiles    fs.FS
	Job         *ManagerJobRecord
	Attempt     ObjectReader
	Profiles    *ProfilesFile
	MergeCommit string
	CopyOf      *EndRecord
	cache       *judgeCache
	positions   *readPositions
	transcripts []readTranscripts
}

func (in *JudgeInput) profiles() (*ProfilesFile, error) {
	if in.Profiles != nil {
		return in.Profiles, nil
	}
	return committedProfiles()
}

func (in *JudgeInput) citedObject(ctx context.Context, ref *ObjectRef) ([]byte, error) {
	if ref == nil {
		return nil, errors.New("the record cites no stored object")
	}
	if in.Attempt == nil {
		return nil, errors.New("no attempt reader for the stored object")
	}
	data, err := in.Attempt.ReadObject(ctx, ref.Object, ref.ObjectGeneration)
	if err != nil {
		return nil, err
	}
	if uint64(len(data)) != ref.Bytes || sha256Hex(data) != ref.SHA256 {
		return nil, errors.New("the stored object differs from its cited size or SHA-256")
	}
	return data, nil
}

func (in *JudgeInput) memStatsIssues(ctx context.Context, sv StepServerReads) []string {
	var issues issueList
	var stored MemStats
	raw, err := in.citedObject(ctx, sv.HeapDebug1.Object)
	if err == nil {
		stored, err = ParseHeapDebug1MemStats(raw)
	}
	switch {
	case err != nil:
		issues.addf("its stored debug=1 profile: %v", err)
	case sv.MemStats == nil:
		issues.addf("the record holds no memstats, and its stored debug=1 profile does")
	case !reflect.DeepEqual(*sv.MemStats, stored):
		issues.addf("the record's memstats are not those of its stored debug=1 profile")
	}
	if err == nil {
		if err := stored.VerifySysSum(); err != nil {
			issues.addf("its stored debug=1 profile: %v", err)
		}
	}
	return issues
}

// CheckJudgeFunc gives verdicts for clauses of one check. A verdict for a clause the run's variant
// does not require is left out of the report.
type CheckJudgeFunc func(ctx context.Context, input *JudgeInput) ([]ClauseVerdict, error)

// CopyTransformFunc makes a registered copy of a record: it gets a deep copy of the original and
// returns the copy the judge reads, with the copy's own expect_fail or must_pass.
type CopyTransformFunc func(rec *EndRecord) (*EndRecord, error)

// ControlExitFunc reports whether rec's nonzero child exit is the failure that the control run
// expects, with expected the run's expanded expected failures. The judge asks it only where nothing
// else fails the check; where it holds, the exit stays as recorded and is no problem of the check.
type ControlExitFunc func(rec *EndRecord, expected []string) bool

// JudgeOptions are one judgement's inputs beside the record. RunID is the run -run names, checked
// against the record and the Job record. JobRecord is the saved final manager Job record. State
// is every attempt read from storage; Attempt reads the newest attempt's folder. MergeCommit is
// the pull request's merge commit as GitHub gives it, which a record cannot vouch for itself.
// CopyOf is the record that a made copy of h-v-api-audit was changed from. RunFiles holds the
// committed run files, runs/<name>.yaml and runs/controls/<name>.yaml; nil is this build's own.
type JudgeOptions struct {
	RunID       string
	CopyKind    string
	JobRecord   *ManagerJobRecord
	State       *RunState
	Attempt     ObjectReader
	Profiles    *ProfilesFile
	MergeCommit string
	CopyOf      *EndRecord
	RunFiles    fs.FS
	copied      bool
	cache       *judgeCache
}

type checkContributor struct {
	owner string
	fn    CheckJudgeFunc
}

type judgeRegistry struct {
	mu           sync.RWMutex
	checks       map[string][]checkContributor
	copies       map[string]CopyTransformFunc
	controlExits map[string]ControlExitFunc
	faults       map[string]map[string]controlFault
}

func newJudgeRegistry() *judgeRegistry {
	return &judgeRegistry{checks: map[string][]checkContributor{}, copies: map[string]CopyTransformFunc{}, controlExits: map[string]ControlExitFunc{}, faults: controlFaults}
}

var defaultJudges = func() *judgeRegistry {
	r := newJudgeRegistry()
	registerSideAJudges(r)
	return r
}()

// RegisterCheckClausesJudge adds the judge of side owner's clauses of check, beside the other
// side's: each judges only its own clauses, and neither replaces the other. It panics on a check
// the manifest lacks, a side that holds no clause of it, a nil judge or a side already registered.
func RegisterCheckClausesJudge(check, owner string, fn CheckJudgeFunc) {
	if owner == "" {
		panic(fmt.Sprintf("RegisterCheckClausesJudge(%q): owner is empty", check))
	}
	defaultJudges.addCheck(check, owner, fn)
}

// RegisterCopyKind adds a copy kind -copy may name. It panics on an empty or taken kind or a nil
// transform.
func RegisterCopyKind(kind string, fn CopyTransformFunc) {
	defaultJudges.addCopy(kind, fn)
}

// RegisterControlExit adds executor's judge of a control run's nonzero child exit. An executor with
// none fails every execution that did not succeed. It panics on an empty or taken executor or a nil
// judge.
func RegisterControlExit(executor string, fn ControlExitFunc) {
	defaultJudges.addControlExit(executor, fn)
}

func (r *judgeRegistry) addCheck(check, owner string, fn CheckJudgeFunc) {
	m, ok := CheckClauseManifest(check)
	if !ok {
		panic(fmt.Sprintf("judge of %q: no such check in the clause manifest", check))
	}
	if fn == nil {
		panic(fmt.Sprintf("judge of %s: nil judge", check))
	}
	if owner != "" && !slices.ContainsFunc(m.Clauses, func(c ManifestClause) bool { return c.Side == owner }) {
		panic(fmt.Sprintf("judge of %s: side %q holds no clause of it", check, owner))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.checks[check] {
		if c.owner == "" || owner == "" || c.owner == owner {
			panic(fmt.Sprintf("judge of %s: side %q's clauses already have a judge", check, cmp.Or(owner, "every")))
		}
	}
	r.checks[check] = append(r.checks[check], checkContributor{owner: owner, fn: fn})
}

func (r *judgeRegistry) addCopy(kind string, fn CopyTransformFunc) {
	if kind == "" || fn == nil {
		panic(fmt.Sprintf("copy kind %q: empty kind or nil transform", kind))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.copies[kind]; taken {
		panic(fmt.Sprintf("copy kind %q is already registered", kind))
	}
	r.copies[kind] = fn
}

func (r *judgeRegistry) copyKind(kind string) (CopyTransformFunc, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	fn, ok := r.copies[kind]
	return fn, ok
}

func (r *judgeRegistry) addControlExit(executor string, fn ControlExitFunc) {
	if executor == "" || fn == nil {
		panic(fmt.Sprintf("control exit of executor %q: empty executor or nil judge", executor))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.controlExits[executor]; taken {
		panic(fmt.Sprintf("control exit of executor %q is already registered", executor))
	}
	r.controlExits[executor] = fn
}

func (r *judgeRegistry) controlExit(executor string) ControlExitFunc {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.controlExits[executor]
}

func (r *judgeRegistry) contributors(check string) []checkContributor {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.checks[check])
}

// ManagerJobCondition is one condition of a Job's status.
type ManagerJobCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

// ManagerJobRecord is the part of a saved manager Job record (kubectl get job -o json) the judge
// reads. RunID is the run the Job's driver container names (RUN_ID, or the spike's RUN).
type ManagerJobRecord struct {
	Name           string
	UID            string
	Namespace      string
	RunID          string
	Complete       bool
	Failed         bool
	Active         int
	FailedCount    int
	SucceededCount int
	StartTime      *time.Time
	CompletionTime *time.Time
	Env            map[string]string
}

// Ended is whether the Job's conditions read Complete or Failed and no pod of it is active: only
// then can an attempt with no end object be read as killed.
func (j ManagerJobRecord) Ended() bool {
	return (j.Complete || j.Failed) && j.Active == 0
}

// The two conditions that end a Job.
const (
	jobComplete = "Complete"
	jobFailed   = "Failed"
)

type jobFields struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name         string `json:"name"`
		Namespace    string `json:"namespace"`
		UID          string `json:"uid"`
		GenerateName string `json:"generateName"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Spec struct {
				Containers []jobContainer `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		Active         int                   `json:"active"`
		Failed         int                   `json:"failed"`
		Succeeded      int                   `json:"succeeded"`
		Conditions     []ManagerJobCondition `json:"conditions"`
		StartTime      *time.Time            `json:"startTime"`
		CompletionTime *time.Time            `json:"completionTime"`
	} `json:"status"`
}

type jobContainer struct {
	Name string   `json:"name"`
	Env  []jobEnv `json:"env"`
}

type jobEnv struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var jobEnvRead = []string{"RUN_ID", "RUN", "RESULTS_FOLDER", "RUN_FILE_SHA256", "HARNESS_COMMIT", "NATS_STORE_CLASS", "POD_DEADLINE_SECONDS"}

func readJobFields(data []byte) (jobFields, error) {
	var job jobFields
	if err := json.Unmarshal(data, &job); err != nil {
		return jobFields{}, fmt.Errorf("job record: %w", err)
	}
	of := &job.Spec.Template.Spec
	of.Containers = slices.DeleteFunc(of.Containers, func(c jobContainer) bool { return c.Name != "driver" })
	for i := range of.Containers {
		of.Containers[i].Env = slices.DeleteFunc(of.Containers[i].Env, func(e jobEnv) bool { return !slices.Contains(jobEnvRead, e.Name) })
	}
	job.Status.Conditions = slices.DeleteFunc(job.Status.Conditions, func(c ManagerJobCondition) bool { return c.Type != jobComplete && c.Type != jobFailed })
	return job, nil
}

// ParseManagerJobRecord reads a Kubernetes Job record. It refuses a record that is no batch/v1
// Job, that lacks its name, UID or namespace, whose driver container names no run, whose name is
// not of its generateName and run, or whose conditions read both Complete and Failed.
func ParseManagerJobRecord(data []byte) (ManagerJobRecord, error) {
	raw, err := readJobFields(data)
	if err != nil {
		return ManagerJobRecord{}, err
	}
	if raw.APIVersion != "batch/v1" || raw.Kind != "Job" {
		return ManagerJobRecord{}, fmt.Errorf("job record: %s %s is not a batch/v1 Job", raw.APIVersion, raw.Kind)
	}
	md := raw.Metadata
	if md.Name == "" || md.UID == "" || md.Namespace == "" {
		return ManagerJobRecord{}, errors.New("job record: the Job has no name, uid or namespace")
	}
	job := ManagerJobRecord{
		Name: md.Name, UID: md.UID, Namespace: md.Namespace,
		Active: raw.Status.Active, FailedCount: raw.Status.Failed, SucceededCount: raw.Status.Succeeded,
		StartTime: raw.Status.StartTime, CompletionTime: raw.Status.CompletionTime,
	}
	var env map[string]string
	for _, c := range raw.Spec.Template.Spec.Containers {
		if env != nil {
			return ManagerJobRecord{}, fmt.Errorf("job record: Job %s has two driver containers", md.Name)
		}
		env = map[string]string{}
		for _, e := range c.Env {
			if _, twice := env[e.Name]; twice {
				return ManagerJobRecord{}, fmt.Errorf("job record: the driver of Job %s has two values of %s", md.Name, e.Name)
			}
			env[e.Name] = e.Value
		}
	}
	if env == nil {
		return ManagerJobRecord{}, fmt.Errorf("job record: Job %s has no driver container", md.Name)
	}
	runID, spikeRun := env["RUN_ID"], env["RUN"]
	if runID != "" && spikeRun != "" && runID != spikeRun {
		return ManagerJobRecord{}, fmt.Errorf("job record: Job %s names run %s and run %s", md.Name, runID, spikeRun)
	}
	job.RunID = cmp.Or(runID, spikeRun)
	if !runIDPattern.MatchString(job.RunID) {
		return ManagerJobRecord{}, fmt.Errorf("job record: Job %s names no run id (%q)", md.Name, job.RunID)
	}
	if !strings.HasPrefix(md.Name, md.GenerateName) || !strings.HasSuffix(md.GenerateName, "-"+job.RunID+"-") {
		return ManagerJobRecord{}, fmt.Errorf("job record: Job %s is not of its generateName %q and its run %s", md.Name, md.GenerateName, job.RunID)
	}
	job.Env = env
	for i, c := range raw.Status.Conditions {
		if slices.ContainsFunc(raw.Status.Conditions[:i], func(before ManagerJobCondition) bool { return before.Type == c.Type }) {
			return ManagerJobRecord{}, fmt.Errorf("job record: Job %s has two conditions %s", md.Name, c.Type)
		}
		if c.Status != "True" {
			continue
		}
		switch c.Type {
		case jobComplete:
			job.Complete = true
		case jobFailed:
			job.Failed = true
		}
	}
	if job.Complete && job.Failed {
		return ManagerJobRecord{}, fmt.Errorf("job record: Job %s reads both Complete and Failed", md.Name)
	}
	return job, nil
}

// VerifyManagerJobRecord refuses a Job record that cannot establish its run's ended attempt: one
// still active, one of a run other than expectedRunID (where given), and one whose run, name or
// namespace is not the end record's (where rec is given). Under MultiKueue the manager Job and its
// worker-cluster mirror share namespace, name and RUN_ID while each cluster assigns its own UID, so
// the end record's Job UID must be present rather than equal to the manager's UID.
func VerifyManagerJobRecord(job ManagerJobRecord, expectedRunID string, rec *EndRecord) error {
	var errs []error
	switch {
	case !job.Complete && !job.Failed:
		errs = append(errs, fmt.Errorf("the Job %s is still active (active %d, no Complete or Failed condition): an active Job establishes no ended or killed attempt", job.Name, job.Active))
	case job.Active > 0:
		errs = append(errs, fmt.Errorf("the Job %s reads ended but still has %d active pod(s): its attempt may still write its end", job.Name, job.Active))
	}
	if expectedRunID != "" && job.RunID != expectedRunID {
		errs = append(errs, fmt.Errorf("the Job %s is of run %s, not run %s", job.Name, job.RunID, expectedRunID))
	}
	if rec != nil {
		if rec.RunID != job.RunID {
			errs = append(errs, fmt.Errorf("the end record is of run %s, but Job %s is of run %s", rec.RunID, job.Name, job.RunID))
		}
		if rec.Job.Name != job.Name || rec.Job.Namespace != job.Namespace || rec.Job.UID == "" {
			errs = append(errs, fmt.Errorf("the end record names Job %s/%s (uid %s), not the Job record's %s/%s",
				rec.Job.Namespace, rec.Job.Name, rec.Job.UID, job.Namespace, job.Name))
		}
	}
	return errors.Join(errs...)
}

// JudgeRecord judges check from rec with envoy-judge's registry. It refuses a check the manifest
// lacks, a variant the check has not, an invalid drive_coverage declaration, an unregistered copy
// kind, a Job record that is active or of another run, and a record of another run or of a run
// that does not serve the check. Before it reads the record it refuses a check that needs the
// merge commit and is given none, and a merge commit that no clause of the check reads. rec is a
// record that ReadEndRecord read. What it should hold comes from the committed run file that it
// names (JudgeOptions.RunFiles), never from the record: one that names no such file is refused, and
// one whose effective run differs from it fails. A clause works each conclusion out from the
// record's raw values. The manifest's variant clauses are narrowed by drive_coverage for
// h-v-drive-events. A nil rec with an ended Job record is a killed attempt (A5), which fails. Each
// required clause with no verdict is incomplete, and an incomplete clause never passes. A check with
// no registered judge is refused with every required clause incomplete.
func JudgeRecord(ctx context.Context, check string, rec *EndRecord, opts JudgeOptions) (JudgeReport, error) {
	return defaultJudges.judge(ctx, check, rec, opts)
}

func (r *judgeRegistry) judge(ctx context.Context, check string, rec *EndRecord, opts JudgeOptions) (JudgeReport, error) {
	m, ok := CheckClauseManifest(check)
	if !ok {
		return JudgeReport{}, fmt.Errorf("no check %q in the clause manifest", check)
	}
	if err := checkMergeCommit(m, opts.MergeCommit); err != nil {
		return JudgeReport{}, err
	}
	if opts.CopyOf != nil {
		if err := checkMadeCopy(check, opts.CopyKind, opts.JobRecord != nil); err != nil {
			return JudgeReport{}, err
		}
	}
	report := JudgeReport{Check: check, RunID: opts.RunID, CopyKind: opts.CopyKind, ExpectFail: []string{}, Clauses: []ClauseVerdict{}, Attempts: attemptNames(opts.State)}
	if rec != nil {
		report.RunID = cmp.Or(report.RunID, rec.RunID)
		if opts.RunID != "" && rec.RunID != opts.RunID {
			return report, fmt.Errorf("the end record is of run %s, not run %s", rec.RunID, opts.RunID)
		}
	}
	var transform CopyTransformFunc
	if opts.CopyKind != "" {
		fn, ok := r.copyKind(opts.CopyKind)
		if !ok {
			return report, fmt.Errorf("copy kind %q: no side registered it", opts.CopyKind)
		}
		if rec == nil {
			return report, fmt.Errorf("copy kind %q: a copy needs the run's end record", opts.CopyKind)
		}
		transform = fn
	}
	if job := opts.JobRecord; job != nil {
		if err := VerifyManagerJobRecord(*job, report.RunID, rec); err != nil {
			return report, err
		}
		report.JobEnded = true
		report.RunID = cmp.Or(report.RunID, job.RunID)
	}
	run := runMetaOf(rec, opts.State).normalized()
	var committed committedRun
	if rec != nil {
		var err error
		if committed, err = statedRun(opts.runFiles(), rec.Run, rec.Harness.Commit); err != nil {
			return report, err
		}
		if opts.copied {
			committed.meta.ExpectFail, committed.meta.MustPass = run.ExpectFail, run.MustPass
		}
		run = committed.meta
	}
	report.Variant, report.MustPass = run.Variant, run.MustPass
	if (rec != nil || opts.State != nil && opts.State.Newest.Started != nil) && !slices.Contains(run.Checks, check) {
		return report, fmt.Errorf("run %s serves the checks %v, not %s", report.RunID, run.Checks, check)
	}
	required, err := m.RequiredClauses(run.Variant)
	if err != nil {
		return report, err
	}
	if check == "h-v-drive-events" {
		if stated, declared := run.Effective["drive_coverage"]; declared {
			var coverage []string
			data, err := json.Marshal(stated)
			if err == nil {
				err = json.Unmarshal(data, &coverage)
			}
			if err == nil {
				err = validateDriveCoverage(&coverage)
			}
			if err != nil {
				return report, fmt.Errorf("invalid drive_coverage: %w", err)
			}
			for _, c := range driveClauses {
				if !slices.Contains(coverage, c.drive) {
					required = slices.DeleteFunc(required, func(id string) bool { return id == c.id })
				}
			}
		}
	}
	expected, err := expectedFailures(m, run)
	if err != nil {
		return report, err
	}
	report.ExpectFail = expected

	if rec == nil {
		if opts.JobRecord == nil {
			return report, errors.New("no end object, and no ended Job record shows the attempt was killed")
		}
		detail := "attempt killed (A5): no results.json or failed.json once Job " + opts.JobRecord.Name + " ended"
		for _, id := range required {
			report.Clauses = append(report.Clauses, ClauseVerdict{ID: id, Status: ClauseFail, Detail: detail})
		}
		report.Status, report.Error = ReportKilled, detail
		return report, nil
	}

	if transform != nil {
		return r.judgeCopy(ctx, check, rec, opts, transform)
	}

	contributors := r.contributors(check)
	if len(contributors) == 0 {
		detail := "no side registered a judge of " + check
		for _, id := range required {
			report.Clauses = append(report.Clauses, ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: detail})
		}
		report.Status, report.Error = ReportIncomplete, detail
		return report, errors.New(detail)
	}
	problems, err := committed.differences(rec.Run)
	if err != nil {
		return report, err
	}
	for i := range problems {
		problems[i] = "the record's effective run is not the one that " + committed.file + " states: " + problems[i]
	}
	problems = append(problems, jobProblems(run, opts)...)
	original := JudgeReport{Passed: true}
	if opts.CopyOf != nil {
		source := opts
		source.CopyOf, source.RunID = nil, ""
		if original, err = r.judge(ctx, check, opts.CopyOf, source); err != nil {
			return report, fmt.Errorf("the record the copy was changed from: %w", err)
		}
	}
	in := &JudgeInput{Check: check, Variant: run.Variant, Required: slices.Clone(required), Record: rec, Run: committed.run, RunFiles: opts.runFiles(), Job: opts.JobRecord, Attempt: opts.Attempt,
		Profiles: opts.Profiles, MergeCommit: opts.MergeCommit, CopyOf: opts.CopyOf, cache: opts.cache}
	verdicts, judgeErrs, err := runContributors(ctx, m, contributors, in)
	if err != nil {
		return report, err
	}
	view := readJudgeView(in)
	problems = append(problems, view.jobIssues(opts)...)
	for _, id := range required {
		if clause, _ := m.Clause(id); clause.Shared {
			verdicts[id] = sharedVerdict(ctx, in, view, id)
		}
	}
	report.Clauses = reconcileVerdicts(m, run.Variant, required, contributors, verdicts, judgeErrs)
	switch {
	case run.Variant == VariantInvalidBuild:
		problems = append(problems, view.brokenBuildIssues()...)
	case rec.Execution.Executor == ExecutorLoad:
		problems = append(problems, reconcileWhole(wholeIssues(ctx, in, view), report.Clauses)...)
	}
	if exit := r.controlExit(rec.Execution.Executor); !opts.copied && exit == nil {
		holdToPlantedFault(r.faults[committed.file], committed.file, committed.run.Run.Knobs, expected, report.Clauses)
	}
	for _, owner := range slices.Sorted(maps.Keys(judgeErrs)) {
		problems = append(problems, fmt.Sprintf("judge of side %s: %v", cmp.Or(owner, "every"), judgeErrs[owner]))
	}
	evaluateReport(&report, m, rec, expected, problems, r.controlExit(rec.Execution.Executor))
	failBesideOriginal(&report, original)
	return report, nil
}

func jobProblems(run RunMeta, opts JudgeOptions) []string {
	job := opts.JobRecord
	if job == nil {
		return nil
	}
	var problems issueList
	if run.Variant != VariantInvalidBuild && !job.Complete {
		problems.addf("the run's Job %s did not complete: %d of its pods failed", job.Name, job.FailedCount)
	}
	if run.Variant == VariantInvalidBuild && !job.Failed {
		problems.addf("the Job %s did not fail, and its run file names a build that does not exist", job.Name)
	}
	if job.Failed && job.FailedCount == 0 {
		problems.addf("the Job %s failed, and none of its pods did", job.Name)
	}
	if job.Complete && job.SucceededCount != 1 {
		problems.addf("the Job %s completed, and %d of its pods succeeded", job.Name, job.SucceededCount)
	}
	if opts.State != nil {
		if pods, stored := job.FailedCount+job.SucceededCount, len(opts.State.Earlier)+1; stored < pods {
			problems.addf("the Job %s ran %d pods, and storage holds the attempts of %d: the newest stored one need not be the last pod's", job.Name, pods, stored)
		}
	}
	return problems
}

func (v *judgeView) jobIssues(opts JudgeOptions) []string {
	var issues issueList
	rec, job := v.rec, opts.JobRecord
	if opts.State != nil && opts.State.Newest.PodUID != rec.Attempt.PodUID {
		issues.addf("the record is of the attempt of pod %s, and it was read from that of pod %s", rec.Attempt.PodUID, opts.State.Newest.PodUID)
	}
	if job == nil {
		return issues
	}
	folder, _ := rec.Run.Effective["results_folder"].(string)
	stated := [][3]string{{"RESULTS_FOLDER", "results folder", folder}, {"RUN_FILE_SHA256", "run file's SHA-256", rec.Run.FileSHA256}, {"HARNESS_COMMIT", "harness commit", rec.Harness.Commit}}
	if v.cluster != nil && v.cluster.StoreVolume != nil {
		stated = append(stated, [3]string{"NATS_STORE_CLASS", "store's class", v.cluster.StoreVolume.StorageClass})
	}
	for _, s := range stated {
		if want := job.Env[s[0]]; s[2] != want {
			issues.addf("the record names the %s %q, and its Job was given %q", s[1], s[2], want)
		}
	}
	if base := job.Name + "-"; len(rec.Job.PodName) != min(len(base), podNameBase)+podNameRandom || !strings.HasPrefix(rec.Job.PodName, base[:min(len(base), podNameBase)]) {
		issues.addf("the record names the pod %s, which the Job %s does not make", rec.Job.PodName, job.Name)
	}
	if job.StartTime == nil || job.StartTime.IsZero() || rec.Attempt.StartedAt.Before(*job.StartTime) {
		issues.addf("the attempt started at %s, before its Job did, at %s", rec.Attempt.StartedAt, deref(job.StartTime))
	}
	if ended := rec.Attempt.EndedAt.Truncate(time.Second); job.Complete && (job.CompletionTime == nil || job.CompletionTime.Before(ended) || job.CompletionTime.After(ended.Add(jobEndSlack))) {
		issues.addf("the attempt ended at %s, and its Job was complete at %s, not within %s after it", rec.Attempt.EndedAt, deref(job.CompletionTime), jobEndSlack)
	}
	seconds, err := strconv.Atoi(job.Env["POD_DEADLINE_SECONDS"])
	if began := rec.Attempt.DeadlineAt.Add(-time.Duration(seconds) * time.Second); err != nil || began.After(rec.Attempt.StartedAt) {
		issues.addf("the attempt that started at %s ends by %s, and its pod may run for %q seconds", rec.Attempt.StartedAt, rec.Attempt.DeadlineAt, job.Env["POD_DEADLINE_SECONDS"])
	}
	return issues
}

func sharedVerdict(ctx context.Context, in *JudgeInput, v *judgeView, id string) ClauseVerdict {
	if strings.HasSuffix(id, "."+notServedClause) {
		verdict := notServedVerdict(ctx, in, v, id)
		verdict.Detail += v.steppedRefusals() + in.madeAgain(ctx, v) + in.reloadedReceipts(v)
		return verdict
	}
	return refusalsVerdict(v, id)
}

func checkMergeCommit(m CheckManifest, commit string) error {
	switch {
	case m.MergeCommit && !commitPattern.MatchString(commit):
		return fmt.Errorf("%s is judged against the merge commit that GitHub gives, 40 hex digits (-merge-commit), not %q", m.Check, commit)
	case !m.MergeCommit && commit != "":
		return fmt.Errorf("%s takes no -merge-commit: no clause of it reads one", m.Check)
	}
	return nil
}

func checkMadeCopy(check, kind string, hasJob bool) error {
	if check != "h-v-api-audit" || kind != "" || hasJob {
		return errors.New("-copy-of is for a made copy of h-v-api-audit's record alone, which has no Job record and is no registered copy (-copy)")
	}
	return nil
}

func failBesideOriginal(report *JudgeReport, original JudgeReport) {
	if original.Passed {
		return
	}
	report.Passed, report.Status = false, ReportFail
	report.Error = strings.Join(append([]string{fmt.Sprintf("the original record reads %s, not pass: no failed original is rescued by its copy", original.Status)}, nonEmpty(report.Error)...), "; ")
}

func (r *judgeRegistry) judgeCopy(ctx context.Context, check string, rec *EndRecord, opts JudgeOptions, transform CopyTransformFunc) (JudgeReport, error) {
	kind := opts.CopyKind
	opts.CopyKind = ""
	original, err := r.judge(ctx, check, rec, opts)
	if err != nil {
		return original, fmt.Errorf("the original of copy %s: %w", kind, err)
	}
	clone, err := reread(rec)
	if err != nil {
		return original, err
	}
	copied, err := transform(clone)
	if err != nil {
		return original, fmt.Errorf("copy kind %s: %w", kind, err)
	}
	if copied == nil {
		return original, fmt.Errorf("copy kind %s made no record", kind)
	}
	if copied, err = reread(copied); err != nil {
		return original, fmt.Errorf("copy kind %s: %w", kind, err)
	}
	opts.copied = true
	report, err := r.judge(ctx, check, copied, opts)
	report.CopyKind = kind
	if err != nil {
		return report, fmt.Errorf("copy kind %s: %w", kind, err)
	}
	failBesideOriginal(&report, original)
	return report, nil
}

func runContributors(ctx context.Context, m CheckManifest, contributors []checkContributor, in *JudgeInput) (map[string]ClauseVerdict, map[string]error, error) {
	verdicts := map[string]ClauseVerdict{}
	judgeErrs := map[string]error{}
	for _, c := range contributors {
		vs, err := c.fn(ctx, in)
		if err != nil {
			judgeErrs[c.owner] = err
		}
		for _, v := range vs {
			clause, ok := m.Clause(v.ID)
			switch {
			case !ok:
				return nil, nil, fmt.Errorf("judge of %s gave a verdict for %q, which the check lacks", m.Check, v.ID)
			case c.owner != "" && clause.Side != c.owner:
				return nil, nil, fmt.Errorf("judge of side %s of %s gave a verdict for side %s's clause %s", c.owner, m.Check, clause.Side, v.ID)
			case !v.Status.valid():
				return nil, nil, fmt.Errorf("judge of %s gave %s the status %q", m.Check, v.ID, v.Status)
			}
			if _, dup := verdicts[v.ID]; dup {
				return nil, nil, fmt.Errorf("two verdicts for %s", v.ID)
			}
			if slices.Contains(in.Required, v.ID) {
				verdicts[v.ID] = v
			}
		}
	}
	return verdicts, judgeErrs, nil
}

func reconcileVerdicts(m CheckManifest, variant string, required []string, contributors []checkContributor, verdicts map[string]ClauseVerdict, judgeErrs map[string]error) []ClauseVerdict {
	out := make([]ClauseVerdict, 0, len(required))
	index := map[string]int{}
	for _, id := range required {
		clause, _ := m.Clause(id)
		v, ok := verdicts[id]
		if !ok {
			v = ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: missingVerdictDetail(m.Check, clause, contributors, judgeErrs)}
		}
		if variant == VariantPreCounterBaseline && clause.BaselineNotAvailable && v.Status == ClausePass {
			v.Status, v.Detail = ClauseFail, "a build before the delivery change has no relay records: this comparison must read not_available, not pass"
		}
		index[id] = len(out)
		out = append(out, v)
	}
	for changed := true; changed; {
		changed = false
		for _, c := range m.Clauses {
			deps, isAgg := m.AggregateDeps[c.ID]
			i, req := index[c.ID]
			if !isAgg || !req {
				continue
			}
			var blockers []string
			for _, d := range deps {
				j, ok := index[d]
				if !ok {
					continue
				}
				dep, _ := m.Clause(d)
				st := out[j].Status
				if st == ClausePass || variant == VariantPreCounterBaseline && dep.BaselineNotAvailable && st == ClauseNotAvailable {
					continue
				}
				blockers = append(blockers, d)
			}
			if len(blockers) == 0 || slices.Equal(out[i].BlockedBy, blockers) {
				continue
			}
			out[i].BlockedBy = blockers
			if out[i].Status == ClausePass {
				out[i].Status = ClauseFail
				out[i].Detail = "blocked by " + strings.Join(blockers, ", ") + ", which do not pass"
			}
			changed = true
		}
	}
	return out
}

func missingVerdictDetail(check string, clause ManifestClause, contributors []checkContributor, judgeErrs map[string]error) string {
	for _, c := range contributors {
		if c.owner == "" || c.owner == clause.Side {
			if err, ok := judgeErrs[c.owner]; ok {
				return "its judge failed: " + err.Error()
			}
			return "its judge gave no verdict"
		}
	}
	return fmt.Sprintf("no judge of side %s's clauses of %s is registered", clause.Side, check)
}

func expectedFailures(m CheckManifest, run RunMeta) ([]string, error) {
	var leaves []string
	for _, id := range run.ExpectFail {
		if _, ok := m.Clause(id); ok {
			leaves = append(leaves, id)
			continue
		}
		if slices.ContainsFunc(run.Checks, func(check string) bool {
			other, ok := CheckClauseManifest(check)
			_, holds := other.Clause(id)
			return ok && holds
		}) {
			continue
		}
		return nil, fmt.Errorf("expect_fail names %q, which is no clause of the checks %v the run serves", id, run.Checks)
	}
	expanded, err := ExpandExpectedFailures(m.Check, leaves)
	if err != nil {
		return nil, err
	}
	return nonNilSlice(expanded), nil
}

func evaluateReport(report *JudgeReport, m CheckManifest, rec *EndRecord, expected, problems []string, controlExit ControlExitFunc) {
	var failing, incomplete, unavailable []string
	for _, v := range report.Clauses {
		clause, _ := m.Clause(v.ID)
		switch v.Status {
		case ClauseFail:
			failing = append(failing, v.ID)
		case ClauseIncomplete:
			incomplete = append(incomplete, v.ID)
		case ClauseNotAvailable:
			if !(report.Variant == VariantPreCounterBaseline && clause.BaselineNotAvailable) {
				unavailable = append(unavailable, v.ID)
			}
		}
	}
	status := ReportPass
	if len(incomplete) > 0 {
		status = ReportIncomplete
		problems = append(problems, "incomplete: "+strings.Join(incomplete, ", "))
	}
	if len(unavailable) > 0 {
		problems = append(problems, "not_available, which is no pass: "+strings.Join(unavailable, ", "))
	}
	if report.MustPass && len(expected) > 0 {
		problems = append(problems, "must_pass beside a non-empty expect_fail")
	}
	if unexpected := setMinus(failing, expected); len(unexpected) > 0 {
		problems = append(problems, "unexpected failure: "+strings.Join(unexpected, ", "))
	}
	if passed := setMinus(expected, failing); len(passed) > 0 {
		problems = append(problems, "expected failure did not fail: "+strings.Join(passed, ", "))
	}
	if rec.Status != StatusComplete && report.Variant != VariantInvalidBuild {
		problems = append(problems, fmt.Sprintf("the attempt ended %s, which fails the check", rec.Status))
		if rec.Status != StatusFailed {
			status = ReportIncomplete
		}
	}
	if rec.Execution.Executor != ExecutorLoad {
		x := rec.Execution
		exit0 := x.Exit != nil && x.Exit.Code != nil && *x.Exit.Code == 0
		switch {
		case exit0 && (len(x.MissingArtifacts) > 0 || len(x.Artifacts) == 0):
			problems = append(problems, fmt.Sprintf("the %s child exited 0 with %d stored and missing artifacts %v: an exit 0 without its artifacts never passes", x.Executor, len(x.Artifacts), x.MissingArtifacts))
		case !rec.Succeeded() && !(len(problems) == 0 && acceptsControlExit(rec, expected, controlExit)):
			problems = append(problems, fmt.Sprintf("the %s execution did not succeed: its child's exit, artifacts or finalizers fail", x.Executor))
		}
	}
	if len(problems) > 0 && status == ReportPass {
		status = ReportFail
	}
	report.Status, report.Passed = status, status == ReportPass
	if report.Variant == VariantPreCounterBaseline {
		report.Passed = false
		if status == ReportPass {
			report.Status = ReportNotAvailable
			problems = append(problems, "a pre_counter_baseline record is never a pass of the check")
		}
	}
	report.Error = strings.Join(problems, "; ")
}

func acceptsControlExit(rec *EndRecord, expected []string, accept ControlExitFunc) bool {
	x := &rec.Execution
	if accept == nil || len(expected) == 0 || rec.Status != StatusComplete || len(rec.Failures) != 0 ||
		x.ExternalTest == nil || x.Exit == nil || x.Exit.Code == nil || *x.Exit.Code == 0 || x.Exit.Signal != nil || x.Exit.TimedOut ||
		len(x.MissingArtifacts) != 0 || len(x.Artifacts) == 0 || len(x.Artifacts) != len(x.ExternalTest.ExpectedArtifacts) {
		return false
	}
	for _, f := range rec.Finalizers {
		if f.Verdict != VerdictPass {
			return false
		}
	}
	return accept(rec, expected)
}

func runMetaOf(rec *EndRecord, state *RunState) RunMeta {
	if rec != nil {
		return rec.Run
	}
	if state != nil && state.Newest.Started != nil {
		return state.Newest.Started.Run
	}
	return RunMeta{}
}

func attemptNames(state *RunState) []string {
	names := []string{}
	if state == nil {
		return names
	}
	for _, a := range state.Earlier {
		names = append(names, fmt.Sprintf("%s %s %s", a.PodUID, cmp.Or(a.Row, "-"), a.State))
	}
	return append(names, fmt.Sprintf("%s %s %s (newest, judged)", state.Newest.PodUID, cmp.Or(state.Newest.Row, "-"), state.Newest.State))
}

func reread(rec *EndRecord) (*EndRecord, error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("copy the record: %w", err)
	}
	return ReadEndRecord(data)
}

func setMinus(a, b []string) []string {
	var out []string
	for _, id := range a {
		if !slices.Contains(b, id) {
			out = append(out, id)
		}
	}
	return out
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

const judgeUsage = `usage: loadgen envoy-judge -check <check id>
  (-record <results.json> [-job-record <job.json>] |
   -bucket <bucket> -results-folder <folder> -run <run id> -job-record <job.json>)
  [-copy <kind>] [-merge-commit <commit>] [-keep <new .tar.zst> -run-files <dir>] [-json]
  or: loadgen envoy-judge -check h-v-api-audit -record <copy.json> -copy-of <results.json> [-json]
  or: loadgen envoy-judge -make-control-record [-out-dir <dir>]
-merge-commit is required for h-v-production, and refused for every other check.`

// RunJudgeCommand is `loadgen envoy-judge`: it judges one check from a committed record (-record)
// or from the newest attempt of a run in storage, read with the metadata credential once the saved
// manager Job record (-job-record) shows the Job ended. It prints a verdict for every required
// clause and fails unless the check passed. -keep also writes what the judge read into an archive,
// from which a short run of testdata/short is made; its run file is no committed one, so -run-files
// names the directory of it. -make-control-record judges nothing: it writes the record made for
// h-v-api-audit's control and its two copies (MakeAPIAuditControlRecords).
func RunJudgeCommand(args []string) error {
	return runJudgeCommand(context.Background(), &StorageClient{Tokens: MetadataTokenSource{}}, args, os.Stdout)
}

func runJudgeCommand(ctx context.Context, client *StorageClient, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("envoy-judge", flag.ContinueOnError)
	check := fs.String("check", "", "the check id (required)")
	record := fs.String("record", "", "judge this end record file in place of a run in storage")
	bucket := fs.String("bucket", "", "the bucket of the run's results")
	folder := fs.String("results-folder", "", "the <folder> of results/<folder>/envoy-harness/")
	run := fs.String("run", "", "the run id")
	jobRecord := fs.String("job-record", "", "the saved final manager Job record (kubectl get job -o json)")
	copyKind := fs.String("copy", "", "judge this registered copy kind of the record")
	copyOf := fs.String("copy-of", "", "the end record file that -record, a made copy of h-v-api-audit's, was changed from")
	mergeCommit := fs.String("merge-commit", "", "the pull request's merge commit, as GitHub gives it (h-v-production)")
	keep := fs.String("keep", "", "write what the judge reads of the run in storage into this new .tar.zst (testdata/short)")
	runFiles := fs.String("run-files", "", "with -keep, judge against the run files of this directory in place of the committed ones")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	makeControl := fs.Bool("make-control-record", false, "write the record made for h-v-api-audit's control and its two copies into -out-dir, and judge nothing")
	outDir := fs.String("out-dir", APIAuditControlRecordDir, "the directory -make-control-record writes into")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *makeControl {
		if *check != "" || *record != "" || *bucket != "" || *folder != "" || *run != "" || *jobRecord != "" || *copyKind != "" || *copyOf != "" || *mergeCommit != "" || *keep != "" || *runFiles != "" || fs.NArg() > 0 {
			return fmt.Errorf("-make-control-record judges nothing: it is refused beside -check, -record, a run's flags and arguments\n%s", judgeUsage)
		}
		if err := MakeAPIAuditControlRecords(*outDir); err != nil {
			return err
		}
		for _, f := range apiAuditControlFiles {
			if _, err := fmt.Fprintln(out, filepath.Join(*outDir, f.file)); err != nil {
				return err
			}
		}
		return nil
	}
	var errs []error
	if fs.NArg() > 0 {
		errs = append(errs, fmt.Errorf("unexpected arguments %q", fs.Args()))
	}
	if *check == "" {
		errs = append(errs, errors.New("-check is required"))
	}
	if m, ok := CheckClauseManifest(*check); ok {
		errs = append(errs, checkMergeCommit(m, *mergeCommit))
	}
	if *copyOf != "" {
		errs = append(errs, checkMadeCopy(*check, *copyKind, *jobRecord != ""))
	}
	fromStorage := *bucket != "" || *folder != ""
	switch {
	case *record != "" && fromStorage:
		errs = append(errs, errors.New("-record is refused beside -bucket and -results-folder"))
	case *record == "" && !fromStorage:
		errs = append(errs, errors.New("name -record, or -bucket, -results-folder and -run"))
	case fromStorage:
		if !bucketPattern.MatchString(*bucket) {
			errs = append(errs, fmt.Errorf("-bucket %q must be a bucket name", *bucket))
		}
		if !folderPattern.MatchString(*folder) {
			errs = append(errs, fmt.Errorf("-results-folder %q must be one plain folder name", *folder))
		}
		if !runIDPattern.MatchString(*run) {
			errs = append(errs, fmt.Errorf("-run %q must be a run id", *run))
		}
		if *jobRecord == "" {
			errs = append(errs, errors.New("-job-record is required to judge a run in storage"))
		}
	}
	if (*keep != "") != (*runFiles != "") || *keep != "" && !fromStorage {
		errs = append(errs, errors.New("-keep and -run-files go together, beside a run in storage"))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w\n%s", err, judgeUsage)
	}

	opts := JudgeOptions{RunID: *run, CopyKind: *copyKind, MergeCommit: *mergeCommit}
	if *copyOf != "" {
		original, err := readEndRecord(*copyOf)
		if err != nil {
			return err
		}
		opts.CopyOf = original
	}
	var jobData []byte
	if *jobRecord != "" {
		var err error
		if jobData, err = os.ReadFile(*jobRecord); err != nil {
			return err
		}
		job, err := ParseManagerJobRecord(jobData)
		if err != nil {
			return err
		}
		opts.JobRecord = &job
	}
	var rec *EndRecord
	var kept *keptReads
	if *record != "" {
		r, err := readEndRecord(*record)
		if err != nil {
			return err
		}
		parts, err := keptBeside(cmp.Or(*copyOf, *record))
		if err != nil {
			return err
		}
		rec, opts.Attempt = r, parts
	} else {
		if err := VerifyManagerJobRecord(*opts.JobRecord, *run, nil); err != nil {
			return err
		}
		state, err := ReadAttemptState(ctx, GCSAttemptStore{Client: client, Bucket: *bucket}, RunPrefix(*folder, *run), opts.JobRecord.Ended())
		if err != nil {
			return err
		}
		opts.State = &state
		opts.Attempt = GCSAttemptStore{Client: client, Bucket: *bucket, Prefix: AttemptPrefix(*folder, *run, state.Newest.PodUID)}
		if *keep != "" {
			if kept, err = keepReads(opts.Attempt, jobData, &state); err != nil {
				return err
			}
			opts.Attempt, opts.RunFiles = kept, os.DirFS(*runFiles)
		}
		if state.Newest.End != nil {
			data, err := opts.Attempt.ReadObject(ctx, state.Newest.EndObject, "")
			if err != nil {
				return err
			}
			if rec, err = ReadEndRecord(data); err != nil {
				return fmt.Errorf("%s of pod %s: %w", state.Newest.EndObject, state.Newest.PodUID, err)
			}
		}
	}
	report, err := JudgeRecord(ctx, *check, rec, opts)
	if err != nil && len(report.Clauses) == 0 {
		return err
	}
	if perr := printJudgeReport(out, report, *asJSON); perr != nil {
		return perr
	}
	if err != nil {
		return err
	}
	if *keep != "" {
		if err := kept.write(*keep); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "kept what the judge read in %s; judged against the run files of %s, so this is no verdict of %s\n", *keep, *runFiles, *check); err != nil {
			return err
		}
	}
	if !report.Passed {
		return fmt.Errorf("%s of run %s reads %s: %s", report.Check, report.RunID, report.Status, report.Error)
	}
	return nil
}

func readEndRecord(file string) (*EndRecord, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	rec, err := ReadEndRecord(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return rec, nil
}

func printJudgeReport(out io.Writer, report JudgeReport, asJSON bool) error {
	if asJSON {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s\n", data)
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "check %s, run %s, variant %s", report.Check, report.RunID, report.Variant)
	if report.CopyKind != "" {
		fmt.Fprintf(&b, ", copy %s", report.CopyKind)
	}
	b.WriteString("\n")
	for _, a := range report.Attempts {
		fmt.Fprintf(&b, "attempt %s\n", a)
	}
	switch {
	case report.MustPass:
		b.WriteString("must_pass\n")
	case len(report.ExpectFail) > 0:
		fmt.Fprintf(&b, "expect_fail %s\n", strings.Join(report.ExpectFail, ", "))
	}
	for _, v := range report.Clauses {
		fmt.Fprintf(&b, "%-13s %s: %s", v.Status, v.ID, v.Detail)
		if len(v.BlockedBy) > 0 {
			fmt.Fprintf(&b, " (blocked by %s)", strings.Join(v.BlockedBy, ", "))
		}
		b.WriteString("\n")
	}
	if report.Error != "" {
		fmt.Fprintf(&b, "why: %s\n", report.Error)
	}
	fmt.Fprintf(&b, "VERDICT %s run %s %s passed=%v\n", report.Check, report.RunID, report.Status, report.Passed)
	_, err := io.WriteString(out, b.String())
	return err
}

func (l LatencySummary) sampled() bool {
	return l.Count > 0 && l.P50MS != nil && l.P99MS != nil && l.MaxMS != nil
}

type jvPhase struct {
	PhaseMeasures
	Offered       json.RawMessage `json:"offered"`
	Registrations json.RawMessage `json:"registration_transcripts"`
	Frames        json.RawMessage `json:"recipient_transcripts"`
	Stops         json.RawMessage `json:"session_stops"`
	Sessions      stepSessions    `json:"sessions"`

	TCPCounters      *PhaseTCPCounters    `json:"tcp_counters"`
	ServiceConsumers serviceConsumerPhase `json:"service_consumers"`

	StoredRows       json.RawMessage `json:"stored_messages"`
	StoredMessages   []StoredMessage `json:"-"`
	UnfollowedStored map[string]int  `json:"unfollowed_stored"`

	cache *judgeCache
}

func (p jvPhase) transcripts() ([]RegistrationTranscript, []FrameTranscript, error) {
	registrations := readRows[RegistrationTranscript](p.cache, "registrations", p.Registrations)
	frames := readRows[FrameTranscript](p.cache, "frames", p.Frames)
	return registrations.rows, frames.rows, errors.Join(registrations.err, frames.err)
}

func (p jvPhase) recounted(changes *RecipientChanges, settle time.Duration) (phaseCounts, error) {
	if changes == nil || p.StoredMessages == nil || p.UnfollowedStored == nil {
		return phaseCounts{}, fmt.Errorf("the record does not hold the stored messages of phase %s with each follow and role claim, so its counts stand on nothing", p.Name)
	}
	registrations, frames, err := p.transcripts()
	if err != nil {
		return phaseCounts{}, fmt.Errorf("the transcripts of phase %s do not read, so its counts stand on nothing: %w", p.Name, err)
	}
	return PhaseRecord{PhaseMeasures: p.PhaseMeasures, Registrations: registrations, Frames: frames, StoredMessages: p.StoredMessages, UnfollowedStored: p.UnfollowedStored}.recount(*changes, settle), nil
}

func (p jvPhase) countIssues(changes *RecipientChanges, settle time.Duration) []string {
	if p.Counts == nil {
		return []string{fmt.Sprintf("phase %s holds no counts", p.Name)}
	}
	again, err := p.recounted(changes, settle)
	if err != nil {
		return []string{err.Error()}
	}
	var issues issueList
	left, first, ledger := 0, "", changes.asOf(p.ComparisonCutAt).ledger()
	for _, subject := range slices.Sorted(maps.Keys(p.UnfollowedStored)) {
		// The listener stores a message on a session's own lane only where it knows the session, and the
		// driver knows each session from its first call on.
		_, lane := agentSubjectSession(subject)
		if ledger.reaches(subject) || lane && strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
			left, first = left+p.UnfollowedStored[subject], cmp.Or(first, subject)
		}
	}
	if left > 0 {
		issues.addf("phase %s counts %d messages as ones that no session follows, on a session's own lane or a subject that a session followed, the first %s", p.Name, left, first)
	}
	counted, shown := *p.Counts, again.summary
	if !sameLatency(counted.StorageToReceipt, shown.StorageToReceipt) {
		issues.addf("the storage-to-receipt times of phase %s are not those that its messages and transcripts show", p.Name)
	}
	counted.StorageToReceipt, shown.StorageToReceipt = LatencySummary{}, LatencySummary{}
	if counted != shown {
		issues.addf("phase %s counts %s, and its messages, follows, claims and transcripts show %s", p.Name, countText(counted), countText(shown))
	}
	for _, list := range []struct {
		name          string
		listed, shown any
	}{
		{"lost_deliveries", nonNilSlice(p.LostDeliveries), again.lost}, {"undecided_deliveries", nonNilSlice(p.UndecidedDeliveries), again.undecided},
		{"unowed_receipts", nonNilSlice(p.UnowedReceipts), again.unowed}, {"role_forwards", nonNilSlice(p.RoleForwards), again.forwarded},
	} {
		if !bytes.Equal(workloadRaw(list.listed), workloadRaw(list.shown)) {
			issues.addf("%s of phase %s is not the list that its messages, follows, claims and transcripts show", list.name, p.Name)
		}
	}
	return issues
}

func countText(c StorageToReceiptSummary) string {
	return fmt.Sprintf("%d stored, %d owed, %d delivered (%d twice), %d lost, %d absent, %d undecided and %d gaps", c.Stored, c.Eligible, c.Delivered, c.DeliveredTwice, c.Lost, c.Absent, c.Undecided, c.Gaps)
}

func (p jvPhase) loadIssue() string {
	if p.Load == nil || len(p.Load.Steady) == 0 {
		return "records no planned load beside what it sent"
	}
	if p.Load.StoredByFamily == nil {
		return "records no stored family beside its profile"
	}
	if short := p.Load.shortfall(); short != "" {
		return "is no load point: " + short
	}
	return ""
}

type jvCluster struct {
	NATSServerVersion string       `json:"nats_server_version"`
	ChartArchive      chartArchive `json:"chart_archive"`
	ConfigSHA256      string       `json:"config_sha256"`
	StoreVolume       *StoreVolume `json:"store_volume"`
	Accounts          []jvAccount  `json:"accounts"`
	Servers           []struct {
		Name        string `json:"name"`
		ServerID    string `json:"server_id"`
		ClientPort  int    `json:"client_port"`
		MonitorPort int    `json:"monitor_port"`
		ProfPort    int    `json:"prof_port"`
	} `json:"servers"`
	Streams []streamReplicas `json:"streams"`
}

type jvAccount struct {
	Name      string `json:"name"`
	JetStream bool   `json:"jetstream"`
}

type jvRoute struct {
	Build     string  `json:"build"`
	Method    string  `json:"method"`
	Path      string  `json:"path"`
	Status    int     `json:"status"`
	Served    bool    `json:"served"`
	NotServed bool    `json:"not_served"`
	Error     *string `json:"error"`
}

type jvProgramNotRun struct {
	Program string `json:"program"`
	Mode    string `json:"mode"`
	Reason  string `json:"reason"`
}

type jvProgram struct {
	Program         string     `json:"program"`
	InstanceID      string     `json:"instance_id"`
	Mode            *string    `json:"mode"`
	Measured        bool       `json:"measured"`
	MachineID       *string    `json:"machine_id"`
	Address         string     `json:"address"`
	InboxPrefix     string     `json:"inbox_prefix"`
	NATSUser        string     `json:"nats_user"`
	Account         string     `json:"account"`
	Build           *string    `json:"build"`
	Drive           string     `json:"drive"`
	Edge            *bool      `json:"edge"`
	PID             *int       `json:"pid"`
	R7ProcessID     *string    `json:"r7_process_id"`
	ConnectionNames []string   `json:"connection_names"`
	StartedAt       time.Time  `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at"`
}

type jvEvent struct {
	Outcome                 string            `json:"outcome"`
	Error                   *string           `json:"error"`
	CurrentAgain            *LatencySummary   `json:"current_again"`
	KilledAt                *time.Time        `json:"killed_at"`
	NextDelivery            *LatencySummary   `json:"next_delivery"`
	RestartedAt             *time.Time        `json:"restarted_at"`
	StreamAcceptsAgainMS    *float64          `json:"stream_accepts_again_ms"`
	ServerServesAgainMS     *float64          `json:"server_serves_again_ms"`
	ReconnectAt             *time.Time        `json:"reconnect_at"`
	MostInFlight            int               `json:"most_registrations_in_flight"`
	Sessions                json.RawMessage   `json:"sessions"`
	Phase                   *string           `json:"phase"`
	Step                    *int              `json:"step"`
	StartedAt               time.Time         `json:"started_at"`
	EndedAt                 *time.Time        `json:"ended_at"`
	InstanceID              string            `json:"instance_id"`
	MovedSessions           int               `json:"moved_sessions"`
	NotCurrent              int               `json:"not_current"`
	NoDelivery              *int              `json:"no_delivery"`
	ReceiptWaits            *LatencySummary   `json:"receipt_waits"`
	Evidence                evidenceList      `json:"evidence"`
	TimingObservations      *ObservationParts `json:"timing_observations"`
	TimingObservedThroughAt *time.Time        `json:"timing_observed_through_at"`
	Server                  string            `json:"server"`
	StreamLeaderBefore      *string           `json:"stream_leader_before"`
	StreamLeaderAtKill      *string           `json:"stream_leader_at_kill"`
	StreamLeaderAfter       *string           `json:"stream_leader_after"`
	LedMetaGroup            *bool             `json:"led_meta_group"`
	OldInstanceID           string            `json:"old_instance_id"`
	NewInstanceID           string            `json:"new_instance_id"`
	SigtermAt               *time.Time        `json:"sigterm_at"`
	AllClosedAt             *time.Time        `json:"all_closed_at"`
	AtS                     *float64          `json:"at_s"`
	MachineID               string            `json:"machine_id"`
	NewReadyAt              *time.Time        `json:"new_ready_at"`
	UnansweredWithinBound   int               `json:"unanswered_within_bound"`
	MessagesAfterMove       int               `json:"messages_after_move"`
	RegisteredAgain         *LatencySummary   `json:"registered_again"`
	MessagesWaiting         int               `json:"messages_waiting"`
	StoredAfterKill         *LatencySummary   `json:"stored_after_kill"`
	OwnMessages             *OwnMessages      `json:"own_messages"`
	Params                  map[string]any    `json:"params"`
	NotRunRoute             *string           `json:"not_run_route"`
	LoadErrors              refusedCounts     `json:"load_errors"`
	HandOverErrors          refusedCounts     `json:"hand_over_errors"`
	Reloads                 []HarnessReload   `json:"harness_reloads"`
	Share                   *float64          `json:"share"`
	ReceiptIntervalS        *float64          `json:"receipt_interval_s"`
	NotSlowed               *int              `json:"not_slowed"`
	ReceivedAnyway          *int              `json:"received_anyway"`
}

// refusedCounts are the load's errors that one event explains, by action and status.
type refusedCounts map[string]map[string]int

func (c refusedCounts) add(failed LoadError) {
	if c[failed.Action] == nil {
		c[failed.Action] = map[string]int{}
	}
	c[failed.Action][failed.Status]++
}

func (c refusedCounts) sum(other refusedCounts) {
	for action, statuses := range other {
		if c[action] == nil {
			c[action] = map[string]int{}
		}
		for status, n := range statuses {
			c[action][status] += n
		}
	}
}

type jvFault struct {
	Outcome        string          `json:"outcome"`
	Every          int             `json:"every"`
	Phase          *string         `json:"phase"`
	DiscardRecords []StoredDiscard `json:"discard_records"`
	Boundaries     faultBoundaries `json:"boundaries"`
	Evidence       evidenceList    `json:"evidence"`
	StartedAt      time.Time       `json:"started_at"`
	EndedAt        *time.Time      `json:"ended_at"`

	fields map[string]any
}

func (r *jvFault) UnmarshalJSON(data []byte) error {
	type plain jvFault
	if err := json.Unmarshal(data, (*plain)(r)); err != nil {
		return err
	}
	return json.Unmarshal(data, &r.fields)
}

type jvDrive struct {
	Phase         *string         `json:"phase"`
	AtS           *float64        `json:"at_s"`
	StartedAt     time.Time       `json:"started_at"`
	EndedAt       *time.Time      `json:"ended_at"`
	Outcome       string          `json:"outcome"`
	NotRunRoute   *string         `json:"not_run_route"`
	Error         *string         `json:"error"`
	Evidence      []EventEvidence `json:"evidence"`
	LoadErrors    refusedCounts   `json:"load_errors"`
	Reloads       []HarnessReload `json:"harness_reloads"`
	Params        map[string]any  `json:"params"`
	Build         string          `json:"build"`
	Reads         []DriveRead     `json:"reads"`
	HandbackProxy string          `json:"handback_proxy"`
	BytesHeld     *bool           `json:"bytes_held_in_client_send_queue"`

	fields map[string]any
}

func (d *jvDrive) UnmarshalJSON(data []byte) error {
	type plain jvDrive
	if err := json.Unmarshal(data, (*plain)(d)); err != nil {
		return err
	}
	return json.Unmarshal(data, &d.fields)
}

func (d jvDrive) copyIssues(at string) []string {
	var issues issueList
	seen := map[string]bool{}
	for _, read := range d.Reads {
		if seen[read.Name] {
			continue
		}
		seen[read.Name] = true
		last, _ := driveRead(d, read.Name)
		if field, ok := d.fields[read.Name]; !ok || !reflect.DeepEqual(field, last) {
			issues.addf("%s holds another %s than its last read of that name", at, read.Name)
		}
	}
	return issues
}

type jvNotRun struct {
	Name           string `json:"name"`
	Build          string `json:"build"`
	Route          string `json:"route"`
	BeforeCounters bool   `json:"before_counters"`
}

type judgeView struct {
	rec            *EndRecord
	run            *EffectiveRun
	cluster        *jvCluster
	programs       []jvProgram
	phases         []jvPhase
	steps          []StepRecord
	consumer       *R3ConsumerReads
	processes      []R3Process
	stored         *ObservationParts
	events         map[string][]jvEvent
	faults         map[string][]jvFault
	drives         map[string][]jvDrive
	replay         *workloadReplay
	evaluator      *EvaluatorRecord
	audit          *AuditRecord
	changes        *RecipientChanges
	notRun         []jvNotRun
	routes         []jvRoute
	programsNotRun []jvProgramNotRun
	absent         map[string]string
}

func readJudgeView(in *JudgeInput) *judgeView {
	rec := in.Record
	v := &judgeView{rec: rec, run: in.Run, absent: map[string]string{}}
	s := rec.LoadSections
	if s == nil {
		s = &LoadSections{}
	}
	section := func(name string, raw json.RawMessage, out any) {
		if !presentJSON(raw) {
			v.absent[name] = "the record holds no " + name
			return
		}
		if err := json.Unmarshal(raw, out); err != nil {
			v.absent[name] = fmt.Sprintf("the record's %s does not read: %v", name, err)
		}
	}
	section("cluster", s.Cluster, &v.cluster)
	section("programs", s.Programs, &v.programs)
	type decoded struct {
		phases []jvPhase
		why    string
	}
	phases := cached(in.cache, "phases", s.Phases, func() decoded {
		section("phases", s.Phases, &v.phases)
		for i := range v.phases {
			p := &v.phases[i]
			p.cache = in.cache
			if !presentJSON(p.StoredRows) {
				continue
			}
			if stored := readRows[StoredMessage](in.cache, "stored messages", p.StoredRows); stored.err != nil {
				v.absent["phases"] = fmt.Sprintf("the record's phases do not read: %v", stored.err)
			} else {
				p.StoredMessages = stored.rows
			}
		}
		return decoded{v.phases, v.absent["phases"]}
	})
	if v.phases = phases.phases; phases.why != "" {
		v.absent["phases"] = phases.why
	}
	section("steps", s.Steps, &v.steps)
	section("consumer_reads", s.ConsumerReads, &v.consumer)
	section("processes", s.Processes, &v.processes)
	section("stored_rows", s.StoredRows, &v.stored)
	section("events", s.Events, &v.events)
	v.findSteps()
	section("faults", s.Faults, &v.faults)
	section("drives", s.Drives, &v.drives)
	section("recipient_changes", s.Recipients, &v.changes)
	section("replay", s.Replay, &v.replay)
	section("evaluator", s.Evaluator, &v.evaluator)
	section("audit", s.Audit, &v.audit)
	section("not_run", s.NotRun, &v.notRun)
	section("routes", s.Routes, &v.routes)
	section("programs_not_run", s.ProgramsNotRun, &v.programsNotRun)
	return v
}

func (v *judgeView) findSteps() {
	for _, events := range v.events {
		for i := range events {
			event := &events[i]
			step := slices.IndexFunc(v.phases, func(p jvPhase) bool {
				return p.Name == deref(event.Phase) && !event.StartedAt.Before(p.StartedAt) && event.StartedAt.Before(p.EndedAt)
			})
			if event.Step == nil && step >= 0 {
				event.Step = v.phases[step].Step
			}
		}
	}
}

type issueList []string

func (l *issueList) addf(format string, args ...any) { *l = append(*l, fmt.Sprintf(format, args...)) }

type verdictList []ClauseVerdict

func (l *verdictList) put(id string, status ClauseStatus, detail string) {
	*l = append(*l, ClauseVerdict{ID: id, Status: status, Detail: detail})
}

func (l *verdictList) putAll(status ClauseStatus, detail string, ids ...string) {
	for _, id := range ids {
		l.put(id, status, detail)
	}
}

func (l *verdictList) rule(id string, issues []string, passDetail string) {
	if len(issues) == 0 {
		l.put(id, ClausePass, passDetail)
		return
	}
	*l = append(*l, ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues), issues: issues})
}

func (l *verdictList) from(v *judgeView, id string, sections []string, f func() ([]string, string)) {
	for _, s := range sections {
		if why, absent := v.absent[s]; absent {
			l.put(id, ClauseIncomplete, why)
			return
		}
	}
	issues, pass := f()
	l.rule(id, issues, pass)
}

func joinIssues(issues []string) string {
	const most = 8
	if len(issues) > most {
		return strings.Join(issues[:most], "; ") + fmt.Sprintf("; and %d more", len(issues)-most)
	}
	return strings.Join(issues, "; ")
}

func readDone(r TimedRead) bool {
	return r.Object != nil && r.Error == nil && r.CompletedAt != nil && !r.StartedAt.IsZero() && !r.CompletedAt.Before(r.StartedAt)
}

func relDiff(a, b float64) float64 {
	if b == 0 {
		if a == 0 {
			return 0
		}
		return math.Inf(1)
	}
	return math.Abs(a-b) / math.Abs(b)
}

func ratioOf(a, b int64) float64 { return relDiff(float64(a), float64(b)) }

func registerSideAJudges(r *judgeRegistry) {
	r.addCheck("h-v-job", "", judgeJob)
	r.addCheck("h-v-profiles", "", judgeProfiles)
	r.addCheck("h-v-event-faults", "", judgeEventsSideA)
	r.addCheck("h-v-events", SideA, judgeEventsSideA)
	r.addCheck("h-v-memory", "", judgeMemory)
	r.addCheck("h-v-api-audit", "", judgeAPIAudit)
	r.addCheck("h-v-replay", "", judgeReplay)
	r.addCheck("h-v-drive-events", "", judgeDriveEvents)
	r.addCheck("h-v-production", "", judgeProduction)
}

func judgeJob(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	var out verdictList
	out = append(out, invalidBuildVerdict(v))
	clusterVerdicts(&out, v, "job.cluster", "job.replicas")
	out.rule("job.harness-identity", harnessIdentityIssues(v), "the harness's commit "+in.Record.Harness.Commit+", its controls and the loadgen binary are recorded")
	out.rule("job.target-identity", targetIdentityIssues(v), fmt.Sprintf("each of the run file's %d builds under test is recorded apart from the harness, by its resolved commit or digest and its binary", len(v.run.Builds)))
	out.from(v, "job.durable-results", []string{"programs", "phases", "steps", "consumer_reads", "processes", "cluster"}, func() ([]string, string) {
		return durableIssues(ctx, in, v), "the attempt's counts, reads, identities and status are stored and its end is complete"
	})
	out.from(v, "job.profile", []string{"phases"}, func() ([]string, string) { return profileIssues(v, in) })
	out.from(v, "job.chart-once", []string{"cluster"}, func() ([]string, string) {
		return chartIssues(v), "the record names the chart archive that the harness's configuration is the render of, " + renderedChart().Path + ", by its SHA-256"
	})
	return out, nil
}

func chartIssues(v *judgeView) []string {
	var issues issueList
	if got, rendered := v.cluster.ChartArchive, renderedChart(); got != rendered {
		issues.addf("the record names the chart archive %q (SHA-256 %q), and the harness's configuration is the render of %s (SHA-256 %s)", got.Path, got.SHA256, rendered.Path, rendered.SHA256)
	}
	return issues
}

const unknownManifest = "MANIFEST_UNKNOWN"

func invalidBuildVerdict(v *judgeView) ClauseVerdict {
	rec := v.rec
	var failed, unknown []string
	for _, b := range rec.Builds {
		why := deref(b.Error)
		if why == "" || b.BinarySHA256 != nil {
			continue
		}
		failed = append(failed, b.Program)
		if slices.ContainsFunc(v.run.Builds, func(want BuildSpec) bool {
			return want.Program == b.Program && want.Digest != "" && strings.Contains(why, want.Digest) && strings.Contains(why, unknownManifest)
		}) {
			unknown = append(unknown, b.Program)
		}
	}
	const id = "job.invalid-build"
	switch {
	case rec.Status == StatusFailed && !rec.LoadOffered && len(unknown) > 0 && len(v.phases) == 0:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: "failed.json stores that the registry holds no such digest (" + unknownManifest + ") for " + strings.Join(unknown, ", ") + ", and the run offered no load"}
	case rec.Status != StatusFailed && len(failed) == 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "every build under test was fetched or built: no build is invalid"}
	}
	return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf(
		"the record is neither an invalid build's stored failure (failed.json, the registry's %s for a digest of the run file, no offered load) nor a valid build's run: status %s, load_offered %v, failed builds %v, of them %v for an unknown digest, %d phase(s)",
		unknownManifest, rec.Status, rec.LoadOffered, failed, unknown, len(v.phases))}
}

func clusterVerdicts(out *verdictList, v *judgeView, clusterID, replicasID string) {
	if why, absent := v.absent["cluster"]; absent {
		out.putAll(ClauseIncomplete, why, clusterID, replicasID)
		return
	}
	servers, replicas := clusterIssues(v)
	out.rule(clusterID, servers, fmt.Sprintf("the run's own %d NATS servers, nats-server %s", len(v.cluster.Servers), v.cluster.NATSServerVersion))
	out.rule(replicasID, replicas, "each server's /jsz lists each stream with 3 replicas")
}

func (c *jvCluster) streamNames() []string {
	names := make([]string, 0, len(c.Streams))
	for _, s := range c.Streams {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func clusterIssues(v *judgeView) (servers, replicas issueList) {
	c := v.cluster
	names, ids := make([]string, 0, len(c.Servers)), map[string]bool{}
	for _, s := range c.Servers {
		names = append(names, s.Name)
		if s.ServerID == "" || ids[s.ServerID] {
			servers.addf("server %s has no id of its own (%q)", s.Name, s.ServerID)
		}
		ids[s.ServerID] = true
	}
	servers = append(servers, v.serverIssues("the cluster", names)...)
	var accounts []jvAccount
	for _, name := range clusterAccounts(v.run) {
		accounts = append(accounts, jvAccount{Name: name, JetStream: name == AccountENVOY})
	}
	if !slices.Equal(c.Accounts, accounts) {
		servers.addf("the cluster holds the accounts %v, and its run file asks for %v", c.Accounts, accounts)
	}
	ports := map[int]bool{}
	for i, s := range c.Servers {
		if want := workloadServerPorts(i); s.ClientPort != want.ClientPort || s.MonitorPort != want.MonitorPort || s.ProfPort != want.ProfPort || ports[s.ClientPort] {
			servers.addf("server %s listens on the ports %d, %d and %d, not on those that the harness gives server %d", s.Name, s.ClientPort, s.MonitorPort, s.ProfPort, i)
		}
		ports[s.ClientPort] = true
	}
	if volume := c.StoreVolume; volume == nil || volume.StorageClass == "" || *volume != natsStoreRates(volume.StorageClass, v.run.Run.NATS.StoreGiB) {
		servers.addf("each server's store is on the volume %+v, and its run file asks for one of %d GiB", volume, v.run.Run.NATS.StoreGiB)
	}
	if c.NATSServerVersion == "" {
		servers.addf("the record names no nats-server version")
	}
	if !sha256Pattern.MatchString(c.ConfigSHA256) {
		servers.addf("the rendered configuration has no SHA-256")
	}
	listed := map[string][]string{bus.Stream: nil}
	for _, s := range c.Streams {
		listed[s.Name] = append(listed[s.Name], s.Server)
		if s.Replicas != 3 {
			replicas.addf("the /jsz of server %q names %d replicas of stream %s, not 3", s.Server, s.Replicas, s.Name)
		}
		if !readDone(s.Read) {
			replicas.addf("the /jsz read of server %q that lists stream %s is not complete", s.Server, s.Name)
		}
	}
	for _, stream := range slices.Sorted(maps.Keys(listed)) {
		for _, server := range jobServers {
			if !slices.Contains(listed[stream], server) {
				replicas.addf("no /jsz read of server %s lists stream %s", server, stream)
			}
		}
	}
	return servers, replicas
}

func harnessIdentityIssues(v *judgeView) []string {
	var issues issueList
	h := v.rec.Harness
	if !commitPattern.MatchString(h.Commit) {
		issues.addf("the harness commit %q is not a full commit", h.Commit)
	}
	if !sha256Pattern.MatchString(h.LoadgenSHA256) {
		issues.addf("the loadgen binary has no SHA-256")
	}
	if h.GoVersion == "" {
		issues.addf("the record names no Go version")
	}
	if paths := patchPaths(h.Controls); !slices.Equal(paths, v.run.Run.Harness.Controls) {
		issues.addf("the harness ran with the controls %v, not %v as its run file states", paths, v.run.Run.Harness.Controls)
	}
	return append(issues, patchIssues("the harness", h.Controls)...)
}

func committedPatchSHA256(path string) string {
	data, err := committedPatches.ReadFile(path)
	if err != nil {
		return ""
	}
	return sha256Hex(data)
}

func patchIssues(who string, refs []PatchRef) []string {
	var issues issueList
	for i, path := range patchPaths(refs) {
		if committed := committedPatchSHA256(path); committed == "" || refs[i].SHA256 != committed {
			issues.addf("%s was built with the control %s of SHA-256 %q, and the committed one has %q", who, path, refs[i].SHA256, committed)
		}
	}
	return issues
}

// Kubernetes names a Job's pod by the Job's name and a hyphen, cut at 58 bytes, and 5 random ones.
const podNameBase, podNameRandom = 58, 5

// A pod ends after its driver has stored the end record, and the manager reads it from the worker cluster.
const jobEndSlack = 10 * time.Minute

func patchPaths(refs []PatchRef) []string {
	paths := make([]string, 0, len(refs))
	for _, ref := range refs {
		paths = append(paths, ref.Path[max(strings.LastIndex(ref.Path, "controls/"), 0):])
	}
	return paths
}

func (b BuildSpec) request() BuildRequest {
	switch {
	case b.Digest != "":
		return BuildRequest{Kind: "digest", Value: b.Digest}
	case b.Baseline:
		return BuildRequest{Kind: "baseline", Value: BaselineCommit}
	}
	return BuildRequest{Kind: "commit", Value: b.Commit}
}

func builtAs(want BuildSpec, got BuildResult) bool {
	return got.Program == want.Program && got.Drive == want.Drive && got.Requested == want.request() && got.BeforeCounters == want.BeforeCounters && deref(got.RelayLogSetting) == DefaultRelayLogSetting &&
		slices.Equal(got.Tags, want.Tags) && slices.Equal(got.LDFlags, want.LDFlags) && maps.Equal(got.Flags, want.Flags) &&
		maps.Equal(got.Settings, want.Settings) && slices.Equal(patchPaths(got.Controls), want.Controls)
}

func buildsNamed(builds []BuildResult, program string) string {
	var named []string
	for _, b := range builds {
		if b.Program == program {
			named = append(named, fmt.Sprintf("%s with tags %v, controls %v", b.Requested.Value, b.Tags, patchPaths(b.Controls)))
		}
	}
	return cmp.Or(strings.Join(named, " and "), "none")
}

func targetIdentityIssues(v *judgeView) []string {
	var issues issueList
	rec := v.rec
	if len(rec.Builds) != len(v.run.Builds) {
		issues.addf("the record names %d builds under test, and its run file %d", len(rec.Builds), len(v.run.Builds))
	}
	for _, want := range v.run.Builds {
		if !slices.ContainsFunc(rec.Builds, func(b BuildResult) bool { return builtAs(want, b) }) {
			issues.addf("the record names no build of %s as its run file states it: %s, tags %v, controls %v; it names %s", want.Program, cmp.Or(want.Digest, want.Commit), want.Tags, want.Controls, buildsNamed(rec.Builds, want.Program))
		}
	}
	for _, b := range rec.Builds {
		switch b.Requested.Kind {
		case "commit", "baseline":
			switch {
			case b.Commit == nil || !commitPattern.MatchString(*b.Commit):
				issues.addf("build %s has no resolved commit", b.Program)
			case b.Digest != nil:
				issues.addf("build %s of a commit names the digest %q", b.Program, *b.Digest)
			case b.Requested.Kind == "commit" && *b.Commit != b.Requested.Value:
				issues.addf("build %s was resolved to commit %s, not to the requested %s", b.Program, *b.Commit, b.Requested.Value)
			}
		case "digest":
			if deref(b.Digest) == "" || *b.Digest != b.Requested.Value || b.Commit != nil {
				issues.addf("build %s was resolved to the digest %q, not to the requested %q", b.Program, deref(b.Digest), b.Requested.Value)
			}
		default:
			issues.addf("build %s states no request (%q)", b.Program, b.Requested.Kind)
		}
		if deref(b.Error) != "" {
			issues.addf("build %s failed: %s", b.Program, *b.Error)
		}
		issues = append(issues, patchIssues("build "+b.Program, b.Controls)...)
		switch {
		case b.BinarySHA256 == nil || !sha256Pattern.MatchString(*b.BinarySHA256):
			issues.addf("build %s has no binary SHA-256", b.Program)
		case *b.BinarySHA256 == rec.Harness.LoadgenSHA256:
			issues.addf("build %s is recorded as the harness's own binary, not apart from it", b.Program)
		}
	}
	return issues
}

func (v *judgeView) eventParams(phase, event string) map[string]any {
	for _, p := range v.run.Run.Phases {
		for _, e := range p.Events {
			if p.Name == phase && e.Event == event {
				return e.Params
			}
		}
	}
	return nil
}

func (v *judgeView) eventIssues() []string {
	var issues issueList
	kinds := RegisteredEventMakers()
	for _, phase := range v.run.Run.Phases {
		scheduled := map[string]int{}
		for _, e := range phase.Events {
			scheduled[e.Event]++
		}
		for _, name := range slices.Sorted(maps.Keys(scheduled)) {
			listed, held := 0, 0
			for _, p := range v.phases {
				for _, e := range p.Events {
					if p.Name == phase.Name && e == name {
						listed++
					}
				}
			}
			if kinds[name] == "drive" {
				for _, d := range v.drives[name] {
					if deref(d.Phase) == phase.Name {
						held++
					}
				}
			} else {
				for _, e := range v.events[name] {
					if deref(e.Phase) == phase.Name {
						held++
					}
				}
			}
			if owed := scheduled[name]; listed < owed || held != listed {
				issues.addf("the run file schedules %s %d time(s) in phase %s: the phase's list names it %d time(s), and the record holds %d of it there", name, owed, phase.Name, listed, held)
			}
		}
	}
	return issues
}

func (v *judgeView) startedIssues() []string {
	var issues issueList
	instances, programOf := startedGenerations(v.run)
	for _, instance := range instances {
		program := programOf[instance]
		if !slices.ContainsFunc(v.programs, func(p jvProgram) bool { return p.Program == program && p.InstanceID == instance }) {
			issues.addf("the record holds no identity of %s %s, which its run file starts", program, instance)
		}
	}
	return issues
}

func durableIssues(ctx context.Context, in *JudgeInput, v *judgeView) []string {
	var issues issueList
	rec, job := v.rec, in.Job
	if rec.Status != StatusComplete {
		issues.addf("the attempt ended %s", rec.Status)
	}
	if len(rec.EventParts) == 0 {
		issues.addf("no event part is stored")
	}
	for _, p := range rec.EventParts {
		if p.Object == "" || !sha256Pattern.MatchString(p.SHA256) || p.ObjectGeneration == "" {
			issues.addf("event part %q is not cited by its SHA-256 and generation", p.Object)
		}
	}
	outputs := map[string]bool{}
	for _, o := range rec.ProcessOutput {
		outputs[o.Program+" "+o.InstanceID] = true
		if o.WaitResult == nil {
			issues.addf("%s has no Wait result", o.InstanceID)
		}
		for _, s := range o.Streams {
			if !s.EOF || !s.Flushed || len(s.Errors) > 0 {
				issues.addf("the %s of %s is not complete", s.Stream, o.InstanceID)
			}
		}
	}
	issues = append(issues, v.startedIssues()...)
	instances, programOf := startedGenerations(v.run)
	for _, instance := range instances {
		program := programOf[instance]
		if !outputs[program+" "+instance] {
			issues.addf("the record holds no output of %s %s, which its run file starts", program, instance)
		}
	}
	if !outputs[evaluatorProgram+" "+evaluatorInstanceID] {
		issues.addf("the record holds no output of the evaluator's %s", evaluatorProgram)
	}
	if f := rec.Finalization; f == nil || f.TimedOut || f.CompletedAt == nil {
		issues.addf("the finalization did not complete inside its bound")
	}
	for _, observer := range v.run.Observers {
		if !slices.ContainsFunc(rec.Finalizers, func(f FinalizerResult) bool { return f.Observer == observer }) {
			issues.addf("the record holds no finalizer of the run's observer %s", observer)
		}
	}
	for _, f := range rec.Finalizers {
		if f.Verdict != VerdictPass {
			issues.addf("finalizer %s reads %s", f.Name, f.Verdict)
		}
	}
	issues = append(issues, r3CountIssues(in, v)...)
	issues = slices.Concat(issues, v.stepReadIssues(), in.storedReadIssues(ctx, v))
	if reads := consumerReadsVerdict(v); reads.Status != ClausePass {
		issues = append(issues, reads.Detail)
	}
	issues = slices.Concat(issues, v.streamBytesIssues(), v.kvRateIssues(), processIssues(v))
	if job != nil && !job.Ended() {
		issues.addf("the Job %s has not ended", job.Name)
	}
	return issues
}

func profileIssues(v *judgeView, in *JudgeInput) ([]string, string) {
	issues := issueList(v.profileRunIssues())
	issues = append(issues, profileVersionIssues(v, in)...)
	var versions []string
	for _, p := range v.phases {
		if !slices.Contains(versions, p.Profile.Version) {
			versions = append(versions, p.Profile.Version)
		}
	}
	return issues, "each phase ran its run file's profile version " + strings.Join(versions, ", ") + ", scale, seed, ramp and duration"
}

func profileVersionIssues(v *judgeView, in *JudgeInput) []string {
	var issues issueList
	pf, err := in.profiles()
	if err != nil {
		issues.addf("the committed profiles file does not load: %v", err)
		return issues
	}
	for _, p := range v.phases {
		pv, ok := profileVersionOf(pf, p.Profile.Version)
		switch {
		case !ok:
			issues.addf("phase %s names profile version %q, which the committed profiles file lacks", p.Name, p.Profile.Version)
		case pv.Provisional != p.Profile.Provisional:
			issues.addf("phase %s records version %s as provisional %v, the profiles file as %v", p.Name, pv.Name, p.Profile.Provisional, pv.Provisional)
		}
	}
	return issues
}

func profileVersionOf(pf *ProfilesFile, name string) (ProfileVersion, bool) {
	i := slices.IndexFunc(pf.Versions, func(v ProfileVersion) bool { return v.Name == name })
	if i < 0 {
		return ProfileVersion{}, false
	}
	return pf.Versions[i], true
}

func judgeProduction(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	rec := in.Record
	var out verdictList
	merge := issueList(append(harnessIdentityIssues(v), targetIdentityIssues(v)...))
	for _, b := range rec.Builds {
		if b.Requested.Kind != "commit" || deref(b.Commit) != in.MergeCommit {
			merge.addf("build %s is of the %s %q, not of the merge commit %s", b.Program, b.Requested.Kind, deref(b.Commit), in.MergeCommit)
		}
	}
	out.rule("production.merge-build", merge, "every build under test is of the merge commit "+in.MergeCommit+", each with its binary; the harness ran at "+rec.Harness.Commit)
	out.from(v, "production.cluster", []string{"cluster"}, func() ([]string, string) {
		servers, replicas := clusterIssues(v)
		return append(servers, replicas...), "the run's own three NATS servers, whose /jsz each list each stream with 3 replicas"
	})
	out.from(v, "production.durable-results", []string{"programs", "phases", "steps", "consumer_reads", "processes", "cluster"}, func() ([]string, string) {
		return durableIssues(ctx, in, v), "the attempt's results are stored and its end is complete"
	})
	out.from(v, "production.counts", []string{"phases"}, func() ([]string, string) {
		return r3CountIssues(in, v), "each phase holds R3's counts, which its transcripts show again"
	})
	out.from(v, "production.profile", []string{"phases"}, func() ([]string, string) { return profileIssues(v, in) })
	return out, nil
}

func judgeEventsSideA(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	var out verdictList
	phases := []string{"phases"}
	out.from(v, "events.counts", phases, func() ([]string, string) {
		return append(v.profileRunIssues(), r3CountIssues(in, v)...), "each phase of the run file ran its load and holds R3's counts, which its transcripts show again"
	})
	out.from(v, "events.timings", phases, func() ([]string, string) { return timingIssues(ctx, in, v) })
	out = append(out, consumerReadsVerdict(v))
	out.from(v, "events.stream-bytes", phases, func() ([]string, string) {
		return v.streamBytesIssues(), "each phase holds the stream bytes read for each delivered message"
	})
	out.from(v, "events.kv-rate", []string{"phases", "cluster"}, func() ([]string, string) {
		return v.kvRateIssues(), fmt.Sprintf("each phase holds the key-value writes a second of each of the run's %d buckets", len(v.bucketsOfTheRun()))
	})
	out.from(v, "events.resources", []string{"processes"}, func() ([]string, string) {
		return processIssues(v), fmt.Sprintf("the peak and end memory and CPU of each of %d processes", len(v.processes))
	})
	out = append(out, noLossVerdict(v, "events.no-loss"), in.dropVerdict(ctx, v), countAtSendVerdict(ctx, in, v), in.storeFaultsVerdict(ctx, v))
	return out, nil
}

func processIssues(v *judgeView) []string {
	var issues issueList
	owed := map[string]string{"harness": "harness", evaluatorInstanceID: evaluatorProgram}
	if v.run.Dispatch {
		owed[postgresProgram] = postgresProgram
	}
	instances, _ := startedGenerations(v.run)
	for _, instance := range instances {
		owed[instance] = "program"
	}
	for _, server := range jobServers {
		owed[server] = "nats_server"
	}
	measured := map[string]int{}
	for _, p := range v.processes {
		measured[p.Kind+" "+p.Name]++
		if p.PeakMemoryBytes == nil || p.EndMemoryBytes == nil || p.PeakCPUCores == nil || p.EndCPUCores == nil {
			issues.addf("process %s has no peak and end memory and CPU", p.Name)
		}
		if source := processMemorySources[p.Kind]; p.MemorySource != source {
			issues.addf("the memory of process %s is its %s, and the harness reads that of a %s as its %s", p.Name, p.MemorySource, p.Kind, source)
		}
		if named := p.Kind != "harness" && p.Kind != "nats_server"; named != (p.InstanceID != nil) || named && *p.InstanceID != p.Name {
			issues.addf("process %s is that of the instance %q", p.Name, deref(p.InstanceID))
		}
		if p.Kind == postgresProgram && p.TreeProcesses < 2 {
			issues.addf("process %s is measured as %d process(es), not as the postmaster with its backends", p.Name, p.TreeProcesses)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(owed)) {
		if n := measured[owed[name]+" "+name]; n != 1 {
			issues.addf("the run's %s process %s is measured %d times, not once", owed[name], name, n)
		}
	}
	return issues
}

func stepFailureIssues(s StepRecord) []string {
	var issues issueList
	for _, failure := range s.Failures {
		issues.addf("%s: %s", stepName(s), failure.Detail)
	}
	return issues
}

func refusalsVerdict(v *judgeView, id string) ClauseVerdict {
	if v.rec.Execution.Executor != ExecutorLoad {
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "the run is an external test's, which sends none of the harness's load"}
	}
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	var issues issueList
	explained := 0.0
	for _, p := range v.phases {
		if p.Load == nil {
			issues.addf("phase %s records no load, so nothing says what of it was refused", p.Name)
			continue
		}
		for _, refusals := range []map[string]AxisRefusals{p.Load.Refused, p.Load.RefusedActions} {
			for _, what := range slices.Sorted(maps.Keys(refusals)) {
				refused := refusals[what]
				for _, status := range slices.Sorted(maps.Keys(refused.Unexplained)) {
					issues.addf("phase %s: %g of %s refused (%s) with no event to explain it", p.Name, refused.Unexplained[status], what, status)
				}
				for _, n := range refused.Explained {
					explained += n
				}
			}
		}
	}
	if v.consumer != nil && v.consumer.Missed > 0 {
		issues.addf("%d consumer samples were not answered whole within their bound", v.consumer.Missed)
	}
	for _, s := range v.steps {
		issues = append(issues, stepFailureIssues(s)...)
	}
	accepted := ""
	if v.replay != nil {
		var refused []string
		refused, accepted = replayRefusals(v.replay)
		issues = append(issues, refused...)
	}
	if len(issues) > 0 {
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues), issues: issues}
	}
	detail := fmt.Sprintf("the system refused none of the scheduled load across %d phase(s)", len(v.phases))
	if explained > 0 {
		detail = fmt.Sprintf("an event explains each refusal of the system across %d phase(s): %g, summed over the axes and the actions", len(v.phases), explained)
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: detail + accepted}
}

func replayRefusals(r *workloadReplay) (issues issueList, accepted string) {
	count := 0
	for _, status := range slices.Sorted(maps.Keys(r.Answers.ByStatus)) {
		n := r.Answers.ByStatus[status]
		if strings.HasPrefix(status, "2") {
			count += n
			continue
		}
		if status == "401" {
			n -= r.ForeignSecret.Refused
		}
		if n > 0 {
			issues.addf("%d replayed deliveries refused (%s) with nothing to explain it", n, status)
		}
	}
	accepted = fmt.Sprintf("; the listener accepted %d of %d replayed deliveries", count, r.Sent)
	if r.ForeignSecret.Refused > 0 {
		accepted += fmt.Sprintf(" and answered 401 to the %d signed with a foreign secret", r.ForeignSecret.Refused)
	}
	return issues, accepted
}

func noLossVerdict(v *judgeView, id string) ClauseVerdict {
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	// The clause of each of these faults holds its phase's losses to the ones that it planted.
	loses := slices.Concat(phasesWithFault(v, "drop_after_storage"), phasesWithFault(v, "expired_or_restored_stream"))
	var issues, unsettled issueList
	clean, undecided := 0, 0
	for _, p := range v.phases {
		if n := len(p.UnowedReceipts); n > 0 {
			first := p.UnowedReceipts[0]
			issues.addf("phase %s received %d messages that nobody was owed, %s at sequence %d by session %s the first", p.Name, n, first.Subject, first.StreamSeq, first.SessionID)
		}
		if slices.Contains(loses, p.Name) {
			continue
		}
		clean++
		for _, d := range p.LostDeliveries {
			if d.Reason != "" {
				issues.addf("phase %s names %s at sequence %d lost, and gives a reason %q that it is undecided", p.Name, d.Subject, d.StreamSeq, d.Reason)
			}
		}
		reasons := map[string]int{}
		for _, d := range p.UndecidedDeliveries {
			reasons[cmp.Or(d.Reason, "no reason")]++
		}
		for _, reason := range slices.Sorted(maps.Keys(reasons)) {
			if reason != UndecidedFollowChanging && reason != UndecidedRoleChanging {
				unsettled.addf("phase %s cannot decide %d deliveries (%s)", p.Name, reasons[reason], reason)
			}
		}
		undecided += reasons[UndecidedFollowChanging] + reasons[UndecidedRoleChanging]
		switch lost := len(p.LostDeliveries); {
		case p.Counts == nil:
			issues.addf("phase %s holds no counts", p.Name)
		case p.SettledAt == nil:
			unsettled.addf("phase %s ended before its settle: its %d lost deliveries are what was owed at its cut", p.Name, lost)
		case lost > 0 || p.Counts.Lost > 0:
			issues.addf("phase %s lost %d deliveries, and no fault planted there loses one", p.Name, max(lost, p.Counts.Lost))
		case p.Counts.Delivered+p.Counts.Absent+p.Counts.Undecided != p.Counts.Eligible:
			issues.addf("phase %s counts %d delivered, 0 lost, %d absent and %d undecided of %d owed deliveries", p.Name, p.Counts.Delivered, p.Counts.Absent, p.Counts.Undecided, p.Counts.Eligible)
		}
	}
	switch {
	case len(issues) > 0:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues), issues: issues}
	case len(unsettled) > 0:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: joinIssues(unsettled)}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("no message received that nobody was owed, and no delivery lost in the %d settled phase(s) where no planted fault loses one; %d undecided, since the listener was changing what the session follows or who holds the role", clean, undecided)}
}

func driveLossVerdict(v *judgeView) ClauseVerdict {
	verdict := noLossVerdict(v, "drives.no-loss")
	// A build that a drive alone starts serves none of the load.
	old := slices.IndexFunc(v.run.Builds, func(b BuildSpec) bool { return b.BeforeCounters && b.Drive == "" })
	if old < 0 || verdict.Status == ClausePass {
		return verdict
	}
	build := v.run.Builds[old]
	return ClauseVerdict{ID: verdict.ID, Status: ClausePass, Detail: fmt.Sprintf("not judged, since the run starts the older build %s of %s: %s", build.revision(), build.Program, verdict.Detail)}
}

func consumerReadsVerdict(v *judgeView) ClauseVerdict {
	const id = "events.consumer-reads"
	if why, absent := v.absent["consumer_reads"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	if why, absent := v.absent["cluster"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	var issues issueList
	c := v.consumer
	if c.IntervalS != 10 {
		issues.addf("the consumers are read every %vs, not every 10s", c.IntervalS)
	}
	if c.Reads == 0 || c.FirstAt == nil || c.LastAt == nil {
		issues.addf("the record holds no consumer read")
	}
	if c.Missed > 0 {
		issues.addf("%d consumer reads were missed", c.Missed)
	}
	slack := time.Duration(1.1 * c.IntervalS * float64(time.Second))
	owed := 0
	for i, p := range v.phases {
		if slack > 0 {
			owed += int(p.EndedAt.Sub(p.StartedAt) / slack)
		}
		if i == 0 && c.FirstAt != nil && c.FirstAt.After(p.StartedAt.Add(slack)) || i == len(v.phases)-1 && c.LastAt != nil && c.LastAt.Before(p.EndedAt.Add(-slack)) {
			issues.addf("the consumer reads do not span phase %s", p.Name)
		}
	}
	if c.Reads < owed {
		issues.addf("the record counts %d consumer reads, too few for one every %gs of its phases", c.Reads, c.IntervalS)
	}
	if c.MaxGapS != nil && *c.MaxGapS > 1.1*c.IntervalS {
		issues.addf("two consecutive consumer reads started %gs apart, more than 10%% over their %gs interval", *c.MaxGapS, c.IntervalS)
	}
	streams, whole := v.cluster.streamNames(), c.Reads-c.Missed
	if len(streams) == 0 {
		issues.addf("no server's /jsz lists a stream, so nothing says whose consumers the run owed")
	}
	for _, stream := range streams {
		r := c.Streams[stream]
		switch {
		case r.Reads == 0:
			issues.addf("no sample read the consumers of stream %s", stream)
		case r.FirstAt == nil || c.FirstAt == nil || !r.FirstAt.After(*c.FirstAt):
			if r.Reads < whole {
				issues.addf("%d of %d samples read the consumers of stream %s", r.Reads, whole, stream)
			}
		case c.LastAt != nil && slack > 0 && r.Reads < int(c.LastAt.Sub(*r.FirstAt)/slack):
			issues.addf("%d samples read the consumers of stream %s from %s on, too few for one every %gs", r.Reads, stream, r.FirstAt.Format(time.RFC3339Nano), c.IntervalS)
		}
	}
	switch {
	case len(issues) > 0:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues), issues: issues}
	case c.MaxGapS == nil:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: "consumer_reads holds no max_gap_s, so the reads' cadence is unknown"}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("%d reads of the consumers of each of %d streams every 10 seconds, none missed, at most %gs apart", c.Reads, len(streams), *c.MaxGapS)}
}

func r3CountIssues(in *JudgeInput, v *judgeView) []string {
	var issues issueList
	for _, p := range v.phases {
		if p.UnreadableMessages > 0 {
			issues.addf("phase %s stored %d messages that the harness could not read, so its counts leave them out", p.Name, p.UnreadableMessages)
		}
		switch c := p.Counts; {
		case c != nil && c.Stored == 0:
			issues.addf("phase %s stored no message", p.Name)
		case c != nil && !c.StorageToReceipt.sampled():
			issues.addf("phase %s holds no storage-to-receipt time", p.Name)
		}
		issues = append(issues, cached(in.cache, "counts", p.countInput(v.changes, v.run.Settle), func() []string { return p.countIssues(v.changes, v.run.Settle) })...)
	}
	return issues
}

func timingIssues(ctx context.Context, in *JudgeInput, v *judgeView) ([]string, string) {
	var issues issueList
	if len(v.phases) == 0 {
		issues.addf("the record holds no phase with individual timing observations")
	}
	requestCount, sessionCount := 0, 0
	named := map[string]int{}
	for _, p := range v.phases {
		if p.RequestAnswers != nil {
			requestCount += p.RequestAnswers.Count
		}
		a := p.Answers
		if a == nil {
			issues.addf("phase %s holds no answer times", p.Name)
		} else {
			for _, s := range []struct {
				name string
				a    AnswerSummary
			}{{"send_direct", a.SendDirect}, {"send_role", a.SendRole}, {"publish", a.Publish}, {"webhook", a.Webhook}} {
				if !s.a.sampled() {
					issues.addf("phase %s has no %s answer times", p.Name, s.name)
				}
			}
		}
		issues = append(issues, in.phaseAnswers(ctx, p).issues...)
		for _, e := range p.Events {
			if slices.ContainsFunc(sideAEvents, func(event namedWaits) bool { return event.name == e }) {
				named[e]++
			}
		}
	}
	if why, absent := v.absent["events"]; absent && len(named) > 0 {
		issues.addf("%s", why)
	}
	for _, event := range sideAEvents {
		name := event.name
		recs := v.events[name]
		if named[name] > len(recs) {
			issues.addf("the phases name %s %d time(s), the record holds %d", name, named[name], len(recs))
		}
		if named[name] > 0 {
			for i, r := range recs {
				if r.Outcome != "made" {
					issues.addf("%s[%d] reads %s", name, i, r.Outcome)
				}
			}
		}
	}
	issues = append(issues, v.eventIssues()...)
	history, historyIssues := readTimingHistory(v)
	issues = append(issues, historyIssues...)
	issues = append(issues, effectIssues(v, history)...)
	issues = append(issues, eventPlanIssues(v, history)...)
	issues = append(issues, ownMessageIssues(v, history)...)
	for i, e := range v.events["reconnect_all"] {
		if e.CurrentAgain == nil || !e.CurrentAgain.sampled() {
			issues.addf("reconnect_all[%d] holds no time until each session is current again", i)
		}
		issues = append(issues, sessionTimingIssues(ctx, in, history, "current_again", e, v.unreadBefore(e.StartedAt))...)
		if e.TimingObservations != nil {
			sessionCount += e.TimingObservations.Count
		}
	}
	for i, e := range v.events["kill_delivering_replica"] {
		if e.KilledAt == nil || e.NextDelivery == nil || !e.NextDelivery.sampled() {
			issues.addf("kill_delivering_replica[%d] holds no time from the kill to each next delivery", i)
		}
		issues = append(issues, sessionTimingIssues(ctx, in, history, "next_delivery", e, v.unreadBefore(e.StartedAt))...)
		if e.TimingObservations != nil {
			sessionCount += e.TimingObservations.Count
		}
	}
	for i, e := range v.events["kill_nats_server"] {
		if e.KilledAt == nil || e.RestartedAt == nil || e.StreamAcceptsAgainMS == nil || e.ServerServesAgainMS == nil {
			issues.addf("kill_nats_server[%d] holds no time until the stream accepts again and until the server serves again", i)
		}
	}
	for i, e := range v.events["revoke_credential"] {
		var sessions []R3RevokedSession
		if err := json.Unmarshal(e.Sessions, &sessions); err != nil || len(sessions) == 0 {
			issues.addf("revoke_credential[%d] names no revoked session", i)
		}
		issues = append(issues, lastMessageIssues(history, e, sessions, i)...)
		for _, s := range sessions {
			if m := s.LastMessageByPath; m.Direct == nil || m.Role == nil || m.Topic == nil {
				issues.addf("revoke_credential[%d] session %s has no last message on each path", i, s.SessionID)
			}
		}
	}
	return issues, fmt.Sprintf("checked %d referenced request observations across %d phase(s) and %d referenced session observations across %d reconnect(s) and %d replica kill(s), with their aggregates",
		requestCount, len(v.phases), sessionCount, len(v.events["reconnect_all"]), len(v.events["kill_delivering_replica"]))
}

func visitTimingParts(ctx context.Context, in *JudgeInput, refs *ObservationParts, visit func(string, time.Time, json.RawMessage)) []string {
	var issues issueList
	if refs == nil || refs.Count < 0 || len(refs.Parts) == 0 {
		return []string{"no individual timing observation parts"}
	}
	if in.Attempt == nil {
		return []string{"no attempt reader for individual timing observation parts"}
	}
	cited := make(map[string]ObjectRef, len(in.Record.EventParts))
	for _, ref := range in.Record.EventParts {
		cited[ref.Object] = ref
	}
	seen := map[string]bool{}
	for _, object := range refs.Parts {
		ref, ok := cited[object]
		if !ok || seen[object] {
			issues.addf("timing part %q is uncited or repeated", object)
			continue
		}
		seen[object] = true
		data, err := in.citedObject(ctx, &ref)
		if err != nil {
			issues.addf("timing part %s: %v", object, err)
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		for {
			var line struct {
				At    time.Time       `json:"at"`
				Kind  string          `json:"kind"`
				Value json.RawMessage `json:"value"`
			}
			if err := decoder.Decode(&line); errors.Is(err, io.EOF) {
				break
			} else if err != nil || line.At.IsZero() || line.Kind == "" || !presentJSON(line.Value) {
				issues.addf("timing part %s has an invalid event envelope: %v", object, err)
				break
			}
			visit(line.Kind, line.At, line.Value)
		}
	}
	return issues
}

func sameLatency(a, b LatencySummary) bool {
	equal := func(a, b *float64) bool {
		return a == nil && b == nil || a != nil && b != nil && math.Abs(*a-*b) <= 0.000001
	}
	return a.Count == b.Count && equal(a.P50MS, b.P50MS) && equal(a.P99MS, b.P99MS) && equal(a.MaxMS, b.MaxMS)
}

type phaseAnswers struct {
	issues []string
	acks   LatencySummary
	sent   []sentRequest
	own    []sentRequest // the harness's own calls beside the load
}

func requestTimings(ctx context.Context, in *JudgeInput, phase jvPhase) phaseAnswers {
	var issues issueList
	var acks []float64
	var sent, own []sentRequest
	seen, count := map[uint64]bool{}, 0
	samples, scheduled := map[string][]float64{}, map[string][]float64{}
	statuses := map[string]map[string]int{}
	for _, kind := range []string{"send_direct", "send_role", "publish", "webhook"} {
		statuses[kind] = map[string]int{}
	}
	if phase.Step == nil || phase.StartedAt.IsZero() || phase.RampEndAt.IsZero() || phase.RampEndAt.Before(phase.StartedAt) || phase.EndedAt.Before(phase.RampEndAt) {
		issues.addf("phase %s has no complete request observation boundaries", phase.Name)
	}
	partIssues := visitTimingParts(ctx, in, phase.RequestAnswers, func(kind string, writtenAt time.Time, raw json.RawMessage) {
		var answer workloadAnswer
		event := ""
		switch kind {
		case "request_answer":
			if err := json.Unmarshal(raw, &answer); err != nil {
				issues.addf("phase %s has an unreadable request answer", phase.Name)
				return
			}
		case "webhook_delivery":
			var replay struct {
				workloadAnswer
				HTTPStatus *int   `json:"status"`
				Event      string `json:"event"`
			}
			if err := json.Unmarshal(raw, &replay); err != nil {
				issues.addf("phase %s has an unreadable replay answer", phase.Name)
				return
			}
			answer, event = replay.workloadAnswer, replay.Event
			answer.Status = "transport_error"
			if replay.HTTPStatus != nil {
				answer.Status = strconv.Itoa(*replay.HTTPStatus)
			}
		default:
			return
		}
		if answer.Phase == nil || answer.Step == nil || phase.Step == nil || *answer.Phase != phase.Name || *answer.Step != *phase.Step {
			return
		}
		count++
		at := answer.At
		if kind == "webhook_delivery" {
			at = answer.StartedAt
		}
		if !writtenAt.Equal(at) {
			issues.addf("phase %s request %d has another observation's envelope time", phase.Name, answer.RequestID)
		}
		if answer.RequestID == 0 || seen[answer.RequestID] || answer.StartedAt.IsZero() || answer.At.Before(answer.StartedAt) ||
			math.Abs(float64(answer.At.Sub(answer.StartedAt))/float64(time.Millisecond)-answer.MS) > 0.001 || statuses[answer.Kind] == nil {
			issues.addf("phase %s has a duplicate or inconsistent request answer %d", phase.Name, answer.RequestID)
			return
		}
		seen[answer.RequestID] = true
		request := sentOf(answer)
		if event != "" {
			request.target = strings.TrimPrefix(deref(answer.Route), "/webhook/") + " " + event
		}
		if answer.Control {
			own = append(own, request)
		} else {
			sent = append(sent, request)
		}
		if answer.MS < 0 || !answerOutcomeValid(answer) {
			issues.addf("phase %s request %d has an invalid answer time or status: %s %q on %s",
				phase.Name, answer.RequestID, answer.Kind, answer.Status, cmp.Or(answer.Transport, answerHTTP))
		}
		window := &answerWindow{answerScope{phase.Name, *phase.Step}, phase.StartedAt, phase.RampEndAt, phase.EndedAt}
		label := window.label(answer)
		if answer.Window != label {
			issues.addf("phase %s request %d labels %s as %s", phase.Name, answer.RequestID, label, answer.Window)
		}
		if label == "steady" && !answer.Control {
			samples[answer.Kind] = append(samples[answer.Kind], answer.MS)
			statuses[answer.Kind][answer.Status]++
		}
		if ms, ok := window.sinceScheduled(answer); ok {
			scheduled[answer.Kind] = append(scheduled[answer.Kind], ms)
		}
		if label == "steady" && answer.ScheduledAt != nil && answer.Transport == answerJetStream && answer.Status == answerPubAck {
			acks = append(acks, answer.MS)
		}
	})
	issues = append(issues, partIssues...)
	if phase.RequestAnswers != nil && count != phase.RequestAnswers.Count {
		issues.addf("phase %s has %d individual request answers, cites %d", phase.Name, count, phase.RequestAnswers.Count)
	}
	if phase.Answers != nil {
		for _, entry := range []struct {
			kind string
			want AnswerSummary
		}{{"send_direct", phase.Answers.SendDirect}, {"send_role", phase.Answers.SendRole}, {"publish", phase.Answers.Publish}, {"webhook", phase.Answers.Webhook}} {
			var fromSchedule LatencySummary
			if entry.want.FromSchedule != nil {
				fromSchedule = *entry.want.FromSchedule
			}
			if !sameLatency(latencySummary(samples[entry.kind]), entry.want.LatencySummary) || !maps.Equal(statuses[entry.kind], entry.want.ByStatus) ||
				!sameLatency(latencySummary(scheduled[entry.kind]), fromSchedule) {
				issues.addf("phase %s %s aggregate differs from its individual observations", phase.Name, entry.kind)
			}
		}
	}
	return phaseAnswers{issues: issues, acks: latencySummary(acks), sent: sent, own: own}
}

type timingRegistration struct {
	SessionID        string
	ListenerInstance string
	SentAt           time.Time
	At               time.Time
	Status           int
	Err              string
}

type timingFrame struct {
	SessionID        string
	ListenerInstance string
	Subject          string
	StreamSeq        uint64
	StoredAt         time.Time
	ReceivedAt       time.Time
	ReceiptAt        *time.Time
	AnswerWord       string
	AnsweredAt       time.Time
	AnswerErr        string
}

func (f timingFrame) transcript() FrameTranscript {
	return FrameTranscript{SessionID: f.SessionID, ListenerInstance: f.ListenerInstance, Subject: f.Subject, StreamSeq: f.StreamSeq, StoredAt: f.StoredAt,
		ReceivedAt: f.ReceivedAt, ReceiptAt: f.ReceiptAt, AnswerWord: f.AnswerWord, AnsweredAt: f.AnsweredAt, AnswerErr: f.AnswerErr}
}

type timingStop struct {
	SessionID string `json:"session_id"`
	Delete    struct {
		Status     int       `json:"status"`
		AnsweredAt time.Time `json:"answered_at"`
		Err        string    `json:"error"`
	} `json:"delete"`
}

type timingPhaseHistory struct {
	phase         *jvPhase
	registrations []timingRegistration
	frames        []timingFrame
	stops         []timingStop
}

func readTimingHistory(v *judgeView) ([]timingPhaseHistory, []string) {
	last, withFrames := -1, map[answerScope]bool{}
	for _, name := range []string{"reconnect_all", "slow_recipients", "absent_recipients", "kill_delivering_replica", "rolling_restart", "kill_nats_server", "revoke_credential"} {
		for _, event := range v.events[name] {
			for i := range v.phases {
				p := &v.phases[i]
				if event.Phase != nil && event.Step != nil && p.Step != nil && p.Name == *event.Phase && *p.Step == *event.Step {
					last = max(last, i)
					withFrames[answerScope{p.Name, *p.Step}] = true
				}
			}
		}
	}
	var issues issueList
	history := make([]timingPhaseHistory, last+1)
	for i := range history {
		p, h := &v.phases[i], &history[i]
		h.phase = p
		decode := func(name string, raw json.RawMessage, out any) {
			if !presentJSON(raw) {
				issues.addf("phase %s has no readable %s timing evidence", p.Name, name)
			} else if err := json.Unmarshal(raw, out); err != nil {
				issues.addf("phase %s has unreadable %s timing evidence: %v", p.Name, name, err)
			}
		}
		decode("registration_transcripts", p.Registrations, &h.registrations)
		decode("session_stops", p.Stops, &h.stops)
		if p.Step != nil && withFrames[answerScope{p.Name, *p.Step}] {
			decode("recipient_transcripts", p.Frames, &h.frames)
		}
	}
	return history, issues
}

func phaseHistoryOf(history []timingPhaseHistory, event jvEvent) int {
	return slices.IndexFunc(history, func(h timingPhaseHistory) bool {
		return event.Phase != nil && event.Step != nil && h.phase.Step != nil && h.phase.Name == *event.Phase && *h.phase.Step == *event.Step
	})
}

func effectIssues(v *judgeView, history []timingPhaseHistory) []string {
	var issues issueList
	changed := map[string]string{}
	for _, name := range []string{"slow_recipients", "absent_recipients", "rolling_restart", "kill_nats_server", "revoke_credential"} {
		for i, event := range v.events[name] {
			h := phaseHistoryOf(history, event)
			if h < 0 {
				issues.addf("%s[%d] began at %s, in no step of the phase that it names", name, i, event.StartedAt.Format(time.RFC3339Nano))
				continue
			}
			var frames []FrameTranscript
			for _, frame := range history[h].frames {
				frames = append(frames, frame.transcript())
			}
			var found []string
			switch name {
			case "slow_recipients", "absent_recipients":
				found = recipientsIssues(name, event, frames, changed)
			case "rolling_restart":
				found = slices.Concat(successorIssues(event.Evidence, frames), restartDeliveryIssues(event, frames), restartMoveIssues(history, event))
			case "kill_nats_server":
				found = append(serverKillIssues(event.Evidence), leadershipIssues(event)...)
			case "revoke_credential":
				found = revocationIssues(event, frames)
			}
			for _, issue := range found {
				issues.addf("%s[%d] %s", name, i, issue)
			}
		}
	}
	return issues
}

func recipientsIssues(name string, event jvEvent, frames []FrameTranscript, changed map[string]string) []string {
	var issues issueList
	var stored []MovedMessage
	if err := event.Evidence.read("messages_stored", &stored); err != nil {
		issues.addf("does not show which messages it stored for its sessions: %v", err)
		return issues
	}
	each := map[string]int{}
	for _, message := range stored {
		each[message.SessionID]++
	}
	sessions := 0
	_ = json.Unmarshal(event.Sessions, &sessions)
	if sessions == 0 || len(each) != sessions {
		issues.addf("stored messages for %d of its %d sessions", len(each), sessions)
	}
	for _, id := range slices.Sorted(maps.Keys(each)) {
		key := stepKey(*event.Phase, *event.Step) + "/" + id
		if other := changed[key]; other != "" {
			issues.addf("chose session %s, which %s had chosen", id, other)
		}
		changed[key] = name
	}
	if name == "absent_recipients" {
		if received := receivedOf(stored, frames); len(received) > 0 {
			issues.addf("stored a message for each absent session, and %d received it, %s the first", len(received), received[0])
		}
		return issues
	}
	receipts, missing := slowReceipts(stored, frames)
	waits, quick := slowWaits(receipts, SlowRecipientInterval)
	single := 0
	for _, n := range each {
		if n < 2 {
			single++
		}
	}
	switch {
	case missing > 0:
		issues.addf("has no receipt of %d of its messages", missing)
	case single > 0:
		issues.addf("stored no second message for %d of its sessions", single)
	case len(quick) > 0:
		issues.addf("slowed %d of its sessions by less than %s for each receipt, %s the first", len(quick), SlowRecipientInterval, quick[0])
	case event.ReceiptWaits == nil || !sameLatency(*event.ReceiptWaits, latencySummary(waits)):
		issues.addf("records other receipt waits than its sessions' frames show")
	}
	return issues
}

func successorIssues(evidence evidenceList, frames []FrameTranscript) []string {
	var stored []MovedMessage
	if err := evidence.read("stored_after_old_process_ended", &stored); err != nil || len(stored) == 0 {
		return []string{"stored no message once its old process had ended, so nothing shows that the new one delivers"}
	}
	ended := slices.IndexFunc(evidence, func(e EventEvidence) bool { return e.Kind == "process_wait" })
	if ended < 0 || stored[0].Stored.StoredAt.Before(evidence[ended].At) {
		return []string{"does not show its old process ended before the message that only the new one can deliver"}
	}
	if len(receivedOf(stored, frames)) == 0 {
		return []string{"has no receipt of the message stored once its old process had ended"}
	}
	return nil
}

func serverKillIssues(evidence evidenceList) []string {
	var down, back struct {
		ServerID string `json:"server_id"`
	}
	if err := errors.Join(evidence.read("nats_down", &down), evidence.read("nats_back", &back)); err != nil {
		return []string{fmt.Sprintf("does not show its server down and then back: %v", err)}
	}
	if down.ServerID == "" || back.ServerID == "" || down.ServerID == back.ServerID {
		return []string{fmt.Sprintf("shows the server %q after its start and %q before its kill, not two processes", back.ServerID, down.ServerID)}
	}
	return nil
}

func revocationIssues(event jvEvent, frames []FrameTranscript) []string {
	var issues issueList
	admitted := map[string]map[string][]string{"admitted_before": {}, "admitted_after": {}}
	for _, entry := range event.Evidence {
		bySession, asked := admitted[entry.Kind]
		if !asked {
			continue
		}
		var answer struct {
			SessionID string   `json:"session_id"`
			Servers   []string `json:"servers"`
		}
		if err := json.Unmarshal([]byte(entry.Detail), &answer); err != nil {
			issues.addf("has unreadable %s evidence: %v", entry.Kind, err)
			continue
		}
		bySession[answer.SessionID] = nonNilSlice(answer.Servers)
	}
	var sessions []R3RevokedSession
	_ = json.Unmarshal(event.Sessions, &sessions)
	for _, s := range sessions {
		before, after := admitted["admitted_before"][s.SessionID], admitted["admitted_after"][s.SessionID]
		if len(before) == 0 || after == nil || len(after) > 0 {
			issues.addf("does not show that NATS admitted a credential only until its revocation: the reads show that servers %v admitted the credential of session %s before it, and servers %v after it", before, s.SessionID, after)
		}
	}
	return append(issues, cutOffIssues(event, sessions, frames)...)
}

func lastMessageIssues(history []timingPhaseHistory, event jvEvent, sessions []R3RevokedSession, index int) []string {
	var issues issueList
	h := phaseHistoryOf(history, event)
	if h < 0 {
		issues.addf("revoke_credential[%d] has no matching phase", index)
		return issues
	}
	var sent []PathMessage
	if err := event.Evidence.read("sent_on_paths", &sent); err != nil {
		issues.addf("revoke_credential[%d] does not show which path each of its messages took: %v", index, err)
	}
	paths := map[uint64]string{}
	stored := history[h].phase.StoredMessages
	for i := range stored {
		if stored[i].RecipientKind == RecipientRole {
			paths[stored[i].StreamSeq] = pathRole
		}
	}
	for _, message := range sent {
		paths[message.Stored.StreamSeq] = message.Path
	}
	latest := map[string]map[string]time.Time{}
	for _, s := range sessions {
		latest[s.SessionID] = map[string]time.Time{}
	}
	for _, frame := range history[h].frames {
		last := latest[frame.SessionID]
		if last == nil {
			continue
		}
		path := paths[frame.StreamSeq]
		if _, direct := agentSubjectSession(frame.Subject); path == "" && direct {
			path = pathDirect
		} else if path == "" {
			path = pathTopic
		}
		if frame.ReceivedAt.After(last[path]) {
			last[path] = frame.ReceivedAt
		}
	}
	for _, s := range sessions {
		recorded := map[string]*time.Time{pathDirect: s.LastMessageByPath.Direct, pathRole: s.LastMessageByPath.Role, pathTopic: s.LastMessageByPath.Topic}
		for _, path := range sessionPathNames {
			if at := recorded[path]; at != nil && !at.Equal(latest[s.SessionID][path]) {
				issues.addf("revoke_credential[%d] session %s records another last message on its %s path than its frames show", index, s.SessionID, path)
			}
		}
	}
	return issues
}

func sessionTimingIssues(ctx context.Context, in *JudgeInput, history []timingPhaseHistory, kind string, event jvEvent, unread map[string]bool) []string {
	var issues issueList
	before, current := sessionsBefore(history, event)
	var phase *jvPhase
	if current != nil {
		phase = current.phase
	}
	expected := map[string]bool{}
	for id, registration := range before {
		if kind != "next_delivery" || registration.ListenerInstance == event.InstanceID {
			expected[id] = true
		}
	}
	if phase == nil || kind == "next_delivery" && event.InstanceID == "" {
		issues.addf("%s has no matching phase or killed instance", kind)
	}
	waiting, waitingFound := waitingMessages(kind, event)
	issues = append(issues, waitingFound...)
	origin := event.ReconnectAt
	if kind == "next_delivery" {
		origin = event.KilledAt
	}
	var receipts map[faultDeliveryKey]time.Time
	var registrations []timingRegistration
	firstAnswers := map[[2]string]time.Time{}
	if current != nil {
		receipts, registrations = firstReceipts(current.frames, origin), current.registrations
		for _, answer := range current.registrations {
			key := [2]string{answer.SessionID, answer.ListenerInstance}
			first, found := firstAnswers[key]
			if answer.Status/100 == 2 && answer.Err == "" && !answer.At.Before(event.StartedAt) &&
				event.EndedAt != nil && !answer.At.After(*event.EndedAt) && (!found || answer.At.Before(first)) {
				firstAnswers[key] = answer.At
			}
		}
	}
	seen := map[string]bool{}
	var samples []float64
	missing := 0
	var moved []SessionSpec
	var again []float64
	partIssues := visitTimingParts(ctx, in, event.TimingObservations, func(lineKind string, writtenAt time.Time, raw json.RawMessage) {
		if lineKind != kind {
			return
		}
		var observation SessionTiming
		if err := json.Unmarshal(raw, &observation); err != nil {
			issues.addf("%s has an unreadable session observation", kind)
			return
		}
		if !writtenAt.Equal(observation.ThroughAt) {
			issues.addf("%s session %s has another observation's envelope time", kind, observation.SessionID)
		}
		if !observation.EventStartedAt.Equal(event.StartedAt) || observation.Phase == nil || event.Phase == nil ||
			*observation.Phase != *event.Phase || observation.Step == nil || event.Step == nil || *observation.Step != *event.Step {
			issues.addf("%s has an observation of another event or step", kind)
			return
		}
		if observation.SessionID == "" || seen[observation.SessionID] || phase == nil || !expected[observation.SessionID] {
			issues.addf("%s has a duplicate or unexpected session %q, or no matching phase", kind, observation.SessionID)
			return
		}
		seen[observation.SessionID] = true
		moved = append(moved, SessionSpec{ID: observation.SessionID, Listener: observation.ListenerInstance})
		message, waits := waiting[observation.SessionID]
		switch {
		case waits && (observation.StreamSeq == nil || *observation.StreamSeq != message.StreamSeq || observation.StoredAt == nil || !observation.StoredAt.Equal(message.StoredAt)),
			!waits && observation.StreamSeq != nil:
			issues.addf("%s session %s cites another message than the one that waited for it", kind, observation.SessionID)
		case !waits && !unread[observation.SessionID]:
			issues.addf("%s session %s had no message waiting for it, and no earlier event stopped it reading", kind, observation.SessionID)
		}
		registered, found := firstAnswers[[2]string{observation.SessionID, observation.ListenerInstance}]
		if waits && !found {
			issues.addf("%s session %s has no accepted registration at %q, the listener it was to move to", kind, observation.SessionID, observation.ListenerInstance)
		}
		if kind == "next_delivery" {
			if event.TimingObservedThroughAt == nil || !event.TimingObservedThroughAt.Equal(phase.EndedAt) || !observation.ThroughAt.Equal(phase.EndedAt) {
				issues.addf("%s session %s does not observe through step end", kind, observation.SessionID)
			}
			if waits && found && registered.Before(message.StoredAt) {
				issues.addf("%s session %s was registered again before its message was stored, so the message did not wait", kind, observation.SessionID)
			}
		} else {
			if found && !registered.After(observation.ThroughAt) && (observation.RegisteredAt == nil || !observation.RegisteredAt.Equal(registered)) {
				issues.addf("%s session %s does not name its first accepted registration", kind, observation.SessionID)
			}
			if observation.RegisteredAt != nil && origin != nil {
				again = append(again, float64(observation.RegisteredAt.Sub(*origin))/float64(time.Millisecond))
			}
			if event.EndedAt == nil || observation.ThroughAt.After(*event.EndedAt) {
				issues.addf("%s session %s has no valid observation boundary", kind, observation.SessionID)
			}
		}
		var at *time.Time
		if first, received := receipts[faultDeliveryKey{observation.SessionID, message.StreamSeq}]; waits && received && !first.After(observation.ThroughAt) {
			at = &first
		}
		if origin == nil || observation.OriginAt == nil || !observation.OriginAt.Equal(*origin) || observation.ThroughAt.Before(*origin) {
			issues.addf("%s session %s uses a different origin", kind, observation.SessionID)
		}
		if at == nil {
			if waits {
				missing++
			}
			if observation.ObservedAt != nil || observation.MS != nil {
				issues.addf("%s session %s invents a missing observation", kind, observation.SessionID)
			}
		} else if observation.ObservedAt == nil || observation.MS == nil || !observation.ObservedAt.Equal(*at) || origin == nil ||
			math.Abs(*observation.MS-float64(at.Sub(*origin))/float64(time.Millisecond)) > 0.001 {
			issues.addf("%s session %s does not time its first matching observation", kind, observation.SessionID)
		} else {
			samples = append(samples, *observation.MS)
		}
	})
	issues = append(issues, partIssues...)
	for id := range expected {
		if !seen[id] {
			issues.addf("%s has no individual sessions record for expected recipient %s", kind, id)
		}
	}
	wantCount, wantMissing, summary := event.MovedSessions, deref(event.NoDelivery), event.NextDelivery
	if kind == "current_again" {
		wantMissing, summary = event.NotCurrent, event.CurrentAgain
		_ = json.Unmarshal(event.Sessions, &wantCount)
	}
	if wantCount != len(expected) {
		issues.addf("%s reports %d sessions, registration and successful-stop history requires %d", kind, wantCount, len(expected))
	}
	issues = append(issues, inFlightIssues(kind, event, registrations, moved, origin)...)
	if kind == "current_again" && (event.RegisteredAgain == nil || !sameLatency(latencySummary(again), *event.RegisteredAgain)) {
		issues.addf("%s records other times until its sessions were registered again than they show", kind)
	}
	wantCount = len(expected)
	if event.TimingObservations == nil || len(seen) != wantCount || len(seen) != event.TimingObservations.Count {
		issues.addf("%s has %d individual sessions, want %d", kind, len(seen), wantCount)
	}
	if summary == nil || !sameLatency(latencySummary(samples), *summary) || missing != wantMissing || len(samples)+missing != len(waiting) {
		issues.addf("%s aggregate or missing count differs from its individual sessions", kind)
	}
	return issues
}

func phasesWithFault(v *judgeView, fault string) []string {
	var names []string
	for _, p := range v.run.Run.Phases {
		if p.Fault != nil && p.Fault.Fault == fault {
			names = append(names, p.Name)
		}
	}
	return names
}

func (v *judgeView) faultParams(phase string) map[string]any {
	i := slices.IndexFunc(v.run.Run.Phases, func(p RunPhase) bool { return p.Name == phase && p.Fault != nil })
	if i < 0 {
		return nil
	}
	return v.run.Run.Phases[i].Fault.Params
}

func (v *judgeView) faultPhase(fault string, r jvFault) *jvPhase {
	i := slices.IndexFunc(v.phases, func(p jvPhase) bool { return r.Phase != nil && p.Name == *r.Phase && deref(p.Fault) == fault })
	if i < 0 || !slices.Contains(phasesWithFault(v, fault), *r.Phase) {
		return nil
	}
	return &v.phases[i]
}

func (in *JudgeInput) dropVerdict(ctx context.Context, v *judgeView) ClauseVerdict {
	const id, fault = "events.drop", "drop_after_storage"
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	planted, recs := phasesWithFault(v, fault), v.faults[fault]
	if len(planted) == 0 && len(recs) == 0 {
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no drop_after_storage is planted: no delivery is dropped"}
	}
	if len(recs) != len(planted) {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%d phase(s) plant drop_after_storage, the record holds %d fault record(s)", len(planted), len(recs))}
	}
	var shown, unseen, off []string
	for i, r := range recs {
		p := v.faultPhase(fault, r)
		if p == nil {
			off = append(off, fmt.Sprintf("%s[%d] names no phase that plants it", fault, i))
			continue
		}
		if len(r.DiscardRecords) == 0 && len(p.LostDeliveries) == 0 {
			unseen = append(unseen, fmt.Sprintf("%s[%d] shows neither discarded nor lost deliveries", fault, i))
			continue
		}
		said, err := in.dropShown(ctx, v, p, r)
		if err != nil {
			off = append(off, fmt.Sprintf("%s[%d]: %v", fault, i, err))
			continue
		}
		shown = append(shown, fmt.Sprintf("%s[%d] %s", fault, i, said))
	}
	switch {
	case len(off) > 0 || len(shown) > 0 && len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: joinIssues(slices.Concat(off, unseen))}
	case len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "the planted drop shows no loss: " + joinIssues(unseen)}
	}
	return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(shown)}
}

func (in *JudgeInput) dropShown(ctx context.Context, v *judgeView, p *jvPhase, r jvFault) (string, error) {
	const fault = "drop_after_storage"
	every, err := eventCount(v.faultParams(p.Name), "every", 100)
	if err != nil {
		return "", err
	}
	cut, err := v.faultCut(p)
	if err != nil {
		return "", err
	}
	counted, err := p.recounted(v.changes, v.run.Settle)
	if err != nil {
		return "", err
	}
	cut.Eligible, cut.Forwarded = counted.owed, counted.forwarded
	if err := r.Evidence.read("stored_messages", &cut.Stored); err != nil {
		return "", err
	}
	if cut.StreamID, err = in.storedStreamID(ctx, v); err != nil {
		return "", err
	}
	comparison, err := reconcileStoredDiscards(cut, r.DiscardRecords)
	if err != nil {
		return "", err
	}
	lost, eligible, processes := len(p.LostDeliveries), comparison.Eligible, len(comparison.Processes)
	share, owed := float64(lost)/float64(max(eligible, 1)), float64(eligible)/float64(every)
	if relDiff(share, 1/float64(every)) > 0.5 {
		return "", fmt.Errorf("the independent loss of %d of %d deliveries, %.3f%%, is not within 50%% of 1/%d", lost, eligible, 100*share, every)
	}
	if math.Abs(float64(lost)-owed) > float64(processes) {
		return "", fmt.Errorf("the independent loss of %d of %d deliveries is not each %dth of them, %.2f, within one for each of the %d listener processes", lost, eligible, every, owed, processes)
	}
	answers := in.phaseAnswers(ctx, *p)
	issues := append(p.wholeStoredIssues(cut.Stored, slices.Concat(answers.sent, answers.own)), v.faultRecordIssues(ctx, fault, p, r, v.dropReads(p, r, cut.StreamID), cut)...)
	if len(issues) > 0 {
		return "", errors.New(joinIssues(issues))
	}
	return fmt.Sprintf("discarded %d identities in %d attempts and independently lost %d of %d deliveries, %.3f%% (every %d, %d listener processes)",
		comparison.Dropped, comparison.DiscardedAttempts, lost, eligible, 100*share, every, processes), nil
}

func readMetricsBodies(ctx context.Context, in *JudgeInput, reads []ListenerMetricsRead) error {
	for i := range reads {
		body, err := in.citedObject(ctx, &reads[i].Object)
		if err != nil {
			return fmt.Errorf("listener %s's /metrics body: %w", reads[i].InstanceID, err)
		}
		reads[i].Body = body
	}
	return nil
}

func countAtSendWindow(ctx context.Context, in *JudgeInput, v *judgeView, r jvFault) (CountAtSendObservation, error) {
	var none CountAtSendObservation
	p := v.faultPhase("count_at_send", r)
	if p == nil {
		return none, errors.New("names no phase that plants it")
	}
	var start, after []ListenerMetricsRead
	if err := errors.Join(r.Evidence.read("metrics_"+metricsStart, &start), r.Evidence.read("metrics_"+metricsAfter, &after)); err != nil {
		return none, fmt.Errorf("holds no /metrics reads of its measured window: %w", err)
	}
	for _, read := range start {
		if read.AskedAt.Before(p.RampEndAt) {
			return none, fmt.Errorf("reads listener %s's /metrics at %s, before its measured window begins at %s", read.InstanceID, read.AskedAt.Format(time.RFC3339Nano), p.RampEndAt.Format(time.RFC3339Nano))
		}
	}
	instances, programOf := startedGenerations(v.run)
	for _, instance := range instances {
		if programOf[instance] == programListener && !slices.ContainsFunc(start, func(read ListenerMetricsRead) bool { return read.InstanceID == instance }) {
			return none, fmt.Errorf("holds no /metrics read of listener %s", instance)
		}
	}
	if p.Counts == nil || p.Counts.Absent == 0 {
		return none, errors.New("owes no delivery to an absent recipient in its phase")
	}
	if err := errors.Join(readMetricsBodies(ctx, in, start), readMetricsBodies(ctx, in, after)); err != nil {
		return none, err
	}
	var frames []FrameTranscript
	if err := json.Unmarshal(p.Frames, &frames); err != nil {
		return none, fmt.Errorf("recipient transcripts: %w", err)
	}
	if err := v.absentShareIssue(p, r, frames); err != nil {
		return none, err
	}
	observations, err := observeCountWindow(start, after, frames)
	return sumCountWindow(observations), err
}

func countAtSendVerdict(ctx context.Context, in *JudgeInput, v *judgeView) ClauseVerdict {
	const id = "events.count-at-send"
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	planted, recs := phasesWithFault(v, "count_at_send"), v.faults["count_at_send"]
	if len(planted) == 0 && len(recs) == 0 {
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no count_at_send is planted"}
	}
	if len(recs) != len(planted) {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%d phase(s) plant count_at_send, the record holds %d fault record(s)", len(planted), len(recs))}
	}
	var issues issueList
	for i, r := range recs {
		window, err := countAtSendWindow(ctx, in, v, r)
		if err != nil {
			return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("count_at_send[%d] %v", i, err)}
		}
		if !window.PositiveExcess {
			issues.addf("count_at_send[%d] counts %d delivered against %d distinct receipts in its measured window: no excess", i, window.DeliveredDelta, window.DistinctReceipts)
			continue
		}
		if off := in.countRecordIssues(ctx, v, r); len(off) > 0 {
			return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("count_at_send[%d]: %s", i, joinIssues(off))}
		}
	}
	if len(issues) > 0 {
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues), issues: issues}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("each of %d count_at_send fault(s) counts delivered above the distinct receipts of its measured window", len(recs))}
}

func (in *JudgeInput) storeFaultShown(ctx context.Context, v *judgeView, name string, r jvFault) (agree bool, missing string, err error) {
	p := v.faultPhase(name, r)
	if p == nil {
		return false, "", errors.New("names no phase that plants it")
	}
	cut, err := v.faultCut(p)
	if err != nil {
		return false, "", err
	}
	reads := storeFaultReads{registrations: cut.Registrations, frames: cut.Frames}
	if err := errors.Join(r.Evidence.read("fault_act", &reads.act), r.Evidence.read("committed_read", &reads.committed)); err != nil {
		return false, "", fmt.Errorf("does not hold the sender's calls, the transcripts and the committed effect: %w", err)
	}
	if len(reads.act.Sends) == 0 || reads.committed.At.IsZero() {
		return false, "", errors.New("does not hold the sender's calls and the committed effect")
	}
	receipts := faultReceipts(reads.frames, slices.Concat(reads.act.Stored, reads.committed.Copies), reads.act.Target)
	o, _ := observeStoreFault(name, reads.act, reads.committed, receipts, reads.frames, reads.registrations)
	if agree, missing = compareStoreFault(name, o); missing != "" {
		return agree, missing, nil
	}
	if issues := append(in.storeFaultIssues(ctx, v, name, p, r, reads), v.faultRecordIssues(ctx, name, p, r, reads.context(name), cut)...); len(issues) > 0 {
		return agree, "", errors.New(joinIssues(issues))
	}
	return agree, "", nil
}

func (in *JudgeInput) storeFaultsVerdict(ctx context.Context, v *judgeView) ClauseVerdict {
	const id = "events.drive-faults"
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	var shown, unseen, off issueList
	for _, fault := range storeFaults {
		name := fault.name
		planted, recs := phasesWithFault(v, name), v.faults[name]
		if len(recs) != len(planted) {
			off.addf("%d phase(s) plant %s, the record holds %d fault record(s)", len(planted), name, len(recs))
		}
		for i, r := range recs {
			agree, missing, err := in.storeFaultShown(ctx, v, name, r)
			switch {
			case err != nil:
				off.addf("%s[%d] %v", name, i, err)
			case missing == "":
				shown.addf("%s[%d] shows its fault (the three observations agree: %v)", name, i, agree)
			default:
				unseen.addf("%s[%d] does not show its fault: %s", name, i, missing)
			}
		}
	}
	switch {
	case len(off) > 0 || len(shown) > 0 && len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: joinIssues(slices.Concat(off, unseen, shown))}
	case len(shown) == 0 && len(unseen) == 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no F-envoy-64 store fault is planted"}
	case len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: joinIssues(unseen)}
	}
	return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(shown)}
}

const (
	raftGroupTolerance = 0.01
	raftGroupChurn     = 5
)

func stepName(s StepRecord) string {
	return fmt.Sprintf("step %s/%d (%vx)", s.Phase, s.Index, s.LoadFactor)
}

func (v *judgeView) stepReadIssues() []string {
	issues := issueList(v.stepIssues())
	for _, s := range v.steps {
		issues = append(issues, v.stepServerIssues(s)...)
		for i := range s.Servers {
			sv := &s.Servers[i]
			if len(sv.JSZPages) == 0 {
				issues.addf("%s server %s: no /jsz page", stepName(s), sv.Server)
			}
			for at, read := range stepReads(sv) {
				if !readDone(*read) {
					issues.addf("%s server %s: its read %d is not complete: %s", stepName(s), sv.Server, at, cmp.Or(deref(read.Error), "no stored object"))
				}
			}
			if sv.MemoryCurrentBytes == nil || len(sv.MemoryStatValues) == 0 {
				issues.addf("%s server %s: no memory.current or memory.stat values", stepName(s), sv.Server)
			}
		}
	}
	return issues
}

func (v *judgeView) stepLoadIssue(s StepRecord, owed []owedStep) string {
	i := slices.IndexFunc(v.phases, func(p jvPhase) bool { return p.Name == s.Phase && p.Step != nil && *p.Step == s.Index })
	if i < 0 {
		return "has no phase record"
	}
	p := v.phases[i]
	if issue := p.loadIssue(); issue != "" {
		return issue
	}
	if j := slices.IndexFunc(owed, func(o owedStep) bool { return o.phase.Name == s.Phase && o.index == s.Index }); j >= 0 {
		if issues := owed[j].loadIssues(p); len(issues) > 0 {
			return "is no load point: " + strings.Join(issues, "; ")
		}
	}
	return ""
}

func judgeMemory(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	var out verdictList
	steps := []string{"steps"}
	out.from(v, "memory.points", []string{"steps", "phases"}, func() ([]string, string) {
		var factors []float64
		var short issueList
		owed := owedSteps(v.run)
		for _, s := range v.steps {
			if issue := v.stepLoadIssue(s, owed); issue != "" {
				short.addf("%s %s", stepName(s), issue)
				continue
			}
			if !slices.Contains(factors, s.LoadFactor) {
				factors = append(factors, s.LoadFactor)
			}
		}
		issues := issueList(append(v.phaseIssues(), v.stepIssues()...))
		if len(factors) < 5 {
			issues.addf("the run has %d load points, fewer than 5", len(factors))
		}
		for _, factor := range []float64{1, 10} {
			if !slices.Contains(factors, factor) {
				issues.addf("the run has no load point at %v times", factor)
			}
		}
		if len(issues) > 0 {
			return append(issues, short...), ""
		}
		said := fmt.Sprintf("%d load points: %v", len(factors), factors)
		if v.cluster != nil && v.cluster.StoreVolume != nil && v.cluster.StoreVolume.FasterThanProduction {
			disk := v.cluster.StoreVolume
			said += fmt.Sprintf(", on disks of %g operations a second where production's servers do %g, so they are no points that production is shown to carry", disk.IOPerS, disk.ProductionIOPerS)
		}
		return nil, strings.Join(append([]string{said}, short...), "; ")
	})
	out.from(v, "memory.complete", steps, func() ([]string, string) {
		return v.stepReadIssues(), fmt.Sprintf("each of %d steps holds every read of each server", len(v.steps))
	})
	out.from(v, "memory.window", steps, func() ([]string, string) {
		var issues issueList
		for _, s := range v.steps {
			var first, last time.Time
			complete := true
			for i := range s.Servers {
				for _, read := range stepReads(&s.Servers[i]) {
					if first.IsZero() || read.StartedAt.Before(first) {
						first = read.StartedAt
					}
					switch {
					case read.CompletedAt == nil:
						complete = false
					case read.CompletedAt.After(last):
						last = *read.CompletedAt
					}
				}
			}
			switch {
			case !complete:
				issues.addf("%s: a read never completed, so its reads hold no 5-second window", stepName(s))
			case last.Sub(first) > stepReadSpan:
				issues.addf("%s: its reads span %v, more than 5 seconds", stepName(s), last.Sub(first))
			}
			issues = append(issues, stepFailureIssues(s)...)
		}
		return issues, "each step's reads lie within 5 seconds of each other"
	})
	out.from(v, "memory.heap-default", steps, func() ([]string, string) {
		var issues issueList
		for _, s := range v.steps {
			for _, sv := range s.Servers {
				switch h, d := sv.HeapProfile.Object, sv.HeapDebug1.Object; {
				case h == nil:
					issues.addf("%s server %s: no heap profile in its default form", stepName(s), sv.Server)
				case d != nil && h.Object == d.Object:
					issues.addf("%s server %s: the default heap profile is its debug=1 object", stepName(s), sv.Server)
				}
			}
		}
		return issues, "each server's heap profile in its default form at each step"
	})
	out.from(v, "memory.raft-groups", steps, func() ([]string, string) {
		var issues issueList
		for _, s := range v.steps {
			for _, sv := range s.Servers {
				i := slices.IndexFunc(sv.RaftzAccounts, func(a AccountRaftRead) bool { return a.Account == AccountENVOY })
				switch {
				case i < 0:
					issues.addf("%s server %s: no Raft groups of the account %s", stepName(s), sv.Server, AccountENVOY)
				case sv.RaftzAccounts[i].Groups == nil || *sv.RaftzAccounts[i].Groups == 0:
					issues.addf("%s server %s: its /raftz lists no group of the account %s", stepName(s), sv.Server, AccountENVOY)
				default:
					listed, named := float64(*sv.RaftzAccounts[i].Groups), float64(sv.RaftzAccounts[i].Replicated)
					if math.Abs(listed-named) > max(raftGroupTolerance*named, raftGroupChurn) {
						issues.addf("%s server %s: its /raftz lists %g groups of the account %s, and its /jsz %g replicated streams and consumers", stepName(s), sv.Server, listed, AccountENVOY, named)
					}
				}
			}
		}
		return issues, "each server's /raftz lists the Raft group of each replicated stream and consumer its /jsz names"
	})
	out.from(v, "memory.memstats", steps, func() ([]string, string) {
		var issues issueList
		for _, s := range v.steps {
			for _, sv := range s.Servers {
				for _, issue := range in.memStatsIssues(ctx, sv) {
					issues.addf("%s server %s: %s", stepName(s), sv.Server, issue)
				}
			}
		}
		return issues, "each server's stored debug=1 profile at each step ends with the # runtime.MemStats section the record holds, whose Sys is the sum of its parts"
	})
	out.from(v, "memory.no-audit", steps, func() ([]string, string) {
		var issues issueList
		if v.audit != nil {
			issues.addf("the run holds audit connections: it is the audit run")
		}
		for _, s := range v.steps {
			if s.IncludingAuditAdvisories {
				issues.addf("%s is marked as including the audit advisories", stepName(s))
			}
			for _, sv := range s.Servers {
				for _, account := range clusterAccounts(v.run) {
					if !slices.ContainsFunc(sv.AdvisorySubscribers, func(a AdvisorySubscriberRead) bool { return a.Account == account }) {
						issues.addf("%s server %s: no /subsz read of $JS.EVENT.ADVISORY.API in account %s", stepName(s), sv.Server, account)
					}
				}
				for _, a := range sv.AdvisorySubscribers {
					switch {
					case !readDone(a.Read) || a.Subscriptions == nil:
						issues.addf("%s server %s: no complete /subsz read of account %s", stepName(s), sv.Server, a.Account)
					case *a.Subscriptions > 0:
						issues.addf("%s server %s: account %s has %d subscribers to $JS.EVENT.ADVISORY.API", stepName(s), sv.Server, a.Account, *a.Subscriptions)
					}
				}
			}
		}
		return issues, "no step of the run has a subscriber to $JS.EVENT.ADVISORY.API"
	})
	out.from(v, "memory.latencies", steps, func() ([]string, string) {
		var issues issueList
		for _, s := range v.steps {
			if !s.PublishAck.sampled() || !s.Fetch.sampled() {
				issues.addf("%s holds no publish-acknowledgement or fetch latency", stepName(s))
			}
		}
		return issues, "each step's publish-acknowledgement and fetch latency"
	})
	return out, nil
}

func stepKey(phase string, index int) string { return fmt.Sprintf("%s/%d", phase, index) }

func judgeAPIAudit(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	var out verdictList
	audit := []string{"audit"}
	out.from(v, "audit.same-schedule", []string{"audit", "steps", "phases", "events"}, func() ([]string, string) {
		issues := issueList(slices.Concat(v.profileRunIssues(), v.stepIssues(), v.eventIssues(), in.memoryScheduleIssues()))
		var owed, tallied []string
		for _, s := range owedSteps(v.run) {
			owed = append(owed, s.name())
		}
		for _, s := range v.audit.Steps {
			tallied = append(tallied, stepKey(s.Phase, s.Index))
		}
		if !slices.Equal(owed, tallied) {
			issues.addf("the audit tallies the steps %v, and the run file states %v", tallied, owed)
		}
		return issues, fmt.Sprintf("the audit tallies each of the %d steps of its run file, each a step of %s", len(owed), memoryRunFile)
	})
	firstRead := map[string]time.Time{}
	if v.audit != nil {
		for _, q := range v.audit.QuietPoint {
			if t, ok := firstRead[q.Server]; !ok || q.startedAt().Before(t) {
				firstRead[q.Server] = q.startedAt()
			}
		}
	}
	out.from(v, "audit.readiness", audit, func() ([]string, string) {
		var issues issueList
		for _, server := range jobServers {
			for _, account := range clusterAccounts(v.run) {
				i := slices.IndexFunc(v.audit.Readiness, func(r AuditReadinessRecord) bool { return r.Server == server && r.Account == account })
				if i < 0 {
					issues.addf("no /subsz readiness read of server %s in account %s", server, account)
					continue
				}
				r := v.audit.Readiness[i]
				switch first, ok := firstRead[server]; {
				case !r.Listed:
					issues.addf("server %s's /subsz of account %s does not list the audit connection", server, account)
				case !readDone(r.Read):
					issues.addf("server %s's /subsz of account %s did not complete", server, account)
				case ok && r.Read.CompletedAt.After(first):
					issues.addf("server %s's /subsz of account %s completed after its first /varz read", server, account)
				}
			}
		}
		return issues, "before the first /varz read, each server's /subsz of each account lists its audit connection"
	})
	markers := map[string]*time.Time{}
	if v.audit != nil {
		for _, d := range v.audit.Drain {
			markers[d.Server] = d.Marker.ReceivedAt
		}
	}
	out.from(v, "audit.pinned", []string{"audit", "cluster"}, func() ([]string, string) {
		var issues issueList
		ids := map[string]string{}
		for _, s := range v.cluster.Servers {
			ids[s.Name] = s.ServerID
		}
		connected := make([]string, 0, len(v.audit.Connections))
		for _, c := range v.audit.Connections {
			connected = append(connected, c.Server)
			if want := ids[c.Server]; c.ServerID == "" || c.ServerID != want {
				issues.addf("the audit connection to %s reached server id %q, not %q", c.Server, c.ServerID, want)
			}
			if !slices.Equal(c.Subscriptions, []string{">"}) {
				issues.addf("the audit connection to %s holds the subscriptions %v, not the one >", c.Server, c.Subscriptions)
			}
			if c.DisconnectedAt != nil {
				if m := markers[c.Server]; m == nil || c.DisconnectedAt.Before(*m) {
					issues.addf("the audit connection to %s disconnected before its marker", c.Server)
				}
			}
		}
		issues = append(issues, v.serverIssues("the list of audit connections", connected)...)
		return issues, "one audit connection to each server, which stays on it with its one subscription"
	})
	out.from(v, "audit.quiet", []string{"audit", "programs"}, func() ([]string, string) {
		issues := issueList(v.startedIssues())
		var firstProgram time.Time
		for _, p := range v.programs {
			if firstProgram.IsZero() || p.StartedAt.Before(firstProgram) {
				firstProgram = p.StartedAt
			}
		}
		for _, server := range jobServers {
			i := slices.IndexFunc(v.audit.QuietPoint, func(q AuditQuietRecord) bool { return q.Server == server })
			if i < 0 {
				issues.addf("server %s has no quiet-point read", server)
				continue
			}
			q := v.audit.QuietPoint[i]
			if q.APIInflight != nil && *q.APIInflight != 0 {
				issues.addf("server %s's quiet-point read shows api.inflight %d", server, *q.APIInflight)
			}
			if q.readAt().After(firstProgram) {
				issues.addf("server %s's quiet-point read follows the first program's start", server)
			}
			if at := v.audit.StreamConsumerStartedAt; at != nil && q.readAt().After(*at) {
				issues.addf("server %s's quiet-point read follows the start of the harness's own stream consumer", server)
			}
		}
		if v.audit.StreamConsumerStartedAt == nil {
			issues.addf("the record does not say when the harness's own stream consumer started")
		}
		return issues, "each server's first /varz read is at a quiet point, before the harness's own stream consumer and any program starts"
	})
	drainOf := func(server string) (AuditDrainRecord, bool) {
		i := slices.IndexFunc(v.audit.Drain, func(d AuditDrainRecord) bool { return d.Server == server })
		if i < 0 {
			return AuditDrainRecord{}, false
		}
		return v.audit.Drain[i], true
	}
	out.from(v, "audit.drain", []string{"audit", "programs"}, func() ([]string, string) {
		var issues issueList
		for _, server := range jobServers {
			d, ok := drainOf(server)
			if !ok {
				issues.addf("server %s has no drain", server)
				continue
			}
			if d.TimedOut {
				issues.addf("server %s's drain timed out", server)
			}
			if len(d.EqualReads) < 2 {
				issues.addf("server %s's drain has %d reads, not two", server, len(d.EqualReads))
				continue
			}
			first, last := d.EqualReads[0], d.EqualReads[len(d.EqualReads)-1]
			if first.APITotal != last.APITotal {
				issues.addf("server %s's api.total moved from %d to %d across its drain", server, first.APITotal, last.APITotal)
			}
			if last.Now.Sub(first.Now) < 10*time.Second {
				issues.addf("server %s's equal drain reads lie %v apart, under 10 seconds", server, last.Now.Sub(first.Now))
			}
			for _, p := range d.EqualReads {
				if p.APIInflight != nil && *p.APIInflight != 0 {
					issues.addf("server %s's drain read shows api.inflight %d", server, *p.APIInflight)
				}
			}
			switch sys := d.SystemVarz; {
			case sys.AnsweredAt == nil || sys.APITotal == nil:
				issues.addf("server %s has no system-account /varz answer", server)
			case sys.RequestedAt.Before(last.readAt()) || sys.AnsweredAt.Before(sys.RequestedAt):
				issues.addf("server %s's system-account /varz was asked at %s and answered at %s, not after its last equal read at %s", server,
					sys.RequestedAt.Format(time.RFC3339Nano), sys.AnsweredAt.Format(time.RFC3339Nano), last.readAt().Format(time.RFC3339Nano))
			case *sys.APITotal < last.APITotal:
				issues.addf("server %s's system-account answer reads api.total %d, below its drain's %d", server, *sys.APITotal, last.APITotal)
			}
			for _, p := range v.programs {
				if p.EndedAt == nil || p.EndedAt.After(first.startedAt()) {
					issues.addf("server %s's drain began at %s, and the record does not show that %s %s had ended", server, first.startedAt().Format(time.RFC3339Nano), p.Program, p.InstanceID)
				}
			}
		}
		return issues, "each server's two equal api.total reads 10 seconds apart and its system-account answer, its last read"
	})
	out.from(v, "audit.marker", audit, func() ([]string, string) {
		var issues issueList
		for _, server := range jobServers {
			d, ok := drainOf(server)
			m := d.Marker
			switch {
			case !ok || m.PublishedAt == nil || m.ReceivedAt == nil:
				issues.addf("server %s's subscription took no marker", server)
			case m.ReceivedAt.Before(*m.PublishedAt):
				issues.addf("server %s's marker arrived before it was published", server)
			case d.SystemVarz.AnsweredAt != nil && m.PublishedAt.Before(*d.SystemVarz.AnsweredAt):
				issues.addf("server %s's marker was published before its system-account answer", server)
			}
		}
		return issues, "each server's tally closes at its marker, after its system-account answer"
	})
	out.from(v, "audit.dimensions", audit, func() ([]string, string) {
		var issues issueList
		for _, s := range v.audit.Steps {
			at, t := "step "+stepKey(s.Phase, s.Index), s.Tally
			unnamed := tallySum(t.UnnamedOtherKinds)
			for _, by := range []struct {
				what string
				sum  int64
			}{{"API subject", tallySum(t.ByOperation) + tallySum(t.UnknownSubjects)}, {"client", tallySum(t.ByClient) + t.NoClient + unnamed}, {"server", tallySum(t.ByServer)}, {"account", tallySum(t.ByAccount)}} {
				if by.sum != s.Advisories {
					issues.addf("%s tallies %d of its %d advisories by %s", at, by.sum, s.Advisories, by.what)
				}
			}
			for _, sv := range s.Servers {
				if n, held := t.ByServer[sv.Server]; !held || n != sv.Advisories {
					issues.addf("%s tallies %d advisories of server %s, whose reads bound %d", at, t.ByServer[sv.Server], sv.Server, sv.Advisories)
				}
			}
		}
		return issues, "each step's advisories tallied by API subject, client name, server and account, with no client and accounts without JetStream apart"
	})
	out.from(v, "audit.programs", []string{"audit", "programs"}, func() ([]string, string) {
		issues := issueList(v.startedIssues())
		seen, used := map[string][]string{}, map[string]string{}
		for name, kind := range harnessAuditClients(jobServers, true) {
			used[name] = kind
		}
		for _, p := range v.programs {
			seen[p.InstanceID] = p.ConnectionNames
			for _, name := range p.ConnectionNames {
				used[name] = p.InstanceID
			}
		}
		called := map[string]bool{}
		advisories := int64(0)
		for _, s := range v.audit.Steps {
			at, t := "step "+stepKey(s.Phase, s.Index), s.Tally
			advisories += s.Advisories
			for _, name := range slices.Sorted(maps.Keys(t.ByClient)) {
				if used[name] == "" && !isSessionConnection(name) {
					issues.addf("%s tallies calls of the client %q, a name that no program and no part of the harness uses", at, name)
				}
			}
			if len(t.UnnamedOtherKinds) > 0 {
				issues.addf("%s tallies calls of connections with no name: %v", at, t.UnnamedOtherKinds)
			}
			for _, id := range slices.Sorted(maps.Keys(t.ByProgram)) {
				called[id] = true
				for _, name := range slices.Sorted(maps.Keys(t.ByProgram[id])) {
					if !slices.Contains(seen[id], name) {
						issues.addf("%s tallies calls of %s under %q, and the program map's connection names of it are %q", at, id, name, seen[id])
					}
				}
			}
		}
		if advisories == 0 {
			return issues, "the steps tally no advisory, so none under a name its program does not use"
		}
		instances, _ := startedGenerations(v.run)
		for _, instance := range instances {
			if !called[instance] {
				issues.addf("no step tallies a call of %s", instance)
			}
		}
		return issues, "each program's calls appear under a name that program uses and the servers listed its connection by"
	})
	out.from(v, "audit.no-next", audit, func() ([]string, string) {
		var issues issueList
		for _, s := range v.audit.Steps {
			if s.Tally.NextPulls > 0 {
				issues.addf("step %s/%d tallies %d $JS.API.CONSUMER.MSG.NEXT. pulls", s.Phase, s.Index, s.Tally.NextPulls)
			}
		}
		return issues, "no $JS.API.CONSUMER.MSG.NEXT. pull is in the tally"
	})
	out.from(v, "audit.step-volume", audit, func() ([]string, string) {
		var issues issueList
		counted, whose := v.audit.Steps, "each step"
		if in.CopyOf != nil {
			original := readJudgeView(&JudgeInput{Record: in.CopyOf, Run: in.Run}).audit
			if original == nil || !slices.EqualFunc(original.Steps, v.audit.Steps, sameAuditReads) {
				issues.addf("its servers' /varz reads are not those of run %s, so it is no copy of that record, and its minimum is not read from it", in.CopyOf.RunID)
				return issues, ""
			}
			counted, whose = original.Steps, "each step of run "+in.CopyOf.RunID+", whose record this one was changed from,"
		}
		for _, s := range counted {
			if s.Advisories < auditMinimumAdvisories {
				issues.addf("step %s/%d holds %d advisories, fewer than %d", s.Phase, s.Index, s.Advisories, auditMinimumAdvisories)
			}
		}
		return issues, whose + " holds at least 2,000 advisories"
	})
	out.from(v, "audit.step-total", audit, func() ([]string, string) {
		var issues issueList
		for _, s := range v.audit.Steps {
			var delta, advisories int64
			names := make([]string, 0, len(s.Servers))
			for _, sv := range s.Servers {
				d := sv.Second.APITotal - sv.First.APITotal
				if d != sv.APITotalDelta {
					twice := ""
					if sv.APITotalDelta == 2*d {
						twice = ": twice as many"
					}
					issues.addf("step %s/%d server %s: api.total moved %d between its reads, the record says %d%s", s.Phase, s.Index, sv.Server, d, sv.APITotalDelta, twice)
				}
				names = append(names, sv.Server)
				delta += d
				advisories += sv.Advisories
			}
			issues = append(issues, v.serverIssues("the tally of step "+stepKey(s.Phase, s.Index), names)...)
			if delta != s.APITotalDelta || advisories != s.Advisories {
				issues.addf("step %s/%d: its servers sum to %d advisories and %d calls, the step says %d and %d", s.Phase, s.Index, advisories, delta, s.Advisories, s.APITotalDelta)
			}
			if r := ratioOf(advisories, delta); r > auditStepTolerance {
				issues.addf("step %s/%d: %d advisories against %d calls differ by %.2f%%, beyond 5%%", s.Phase, s.Index, advisories, delta, 100*r)
			}
		}
		return append(issues, noJetStreamIssues(in, v)...), "each step's advisories equal the change of api.total within 5%, and those of the account without JetStream are tallied apart"
	})
	out.from(v, "audit.whole-total", audit, func() ([]string, string) {
		var issues issueList
		w := v.audit.WholeRun
		var delta, tallied int64
		for _, server := range jobServers {
			i := slices.IndexFunc(v.audit.QuietPoint, func(q AuditQuietRecord) bool { return q.Server == server })
			d, drained := drainOf(server)
			if i < 0 || !drained || d.SystemVarz.APITotal == nil {
				issues.addf("server %s has no first and last read to bound the whole run", server)
				continue
			}
			delta += *d.SystemVarz.APITotal - v.audit.QuietPoint[i].APITotal
		}
		for _, s := range v.audit.Steps {
			tallied += s.Advisories
		}
		if delta != w.APITotalDelta || w.Advisories < tallied {
			issues.addf("the servers' first and last reads lie %d calls apart and the steps tally %d advisories, and the record says %d and %d for the whole run", delta, tallied, w.APITotalDelta, w.Advisories)
		}
		if r := ratioOf(w.Advisories, delta); r > auditWholeRunTolerance {
			issues.addf("the whole run's %d advisories against %d calls differ by %.3f%%, beyond 1%%", w.Advisories, delta, 100*r)
		}
		return issues, fmt.Sprintf("the whole run's %d advisories equal the change of api.total within 1%%", w.Advisories)
	})
	out.from(v, "audit.no-drop", audit, func() ([]string, string) {
		var issues issueList
		for _, c := range v.audit.Connections {
			if c.Dropped > 0 || c.SlowConsumerEvents > 0 {
				issues.addf("the audit connection to %s dropped %d messages with %d slow-consumer events", c.Server, c.Dropped, c.SlowConsumerEvents)
			}
			if c.Unparsed > 0 {
				issues.addf("the audit connection to %s took %d messages that do not read", c.Server, c.Unparsed)
			}
		}
		return issues, "no audit connection dropped a message, took one that does not read or saw a slow-consumer event"
	})
	out.from(v, "audit.cost-reads", []string{"audit", "steps"}, func() ([]string, string) {
		issues := issueList(v.stepReadIssues())
		for _, s := range v.steps {
			if !s.IncludingAuditAdvisories {
				issues.addf("%s is not marked as including the audit advisories", stepName(s))
			}
			issues = append(issues, stepFailureIssues(s)...)
		}
		return issues, fmt.Sprintf("the run's %d R4 steps are marked including_audit_advisories, apart from h-v-memory's", len(v.steps))
	})
	out.from(v, "audit.hold-each", audit, func() ([]string, string) {
		if len(v.audit.Holds) != 1 {
			return []string{fmt.Sprintf("the receive paths of %d servers held advisories, not of one", len(v.audit.Holds))}, ""
		}
		var issues issueList
		h := v.audit.Holds[0]
		if h.Held == 0 || h.Held != h.Advisories {
			issues.addf("server %s's receive path held %d of its %d advisories, not each", h.Server, h.Held, h.Advisories)
		}
		if h.ShortestS < auditHoldEach.Seconds() {
			issues.addf("server %s's receive path held an advisory for %.3fs, under %v", h.Server, h.ShortestS, auditHoldEach)
		}
		return issues, fmt.Sprintf("server %s's receive path held each of its %d advisories, for %.3fs to %.3fs", h.Server, h.Advisories, h.ShortestS, h.LongestS)
	})
	out.from(v, "audit.hold-last", audit, func() ([]string, string) {
		var held []AuditDrainRecord
		for _, d := range v.audit.Drain {
			if d.HeldAdvisories > 0 {
				held = append(held, d)
			}
		}
		if len(held) != 1 {
			return []string{fmt.Sprintf("%d servers' last advisories were held past their system-account answer, not one's", len(held))}, ""
		}
		var issues issueList
		d, run := held[0], v.audit.WholeRun.Advisories
		if 100*d.HeldAdvisories < auditHoldLastPercent*run {
			issues.addf("server %s's receive path held %d of the run's %d advisories, under %d%%", d.Server, d.HeldAdvisories, run, auditHoldLastPercent)
		}
		answered, taken := d.SystemVarz.AnsweredAt, d.Marker.ReceivedAt
		if answered == nil || taken == nil {
			issues.addf("server %s has no system-account answer and marker to time its hold by", d.Server)
			return issues, ""
		}
		if after := taken.Sub(*answered); after < auditHoldLast {
			issues.addf("server %s's marker, behind its held advisories, was taken %v after its system-account answer, under %v", d.Server, after, auditHoldLast)
		}
		return issues, fmt.Sprintf("server %s's receive path held its last %d of the run's %d advisories until %v after its system-account answer", d.Server, d.HeldAdvisories, run, taken.Sub(*answered))
	})
	if v.audit != nil {
		out.failTally(v.audit, in.CopyOf != nil)
	}
	return out, nil
}

func tallySum(counts map[string]int64) (sum int64) {
	for _, n := range counts {
		sum += n
	}
	return sum
}

func sameAuditReads(a, b AuditStepRecord) bool {
	same := func(x, y AuditVarzPoint) bool { return x.Now.Equal(y.Now) && x.APITotal == y.APITotal }
	return a.Phase == b.Phase && a.Index == b.Index && slices.EqualFunc(a.Servers, b.Servers, func(x, y AuditStepServer) bool {
		return x.Server == y.Server && same(x.First, y.First) && same(x.Second, y.Second)
	})
}

const (
	auditHoldEach        = 3 * time.Second
	auditHoldLast        = 30 * time.Second
	auditHoldLastPercent = 3
)

const auditUnownedFailures = "audit.no-drop"

var auditFailureClauses = map[string]string{
	auditFailReadiness:      "audit.readiness",
	auditFailQuiet:          "audit.quiet",
	auditFailRead:           "audit.step-total",
	auditFailVolume:         "audit.step-volume",
	auditFailTotal:          "audit.step-total",
	auditFailNextPull:       "audit.no-next",
	auditFailUnknownClient:  "audit.programs",
	auditFailUnknownSubject: "audit.dimensions",
	auditFailUnparsed:       "audit.no-drop",
	auditFailDropped:        "audit.no-drop",
	auditFailDisconnected:   "audit.pinned",
	auditFailSubscriptions:  "audit.pinned",
	auditFailConnection:     "audit.pinned",
	auditFailShutdown:       "audit.drain",
	auditFailDrain:          "audit.drain",
	auditFailSystemVarz:     "audit.drain",
	auditFailMarker:         "audit.marker",
	auditFailWholeRun:       "audit.whole-total",
}

func (l verdictList) failTally(audit *AuditRecord, copied bool) {
	issues := map[string]issueList{}
	add := func(kind, detail string) {
		clause := cmp.Or(auditFailureClauses[kind], auditUnownedFailures)
		issues[clause] = append(issues[clause], detail)
	}
	listed := audit.Failures != nil
	for _, f := range audit.Failures {
		add(f.Kind, f.Detail)
	}
	for _, s := range audit.Steps {
		listed = listed && s.Failures != nil
		for _, f := range s.Failures {
			if copied && f.Kind == auditFailVolume {
				continue
			}
			add(f.Kind, fmt.Sprintf("step %s/%d: %s", s.Phase, s.Index, f.Detail))
		}
	}
	if !listed {
		for _, clause := range auditFailureClauses {
			issues[clause] = issueList{"the record holds no list of the failures of the tally or of a step"}
		}
	}
	for i := range l {
		own := issues[l[i].ID]
		switch {
		case len(own) == 0 || l[i].Status == ClauseIncomplete:
		case l[i].Status == ClauseFail:
			l[i].Detail += "; " + joinIssues(own)
			l[i].issues = slices.Concat(l[i].issues, own)
		default:
			l[i].Status, l[i].Detail, l[i].issues = ClauseFail, joinIssues(own), own
		}
	}
}

// APIAuditControlRecordDir is where `loadgen envoy-judge -make-control-record` writes the record
// and its copies, relative to packages/envoy.
const APIAuditControlRecordDir = "loadtest/envoyload/testdata"

type auditControlChange func([]auditControlAdvisory) []auditControlAdvisory

var apiAuditControlFiles = []struct {
	file, runID string
	change      auditControlChange
}{
	{"api-audit-control-record.json", "api-audit-control", nil},
	{"api-audit-control-record-last-20-out.json", "api-audit-control-last-20-out", auditControlLeaveOutLast(20)},
	{"api-audit-control-record-timestamps-moved.json", "api-audit-control-timestamps-moved", auditControlMovePastStepEnd(1, 50)},
}

const (
	auditControlRunFile  = "runs/controls/audit-made-record.yaml"
	auditControlSteps    = 5
	auditControlPerStep  = 2000
	auditControlShutdown = 30
	auditControlDrain    = 54 * time.Minute
	auditControlListenA  = "envoy-listener machine-0-a"
	auditControlListenB  = "envoy-listener machine-1-a"
	auditControlDispatch = "dispatch"
	auditControlInfo     = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.load-session-00000001"
	auditControlDelete   = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.load-session-00000001"
)

var (
	auditControlT0    = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	auditControlUsers = map[string]string{auditControlListenA: "listener-machine-0-a", auditControlListenB: "listener-machine-1-a", auditControlDispatch: "dispatch-a", HarnessAdminUser: HarnessAdminUser}
	auditControlQuiet = []int64{1500, 1300, 1200}
	auditControlCycle = []struct {
		server          int
		subject, client string
	}{
		{0, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", auditControlListenA},
		{0, auditControlInfo, auditControlListenB},
		{0, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", HarnessAdminUser},
		{0, auditControlDelete, auditControlListenA},
		{1, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", auditControlListenB},
		{1, auditControlInfo, auditControlListenA},
		{1, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", auditControlDispatch},
		{2, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", auditControlListenA},
		{2, auditControlInfo, auditControlListenB},
		{2, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", HarnessAdminUser},
	}
)

type auditControlAdvisory struct {
	server string
	step   int
	entry  auditEntry
}

func auditControlAt(d time.Duration) time.Time { return auditControlT0.Add(d) }

func auditControlBounds() []time.Time {
	bounds := []time.Time{auditControlAt(2 * time.Minute)}
	for i := range auditControlSteps {
		bounds = append(bounds, auditControlAt(3*time.Minute+time.Duration(i+1)*10*time.Minute))
	}
	return append(bounds, auditControlAt(auditControlDrain+11*time.Second))
}

func auditControlAdvisories() ([]auditControlAdvisory, error) {
	var out []auditControlAdvisory
	add := func(step, n int, from, to time.Duration, row func(int) (int, string, string)) error {
		spacing := (to - from) / time.Duration(n+1)
		for j := range n {
			server, subject, client := row(j)
			op, excluded, err := ClassifyAPISubject(subject)
			if err != nil {
				return err
			}
			out = append(out, auditControlAdvisory{server: jobServers[server], step: step, entry: auditEntry{
				at: auditControlAt(from + spacing*time.Duration(j+1)), subject: subject, op: op, client: client, user: auditControlUsers[client],
				kind: "Client", account: AccountENVOY, next: excluded,
			}})
		}
		return nil
	}
	cycle := func(j int) (int, string, string) {
		c := auditControlCycle[j%len(auditControlCycle)]
		return c.server, c.subject, c.client
	}
	for i := range auditControlSteps {
		from := 3*time.Minute + time.Duration(i)*10*time.Minute
		if err := add(i, auditControlPerStep, from, from+10*time.Minute, cycle); err != nil {
			return nil, err
		}
	}
	shutdown := func(j int) (int, string, string) {
		return j % len(jobServers), auditControlDelete, auditControlListenA
	}
	from := 3*time.Minute + auditControlSteps*10*time.Minute
	if err := add(auditControlSteps, auditControlShutdown, from, from+30*time.Second, shutdown); err != nil {
		return nil, err
	}
	return out, nil
}

func auditControlLeaveOutLast(n int) auditControlChange {
	return func(advs []auditControlAdvisory) []auditControlAdvisory {
		last := auditControlSteps - 1
		end := slices.IndexFunc(advs, func(a auditControlAdvisory) bool { return a.step > last })
		if end < 0 {
			end = len(advs)
		}
		return slices.Delete(slices.Clone(advs), end-n, end)
	}
}

func auditControlMovePastStepEnd(step, n int) auditControlChange {
	return func(advs []auditControlAdvisory) []auditControlAdvisory {
		out, bound := slices.Clone(advs), auditControlBounds()[step+1]
		end := slices.IndexFunc(out, func(a auditControlAdvisory) bool { return a.step > step })
		for i := range n {
			out[end-n+i].entry.at = bound.Add(time.Duration(i+1) * time.Millisecond)
		}
		return out
	}
}

func apiAuditControlRecord(runID string, change auditControlChange) (*madeRecord, error) {
	made, err := newMadeRecord(committedRunFiles, auditControlRunFile, strings.Repeat("0", 40), runID)
	if err != nil {
		return nil, err
	}
	stated, err := auditControlAdvisories()
	if err != nil {
		return nil, err
	}
	known, programs := harnessAuditClients(jobServers, false), map[string]AuditProgram{}
	for _, p := range made.programs {
		user, names := p["nats_user"].(string), p["connection_names"].([]string)
		program := AuditProgram{InstanceID: p["instance_id"].(string)}
		for _, name := range names {
			client := auditClientBuild.ReplaceAllString(name, "")
			program.ClientNames = append(program.ClientNames, client)
			for i := range stated {
				if stated[i].entry.user == user && stated[i].entry.client == client {
					stated[i].entry.client = name
				}
			}
		}
		programs[user] = program
	}
	taken := stated
	if change != nil {
		taken = change(stated)
	}
	at, ptr := auditControlAt, func(t time.Time) *time.Time { return &t }
	bounds := auditControlBounds()
	audit := AuditRecord{
		Connections: []AuditConnectionRecord{}, Readiness: []AuditReadinessRecord{}, QuietPoint: []AuditQuietRecord{},
		StreamConsumerStartedAt: ptr(at(150 * time.Second)),
		Steps:                   []AuditStepRecord{}, Drain: []AuditDrainRecord{}, Holds: []AuditHoldRecord{}, Failures: []FailureRecord{},
	}
	limits, err := auditPendingLimits(&made.run.Run)
	if err != nil {
		return nil, err
	}
	servers := map[string]*auditServerState{}
	for i, name := range jobServers {
		audit.Connections = append(audit.Connections, AuditConnectionRecord{
			Server: name, ServerID: madeServerID(name), ConnectedAt: at(time.Minute), Subscriptions: []string{">"},
			PendingLimits: limits,
		})
		for _, account := range clusterAccounts(made.run) {
			listed, err := made.auditReadiness(name, account, at(70*time.Second))
			if err != nil {
				return nil, err
			}
			audit.Readiness = append(audit.Readiness, listed)
		}
		s := &auditServerState{name: name}
		total := auditControlQuiet[i]
		for k, bound := range bounds {
			for _, a := range stated {
				if k > 0 && a.server == name && a.entry.at.After(bounds[k-1]) && !a.entry.at.After(bound) {
					total++
				}
			}
			point, err := made.auditPoint(name, fmt.Sprintf("bound-%d.json", k), bound, total)
			if err != nil {
				return nil, err
			}
			if _, err := s.addBound(point, k == len(bounds)-1); err != nil {
				return nil, err
			}
		}
		for _, a := range taken {
			if a.server == name {
				s.place(a.entry)
			}
		}
		servers[name] = s
		final := s.points[len(s.points)-1].APITotal
		audit.QuietPoint = append(audit.QuietPoint, AuditQuietRecord{Server: name, AuditVarzPoint: s.points[0]})
		drain, err := made.auditDrain(name, at(auditControlDrain), final)
		if err != nil {
			return nil, err
		}
		audit.Drain = append(audit.Drain, drain)
	}
	for i, owed := range made.steps {
		step := AuditStepRecord{Phase: owed.Phase, Index: owed.Index, Servers: []AuditStepServer{}, Failures: []FailureRecord{}}
		merged, byServer := newAuditCounts(), map[string]int64{}
		for _, name := range jobServers {
			s := servers[name]
			first, second, counts := s.points[i], s.points[i+1], s.tallies[i]
			delta := second.APITotal - first.APITotal
			step.Servers = append(step.Servers, AuditStepServer{Server: name, First: first, Second: second, APITotalDelta: delta, Advisories: counts.advisories})
			step.Advisories += counts.advisories
			step.APITotalDelta += delta
			merged.merge(counts)
			byServer[name] = counts.advisories
		}
		step.Tally = merged.tally(byServer, known, programs)
		step.checkTotals()
		audit.Steps = append(audit.Steps, step)
	}
	whole := newAuditCounts()
	var delta int64
	for _, name := range jobServers {
		s := servers[name]
		for _, t := range s.tallies {
			whole.merge(t)
		}
		delta += s.points[len(s.points)-1].APITotal - s.points[0].APITotal
	}
	audit.Subjects = *made.put(runID+"/"+auditSubjectsObject, workloadRaw(whole.subjects))
	ratio := auditRatio(whole.advisories, delta)
	audit.WholeRun = AuditWholeRun{Advisories: whole.advisories, APITotalDelta: delta, DifferenceRatio: ratio,
		WithinTolerance: ratio != nil && *ratio <= auditWholeRunTolerance}
	if !audit.WholeRun.WithinTolerance {
		audit.Failures = append(audit.Failures, audit.WholeRun.failure())
	}
	made.audit = &audit
	return made, nil
}

// MakeAPIAuditControlRecords writes the record made for h-v-api-audit's control and its two
// copies, and the archive of the stored objects that the three cite, into dir (`loadgen envoy-judge
// -make-control-record`).
func MakeAPIAuditControlRecords(dir string) error {
	stored := keptParts{}
	for _, f := range apiAuditControlFiles {
		made, err := apiAuditControlRecord(f.runID, f.change)
		if err != nil {
			return fmt.Errorf("%s: %w", f.file, err)
		}
		rec, err := made.finish()
		if err != nil {
			return fmt.Errorf("%s: %w", f.file, err)
		}
		data, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return fmt.Errorf("%s: %w", f.file, err)
		}
		if err := os.WriteFile(filepath.Join(dir, f.file), append(data, '\n'), 0o644); err != nil {
			return err
		}
		maps.Copy(stored, made.stored)
	}
	return stored.write(filepath.Join(dir, strings.TrimSuffix(apiAuditControlFiles[0].file, ".json")+keptArchive))
}

func judgeReplay(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	var out verdictList
	replay := []string{"replay", "phases"}
	corpus := v.run.Run.Corpus
	var sent replayedDeliveries
	if v.replay != nil {
		refs := make([]*ObservationParts, len(v.phases))
		for i, p := range v.phases {
			refs[i] = p.RequestAnswers
		}
		sent = cached(in.cache, "replayed deliveries", in.partInput(refs...), func() replayedDeliveries { return readReplayedDeliveries(ctx, in, v.phases) })
	}
	out.from(v, "replay.corpus", replay, func() ([]string, string) {
		var issues issueList
		c := v.replay.Corpus
		if committed := committedCorpora[c.Name]; c.Deliveries != committed.deliveries || c.Deliveries == 0 {
			issues.addf("the replay read %d deliveries of the corpus %s, and its committed manifest holds %d", c.Deliveries, c.Name, committed.deliveries)
		}
		if !c.FilesVerified {
			issues.addf("the corpus %s's staged files were not each checked against its manifest", c.Name)
		}
		if !strings.HasSuffix(c.ManifestObject, "/"+c.Name+"/manifest.json") || !strings.HasPrefix(c.Name, c.Source+"-") {
			issues.addf("the replay read the manifest %s of the source %s, which is not that of the corpus %s", c.ManifestObject, c.Source, c.Name)
		}
		switch {
		case corpus == nil:
			issues.addf("the run file names no corpus")
		case corpus.Name != c.Name || corpus.ManifestSHA256 != c.ManifestSHA256:
			issues.addf("the run file names corpus %s (%s), the replay sent %s (%s)", corpus.Name, corpus.ManifestSHA256, c.Name, c.ManifestSHA256)
		default:
			issues = append(issues, sent.orderIssues(corpusDeliveries[c.Name], v.run.Run.Seed)...)
		}
		return issues, "the run names its corpus " + c.Name + ", each staged file checked against its manifest, and each delivery is the one that the run's seed puts there"
	})
	out.from(v, "replay.answers", replay, func() ([]string, string) {
		issues := slices.Clone(sent.issues)
		r := v.replay
		if sent.count == 0 {
			issues.addf("the record holds the row of no replayed delivery")
		}
		if sent.count != r.Sent || !maps.Equal(sent.statuses, r.Answers.ByStatus) || !sameLatency(latencySummary(slices.Clone(sent.ms)), r.Answers.LatencySummary) {
			issues.addf("the replay counts %d deliveries answered %v, and its rows show %d answered %v, or other answer times", r.Sent, r.Answers.ByStatus, sent.count, sent.statuses)
		}
		if none := sent.statuses["transport_error"]; none > 0 {
			issues.addf("%d of %d replayed deliveries got no HTTP answer", none, sent.count)
		}
		return issues, fmt.Sprintf("each of %d replayed deliveries has its answer time and outcome", sent.count)
	})
	out.from(v, "replay.rate", replay, func() ([]string, string) {
		issues := issueList(v.profileRunIssues())
		stated, planned := 0.0, 0.0
		for i, phase := range v.run.Phases {
			if rate := v.run.Run.Phases[i].ReplayRatePerS; rate != nil {
				stated, planned = *rate, *rate*phase.Duration.Seconds()
			}
		}
		offered := sent.rate()
		if stated <= 0 || v.replay.RatePerS != stated {
			issues.addf("the replay ran at a stated %v/s, and its run file states %v/s", v.replay.RatePerS, stated)
		}
		if said := v.replay.OfferedPerS; said == nil || relDiff(*said, offered) > 0.01 {
			issues.addf("the replay says that it offered %v/s, and its rows show %.3f/s", deref(said), offered)
		}
		if relDiff(offered, stated) > 0.05 || relDiff(float64(sent.count), planned) > 0.05 {
			issues.addf("the replay's rows show %d deliveries at %.3f/s, not within 5%% of the %.0f that the stated %v/s makes", sent.count, offered, planned, stated)
		}
		return issues, fmt.Sprintf("%d deliveries at %.3f/s, within 5%% of the stated %v/s", sent.count, offered, stated)
	})
	out = append(out, publicInputVerdict(v), signatureVerdict(v, sent))
	return out, nil
}

// corpusDeliveries are the sender and the event of each delivery of a committed corpus, in its
// manifest's order.
var corpusDeliveries = map[string][]string{
	"fixtures-ea0093ba8dcec959294374276f9ad0811307d79a34dd2064f377a06ad9be3398": {
		"github check_run", "github check_run", "github check_run", "github check_run", "github check_run", "github check_run",
		"github check_suite", "github check_suite", "github workflow_run", "github workflow_run", "github workflow_run", "github issue_comment",
		"github issue_comment", "github issue_comment", "github issue_comment", "github pull_request", "github pull_request", "github pull_request",
		"github pull_request", "github pull_request_review_comment", "github pull_request_review", "github pull_request", "github push", "github repository",
		"github status", "github sub_issues", "github workflow_run", "github workflow_run", "github workflow_run", "github workflow_run",
		"github workflow_run", "github workflow_run", "github workflow_run", "slack event_callback", "slack app_rate_limited", "slack event_callback",
		"slack event_callback", "slack url_verification",
	},
	"webhook-corpus-e0391df271d58b2e9cc165e7dbb9ee528a22b3dcd17c76e2f0d7f689a940d7d6": {
		"github check_run", "github check_run", "github check_suite", "github push", "slack mention", "slack message",
		"github check_suite", "github merge_group", "github merge_group",
	},
}

// orderIssues holds each row to the delivery that ReplayCorpus sends in its place: it goes through the
// corpus again and again, in one order that the run's seed gives.
func (d replayedDeliveries) orderIssues(corpus []string, seed int64) []string {
	var issues issueList
	if len(corpus) == 0 {
		return nil // the clause already refuses a corpus that this repository does not commit
	}
	order := rand.New(rand.NewPCG(uint64(seed), 0)).Perm(len(corpus))
	wrong, first := 0, ""
	for i := range d.count {
		sent, want := d.kinds[i], corpus[order[i%len(order)]]
		if len(sent) == 1 && sent[0] == want {
			continue
		}
		if wrong++; wrong == 1 {
			first = fmt.Sprintf("%d is %q, not %q", i, sent, want)
		}
	}
	if wrong > 0 {
		issues.addf("%d of the replay's %d deliveries are not those that its corpus and its seed put there: %s", wrong, d.count, first)
	}
	return issues
}

type replayedDeliveries struct {
	issues                 issueList
	kinds                  map[int][]string // the sender and the event of each row, by its place
	count                  int
	first, last            time.Time
	ms                     []float64
	statuses               map[string]int
	foreign, foreignDenied int
}

func readReplayedDeliveries(ctx context.Context, in *JudgeInput, phases []jvPhase) replayedDeliveries {
	sent := replayedDeliveries{statuses: map[string]int{}, kinds: map[int][]string{}}
	for _, p := range phases {
		sent.issues = append(sent.issues, visitTimingParts(ctx, in, p.RequestAnswers, func(kind string, _ time.Time, raw json.RawMessage) {
			if kind != "webhook_delivery" {
				return
			}
			var row struct {
				workloadAnswer
				Index         int    `json:"index"`
				Event         string `json:"event"`
				HTTPStatus    *int   `json:"status"`
				ForeignSecret bool   `json:"foreign_secret"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				sent.issues.addf("the row of a replayed delivery does not read: %v", err)
				return
			}
			status := "transport_error"
			if row.HTTPStatus != nil {
				status = strconv.Itoa(*row.HTTPStatus)
			}
			sent.count++
			sent.kinds[row.Index] = append(sent.kinds[row.Index], strings.TrimPrefix(deref(row.Route), "/webhook/")+" "+row.Event)
			sent.statuses[status]++
			sent.ms = append(sent.ms, row.MS)
			if sent.first.IsZero() || row.StartedAt.Before(sent.first) {
				sent.first = row.StartedAt
			}
			if row.StartedAt.After(sent.last) {
				sent.last = row.StartedAt
			}
			if row.ForeignSecret {
				sent.foreign++
				if status == "401" {
					sent.foreignDenied++
				}
			}
		})...)
	}
	return sent
}

func (d replayedDeliveries) rate() float64 {
	if d.count < 2 || !d.last.After(d.first) {
		return 0
	}
	return float64(d.count-1) / d.last.Sub(d.first).Seconds()
}

func publicInputVerdict(v *judgeView) ClauseVerdict {
	const id = "replay.public-input"
	if why, absent := v.absent["replay"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	c := v.replay.Corpus
	if err := checkCommittedCorpus(c.ManifestSHA256); err != nil {
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: err.Error()}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: "the corpus " + c.Name + " is one that this public repository commits, by the SHA-256 of its manifest"}
}

func signatureVerdict(v *judgeView, sent replayedDeliveries) ClauseVerdict {
	const id = "replay.signature"
	if why, absent := v.absent["replay"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	owed := 0
	if knob, planted := v.run.Run.Knobs["foreign_secret"]; planted {
		owed, _ = knobCount(knob)
	}
	fs := v.replay.ForeignSecret
	switch denied := sent.statuses["401"]; {
	case sent.foreign != owed || fs.Sent != sent.foreign || fs.Refused != sent.foreignDenied:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("the run file signs %d deliveries with a foreign secret, the rows show %d of them and %d refused, and the record counts %d and %d", owed, sent.foreign, sent.foreignDenied, fs.Sent, fs.Refused)}
	case denied != sent.foreignDenied:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%d deliveries were refused with 401, %d of them foreign-secret: the listener refused the run's own signature", denied, sent.foreignDenied)}
	case owed == 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no delivery was signed with a foreign secret"}
	case sent.foreignDenied == sent.foreign:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: fmt.Sprintf("the intake refused each of %d foreign-secret deliveries with 401, and the run records the refusals", sent.foreign)}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("the intake accepted %d of %d foreign-secret deliveries", sent.foreign-sent.foreignDenied, sent.foreign)}
}

var driveClauses = []struct {
	id, drive string
	reads     []string
}{
	{"drives.registration", "interest_registration", []string{"answers", "interest_record", "interest_keys_after_register", "interest_keys_after_heartbeat",
		"claim_revisions", "second_listener", "interest_keys_after_deregister", interestRowRead, "log"}},
	{"drives.first-delivery", "held_first_delivery_mention", []string{"programs", "order", "held_delivery", "stored_mention", "log"}},
	{"drives.role-kill", "role_holder_kill", []string{"deliveries_to_next_holder", "kept_role_message", "log"}},
	{"drives.handback", "takeover_stalled_handback", []string{"client_send_queue", "handed_back", "durable_created", "deliveries", "naks", "severed_lines"}},
	{"drives.refused-role", "role_lane_refused_revoked", []string{"grant_changes", "lane_refused", "self_health_probe", "rebind", "log"}},
	{"drives.revoked-role", "role_lane_refused_revoked", []string{"grant_changes", "lane_revoked", "self_health_probe", "rebind", "log"}},
	{"drives.failed-requests", "two_failed_requests", []string{"requests"}},
	{"drives.resends", "resend_in_process", []string{"answers", "in_process"}},
	{"drives.replay-inflight", "webhook_replay_in_process", []string{"answers", "in_process_lines", "log"}},
	{"drives.bad-envelope", "undecodable_role_envelope", []string{"stored_frames", "session_copies", "kept_lane_copy", "log"}},
	{"drives.unreadable-role", "unreadable_role_frame_kept", []string{"kept_lane_error_line", "log"}},
}

func driveRead(d jvDrive, name string) (any, bool) {
	for i := len(d.Reads) - 1; i >= 0; i-- {
		if d.Reads[i].Name == name {
			return d.Reads[i].Value, true
		}
	}
	return nil, false
}

func listLen(value any) int {
	if list, ok := value.([]any); ok {
		return len(list)
	}
	return 0
}

func judgeDriveEvents(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	var out verdictList
	var outside issueList
	for _, c := range driveClauses {
		required := slices.Contains(in.Required, c.id)
		if !required && len(v.drives[c.drive]) == 0 {
			continue
		}
		check := func() ([]string, string) {
			var issues issueList
			recs := v.drives[c.drive]
			if len(recs) == 0 {
				issues.addf("the record holds no %s", c.drive)
			}
			for i, d := range recs {
				at := fmt.Sprintf("%s[%d]", c.drive, i)
				d.Params = v.eventParams(deref(d.Phase), c.drive)
				if d.Outcome != "made" {
					issues.addf("%s reads %s (%s)", at, d.Outcome, cmp.Or(deref(d.Error), "no error"))
				}
				if d.Build == "" {
					issues.addf("%s names no build", at)
				}
				if d.Build != "" && !slices.ContainsFunc(v.run.Builds, func(b BuildSpec) bool { return b.revision() == d.Build }) {
					issues.addf("%s names build %s, which its run does not make", at, d.Build)
				}
				for _, b := range v.run.Builds {
					own := b.revision()
					if b.Drive == c.drive && slices.Index(driveStarts[c.drive], b.Program) == 0 && d.Build != own {
						issues.addf("%s names build %s, not %s, the one its run gives the drive", at, d.Build, own)
					}
				}
				for _, name := range c.reads {
					if value, ok := driveRead(d, name); !ok || value == nil {
						issues.addf("%s holds no read %s", at, name)
					}
				}
				if slices.Contains(c.reads, "log") {
					issues = append(issues, driveLogIssues(at, c.drive, d)...)
				}
				issues = append(issues, d.copyIssues(at)...)
				issues = append(issues, driveSpecificIssues(c.id, at, d)...)
				if c.drive == mentionDrive {
					issues = append(issues, mentionProgramIssues(at, d, v.run.Builds)...)
				}
			}
			return issues, fmt.Sprintf("%s was made with each read the catalogue names", c.drive)
		}
		if required {
			out.from(v, c.id, []string{"drives"}, check)
		} else {
			issues, _ := check()
			outside = append(outside, issues...)
		}
	}
	out.from(v, "drives.event-exists", []string{"drives", "phases"}, func() ([]string, string) {
		issues := issueList(slices.Concat(outside, v.profileRunIssues(), v.eventIssues()))
		kinds := RegisteredEventMakers()
		named := 0
		for _, p := range v.phases {
			for _, e := range p.Events {
				kind, known := kinds[e]
				switch {
				case !known:
					issues.addf("phase %s names event %s, which the catalogue lacks: the record shows no such event", p.Name, e)
				case kind == "drive":
					named++
					if !slices.ContainsFunc(v.drives[e], func(d jvDrive) bool { return d.Outcome != "" && d.Outcome != "not_run" }) {
						issues.addf("phase %s names drive %s, which the record does not show", p.Name, e)
					}
				}
			}
		}
		for name := range v.drives {
			if kinds[name] != "drive" {
				issues.addf("the record holds drive %s, which the catalogue lacks", name)
			}
		}
		if named == 0 {
			issues.addf("the run's phases name no drive event")
		}
		return issues, fmt.Sprintf("each event the run file schedules is in its phase's list and has its record, and each of the %d drives among them is in the catalogue", named)
	})
	out = append(out, driveLossVerdict(v))
	return out, nil
}

func driveSpecificIssues(id, at string, d jvDrive) []string {
	var issues issueList
	read := func(name string) any { value, _ := driveRead(d, name); return value }
	switch id {
	case "drives.registration":
		issues = append(issues, registrationIssues(at, d)...)
	case "drives.first-delivery":
		issues = append(issues, heldMentionIssues(at, d)...)
	case "drives.role-kill":
		issues = append(issues, nextHolderIssues(at, d)...)
	case "drives.handback":
		issues = append(issues, handbackIssues(at, d)...)
	case "drives.refused-role":
		issues = append(issues, laneChangeIssues(at, d, laneGrantRefused, laneRefusedRead, "NATS's refusal of a new subscription of the role lane", 2)...)
	case "drives.revoked-role":
		issues = append(issues, laneChangeIssues(at, d, laneGrantRevoked, laneRevokedRead, "the end of the live role lane's subscription", 1)...)
	case "drives.failed-requests":
		issues = append(issues, failedRequestIssues(at, d, directReadWait)...)
	case "drives.resends":
		issues = append(issues, resendIssues(at, d)...)
	case "drives.replay-inflight":
		if listLen(read("in_process_lines")) == 0 {
			issues.addf("%s holds no in-process line", at)
		}
		issues = append(issues, webhookReplayIssues(at, d)...)
	case "drives.bad-envelope":
		issues = append(issues, roleFrameIssues(at, d)...)
	case "drives.unreadable-role":
		issues = append(issues, keptErrorLineIssues(at, d)...)
	}
	return issues
}

func driveReadAs[T any](d jvDrive, name string) (T, error) {
	var read T
	value, _ := driveRead(d, name)
	raw, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(raw, &read)
	}
	if err == nil && value != nil && !bytes.Equal(sortedJSON(value), sortedJSON(read)) {
		err = errors.New("it lacks a member that its writer gives, or holds one that it does not")
	}
	if err != nil {
		return read, fmt.Errorf("read %s: %w", name, err)
	}
	return read, nil
}

func driveLogIssues(at, drive string, d jvDrive) []string {
	var issues issueList
	recorded, err := driveReadAs[DriveLogMatch](d, "log")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	match, err := judgeDriveLog(drive, recorded.cited())
	if err != nil {
		issues.addf("%s's log is unread: %v", at, err)
		return issues
	}
	for _, missing := range match.Missing {
		issues.addf("%s's log does not show the pass read: %s", at, missing)
	}
	for _, refused := range match.Refused {
		issues.addf("%s's log holds a line it must not: %s", at, refused.Why)
	}
	return issues
}

func keptErrorLineIssues(at string, d jvDrive) []string {
	var issues issueList
	lines, err := driveReadAs[[]DriveLogLine](d, "kept_lane_error_line")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	match, err := judgeDriveLog("unreadable_role_frame_kept", lines)
	if err != nil {
		issues.addf("%s's kept-lane line is unread: %v", at, err)
		return issues
	}
	for _, missing := range match.Missing {
		issues.addf("%s's kept_lane_error_line: %s", at, missing)
	}
	for _, refused := range match.Refused {
		issues.addf("%s's kept_lane_error_line holds a line it must not: %s", at, refused.Why)
	}
	return issues
}

func registrationIssues(at string, d jvDrive) []string {
	var issues issueList
	answers, answersErr := driveReadAs[[]DriveAnswer](d, "answers")
	record, recordErr := driveReadAs[InterestRecordRead](d, "interest_record")
	registered, registeredErr := driveReadAs[[]string](d, "interest_keys_after_register")
	beat, beatErr := driveReadAs[[]string](d, "interest_keys_after_heartbeat")
	left, leftErr := driveReadAs[[]string](d, "interest_keys_after_deregister")
	claim, claimErr := driveReadAs[map[string]uint64](d, "claim_revisions")
	second, secondErr := driveReadAs[InterestCopyRead](d, "second_listener")
	if err := errors.Join(answersErr, recordErr, registeredErr, beatErr, leftErr, claimErr, secondErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	for _, request := range []string{"register", "heartbeat", "remove_interest"} {
		i := slices.IndexFunc(answers, func(a DriveAnswer) bool { return a.Request == request })
		switch {
		case i < 0:
			issues.addf("%s holds no answer to its %s", at, request)
		case !answers[i].accepted():
			issues.addf("%s's %s was answered %d with Retry-After %q, not 200 with none: %s", at, request, answers[i].Status, answers[i].RetryAfter, answers[i].Error)
		}
	}
	for _, stated := range []struct {
		param string
		value int
	}{{"topics", record.Topics}, {"total_bytes", record.TopicsBytes}} {
		if want, err := eventCount(d.Params, stated.param, stated.value); err != nil || stated.value <= 0 || stated.value != want {
			issues.addf("%s's record states %d %s, not the %v its event names", at, stated.value, stated.param, d.Params[stated.param])
		}
	}
	if record.Chunks == 0 {
		issues.addf("%s's interest record of %d bytes was stored in no chunks", at, record.RecordBytes)
	}
	for _, key := range append(kvchunk.Layout{Generation: record.Generation, Chunks: record.Chunks}.Keys(), driveInterestSession) {
		if !slices.Contains(registered, key) {
			issues.addf("%s's registration left no interest key %s", at, key)
		}
	}
	if !slices.Contains(beat, driveInterestSession) || !slices.ContainsFunc(beat, kvchunk.IsChunkKey) {
		issues.addf("%s's heartbeat left no interest record with its chunks: keys %v", at, beat)
	}
	if claim["before_heartbeat"] == 0 || claim["after_heartbeat"] <= claim["before_heartbeat"] {
		issues.addf("%s's heartbeat renewed no role claim: revision %d, then %d", at, claim["before_heartbeat"], claim["after_heartbeat"])
	}
	if second.Topics == 0 || second.Topics != record.Topics || second.Missing != 0 {
		issues.addf("%s's second listener %q answered %d of the session's %d topics", at, second.Listener, second.Topics, record.Topics)
	}
	var unexpected []string
	sessionLeft := false
	for _, key := range left {
		if key == driveInterestSession {
			sessionLeft = true
			continue
		}
		unexpected = append(unexpected, key)
	}
	if len(unexpected) > 0 {
		issues.addf("%s's deregistration left interest keys behind: %v", at, unexpected)
	}
	if sessionLeft {
		if after, err := driveReadAs[InterestRowRead](d, interestRowRead); err != nil {
			issues.addf("%s holds a read of another form: %v", at, err)
		} else if !after.Found {
			issues.addf("%s's deregistration left %s behind, but its record read did not find it", at, driveInterestSession)
		} else if after.Topics != 0 {
			issues.addf("%s's deregistration left %s with %d topics, want 0", at, driveInterestSession, after.Topics)
		}
	}
	return issues
}

func heldMentionIssues(at string, d jvDrive) []string {
	var issues issueList
	order, orderErr := driveReadAs[[]HeldMentionMoment](d, "order")
	held, heldErr := driveReadAs[[]DriveMessage](d, "held_delivery")
	copies, copiesErr := driveReadAs[[]DriveMessage](d, "stored_mention")
	if err := errors.Join(orderErr, heldErr, copiesErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	moments := map[string]time.Time{}
	for _, moment := range order {
		moments[moment.Step] = moment.At
	}
	last := ""
	for _, step := range heldMentionSteps {
		when, shown := moments[step]
		if !shown || when.IsZero() {
			issues.addf("%s shows no %s", at, step)
			continue
		}
		if last != "" && when.Before(moments[last]) {
			issues.addf("%s's %s, at %s, came before its %s, at %s", at, step, when.Format(time.RFC3339Nano), last, moments[last].Format(time.RFC3339Nano))
		}
		last = step
	}
	if stored, released := moments[heldMentionStored], moments[heldDeliveryReleased]; !stored.IsZero() && !released.IsZero() && released.Sub(stored) < time.Minute {
		issues.addf("%s held the event for %s after it stored the mention, less than a minute", at, released.Sub(stored))
	}
	if len(held) != 1 {
		issues.addf("%s's session received %d copies of the held event, not one", at, len(held))
	}
	if len(copies) != 1 {
		issues.addf("%s's session received %d copies of the mention, not one", at, len(copies))
	}
	return issues
}

func nextHolderIssues(at string, d jvDrive) []string {
	var issues issueList
	reads, err := driveReadAs[RoleHolderKillReads](d, "deliveries_to_next_holder")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	if len(reads.Owed) == 0 {
		issues.addf("%s's killed holder was owed no role message", at)
	}
	for _, id := range reads.Owed {
		if reads.NextHolder == "" || !slices.ContainsFunc(reads.Received, func(m DriveMessage) bool {
			return m.EventID == id && m.Receiver == reads.NextHolder
		}) {
			issues.addf("%s's next holder %q received no copy of owed message %s", at, reads.NextHolder, id)
		}
	}
	for _, copy := range reads.Received {
		if copy.Receiver != reads.NextHolder {
			issues.addf("%s's owed message %s went to %s, which is not the next holder", at, copy.EventID, copy.Receiver)
		}
	}
	return append(issues, keptRoleIssues(at, d)...)
}

func keptRoleIssues(at string, d jvDrive) []string {
	var issues issueList
	message, err := driveReadAs[KeptRoleMessage](d, "kept_role_message")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	lane, last := bus.KeptRoleSubject(message.Role), uint64(0)
	if message.Role == "" || message.EventID == "" || len(message.Stored) == 0 {
		issues.addf("%s's message to a role that no session had held has no copy on the kept lane %s", at, lane)
		return issues
	}
	for _, stored := range message.Stored {
		if stored.Subject != lane {
			issues.addf("%s's message to role %s was stored on %s before any session took the role, not on the kept lane %s alone", at, message.Role, stored.Subject, lane)
		}
		last = max(last, stored.StreamSeq)
	}
	if !slices.ContainsFunc(message.Received, func(m DriveMessage) bool {
		return m.EventID == message.EventID && m.Receiver == message.NextHolder && m.StreamSeq > last
	}) {
		issues.addf("%s's next holder %q received no forward of the message %s that the kept lane held for role %s", at, message.NextHolder, message.EventID, message.Role)
	}
	for _, copy := range message.Received {
		if copy.Receiver != message.NextHolder {
			issues.addf("%s's kept message %s went to %s, which is not the next holder", at, copy.EventID, copy.Receiver)
		}
	}
	return issues
}

func laneChangeIssues(at string, d jvDrive, change, effect, what string, probes int) []string {
	var issues issueList
	changes, changesErr := driveReadAs[[]RoleLaneChange](d, "grant_changes")
	effects, effectsErr := driveReadAs[[]DriveLogLine](d, effect)
	failed, failedErr := driveReadAs[[]DriveLogLine](d, laneProbeRead)
	rebound, reboundErr := driveReadAs[[]DriveLogLine](d, laneRebindRead)
	if err := errors.Join(changesErr, effectsErr, failedErr, reboundErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	i := slices.IndexFunc(changes, func(c RoleLaneChange) bool { return c.Change == change })
	if i < 0 || i+1 == len(changes) || changes[i+1].Change != laneGrantRestored {
		issues.addf("%s records no %s of the lane's grant and its restore: %v", at, change, changes)
		return issues
	}
	taken, restored := changes[i].At, changes[i+1].At
	var next time.Time
	if i+2 < len(changes) {
		next = changes[i+2].At
	}
	before, back := 0, 0
	for _, l := range rebound {
		when, err := l.at()
		switch {
		case err != nil || roleLaneRead(l) != laneRebindRead:
		case when.Before(taken):
			before = max(before, l.Line)
		case !when.Before(restored) && (next.IsZero() || when.Before(next)) && back == 0:
			back = l.Line
		}
	}
	if back == 0 {
		issues.addf("%s's log holds no rebind of the lane once its grant was restored at %s", at, restored.Format(time.RFC3339Nano))
		return issues
	}
	during := func(lines []DriveLogLine, read string) (n int) {
		for _, l := range lines {
			if roleLaneRead(l) == read && l.Line > before && l.Line < back {
				n++
			}
		}
		return n
	}
	if during(effects, effect) == 0 {
		issues.addf("%s's log holds no line of %s between the %s at %s and the lane's return", at, what, change, taken.Format(time.RFC3339Nano))
	}
	if n := during(failed, laneProbeRead); n < probes {
		issues.addf("%s's log holds %d failed self-health probes of the lane after the %s, not %d or more", at, n, change, probes)
	}
	return issues
}

func roleFrameIssues(at string, d jvDrive) []string {
	var issues issueList
	stored, storedErr := driveReadAs[RoleFrameStores](d, "stored_frames")
	session, sessionErr := driveReadAs[[]DriveMessage](d, "session_copies")
	holder, holderErr := driveReadAs[[]DriveMessage](d, "kept_lane_copy")
	if err := errors.Join(storedErr, sessionErr, holderErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	places := func(copies []DriveMessage) string {
		var places []string
		for _, copy := range copies {
			places = append(places, fmt.Sprintf("%s from %s at %d", copy.Receiver, copy.Path, copy.StreamSeq))
		}
		return strings.Join(places, ", ")
	}
	if len(stored.Kept) != 1 || stored.Original == 0 || stored.Kept[0] <= stored.Original {
		issues.addf("%s stored the frame at %d and its kept-lane copies at %v, not one copy after the frame", at, stored.Original, stored.Kept)
	}
	if len(session) > 0 {
		issues.addf("%s's sessions that do not hold the role received %d copies of the frame: %s", at, len(session), places(session))
	}
	if len(holder) != 1 {
		issues.addf("%s's holder received %d copies of the frame, not one: %s", at, len(holder), places(holder))
	}
	for _, copy := range holder {
		if !slices.Contains(stored.Kept, copy.StreamSeq) && !(slices.Contains(stored.Forwarded, copy.StreamSeq) && len(stored.Kept) > 0 && copy.StreamSeq > stored.Kept[0]) {
			issues.addf("%s's holder received the copy at %d, which came from no copy on the kept lane", at, copy.StreamSeq)
		}
	}
	return issues
}

func handbackIssues(at string, d jvDrive) []string {
	var issues issueList
	if d.HandbackProxy != "stalling" {
		issues.addf("%s ran behind the %q proxy, not the stalling one", at, d.HandbackProxy)
	}
	if d.BytesHeld == nil || !*d.BytesHeld {
		issues.addf("%s's hand-back bytes left the client's own send queue", at)
	}
	sockets, socketsErr := driveReadAs[[]HandbackSocket](d, "client_send_queue")
	handedBack, handedBackErr := driveReadAs[[]string](d, "handed_back")
	created, createdErr := driveReadAs[[]HandbackConsumer](d, "durable_created")
	deliveries, deliveriesErr := driveReadAs[[]DriveMessage](d, "deliveries")
	naks, naksErr := driveReadAs[[]DriveMessage](d, "naks")
	severed, severedErr := driveReadAs[[]DriveLogLine](d, "severed_lines")
	if err := errors.Join(socketsErr, handedBackErr, createdErr, deliveriesErr, naksErr, severedErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	if !slices.ContainsFunc(sockets, func(s HandbackSocket) bool { return s.Moment == handbackHandedBack && s.TxQueue > 0 }) {
		issues.addf("%s read no byte in the client's own send queue before the hold was lost", at)
	}
	if !slices.ContainsFunc(sockets, func(s HandbackSocket) bool { return s.Moment == handbackTakenOver }) {
		issues.addf("%s holds no read of the client's socket after the hold was lost", at)
	}
	if len(severed) == 0 {
		issues.addf("%s's holder logged no WARN that it severed the connection that carried its hand-back", at)
	}
	if len(handedBack) == 0 {
		issues.addf("%s's holder handed back no message", at)
	}
	standby := slices.IndexFunc(created, func(c HandbackConsumer) bool { return c.Receiver == "standby" })
	if standby < 0 {
		issues.addf("%s's standby did not create the durable again", at)
		return issues
	}
	late := 0
	for _, nak := range naks {
		if !nak.At.Before(created[standby].CreatedAt) {
			late++
		}
	}
	if late > 0 {
		issues.addf("%s: %d naks reached the durable after the standby created it again", at, late)
	}
	first, again := map[string]uint64{}, map[string]uint64{}
	for _, delivery := range deliveries {
		counts := first
		if delivery.Consumer == created[standby].Consumer {
			counts = again
		}
		counts[delivery.EventID] = max(counts[delivery.EventID]+1, delivery.Count)
	}
	var unheld, missed, repeated []string
	for _, id := range handedBack {
		if first[id] == 0 {
			unheld = append(unheld, id)
		}
		if again[id] == 0 {
			missed = append(missed, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(again)) {
		if again[id] > 1 {
			repeated = append(repeated, id)
		}
	}
	if len(unheld) > 0 {
		issues.addf("%s's holder was not delivered %d of the %d messages it is said to have handed back, %s among them", at, len(unheld), len(handedBack), unheld[0])
	}
	if len(missed) > 0 {
		issues.addf("%s's standby was not delivered %d of the %d messages the holder handed back, %s among them", at, len(missed), len(handedBack), missed[0])
	}
	if len(repeated) > 0 {
		issues.addf("%s's standby was delivered %d of its messages more than once, %s %d times", at, len(repeated), repeated[0], again[repeated[0]])
	}
	return issues
}

func resendIssues(at string, d jvDrive) []string {
	var issues issueList
	answers, answersErr := driveReadAs[[]DriveAnswer](d, "answers")
	carried, carriedErr := driveReadAs[[]InProcessPublish](d, "in_process")
	if err := errors.Join(answersErr, carriedErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	byRequest := map[string]DriveAnswer{}
	for _, answer := range answers {
		byRequest[answer.Request] = answer
	}
	for _, request := range []string{"team_publish", "captured_publish"} {
		first, sent := byRequest[request]
		resend, resent := byRequest[request+driveResendSuffix]
		if !sent || !resent {
			issues.addf("%s holds no answer to its %s and its resend", at, request)
			continue
		}
		if !resend.SentAt.Before(first.At) {
			issues.addf("%s resent its %s at %s, once the first was answered", at, request, resend.SentAt.Format(time.RFC3339Nano))
		}
		i := slices.IndexFunc(carried, func(p InProcessPublish) bool { return p.Request == request })
		switch {
		case i < 0 || carried[i].SeenAt.IsZero() || carried[i].MessageID == "" || resend.SentAt.Before(carried[i].SeenAt):
			issues.addf("%s does not show its first %s at NATS before the resend at %s", at, request, resend.SentAt.Format(time.RFC3339Nano))
		case carried[i].RefusedAt.IsZero() || carried[i].RefusedAt.Before(resend.SentAt):
			issues.addf("%s does not show that the stream refused the resend of its %s: nothing says that the first was in process", at, request)
		}
		switch {
		case resend.accepted() && resend.Stored && resend.Duplicate && (first.Status != http.StatusOK || first.EventID == resend.EventID):
		case resend.Status == http.StatusServiceUnavailable && resend.Code == listenerwire.CodeMaybeStored && resend.RetryAfter == "1":
		default:
			issues.addf("%s's resend of its %s was answered %d %q (event %q, the stream's one copy: %t), not the first's stored copy (event %q) nor 503 %s with Retry-After 1: %s",
				at, request, resend.Status, resend.Code, resend.EventID, resend.Stored, first.EventID, listenerwire.CodeMaybeStored, resend.Error)
		}
	}
	return issues
}

func webhookReplayIssues(at string, d jvDrive) []string {
	var issues issueList
	answers, err := driveReadAs[[]DriveAnswer](d, "answers")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	answered := func(request string) (DriveAnswer, bool) {
		i := slices.IndexFunc(answers, func(a DriveAnswer) bool { return a.Request == request && a.Status != 0 })
		if i < 0 {
			issues.addf("%s holds no answer to its %s", at, request)
			return DriveAnswer{}, false
		}
		return answers[i], true
	}
	original, delivered := answered("webhook_delivery")
	replay, replayed := answered("webhook_replay")
	if delivered && replayed && (replay.SentAt.Before(original.SentAt) || !replay.SentAt.Before(original.At)) {
		issues.addf("%s sent its replay at %s, not while its original was in process, from %s to %s", at,
			replay.SentAt.Format(time.RFC3339Nano), original.SentAt.Format(time.RFC3339Nano), original.At.Format(time.RFC3339Nano))
	}
	if delivered && replayed && (original.Status != http.StatusOK || replay.Status != http.StatusServiceUnavailable) {
		issues.addf("%s's delivery was answered %d and its replay %d, not %d and, with the first in process, %d", at, original.Status, replay.Status, http.StatusOK, http.StatusServiceUnavailable)
	}
	if !slices.ContainsFunc(answers, func(a DriveAnswer) bool { return a.Request == "delivery_exception" && a.Stored }) {
		issues.addf("%s's delivery exception was not stored", at)
	}
	return issues
}

const githubBusiestMinuteComponent = "github/busiest_minute"

func profileComponents(a ProfileAxes) map[string]map[string]float64 {
	out := map[string]map[string]float64{
		"live_sessions":                   {"": a.LiveSessions.Value},
		"session_starts_and_ends_per_min": {"starts": a.SessionStartsAndEndsPerMin.Value, "ends": a.SessionStartsAndEndsPerMin.Value},
		"stored_per_s_by_family":          {},
		"recipients_per_message_by_kind":  {},
		"registrations_per_s":             {"": a.RegistrationsPerS.Value},
		"topics_per_session":              {"": 0},
		"roles_held":                      {"": a.RolesHeld.Value},
		"role_sends_per_s":                {"": a.RoleSendsPerS.Value},
		"webhook_deliveries_per_s":        {},
		"burst":                           {"": a.Burst.Value},
		"question_map_per_s":              {"": a.QuestionMapPerS.Value},
	}
	maps.Copy(out["stored_per_s_by_family"], a.StoredPerSByFamily.Value)
	for kind, buckets := range a.RecipientsPerMessageByKind.Value {
		if kind == RecipientServiceDurable && a.RecipientsPerMessageByKind.ServiceMean.Value > 0 {
			continue
		}
		for _, b := range buckets {
			out["recipients_per_message_by_kind"][kind] += b.Recipients * b.Share
		}
	}
	if mean := a.RecipientsPerMessageByKind.ServiceMean.Value; mean > 0 {
		out["recipients_per_message_by_kind"][RecipientServiceDurable] = mean
	}
	for _, b := range a.TopicsPerSession.Value {
		out["topics_per_session"][""] += b.Topics * b.Share
	}
	for route, events := range a.WebhookDeliveriesPerS.Value {
		for event, rate := range events {
			out["webhook_deliveries_per_s"][route+" "+event] = rate
		}
	}
	if minute := a.WebhookDeliveriesPerS.GitHubBusiestMinute.Value; minute > 0 {
		out["webhook_deliveries_per_s"][githubBusiestMinuteComponent] = minute
	}
	return out
}

func offeredComponents(m OfferedMeasures) map[string]map[string]float64 {
	out := map[string]map[string]float64{
		"live_sessions":                   {"": m.LiveSessions},
		"session_starts_and_ends_per_min": {"starts": m.SessionStartsAndEndsPerMin.Starts, "ends": m.SessionStartsAndEndsPerMin.Ends},
		"stored_per_s_by_family":          {},
		"recipients_per_message_by_kind":  {},
		"registrations_per_s":             {"": m.RegistrationsPerS},
		"topics_per_session":              {"": m.TopicsPerSession},
		"roles_held":                      {"": m.RolesHeld},
		"role_sends_per_s":                {"": m.RoleSendsPerS},
		"webhook_deliveries_per_s":        {githubBusiestMinuteComponent: m.GitHubBusiestMinute},
		"burst":                           {"": m.Burst},
		"question_map_per_s":              {"": m.QuestionMapPerS},
	}
	maps.Copy(out["stored_per_s_by_family"], m.StoredPerSByFamily)
	maps.Copy(out["recipients_per_message_by_kind"], m.RecipientsPerMessageByKind)
	for route, events := range m.WebhookDeliveriesPerS {
		for event, rate := range events {
			out["webhook_deliveries_per_s"][route+" "+event] = rate
		}
	}
	return out
}

func axisDiffers(a, b map[string]map[string]float64, axis string, scale, tolerance, slack float64) []string {
	var keys []string
	for k := range a[axis] {
		keys = append(keys, k)
	}
	for k := range b[axis] {
		if _, ok := a[axis][k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var out []string
	for _, k := range keys {
		target, declared := b[axis][k]
		if axis == "webhook_deliveries_per_s" && k == githubBusiestMinuteComponent && !declared {
			continue
		}
		if want := target * scale; relDiff(a[axis][k], want) > tolerance && math.Abs(a[axis][k]-want) > slack {
			out = append(out, fmt.Sprintf("%s[%s] %.4g, not %.4g", axis, k, a[axis][k], want))
		}
	}
	return out
}

func doubledAxis(p jvPhase) (string, float64, bool) {
	var axis string
	var mult float64
	n := 0
	for name, m := range p.Profile.Axes {
		if m != 1 {
			axis, mult, n = name, m, n+1
		}
	}
	return axis, mult, n == 1
}

//go:embed testdata/traffic-one-axis-25.json
var oneAxisTraffic []byte

const trafficAxisAbove = "registrations_per_s"

func judgeProfiles(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in)
	var out verdictList
	ids := []string{"profiles.axes", "profiles.burst", "profiles.question-map", "profiles.compare", "profiles.ten-times",
		"profiles.recipient-distribution", "profiles.topic-distribution", "profiles.stress-fanout", "profiles.stress-topics", "profiles.independent-offer"}
	if why, absent := v.absent["phases"]; absent {
		out.putAll(ClauseIncomplete, why, ids...)
		return out, nil
	}
	pf, err := in.profiles()
	if err != nil {
		out.put("profiles.axes", ClauseFail, "the committed profiles file does not load with every axis: "+err.Error())
		out.putAll(ClauseIncomplete, "the committed profiles file does not load", ids[1:]...)
		return out, nil
	}
	var versions []string
	for _, p := range v.run.Run.Phases {
		if !slices.Contains(versions, p.Profile) {
			versions = append(versions, p.Profile)
		}
	}
	resolve := func(version, scale string, axes map[string]float64) (map[string]map[string]float64, ResolvedProfile, error) {
		r, err := ResolveProfile(pf, version, scale, axes)
		if err != nil {
			return nil, r, err
		}
		return profileComponents(r.Axes), r, nil
	}
	offered := make([]phaseOffered, len(v.phases))
	for i, p := range v.phases {
		offered[i] = offeredOf(p)
	}
	var axes issueList
	for i, p := range v.phases {
		if err := offered[i].keysErr; err != nil {
			axes.addf("phase %s holds no offered load: %v", p.Name, err)
			continue
		}
		for _, axis := range profileAxisNames {
			if !presentJSON(offered[i].keys[axis]) {
				axes.addf("phase %s's offered load holds no %s", p.Name, axis)
			}
		}
	}
	for _, axis := range profileAxisNames {
		if !slices.ContainsFunc(v.phases, func(p jvPhase) bool { a, _, one := doubledAxis(p); return one && a == axis }) {
			axes.addf("no phase multiplies %s alone", axis)
		}
	}
	out.rule("profiles.axes", axes, fmt.Sprintf("every version of the committed profiles file loads with every axis, and the run measures each of %d axes in a phase that multiplies it alone", len(profileAxisNames)))

	var traffic TrafficReading
	if err := json.Unmarshal(oneAxisTraffic, &traffic); err != nil {
		return nil, fmt.Errorf("the committed traffic reading: %w", err)
	}
	var burst, question, compare, ten, recipients, topics, fanout, topicStress issueList
	for _, version := range versions {
		base, baseProfile, err := resolve(version, "1", nil)
		if err != nil {
			for _, l := range []*issueList{&burst, &question, &compare, &ten, &recipients, &topics, &fanout, &topicStress} {
				l.addf("version %s does not resolve: %v", version, err)
			}
			continue
		}
		if base["burst"][""] <= 0 {
			burst.addf("version %s has no burst", version)
		}
		if base["question_map_per_s"][""] <= 0 {
			question.addf("version %s has no question-map rate", version)
		}
		comparisons, err := CompareProfileWithTraffic(pf, version, traffic)
		if err != nil {
			compare.addf("version %s does not compare with the traffic reading: %v", version, err)
		}
		var named []string
		for _, c := range comparisons {
			if c.ExceedsTwentyPercent {
				named = append(named, c.Axis)
			}
		}
		if !slices.Equal(named, []string{trafficAxisAbove}) {
			compare.addf("the traffic reading holds %s 25%% above version %s, and the comparison names %v, not that axis alone", trafficAxisAbove, version, named)
		}
		tenTimes, tenProfile, err := resolve(version, "10", nil)
		if err != nil {
			ten.addf("the ten-times profile of %s does not resolve: %v", version, err)
		} else {
			rule := pf.Rules.TenTimes
			if rule.Multiplier != 10 {
				ten.addf("the ten-times rule multiplies by %v, not 10", rule.Multiplier)
			}
			for _, axis := range profileAxisNames {
				if slices.Contains(rule.Keep, axis) {
					continue
				}
				ten = append(ten, axisDiffers(tenTimes, base, axis, 10, 1e-9, 0)...)
			}
			if !recipientsEqual(tenProfile.Axes.RecipientsPerMessageByKind.Value, baseProfile.Axes.RecipientsPerMessageByKind.Value) {
				recipients.addf("the ten-times profile of %s changes the recipient distributions", version)
			}
			if !slices.Equal(tenProfile.Axes.TopicsPerSession.Value, baseProfile.Axes.TopicsPerSession.Value) {
				topics.addf("the ten-times profile of %s changes the topic distribution", version)
			}
		}
		for _, stress := range []struct {
			scale, axis string
			issues      *issueList
		}{{"fanout", "recipients_per_message_by_kind", &fanout}, {"topics", "topics_per_session", &topicStress}} {
			rule, ok := pf.Rules.Stress[stress.scale]
			if !ok || rule.Axis != stress.axis {
				stress.issues.addf("the %s stress rule multiplies %q, not %s", stress.scale, rule.Axis, stress.axis)
				continue
			}
			got, _, err := resolve(version, stress.scale, nil)
			if err != nil || tenTimes == nil {
				stress.issues.addf("the %s stress profile of %s does not resolve beside its ten-times profile: %v", stress.scale, version, err)
				continue
			}
			for _, axis := range profileAxisNames {
				if stress.scale == "fanout" && axis == rule.Axis {
					for _, kind := range profileRecipientKinds {
						scale := rule.Multiplier
						if kind == "role" {
							scale = 1
						}
						if want := tenTimes[axis][kind] * scale; relDiff(got[axis][kind], want) > 1e-9 {
							stress.issues.addf("%s[%s] %.4g, not %.4g", axis, kind, got[axis][kind], want)
						}
					}
					continue
				}
				scale := 1.0
				if axis == rule.Axis {
					scale = rule.Multiplier
				}
				*stress.issues = append(*stress.issues, axisDiffers(got, tenTimes, axis, scale, 1e-9, 0)...)
			}
		}
	}
	for i, p := range v.phases {
		o := offered[i]
		if o.err != nil {
			continue
		}
		if presentJSON(o.keys["burst"]) && o.measures.Burst <= 0 {
			burst.addf("phase %s offered no burst", p.Name)
		}
		if presentJSON(o.keys["question_map_per_s"]) && o.measures.QuestionMapPerS <= 0 {
			question.addf("phase %s offered no question-map requests", p.Name)
		}
	}
	all := strings.Join(versions, ", ")
	out.rule("profiles.burst", burst, "each version holds its burst, and each phase offers it")
	out.rule("profiles.question-map", question, "each version holds its question-map rate, and each phase offers it")
	out.rule("profiles.compare", compare, "the comparison of "+all+" with a traffic reading whose "+trafficAxisAbove+" is 25% above names that axis alone")
	out.rule("profiles.ten-times", ten, "the ten-times profile of "+all+" is ten times each axis that grows with use")
	out.rule("profiles.recipient-distribution", recipients, "the ten-times profile keeps the recipient distributions")
	out.rule("profiles.topic-distribution", topics, "the ten-times profile keeps the topic distribution")
	out.rule("profiles.stress-fanout", fanout, "the fanout stress profile scales session and service-durable recipients alone and keeps the role distribution")
	out.rule("profiles.stress-topics", topicStress, "the topics stress profile changes the topic axis alone")

	independent := issueList(v.profileRunIssues())
	for i, p := range v.phases {
		axis, mult, one := doubledAxis(p)
		if !one {
			independent.addf("phase %s multiplies %d axes, not one", p.Name, len(p.Profile.Axes))
			continue
		}
		base, _, err := resolve(p.Profile.Version, cmp.Or(deref(p.Profile.Scale), "1"), nil)
		if err != nil {
			independent.addf("phase %s: %v", p.Name, err)
			continue
		}
		o := offered[i]
		if o.err != nil {
			independent.addf("phase %s holds no offered load: %v", p.Name, o.err)
			continue
		}
		measured := offeredComponents(o.measures)
		for _, other := range profileAxisNames {
			if !presentJSON(o.keys[other]) {
				continue
			}
			scale := 1.0
			if other == axis {
				scale = mult
			}
			for _, d := range axisDiffers(measured, base, other, scale, offeredTolerance, offeredSlack(other, p.EndedAt.Sub(p.RampEndAt))) {
				independent.addf("phase %s (%s ×%v): offered %s, beyond 20%%", p.Name, axis, mult, d)
			}
		}
	}
	out.rule("profiles.independent-offer", independent, "in each phase the multiplied axis is offered at its multiple and every other axis at its profile value, each within 20%")
	return out, nil
}

func recipientsEqual(a, b map[string][]RecipientBucket) bool {
	return maps.EqualFunc(a, b, func(x, y []RecipientBucket) bool { return slices.Equal(x, y) })
}

type phaseOffered struct {
	keys     map[string]json.RawMessage
	keysErr  error
	measures OfferedMeasures
	err      error
}

func offeredOf(p jvPhase) phaseOffered {
	var o phaseOffered
	if o.keysErr = json.Unmarshal(p.Offered, &o.keys); o.keysErr != nil {
		o.err = o.keysErr
		return o
	}
	o.err = json.Unmarshal(p.Offered, &o.measures)
	return o
}
