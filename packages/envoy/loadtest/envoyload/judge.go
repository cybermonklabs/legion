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
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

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
// requires, the end record (a registered copy's where -copy is given), the saved Job record
// where one was given, and a reader of the attempt's folder where the record was read from
// storage.
type JudgeInput struct {
	Check    string
	Variant  string
	Required []string
	Record   *EndRecord
	Job      *ManagerJobRecord
	Attempt  ObjectReader
	Profiles *ProfilesFile
}

func (in *JudgeInput) profiles() (*ProfilesFile, error) {
	if in.Profiles != nil {
		return in.Profiles, nil
	}
	return committedProfiles()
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
// is every attempt read from storage; Attempt reads the newest attempt's folder.
type JudgeOptions struct {
	RunID     string
	CopyKind  string
	JobRecord *ManagerJobRecord
	State     *RunState
	Attempt   ObjectReader
	Profiles  *ProfilesFile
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
}

func newJudgeRegistry() *judgeRegistry {
	return &judgeRegistry{checks: map[string][]checkContributor{}, copies: map[string]CopyTransformFunc{}, controlExits: map[string]ControlExitFunc{}}
}

var defaultJudges = func() *judgeRegistry {
	r := newJudgeRegistry()
	registerSideAJudges(r)
	return r
}()

// RegisterCheckJudge adds the judge of every clause of check. It panics on a check the manifest
// lacks, a nil judge or a check that already has a judge, as a registration at init does.
func RegisterCheckJudge(check string, fn CheckJudgeFunc) {
	defaultJudges.addCheck(check, "", fn)
}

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

// LookupCopyKind is the transform of a registered copy kind.
func LookupCopyKind(kind string) (CopyTransformFunc, bool) {
	return defaultJudges.copyKind(kind)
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
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason"`
	Message            string    `json:"message"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

// ManagerJobRecord is the part of a saved manager Job record (kubectl get job -o json) the judge
// reads. RunID is the run the Job's driver container names (RUN_ID, or the spike's RUN).
type ManagerJobRecord struct {
	Name           string
	UID            string
	Namespace      string
	GenerateName   string
	RunID          string
	Complete       bool
	Failed         bool
	Active         int
	FailedCount    int
	Conditions     []ManagerJobCondition
	StartTime      *time.Time
	CompletionTime *time.Time
}

// Ended is whether the Job's conditions read Complete or Failed and no pod of it is active: only
// then can an attempt with no end object be read as killed.
func (j ManagerJobRecord) Ended() bool {
	return (j.Complete || j.Failed) && j.Active == 0
}

// ParseManagerJobRecord reads a Kubernetes Job record. It refuses a record that is no batch/v1
// Job, that lacks its name, UID or namespace, whose driver container names no run, whose name is
// not of its generateName and run, or whose conditions read both Complete and Failed.
func ParseManagerJobRecord(data []byte) (ManagerJobRecord, error) {
	var raw struct {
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
					Containers []struct {
						Name string `json:"name"`
						Env  []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			Active         int                   `json:"active"`
			Failed         int                   `json:"failed"`
			Conditions     []ManagerJobCondition `json:"conditions"`
			StartTime      *time.Time            `json:"startTime"`
			CompletionTime *time.Time            `json:"completionTime"`
		} `json:"status"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ManagerJobRecord{}, fmt.Errorf("job record: %w", err)
	}
	if raw.APIVersion != "batch/v1" || raw.Kind != "Job" {
		return ManagerJobRecord{}, fmt.Errorf("job record: %s %s is not a batch/v1 Job", raw.APIVersion, raw.Kind)
	}
	md := raw.Metadata
	if md.Name == "" || md.UID == "" || md.Namespace == "" {
		return ManagerJobRecord{}, errors.New("job record: the Job has no name, uid or namespace")
	}
	job := ManagerJobRecord{
		Name: md.Name, UID: md.UID, Namespace: md.Namespace, GenerateName: md.GenerateName,
		Active: raw.Status.Active, FailedCount: raw.Status.Failed, Conditions: raw.Status.Conditions,
		StartTime: raw.Status.StartTime, CompletionTime: raw.Status.CompletionTime,
	}
	var env map[string]string
	for _, c := range raw.Spec.Template.Spec.Containers {
		if c.Name != "driver" {
			continue
		}
		env = map[string]string{}
		for _, e := range c.Env {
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
	if md.GenerateName != "" && (!strings.HasPrefix(md.Name, md.GenerateName) || !strings.HasSuffix(md.GenerateName, "-"+job.RunID+"-")) {
		return ManagerJobRecord{}, fmt.Errorf("job record: Job %s is not of its generateName %s and its run %s", md.Name, md.GenerateName, job.RunID)
	}
	for _, c := range job.Conditions {
		if c.Status != "True" {
			continue
		}
		switch c.Type {
		case "Complete":
			job.Complete = true
		case "Failed":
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
// that does not serve the check. The manifest's variant clauses are narrowed by drive_coverage
// for h-v-drive-events. A nil rec with an ended Job record is a killed attempt (A5), which fails.
// Each required clause with no verdict is incomplete, and an incomplete clause never passes.
// A check with no registered judge is refused with every required clause incomplete.
func JudgeRecord(ctx context.Context, check string, rec *EndRecord, opts JudgeOptions) (JudgeReport, error) {
	return defaultJudges.judge(ctx, check, rec, opts)
}

func (r *judgeRegistry) judge(ctx context.Context, check string, rec *EndRecord, opts JudgeOptions) (JudgeReport, error) {
	m, ok := CheckClauseManifest(check)
	if !ok {
		return JudgeReport{}, fmt.Errorf("no check %q in the clause manifest", check)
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
	in := &JudgeInput{Check: check, Variant: run.Variant, Required: slices.Clone(required), Record: rec, Job: opts.JobRecord, Attempt: opts.Attempt, Profiles: opts.Profiles}
	verdicts, judgeErrs, err := runContributors(ctx, m, contributors, in)
	if err != nil {
		return report, err
	}
	for _, id := range required {
		if clause, _ := m.Clause(id); clause.Shared {
			verdicts[id] = refusalsVerdict(rec, id)
		}
	}
	report.Clauses = reconcileVerdicts(m, run.Variant, required, contributors, verdicts, judgeErrs)
	evaluateReport(&report, m, rec, expected, r.controlExit(rec.Execution.Executor))
	if len(judgeErrs) > 0 {
		var msgs []string
		for owner, err := range judgeErrs {
			msgs = append(msgs, fmt.Sprintf("judge of side %s: %v", cmp.Or(owner, "every"), err))
		}
		slices.Sort(msgs)
		report.Error = strings.Join(append(msgs, nonEmpty(report.Error)...), "; ")
	}
	return report, nil
}

func (r *judgeRegistry) judgeCopy(ctx context.Context, check string, rec *EndRecord, opts JudgeOptions, transform CopyTransformFunc) (JudgeReport, error) {
	kind := opts.CopyKind
	opts.CopyKind = ""
	original, err := r.judge(ctx, check, rec, opts)
	if err != nil {
		return original, fmt.Errorf("the original of copy %s: %w", kind, err)
	}
	clone, err := deepCopyRecord(rec)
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
	report, err := r.judge(ctx, check, copied, opts)
	report.CopyKind = kind
	if err != nil {
		return report, fmt.Errorf("copy kind %s: %w", kind, err)
	}
	if !original.Passed {
		report.Passed, report.Status = false, ReportFail
		report.Error = strings.Join(append([]string{fmt.Sprintf("the original record reads %s, not pass: no failed original is rescued by its copy", original.Status)}, nonEmpty(report.Error)...), "; ")
	}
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

func evaluateReport(report *JudgeReport, m CheckManifest, rec *EndRecord, expected []string, controlExit ControlExitFunc) {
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
	var problems []string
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

func deepCopyRecord(rec *EndRecord) (*EndRecord, error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("copy the record: %w", err)
	}
	var out EndRecord
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("copy the record: %w", err)
	}
	return &out, nil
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
  [-copy <kind>] [-json]
  or: loadgen envoy-judge -make-control-record [-out-dir <dir>]`

// RunJudgeCommand is `loadgen envoy-judge`: it judges one check from a committed record (-record)
// or from the newest attempt of a run in storage, read with the metadata credential once the saved
// manager Job record (-job-record) shows the Job ended. It prints a verdict for every required
// clause and fails unless the check passed. -make-control-record judges nothing: it writes the
// record made for h-v-api-audit's control and its two copies (MakeAPIAuditControlRecords).
func RunJudgeCommand(args []string) error {
	return runJudgeCommand(context.Background(), args, os.Stdout)
}

func runJudgeCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("envoy-judge", flag.ContinueOnError)
	check := fs.String("check", "", "the check id (required)")
	record := fs.String("record", "", "judge this end record file in place of a run in storage")
	bucket := fs.String("bucket", "", "the bucket of the run's results")
	folder := fs.String("results-folder", "", "the <folder> of results/<folder>/envoy-harness/")
	run := fs.String("run", "", "the run id")
	jobRecord := fs.String("job-record", "", "the saved final manager Job record (kubectl get job -o json)")
	copyKind := fs.String("copy", "", "judge this registered copy kind of the record")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	makeControl := fs.Bool("make-control-record", false, "write the record made for h-v-api-audit's control and its two copies into -out-dir, and judge nothing")
	outDir := fs.String("out-dir", APIAuditControlRecordDir, "the directory -make-control-record writes into")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *makeControl {
		if *check != "" || *record != "" || *bucket != "" || *folder != "" || *run != "" || *jobRecord != "" || *copyKind != "" || fs.NArg() > 0 {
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
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w\n%s", err, judgeUsage)
	}

	opts := JudgeOptions{RunID: *run, CopyKind: *copyKind}
	if *jobRecord != "" {
		data, err := os.ReadFile(*jobRecord)
		if err != nil {
			return err
		}
		job, err := ParseManagerJobRecord(data)
		if err != nil {
			return err
		}
		opts.JobRecord = &job
	}
	var rec *EndRecord
	if *record != "" {
		data, err := os.ReadFile(*record)
		if err != nil {
			return err
		}
		var r EndRecord
		if err := json.Unmarshal(data, &r); err != nil {
			return fmt.Errorf("%s: %w", *record, err)
		}
		rec = &r
	} else {
		if err := VerifyManagerJobRecord(*opts.JobRecord, *run, nil); err != nil {
			return err
		}
		client := &StorageClient{Tokens: MetadataTokenSource{}}
		state, err := ReadAttemptState(ctx, GCSAttemptStore{Client: client, Bucket: *bucket}, RunPrefix(*folder, *run), opts.JobRecord.Ended())
		if err != nil {
			return err
		}
		opts.State = &state
		opts.Attempt = GCSAttemptStore{Client: client, Bucket: *bucket, Prefix: AttemptPrefix(*folder, *run, state.Newest.PodUID)}
		rec = state.Newest.End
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
	if !report.Passed {
		return fmt.Errorf("%s of run %s reads %s: %s", report.Check, report.RunID, report.Status, report.Error)
	}
	return nil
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

type jvCounts struct {
	Stored           int            `json:"stored"`
	Eligible         int            `json:"eligible"`
	Delivered        int            `json:"delivered"`
	Lost             int            `json:"lost"`
	Absent           int            `json:"absent"`
	StorageToReceipt LatencySummary `json:"storage_to_receipt"`
}

type jvProfile struct {
	Version     string             `json:"version"`
	Provisional bool               `json:"provisional"`
	Scale       *string            `json:"scale"`
	Steps       []float64          `json:"steps"`
	Axes        map[string]float64 `json:"axes"`
	Seed        int64              `json:"seed"`
}

type jvPhase struct {
	Name                    string             `json:"name"`
	Profile                 jvProfile          `json:"profile"`
	Offered                 json.RawMessage    `json:"offered"`
	Load                    *StepLoad          `json:"load"`
	Counts                  *jvCounts          `json:"counts"`
	Answers                 *R3Answers         `json:"answers"`
	Step                    *int               `json:"step"`
	StartedAt               time.Time          `json:"started_at"`
	RampEndAt               time.Time          `json:"ramp_end_at"`
	EndedAt                 time.Time          `json:"ended_at"`
	SettledAt               *time.Time         `json:"settled_at"`
	LostDeliveries          []LostDelivery     `json:"lost_deliveries"`
	ComparisonCutAt         time.Time          `json:"comparison_cut_at"`
	RequestAnswers          *ObservationParts  `json:"request_answers"`
	Registrations           json.RawMessage    `json:"registration_transcripts"`
	Frames                  json.RawMessage    `json:"recipient_transcripts"`
	Stops                   json.RawMessage    `json:"session_stops"`
	KVWritesPerS            map[string]float64 `json:"kv_writes_per_s"`
	StreamBytesRead         *uint64            `json:"stream_bytes_read"`
	StreamBytesPerDelivered *float64           `json:"stream_bytes_per_delivered"`
	Events                  []string           `json:"events"`
	Fault                   *string            `json:"fault"`
}

func (p jvPhase) loadIssue() string {
	if p.Load == nil || len(p.Load.Steady) == 0 {
		return "records no planned load beside what it sent"
	}
	if short := p.Load.shortfall(); short != "" {
		return "sent too little of its schedule to be a load point: " + short
	}
	return ""
}

type jvCluster struct {
	NATSServerVersion string `json:"nats_server_version"`
	ChartArchive      struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"chart_archive"`
	ConfigSHA256 string       `json:"config_sha256"`
	StoreVolume  *StoreVolume `json:"store_volume"`
	Servers      []struct {
		Name     string `json:"name"`
		ServerID string `json:"server_id"`
	} `json:"servers"`
	Accounts []struct {
		Name      string `json:"name"`
		JetStream bool   `json:"jetstream"`
	} `json:"accounts"`
	Streams []struct {
		Name     string    `json:"name"`
		Replicas int       `json:"replicas"`
		Read     TimedRead `json:"read"`
	} `json:"streams"`
}

type jvProgram struct {
	Program         string    `json:"program"`
	InstanceID      string    `json:"instance_id"`
	ConnectionNames []string  `json:"connection_names"`
	StartedAt       time.Time `json:"started_at"`
}

type jvProcess struct {
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	PeakMemoryBytes *uint64  `json:"peak_memory_bytes"`
	EndMemoryBytes  *uint64  `json:"end_memory_bytes"`
	PeakCPUCores    *float64 `json:"peak_cpu_cores"`
	EndCPUCores     *float64 `json:"end_cpu_cores"`
}

type jvEvent struct {
	Outcome                 string            `json:"outcome"`
	Error                   *string           `json:"error"`
	CurrentAgain            *LatencySummary   `json:"current_again"`
	KilledAt                *time.Time        `json:"killed_at"`
	NextDelivery            *LatencySummary   `json:"next_delivery"`
	RestartedAt             *time.Time        `json:"restarted_at"`
	StreamAcceptsAgainMS    *float64          `json:"stream_accepts_again_ms"`
	Sessions                json.RawMessage   `json:"sessions"`
	Phase                   *string           `json:"phase"`
	Step                    *int              `json:"step"`
	StartedAt               time.Time         `json:"started_at"`
	EndedAt                 *time.Time        `json:"ended_at"`
	InstanceID              string            `json:"instance_id"`
	MovedSessions           int               `json:"moved_sessions"`
	NotCurrent              int               `json:"not_current"`
	NoDelivery              int               `json:"no_delivery"`
	TimingObservations      *ObservationParts `json:"timing_observations"`
	TimingObservedThroughAt *time.Time        `json:"timing_observed_through_at"`
}

type jvFaultSide struct {
	Source string `json:"source"`
}

type jvFault struct {
	Outcome           string          `json:"outcome"`
	Every             int             `json:"every"`
	Dropped           int             `json:"dropped"`
	Lost              int             `json:"lost"`
	LostShare         *float64        `json:"lost_share"`
	Phase             *string         `json:"phase"`
	FaultSeen         bool            `json:"fault_seen"`
	DiscardedAttempts int             `json:"discarded_attempts"`
	MatchedLost       int             `json:"matched_lost"`
	DiscardRecords    []StoredDiscard `json:"discard_records"`
	Boundaries        faultBoundaries `json:"boundaries"`
	Evidence          []EventEvidence `json:"evidence"`
	DeliveredCounter  struct {
		Delta *float64 `json:"delta"`
	} `json:"delivered_counter"`
	DistinctReceipts    int          `json:"distinct_receipts"`
	Excess              *float64     `json:"excess"`
	Snapshots           []ObjectRef  `json:"snapshots"`
	SenderStatus        *jvFaultSide `json:"sender_status"`
	RecipientTranscript *jvFaultSide `json:"recipient_transcript"`
	CommittedEffect     *jvFaultSide `json:"committed_effect"`
	Agree               bool         `json:"agree"`
	Detected            bool         `json:"detected"`
}

type jvDrive struct {
	Outcome       string         `json:"outcome"`
	Error         *string        `json:"error"`
	Params        map[string]any `json:"params"`
	Build         string         `json:"build"`
	Reads         []DriveRead    `json:"reads"`
	HandbackProxy string         `json:"handback_proxy"`
	BytesHeld     *bool          `json:"bytes_held_in_client_send_queue"`
}

type jvReplay struct {
	Corpus struct {
		Name                     string          `json:"name"`
		Source                   string          `json:"source"`
		ManifestObject           string          `json:"manifest_object"`
		ManifestSHA256           string          `json:"manifest_sha256"`
		ManifestObjectGeneration json.RawMessage `json:"manifest_object_generation"`
		Deliveries               int             `json:"deliveries"`
		FilesVerified            bool            `json:"files_verified"`
	} `json:"corpus"`
	RatePerS      float64       `json:"rate_per_s"`
	OfferedPerS   *float64      `json:"offered_per_s"`
	Sent          int           `json:"sent"`
	Answers       AnswerSummary `json:"answers"`
	ForeignSecret struct {
		Sent    int `json:"sent"`
		Refused int `json:"refused"`
	} `json:"foreign_secret"`
}

type jvEvaluator struct {
	Rules []struct {
		Group         string   `json:"group"`
		Alert         string   `json:"alert"`
		Series        []string `json:"series"`
		Status        string   `json:"status"`
		Program       string   `json:"program"`
		MissingSeries []string `json:"missing_series"`
	} `json:"rules"`
}

type jvNotRun struct {
	Name           string `json:"name"`
	Build          string `json:"build"`
	Route          string `json:"route"`
	BeforeCounters bool   `json:"before_counters"`
}

type jvAuditTally struct {
	ByOperation         map[string]int64 `json:"by_operation"`
	ByClient            map[string]int64 `json:"by_client"`
	ByServer            map[string]int64 `json:"by_server"`
	ByAccount           map[string]int64 `json:"by_account"`
	NoClient            int64            `json:"no_client"`
	NoJetStreamAccounts map[string]int64 `json:"no_jetstream_accounts"`
	NextPulls           int64            `json:"next_pulls"`
	UnknownClients      []string         `json:"unknown_clients"`
}

type jvAuditStepServer struct {
	Server        string         `json:"server"`
	First         AuditVarzPoint `json:"first"`
	Second        AuditVarzPoint `json:"second"`
	APITotalDelta int64          `json:"api_total_delta"`
	Advisories    int64          `json:"advisories"`
}

type jvAuditStep struct {
	Phase           string              `json:"phase"`
	Index           int                 `json:"index"`
	Servers         []jvAuditStepServer `json:"servers"`
	Advisories      int64               `json:"advisories"`
	APITotalDelta   int64               `json:"api_total_delta"`
	MinimumMet      bool                `json:"minimum_met"`
	WithinTolerance bool                `json:"within_tolerance"`
	Tally           json.RawMessage     `json:"tally"`
}

type jvAuditQuiet struct {
	Server string `json:"server"`
	AuditVarzPoint
}

type jvAuditDrain struct {
	Server     string           `json:"server"`
	EqualReads []AuditVarzPoint `json:"equal_reads"`
	SystemVarz struct {
		AnsweredAt *time.Time `json:"answered_at"`
		APITotal   *int64     `json:"api_total"`
	} `json:"system_varz"`
	Marker struct {
		PublishedAt *time.Time `json:"published_at"`
		ReceivedAt  *time.Time `json:"received_at"`
	} `json:"marker"`
	TimedOut bool `json:"timed_out"`
}

type jvAudit struct {
	Connections []struct {
		Server             string     `json:"server"`
		ServerID           string     `json:"server_id"`
		DisconnectedAt     *time.Time `json:"disconnected_at"`
		Subscriptions      []string   `json:"subscriptions"`
		Dropped            int64      `json:"dropped"`
		SlowConsumerEvents int64      `json:"slow_consumer_events"`
	} `json:"connections"`
	Readiness  []AuditReadinessRecord `json:"readiness"`
	QuietPoint []jvAuditQuiet         `json:"quiet_point"`
	Steps      []jvAuditStep          `json:"steps"`
	Drain      []jvAuditDrain         `json:"drain"`
	WholeRun   struct {
		Advisories      int64 `json:"advisories"`
		APITotalDelta   int64 `json:"api_total_delta"`
		WithinTolerance bool  `json:"within_tolerance"`
	} `json:"whole_run"`
}

type judgeView struct {
	rec       *EndRecord
	cluster   *jvCluster
	programs  []jvProgram
	phases    []jvPhase
	steps     []StepRecord
	consumer  *R3ConsumerReads
	processes []jvProcess
	events    map[string][]jvEvent
	faults    map[string][]jvFault
	drives    map[string][]jvDrive
	replay    *jvReplay
	evaluator *jvEvaluator
	audit     *jvAudit
	notRun    []jvNotRun
	absent    map[string]string
}

func readJudgeView(rec *EndRecord) *judgeView {
	v := &judgeView{rec: rec, absent: map[string]string{}}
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
	section("phases", s.Phases, &v.phases)
	section("steps", s.Steps, &v.steps)
	section("consumer_reads", s.ConsumerReads, &v.consumer)
	section("processes", s.Processes, &v.processes)
	section("events", s.Events, &v.events)
	section("faults", s.Faults, &v.faults)
	section("drives", s.Drives, &v.drives)
	section("replay", s.Replay, &v.replay)
	section("evaluator", s.Evaluator, &v.evaluator)
	section("audit", s.Audit, &v.audit)
	section("not_run", s.NotRun, &v.notRun)
	return v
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
	l.put(id, ClauseFail, joinIssues(issues))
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

func readDone(r TimedRead) bool { return r.Object != nil && r.Error == nil && r.CompletedAt != nil }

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

func presentJSON(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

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

func judgeJob(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in.Record)
	var out verdictList
	out = append(out, invalidBuildVerdict(v))
	clusterVerdicts(&out, v, "job.cluster", "job.replicas")
	out.rule("job.harness-identity", harnessIdentityIssues(in.Record), "the harness's commit "+in.Record.Harness.Commit+", its controls and the loadgen binary are recorded")
	out.rule("job.target-identity", targetIdentityIssues(in.Record), fmt.Sprintf("each of %d builds under test is recorded apart from the harness, by its resolved commit or digest and its binary", len(in.Record.Builds)))
	out.from(v, "job.not-served", []string{"evaluator"}, func() ([]string, string) { return notServedIssues(v) })
	out.from(v, "job.durable-results", []string{"phases", "consumer_reads", "processes"}, func() ([]string, string) {
		return durableIssues(v, in.Job), "the attempt's counts, reads, identities and status are stored and its end is complete"
	})
	out.from(v, "job.profile", []string{"phases"}, func() ([]string, string) { return profileIssues(v, in) })
	out.from(v, "job.chart-once", []string{"cluster"}, func() ([]string, string) {
		var issues issueList
		a := v.cluster.ChartArchive
		if base := path.Base(a.Path); a.Path == "" || !strings.HasPrefix(base, "nats-") || !strings.HasSuffix(base, ".tgz") {
			issues.addf("the chart archive %q is no nats-<version>.tgz", a.Path)
		}
		if !sha256Pattern.MatchString(a.SHA256) {
			issues.addf("the chart archive %s has no SHA-256", a.Path)
		}
		return issues, "the cluster is the render of the one chart archive " + a.Path
	})
	return out, nil
}

func invalidBuildVerdict(v *judgeView) ClauseVerdict {
	rec := v.rec
	var failed []string
	for _, b := range rec.Builds {
		if deref(b.Error) != "" && b.BinarySHA256 == nil {
			failed = append(failed, b.Program+": "+*b.Error)
		}
	}
	const id = "job.invalid-build"
	switch {
	case rec.Status == StatusFailed && !rec.LoadOffered && len(failed) > 0 && len(v.phases) == 0:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: "failed.json stores the build's error (" + strings.Join(failed, "; ") + ") and the run offered no load"}
	case rec.Status != StatusFailed && len(failed) == 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "every build under test was fetched or built: no build is invalid"}
	}
	return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf(
		"the record is neither an invalid build's stored failure (failed.json, a build's error, no offered load) nor a valid build's run: status %s, load_offered %v, %d failed build(s), %d phase(s)",
		rec.Status, rec.LoadOffered, len(failed), len(v.phases))}
}

func clusterVerdicts(out *verdictList, v *judgeView, clusterID, replicasID string) {
	if why, absent := v.absent["cluster"]; absent {
		out.putAll(ClauseIncomplete, why, clusterID, replicasID)
		return
	}
	servers, replicas := clusterIssues(v.cluster)
	out.rule(clusterID, servers, fmt.Sprintf("the run's own %d NATS servers, nats-server %s", len(v.cluster.Servers), v.cluster.NATSServerVersion))
	out.rule(replicasID, replicas, fmt.Sprintf("each of %d streams holds 3 replicas by its /jsz read", len(v.cluster.Streams)))
}

func clusterIssues(c *jvCluster) (servers, replicas issueList) {
	if len(c.Servers) != 3 {
		servers.addf("the cluster ran %d NATS servers, not 3", len(c.Servers))
	}
	for _, s := range c.Servers {
		if s.Name == "" || s.ServerID == "" {
			servers.addf("a server has no name or id (%q, %q)", s.Name, s.ServerID)
		}
	}
	if c.NATSServerVersion == "" {
		servers.addf("the record names no nats-server version")
	}
	if !sha256Pattern.MatchString(c.ConfigSHA256) {
		servers.addf("the rendered configuration has no SHA-256")
	}
	if len(c.Streams) == 0 {
		replicas.addf("no stream was read from /jsz")
	}
	for _, s := range c.Streams {
		if s.Replicas != 3 {
			replicas.addf("stream %s holds %d replicas, not 3", s.Name, s.Replicas)
		}
		if !readDone(s.Read) {
			replicas.addf("stream %s has no complete /jsz read", s.Name)
		}
	}
	return servers, replicas
}

func harnessIdentityIssues(rec *EndRecord) []string {
	var issues issueList
	h := rec.Harness
	if !commitPattern.MatchString(h.Commit) {
		issues.addf("the harness commit %q is not a full commit", h.Commit)
	}
	if !sha256Pattern.MatchString(h.LoadgenSHA256) {
		issues.addf("the loadgen binary has no SHA-256")
	}
	if h.GoVersion == "" {
		issues.addf("the record names no Go version")
	}
	for _, c := range h.Controls {
		if c.Path == "" || !sha256Pattern.MatchString(c.SHA256) {
			issues.addf("the harness control %q has no SHA-256", c.Path)
		}
	}
	return issues
}

func targetIdentityIssues(rec *EndRecord) []string {
	var issues issueList
	if len(rec.Builds) == 0 {
		issues.addf("the record names no build under test")
	}
	for _, b := range rec.Builds {
		switch b.Requested.Kind {
		case "commit", "baseline":
			if b.Commit == nil || !commitPattern.MatchString(*b.Commit) {
				issues.addf("build %s has no resolved commit", b.Program)
			}
		case "digest":
			if b.Digest == nil || *b.Digest == "" {
				issues.addf("build %s has no digest", b.Program)
			}
		default:
			issues.addf("build %s states no request (%q)", b.Program, b.Requested.Kind)
		}
		if deref(b.Error) != "" {
			issues.addf("build %s failed: %s", b.Program, *b.Error)
		}
		switch {
		case b.BinarySHA256 == nil || !sha256Pattern.MatchString(*b.BinarySHA256):
			issues.addf("build %s has no binary SHA-256", b.Program)
		case *b.BinarySHA256 == rec.Harness.LoadgenSHA256:
			issues.addf("build %s is recorded as the harness's own binary, not apart from it", b.Program)
		}
	}
	return issues
}

func notServedIssues(v *judgeView) ([]string, string) {
	var issues issueList
	before := len(v.rec.Builds) > 0 && !slices.ContainsFunc(v.rec.Builds, func(b BuildResult) bool { return !b.BeforeCounters })
	started, programsRead := runFilePrograms(v.rec)
	notServed := 0
	var notRun []string
	for _, r := range v.evaluator.Rules {
		switch r.Status {
		case "not_served":
			notServed++
			if !before {
				issues.addf("rule %s/%s is not served by a build with before_counters: false", r.Group, r.Alert)
			}
			if len(r.MissingSeries) == 0 {
				issues.addf("the not-served rule %s/%s names no series the build lacks", r.Group, r.Alert)
			}
		case "not_run":
			needs := rulePrograms(r.Series)
			switch {
			case !programsRead:
				issues.addf("the not_run rule %s/%s is unchecked: the record's run file names no programs", r.Group, r.Alert)
			case len(needs) == 0:
				issues.addf("the not_run rule %s/%s names no series", r.Group, r.Alert)
			case r.Program != strings.Join(needs, ","):
				issues.addf("the not_run rule %s/%s names the program %q, but its series %v are served by %s", r.Group, r.Alert, r.Program, r.Series, strings.Join(needs, ","))
			}
			for _, p := range needs {
				if started[p] {
					issues.addf("rule %s/%s is not_run, but the run file starts %s, which serves its series %v", r.Group, r.Alert, p, r.Series)
				}
			}
			notRun = append(notRun, fmt.Sprintf("%s/%s (%s)", r.Group, r.Alert, r.Program))
		}
	}
	for _, n := range v.notRun {
		if !n.BeforeCounters {
			issues.addf("%s was not run for route %s, which build %s with before_counters: false does not serve", n.Name, n.Route, n.Build)
		}
	}
	detail := fmt.Sprintf("%d of %d rules not served, each by a build with before_counters: true, and none fails the run", notServed, len(v.evaluator.Rules))
	if len(notRun) > 0 {
		detail += "; not run, each for a program the run file does not start: " + strings.Join(notRun, ", ")
	}
	return issues, detail
}

func runFilePrograms(rec *EndRecord) (started map[string]bool, ok bool) {
	programs, ok := rec.Run.Effective["programs"].([]any)
	if !ok {
		return nil, false
	}
	started = map[string]bool{}
	for _, p := range programs {
		entry, _ := p.(map[string]any)
		name, _ := entry["program"].(string)
		if name == "" || (name == programDispatch && rec.Run.Effective["dispatch"] == DispatchOff) {
			continue
		}
		started[name] = true
	}
	return started, true
}

func durableIssues(v *judgeView, job *ManagerJobRecord) []string {
	var issues issueList
	rec := v.rec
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
	for _, o := range rec.ProcessOutput {
		if o.WaitResult == nil {
			issues.addf("%s has no Wait result", o.InstanceID)
		}
		for _, s := range o.Streams {
			if !s.EOF || !s.Flushed || len(s.Errors) > 0 {
				issues.addf("the %s of %s is not complete", s.Stream, o.InstanceID)
			}
		}
	}
	if f := rec.Finalization; f == nil || f.TimedOut || f.CompletedAt == nil {
		issues.addf("the finalization did not complete inside its bound")
	}
	for _, f := range rec.Finalizers {
		if f.Verdict != VerdictPass {
			issues.addf("finalizer %s reads %s", f.Name, f.Verdict)
		}
	}
	if len(v.phases) == 0 {
		issues.addf("the record holds no phase")
	}
	for _, p := range v.phases {
		if p.Counts == nil {
			issues.addf("phase %s holds no counts", p.Name)
		}
		if !presentJSON(p.Offered) {
			issues.addf("phase %s holds no offered load", p.Name)
		}
	}
	if v.consumer == nil || v.consumer.Reads == 0 {
		issues.addf("the record holds no consumer read")
	}
	if len(v.processes) == 0 {
		issues.addf("the record holds no process's memory and CPU")
	}
	if job != nil && !job.Ended() {
		issues.addf("the Job %s has not ended", job.Name)
	}
	return issues
}

func profileIssues(v *judgeView, in *JudgeInput) ([]string, string) {
	var issues issueList
	if len(v.phases) == 0 {
		issues.addf("the record holds no phase")
	}
	pf, err := in.profiles()
	if err != nil {
		issues.addf("the committed profiles file does not load: %v", err)
		return issues, ""
	}
	var versions []string
	for _, p := range v.phases {
		pv, ok := profileVersionOf(pf, p.Profile.Version)
		switch {
		case !ok:
			issues.addf("phase %s names profile version %q, which the committed profiles file lacks", p.Name, p.Profile.Version)
		case pv.Provisional != p.Profile.Provisional:
			issues.addf("phase %s records version %s as provisional %v, the profiles file as %v", p.Name, pv.Name, p.Profile.Provisional, pv.Provisional)
		}
		if p.Profile.Seed == 0 {
			issues.addf("phase %s records no seed", p.Name)
		}
		if !slices.Contains(versions, p.Profile.Version) {
			versions = append(versions, p.Profile.Version)
		}
	}
	return issues, "each phase records its committed profile version " + strings.Join(versions, ", ") + " and its seed"
}

func profileVersionOf(pf *ProfilesFile, name string) (ProfileVersion, bool) {
	i := slices.IndexFunc(pf.Versions, func(v ProfileVersion) bool { return v.Name == name })
	if i < 0 {
		return ProfileVersion{}, false
	}
	return pf.Versions[i], true
}

func judgeProduction(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in.Record)
	rec := in.Record
	var out verdictList
	var merge issueList
	if !commitPattern.MatchString(rec.Harness.Commit) {
		merge.addf("the harness commit %q is not a full commit", rec.Harness.Commit)
	}
	if len(rec.Builds) == 0 {
		merge.addf("the record holds no build identity")
	}
	for _, b := range rec.Builds {
		if b.Requested.Kind != "commit" || b.Commit == nil || *b.Commit != rec.Harness.Commit {
			merge.addf("build %s is not a build of the merge commit %s", b.Program, rec.Harness.Commit)
		}
		if b.BinarySHA256 == nil || !sha256Pattern.MatchString(*b.BinarySHA256) {
			merge.addf("build %s has no binary SHA-256", b.Program)
		}
		if deref(b.Error) != "" {
			merge.addf("build %s failed: %s", b.Program, *b.Error)
		}
	}
	out.rule("production.merge-build", merge, "every build under test is of the merge commit "+rec.Harness.Commit+", with its binary")
	out.from(v, "production.cluster", []string{"cluster"}, func() ([]string, string) {
		servers, replicas := clusterIssues(v.cluster)
		return append(servers, replicas...), "the run's own three NATS servers, each stream with 3 replicas"
	})
	out.from(v, "production.durable-results", []string{"phases", "consumer_reads", "processes"}, func() ([]string, string) {
		return durableIssues(v, in.Job), "the attempt's results are stored and its end is complete"
	})
	out.from(v, "production.counts", []string{"phases"}, func() ([]string, string) {
		return r3CountIssues(v), "each phase holds R3's counts"
	})
	out.from(v, "production.profile", []string{"phases"}, func() ([]string, string) { return profileIssues(v, in) })
	return out, nil
}

func judgeEventsSideA(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in.Record)
	var out verdictList
	phases := []string{"phases"}
	out.from(v, "events.counts", phases, func() ([]string, string) {
		return r3CountIssues(v), "each phase holds its offered load and R3's counts"
	})
	out.from(v, "events.timings", phases, func() ([]string, string) { return timingIssues(ctx, in, v) })
	out = append(out, consumerReadsVerdict(v))
	out.from(v, "events.stream-bytes", phases, func() ([]string, string) {
		var issues issueList
		for _, p := range v.phases {
			if p.StreamBytesRead == nil || p.StreamBytesPerDelivered == nil {
				issues.addf("phase %s holds no stream bytes per delivered message", p.Name)
			}
		}
		return issues, "each phase holds the stream bytes read for each delivered message"
	})
	out.from(v, "events.kv-rate", phases, func() ([]string, string) {
		var issues issueList
		for _, p := range v.phases {
			if len(p.KVWritesPerS) == 0 {
				issues.addf("phase %s holds no key-value write rate", p.Name)
			}
		}
		return issues, "each phase holds the key-value writes a second of each bucket"
	})
	out.from(v, "events.resources", []string{"processes"}, func() ([]string, string) {
		var issues issueList
		kinds := map[string]bool{}
		for _, p := range v.processes {
			kinds[p.Kind] = true
			if p.PeakMemoryBytes == nil || p.EndMemoryBytes == nil || p.PeakCPUCores == nil || p.EndCPUCores == nil {
				issues.addf("process %s has no peak and end memory and CPU", p.Name)
			}
		}
		for _, kind := range []string{"program", "nats_server", "harness"} {
			if !kinds[kind] {
				issues.addf("no process of kind %s is measured", kind)
			}
		}
		return issues, fmt.Sprintf("the peak and end memory and CPU of each of %d processes", len(v.processes))
	})
	out = append(out, noLossVerdict(v), dropVerdict(v), countAtSendVerdict(v), storeFaultsVerdict(v))
	return out, nil
}

func stepReadIssues(s StepRecord) []string {
	var issues issueList
	for _, failure := range s.Failures {
		issues.addf("%s: %s", stepName(s), failure.Detail)
	}
	return issues
}

func refusalsVerdict(rec *EndRecord, id string) ClauseVerdict {
	if rec.Execution.Executor != ExecutorLoad {
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "the run is an external test's, which sends none of the harness's load"}
	}
	v := readJudgeView(rec)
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
		for _, axis := range slices.Sorted(maps.Keys(p.Load.Refused)) {
			refused := p.Load.Refused[axis]
			for _, status := range slices.Sorted(maps.Keys(refused.Unexplained)) {
				issues.addf("phase %s: %g of %s refused (%s) with no event to explain it", p.Name, refused.Unexplained[status], axis, status)
			}
			for _, n := range refused.Explained {
				explained += n
			}
		}
	}
	if v.consumer != nil && v.consumer.Missed > 0 {
		issues.addf("%d consumer samples were not answered whole within their bound", v.consumer.Missed)
	}
	for _, s := range v.steps {
		issues = append(issues, stepReadIssues(s)...)
	}
	if len(issues) > 0 {
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues)}
	}
	detail := fmt.Sprintf("the system refused nothing across %d phase(s)", len(v.phases))
	if explained > 0 {
		detail = fmt.Sprintf("an event explains each refusal of the system across %d phase(s): %g, summed over the axes", len(v.phases), explained)
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: detail}
}

func noLossVerdict(v *judgeView) ClauseVerdict {
	const id = "events.no-loss"
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	var issues, unsettled issueList
	clean := 0
	for _, p := range v.phases {
		if p.Fault != nil {
			continue
		}
		clean++
		switch {
		case p.Counts == nil:
			issues.addf("phase %s holds no counts", p.Name)
		case p.SettledAt == nil:
			unsettled.addf("phase %s ended before its settle: its %d lost deliveries are what was owed at its cut", p.Name, p.Counts.Lost)
		case p.Counts.Lost > 0:
			issues.addf("phase %s lost %d deliveries with no planted fault", p.Name, p.Counts.Lost)
		}
	}
	switch {
	case len(issues) > 0:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues)}
	case len(unsettled) > 0:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: joinIssues(unsettled)}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("no delivery lost in the %d settled phase(s) with no planted fault", clean)}
}

func consumerReadsVerdict(v *judgeView) ClauseVerdict {
	const id = "events.consumer-reads"
	if why, absent := v.absent["consumer_reads"]; absent {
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
	if c.MaxGapS != nil && *c.MaxGapS > 1.1*c.IntervalS {
		issues.addf("two consecutive consumer reads started %gs apart, more than 10%% over their %gs interval", *c.MaxGapS, c.IntervalS)
	}
	switch {
	case len(issues) > 0:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues)}
	case c.MaxGapS == nil:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: "consumer_reads holds no max_gap_s, so the reads' cadence is unknown"}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("%d consumer reads every 10 seconds, none missed, at most %gs apart", c.Reads, *c.MaxGapS)}
}

func r3CountIssues(v *judgeView) []string {
	var issues issueList
	if len(v.phases) == 0 {
		issues.addf("the record holds no phase")
	}
	for _, p := range v.phases {
		if !presentJSON(p.Offered) {
			issues.addf("phase %s holds no offered load", p.Name)
		}
		if issue := p.loadIssue(); issue != "" {
			issues.addf("phase %s %s", p.Name, issue)
		}
		switch c := p.Counts; {
		case c == nil:
			issues.addf("phase %s holds no counts", p.Name)
		case c.Stored == 0:
			issues.addf("phase %s stored no message", p.Name)
		case !c.StorageToReceipt.sampled():
			issues.addf("phase %s holds no storage-to-receipt time", p.Name)
		}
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
		issues = append(issues, requestTimingIssues(ctx, in, p)...)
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
	history, historyIssues := readTimingHistory(v)
	issues = append(issues, historyIssues...)
	for i, e := range v.events["reconnect_all"] {
		if e.CurrentAgain == nil || !e.CurrentAgain.sampled() {
			issues.addf("reconnect_all[%d] holds no time until each session is current again", i)
		}
		issues = append(issues, sessionTimingIssues(ctx, in, history, "current_again", e)...)
		if e.TimingObservations != nil {
			sessionCount += e.TimingObservations.Count
		}
	}
	for i, e := range v.events["kill_delivering_replica"] {
		if e.KilledAt == nil || e.NextDelivery == nil || !e.NextDelivery.sampled() {
			issues.addf("kill_delivering_replica[%d] holds no time from the kill to each next delivery", i)
		}
		issues = append(issues, sessionTimingIssues(ctx, in, history, "next_delivery", e)...)
		if e.TimingObservations != nil {
			sessionCount += e.TimingObservations.Count
		}
	}
	for i, e := range v.events["kill_nats_server"] {
		if e.KilledAt == nil || e.RestartedAt == nil || e.StreamAcceptsAgainMS == nil {
			issues.addf("kill_nats_server[%d] holds no time until the stream accepts again", i)
		}
	}
	for i, e := range v.events["revoke_credential"] {
		var sessions []R3RevokedSession
		if err := json.Unmarshal(e.Sessions, &sessions); err != nil || len(sessions) == 0 {
			issues.addf("revoke_credential[%d] names no revoked session", i)
		}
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
		data, err := in.Attempt.ReadObject(ctx, object, ref.ObjectGeneration)
		if err != nil {
			issues.addf("timing part %s: %v", object, err)
			continue
		}
		if uint64(len(data)) != ref.Bytes || sha256Hex(data) != ref.SHA256 {
			issues.addf("timing part %s differs from its cited size or SHA-256", object)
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

func requestTimingIssues(ctx context.Context, in *JudgeInput, phase jvPhase) []string {
	var issues issueList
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
		switch kind {
		case "request_answer":
			if err := json.Unmarshal(raw, &answer); err != nil {
				issues.addf("phase %s has an unreadable request answer", phase.Name)
				return
			}
		case "webhook_delivery":
			var replay struct {
				workloadAnswer
				HTTPStatus *int `json:"status"`
			}
			if err := json.Unmarshal(raw, &replay); err != nil {
				issues.addf("phase %s has an unreadable replay answer", phase.Name)
				return
			}
			answer = replay.workloadAnswer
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
		if answer.MS < 0 || !answerOutcomeValid(answer) {
			issues.addf("phase %s request %d has an invalid answer time or status: %s %q on %s",
				phase.Name, answer.RequestID, answer.Kind, answer.Status, cmp.Or(answer.Transport, answerHTTP))
		}
		window := &answerWindow{answerScope{phase.Name, *phase.Step}, phase.StartedAt, phase.RampEndAt, phase.EndedAt}
		label := window.label(answer)
		if answer.Window != label {
			issues.addf("phase %s request %d labels %s as %s", phase.Name, answer.RequestID, label, answer.Window)
		}
		if label == "steady" {
			samples[answer.Kind] = append(samples[answer.Kind], answer.MS)
			statuses[answer.Kind][answer.Status]++
		}
		if ms, ok := window.sinceScheduled(answer); ok {
			scheduled[answer.Kind] = append(scheduled[answer.Kind], ms)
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
	return issues
}

type timingRegistration struct {
	SessionID        string
	ListenerInstance string
	At               time.Time
	Status           int
	Err              string
}

type timingFrame struct {
	SessionID        string
	ListenerInstance string
	StreamSeq        uint64
	StoredAt         time.Time
	ReceivedAt       time.Time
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
	last := -1
	frameScopes := map[answerScope]bool{}
	for _, name := range []string{"reconnect_all", "kill_delivering_replica"} {
		for _, event := range v.events[name] {
			for i := range v.phases {
				p := &v.phases[i]
				if event.Phase != nil && event.Step != nil && p.Step != nil && p.Name == *event.Phase && *p.Step == *event.Step {
					last = max(last, i)
					if name == "kill_delivering_replica" {
						frameScopes[answerScope{p.Name, *p.Step}] = true
					}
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
		if p.Step != nil && frameScopes[answerScope{p.Name, *p.Step}] {
			decode("recipient_transcripts", p.Frames, &h.frames)
		}
	}
	return history, issues
}

func sessionTimingIssues(ctx context.Context, in *JudgeInput, history []timingPhaseHistory, kind string, event jvEvent) []string {
	var issues issueList
	var phase *jvPhase
	var current *timingPhaseHistory
	latest := map[string]*timingRegistration{}
	stopped := map[string]time.Time{}
	for i := range history {
		h := &history[i]
		for j := range h.registrations {
			answer := &h.registrations[j]
			if answer.At.After(event.StartedAt) || answer.Status/100 != 2 || answer.Err != "" {
				continue
			}
			if prior := latest[answer.SessionID]; prior == nil || !answer.At.Before(prior.At) {
				latest[answer.SessionID] = answer
			}
		}
		for _, stop := range h.stops {
			if stop.Delete.Status/100 == 2 && stop.Delete.Err == "" && !stop.Delete.AnsweredAt.After(event.StartedAt) &&
				stop.Delete.AnsweredAt.After(stopped[stop.SessionID]) {
				stopped[stop.SessionID] = stop.Delete.AnsweredAt
			}
		}
		p := h.phase
		if event.Phase != nil && event.Step != nil && p.Step != nil && p.Name == *event.Phase && *p.Step == *event.Step {
			phase, current = p, h
			break
		}
	}
	expected := map[string]bool{}
	for id, registration := range latest {
		if !stopped[id].Before(registration.At) || kind == "next_delivery" && registration.ListenerInstance != event.InstanceID {
			continue
		}
		expected[id] = true
	}
	if phase == nil || kind == "next_delivery" && event.InstanceID == "" {
		issues.addf("%s has no matching phase or killed instance", kind)
	}
	firstFrames := map[string]*timingFrame{}
	firstAnswers := map[[2]string]time.Time{}
	if current != nil {
		for i := range current.frames {
			frame := &current.frames[i]
			if kind == "next_delivery" && event.KilledAt != nil && !frame.ReceivedAt.Before(*event.KilledAt) && !frame.ReceivedAt.After(phase.EndedAt) {
				first := firstFrames[frame.SessionID]
				if first == nil || frame.ReceivedAt.Before(first.ReceivedAt) {
					firstFrames[frame.SessionID] = frame
				}
			}
		}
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
		origin := new(event.StartedAt)
		var at *time.Time
		var firstFrame *timingFrame
		if kind == "next_delivery" {
			origin = event.KilledAt
			if event.TimingObservedThroughAt == nil || !event.TimingObservedThroughAt.Equal(phase.EndedAt) || !observation.ThroughAt.Equal(phase.EndedAt) {
				issues.addf("%s session %s does not observe through step end", kind, observation.SessionID)
			}
			firstFrame = firstFrames[observation.SessionID]
			if firstFrame != nil {
				at = new(firstFrame.ReceivedAt)
			}
		} else {
			if first, found := firstAnswers[[2]string{observation.SessionID, observation.ListenerInstance}]; found && !first.After(observation.ThroughAt) {
				at = new(first)
			}
			if event.EndedAt == nil || observation.ThroughAt.After(*event.EndedAt) {
				issues.addf("%s session %s has no valid observation boundary", kind, observation.SessionID)
			}
		}
		if origin == nil || observation.OriginAt == nil || !observation.OriginAt.Equal(*origin) || observation.ThroughAt.Before(*origin) {
			issues.addf("%s session %s uses a different origin", kind, observation.SessionID)
		}
		if at == nil {
			missing++
			if observation.ObservedAt != nil || observation.MS != nil {
				issues.addf("%s session %s invents a missing observation", kind, observation.SessionID)
			}
		} else if observation.ObservedAt == nil || observation.MS == nil || !observation.ObservedAt.Equal(*at) || origin == nil ||
			math.Abs(*observation.MS-float64(at.Sub(*origin))/float64(time.Millisecond)) > 0.001 {
			issues.addf("%s session %s does not time its first matching observation", kind, observation.SessionID)
		} else {
			samples = append(samples, *observation.MS)
		}
		if firstFrame != nil && (observation.StreamSeq == nil || *observation.StreamSeq != firstFrame.StreamSeq ||
			observation.StoredAt == nil || !observation.StoredAt.Equal(firstFrame.StoredAt) || observation.ListenerInstance != firstFrame.ListenerInstance) {
			issues.addf("%s session %s cites a different frame", kind, observation.SessionID)
		}
	})
	issues = append(issues, partIssues...)
	for id := range expected {
		if !seen[id] {
			issues.addf("%s has no individual sessions record for expected recipient %s", kind, id)
		}
	}
	wantCount, wantMissing, summary := event.MovedSessions, event.NoDelivery, event.NextDelivery
	if kind == "current_again" {
		wantMissing, summary = event.NotCurrent, event.CurrentAgain
		_ = json.Unmarshal(event.Sessions, &wantCount)
	}
	if wantCount != len(expected) {
		issues.addf("%s reports %d sessions, registration and successful-stop history requires %d", kind, wantCount, len(expected))
	}
	wantCount = len(expected)
	if event.TimingObservations == nil || len(seen) != wantCount || len(seen) != event.TimingObservations.Count {
		issues.addf("%s has %d individual sessions, want %d", kind, len(seen), wantCount)
	}
	if summary == nil || !sameLatency(latencySummary(samples), *summary) || missing != wantMissing || len(samples)+missing != wantCount {
		issues.addf("%s aggregate or missing count differs from its individual sessions", kind)
	}
	return issues
}

func phasesWithFault(v *judgeView, fault string) []string {
	var names []string
	for _, p := range v.phases {
		if p.Fault != nil && *p.Fault == fault {
			names = append(names, p.Name)
		}
	}
	return names
}

func dropVerdict(v *judgeView) ClauseVerdict {
	const id = "events.drop"
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	planted, recs := phasesWithFault(v, "drop_after_storage"), v.faults["drop_after_storage"]
	if len(planted) == 0 && len(recs) == 0 {
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no drop_after_storage is planted: no delivery is dropped"}
	}
	if len(recs) != len(planted) {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%d phase(s) plant drop_after_storage, the record holds %d fault record(s)", len(planted), len(recs))}
	}
	var shown, unseen, off []string
	for i, r := range recs {
		if r.Dropped == 0 && r.Lost == 0 && len(r.DiscardRecords) == 0 {
			unseen = append(unseen, fmt.Sprintf("drop_after_storage[%d] shows neither discarded nor lost deliveries", i))
			continue
		}
		phase := slices.IndexFunc(v.phases, func(p jvPhase) bool {
			return r.Phase != nil && p.Name == *r.Phase && p.Fault != nil && *p.Fault == "drop_after_storage"
		})
		if phase < 0 {
			off = append(off, fmt.Sprintf("drop_after_storage[%d] names no planted phase", i))
			continue
		}
		p := v.phases[phase]
		cut, err := dropJudgeCut(p, r)
		if err == nil {
			var comparison DropReconciliation
			comparison, err = reconcileStoredDiscards(cut, r.DiscardRecords)
			if err == nil && (comparison.Dropped != r.Dropped || comparison.DiscardedAttempts != r.DiscardedAttempts || comparison.MatchedLost != r.MatchedLost) {
				err = errors.New("discard counts differ from the recorded attempts and independent lost identities")
			}
		}
		if err == nil && (r.Outcome != "made" || !r.FaultSeen || r.Every < 1 || r.LostShare == nil || p.Counts == nil ||
			r.Lost != p.Counts.Lost || r.Lost != len(p.LostDeliveries) || p.Counts.Delivered+r.Lost == 0) {
			err = errors.New("fault outcome or independent full lost set is missing or inconsistent")
		}
		if err == nil {
			share := float64(p.Counts.Lost) / float64(p.Counts.Delivered+p.Counts.Lost)
			if math.Abs(*r.LostShare-share) > 1e-12 || relDiff(share, 1/float64(r.Every)) > 0.5 {
				err = fmt.Errorf("full independent loss %.3f%% is not the recorded share within 50%% of 1/%d", 100*share, r.Every)
			}
		}
		if err != nil {
			off = append(off, fmt.Sprintf("drop_after_storage[%d]: %v", i, err))
			continue
		}
		shown = append(shown, fmt.Sprintf("drop_after_storage[%d] discarded %d identities in %d attempts and independently lost %.3f%% (every %d)", i, r.Dropped, r.DiscardedAttempts, 100**r.LostShare, r.Every))
	}
	switch {
	case len(off) > 0 || len(shown) > 0 && len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: joinIssues(slices.Concat(off, unseen))}
	case len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "the planted drop shows no loss: " + joinIssues(unseen)}
	}
	return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(shown)}
}

func dropJudgeCut(p jvPhase, r jvFault) (faultCut, error) {
	cut := faultCut{Lost: p.LostDeliveries, MeasuredFrom: p.RampEndAt, WorkloadStoppedAt: p.EndedAt, ComparisonCutAt: p.ComparisonCutAt}
	if p.Counts == nil || p.SettledAt == nil || r.Boundaries.MeasuredFrom == nil || r.Boundaries.WorkloadStoppedAt == nil ||
		r.Boundaries.SettledAt == nil || r.Boundaries.ComparisonCutAt == nil {
		return cut, errors.New("no independent settled phase or fault window")
	}
	cut.SettledAt = *p.SettledAt
	if !cut.MeasuredFrom.Equal(*r.Boundaries.MeasuredFrom) || !cut.WorkloadStoppedAt.Equal(*r.Boundaries.WorkloadStoppedAt) ||
		!cut.SettledAt.Equal(*r.Boundaries.SettledAt) || !cut.ComparisonCutAt.Equal(*r.Boundaries.ComparisonCutAt) {
		return cut, errors.New("fault and independent phase windows differ")
	}
	cut.Counts = StorageToReceiptSummary{Stored: p.Counts.Stored, Eligible: p.Counts.Eligible, Delivered: p.Counts.Delivered, Lost: p.Counts.Lost, Absent: p.Counts.Absent}
	if err := json.Unmarshal(p.Frames, &cut.Frames); err != nil {
		return cut, fmt.Errorf("recipient transcripts: %w", err)
	}
	for _, value := range []struct {
		kind string
		dst  any
	}{{"stream_id", &cut.StreamID}, {"stored_messages", &cut.Stored}, {"eligible_deliveries", &cut.Eligible}} {
		found := false
		for _, evidence := range r.Evidence {
			if evidence.Kind != value.kind {
				continue
			}
			if found {
				return cut, fmt.Errorf("duplicate %s evidence", value.kind)
			}
			found = true
			if err := json.Unmarshal([]byte(evidence.Detail), value.dst); err != nil {
				return cut, fmt.Errorf("%s evidence: %w", value.kind, err)
			}
		}
		if !found {
			return cut, fmt.Errorf("no independent %s evidence", value.kind)
		}
	}
	return cut, nil
}

func countAtSendVerdict(v *judgeView) ClauseVerdict {
	const id = "events.count-at-send"
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	planted, recs := phasesWithFault(v, "count_at_send"), v.faults["count_at_send"]
	if len(planted) == 0 && len(recs) == 0 {
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no count_at_send is planted"}
	}
	if len(recs) < len(planted) {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%d phase(s) plant count_at_send, the record holds %d fault record(s)", len(planted), len(recs))}
	}
	var issues issueList
	for i, r := range recs {
		delta, excess := r.DeliveredCounter.Delta, r.Excess
		switch {
		case delta == nil || excess == nil || len(r.Snapshots) == 0:
			return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("count_at_send[%d] holds no delivered count from raw /metrics snapshots", i)}
		case math.Abs(*excess-(*delta-float64(r.DistinctReceipts))) > 1e-6:
			issues.addf("count_at_send[%d]'s excess %v is not the delivered count %v less the %d distinct receipts", i, *excess, *delta, r.DistinctReceipts)
		case *excess <= 0:
			issues.addf("count_at_send[%d] counts %v delivered against %d distinct receipts: no excess", i, *delta, r.DistinctReceipts)
		}
	}
	if len(issues) > 0 {
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(issues)}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("each of %d count_at_send fault(s) counts delivered above the distinct receipts", len(recs))}
}

func storeFaultsVerdict(v *judgeView) ClauseVerdict {
	const id = "events.drive-faults"
	if why, absent := v.absent["phases"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	var shown, unseen []string
	for _, fault := range storeFaults {
		name := fault.name
		planted, recs := phasesWithFault(v, name), v.faults[name]
		if len(recs) < len(planted) {
			return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%d phase(s) plant %s, the record holds %d fault record(s)", len(planted), name, len(recs))}
		}
		for i, r := range recs {
			for _, side := range []*jvFaultSide{r.SenderStatus, r.RecipientTranscript, r.CommittedEffect} {
				if side == nil || side.Source == "" {
					return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%s[%d] does not compare the sender's status, the transcripts and the committed effect", name, i)}
				}
			}
			if r.Detected {
				shown = append(shown, fmt.Sprintf("%s[%d] shows its fault (the three observations agree: %v)", name, i, r.Agree))
			} else {
				unseen = append(unseen, fmt.Sprintf("%s[%d] does not show its fault", name, i))
			}
		}
	}
	switch {
	case len(shown) == 0 && len(unseen) == 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no F-envoy-64 store fault is planted"}
	case len(shown) > 0 && len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: joinIssues(slices.Concat(unseen, shown))}
	case len(unseen) > 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: joinIssues(unseen)}
	}
	return ClauseVerdict{ID: id, Status: ClauseFail, Detail: joinIssues(shown)}
}

type namedRead struct {
	name string
	read TimedRead
}

func stepServerReads(sv StepServerReads) []namedRead {
	reads := []namedRead{
		{"heap profile", sv.HeapProfile}, {"debug=1 heap profile", sv.HeapDebug1}, {"/varz", sv.Varz},
		{"/raftz", sv.Raftz}, {"memory.current", sv.MemoryCurrent}, {"memory.stat", sv.MemoryStat},
	}
	for i, p := range sv.JSZPages {
		reads = append(reads, namedRead{fmt.Sprintf("/jsz page %d", i), p})
	}
	return reads
}

func stepName(s StepRecord) string {
	return fmt.Sprintf("step %s/%d (%vx)", s.Phase, s.Index, s.LoadFactor)
}

func (v *judgeView) stepLoadIssue(s StepRecord) string {
	i := slices.IndexFunc(v.phases, func(p jvPhase) bool { return p.Name == s.Phase && p.Step != nil && *p.Step == s.Index })
	if i < 0 {
		return "has no phase record"
	}
	return v.phases[i].loadIssue()
}

func judgeMemory(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in.Record)
	var out verdictList
	steps := []string{"steps"}
	out.from(v, "memory.points", []string{"steps", "phases"}, func() ([]string, string) {
		var factors []float64
		var short issueList
		for _, s := range v.steps {
			if issue := v.stepLoadIssue(s); issue != "" {
				short.addf("%s %s", stepName(s), issue)
				continue
			}
			if !slices.Contains(factors, s.LoadFactor) {
				factors = append(factors, s.LoadFactor)
			}
		}
		if len(factors) < 5 {
			return append([]string{fmt.Sprintf("the run has %d load points, fewer than 5", len(factors))}, short...), ""
		}
		said := fmt.Sprintf("%d load points: %v", len(factors), factors)
		if v.cluster != nil && v.cluster.StoreVolume != nil && v.cluster.StoreVolume.FasterThanProduction {
			disk := v.cluster.StoreVolume
			said += fmt.Sprintf(", on disks of %g operations a second where production's servers do %g, so they are no points that production is shown to carry", disk.IOPerS, disk.ProductionIOPerS)
		}
		return nil, strings.Join(append([]string{said}, short...), "; ")
	})
	out.from(v, "memory.complete", steps, func() ([]string, string) {
		var issues issueList
		want := 0
		if v.cluster != nil {
			want = len(v.cluster.Servers)
		}
		for _, s := range v.steps {
			if len(s.Servers) == 0 || want > 0 && len(s.Servers) != want {
				issues.addf("%s read %d servers, not %d", stepName(s), len(s.Servers), want)
			}
			for _, sv := range s.Servers {
				if len(sv.JSZPages) == 0 {
					issues.addf("%s server %s: no /jsz page", stepName(s), sv.Server)
				}
				for _, r := range stepServerReads(sv) {
					if !readDone(r.read) {
						issues.addf("%s server %s: no complete %s read", stepName(s), sv.Server, r.name)
					}
				}
				if sv.MemoryCurrentBytes == nil || len(sv.MemoryStatValues) == 0 {
					issues.addf("%s server %s: no memory.current or memory.stat values", stepName(s), sv.Server)
				}
			}
		}
		return issues, fmt.Sprintf("each of %d steps holds every read of each server", len(v.steps))
	})
	out.from(v, "memory.window", steps, func() ([]string, string) {
		var issues issueList
		for _, s := range v.steps {
			var first, last time.Time
			complete := true
			for _, sv := range s.Servers {
				for _, r := range stepServerReads(sv) {
					if first.IsZero() || r.read.StartedAt.Before(first) {
						first = r.read.StartedAt
					}
					switch {
					case r.read.CompletedAt == nil:
						complete = false
					case r.read.CompletedAt.After(last):
						last = *r.read.CompletedAt
					}
				}
			}
			switch {
			case !complete:
				issues.addf("%s: a read never completed, so its reads hold no 5-second window", stepName(s))
			case last.Sub(first) > 5*time.Second:
				issues.addf("%s: its reads span %v, more than 5 seconds", stepName(s), last.Sub(first))
			}
			if !s.Collection.Within5S || s.Collection.SpanS == nil || *s.Collection.SpanS > 5 {
				issues.addf("%s: the run marks its reads not within 5 seconds", stepName(s))
			}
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
	out.from(v, "memory.memstats", steps, func() ([]string, string) {
		var issues issueList
		for _, s := range v.steps {
			for _, sv := range s.Servers {
				switch {
				case sv.MemStats == nil:
					issues.addf("%s server %s: the debug=1 profile holds no # runtime.MemStats section", stepName(s), sv.Server)
				case sv.MemStatsSumHolds == nil || !*sv.MemStatsSumHolds:
					issues.addf("%s server %s: the run marks Sys not the sum of its parts", stepName(s), sv.Server)
				default:
					if err := sv.MemStats.VerifySysSum(); err != nil {
						issues.addf("%s server %s: %v", stepName(s), sv.Server, err)
					}
				}
			}
		}
		return issues, "each server's # runtime.MemStats section at each step, whose Sys is the sum of its parts"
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
				if len(sv.AdvisorySubscribers) == 0 {
					issues.addf("%s server %s: no /subsz read of $JS.EVENT.ADVISORY.API", stepName(s), sv.Server)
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

func auditTally(s jvAuditStep) (jvAuditTally, map[string]json.RawMessage, error) {
	var t jvAuditTally
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(s.Tally, &keys); err != nil {
		return t, nil, err
	}
	if err := json.Unmarshal(s.Tally, &t); err != nil {
		return t, nil, err
	}
	return t, keys, nil
}

func judgeAPIAudit(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in.Record)
	var out verdictList
	audit := []string{"audit"}
	withCluster := []string{"audit", "cluster"}
	out.from(v, "audit.same-schedule", []string{"audit", "steps", "phases"}, func() ([]string, string) {
		var issues issueList
		for _, p := range v.phases {
			if len(p.Profile.Steps) == 0 {
				issues.addf("phase %s is not a stepped schedule", p.Name)
				continue
			}
			if issue := p.loadIssue(); p.Load != nil && issue != "" {
				issues.addf("phase %s at %s times %s", p.Name, deref(p.Profile.Scale), issue)
			}
			var factors []float64
			for _, s := range v.steps {
				if s.Phase == p.Name {
					factors = append(factors, s.LoadFactor)
				}
			}
			if !slices.Equal(factors, p.Profile.Steps) {
				issues.addf("phase %s read its steps at %v, not at its schedule %v", p.Name, factors, p.Profile.Steps)
			}
		}
		var reads, tallied []string
		for _, s := range v.steps {
			reads = append(reads, stepKey(s.Phase, s.Index))
		}
		for _, s := range v.audit.Steps {
			tallied = append(tallied, stepKey(s.Phase, s.Index))
		}
		slices.Sort(reads)
		slices.Sort(tallied)
		if !slices.Equal(reads, tallied) {
			issues.addf("the audit tallies the steps %v, the R4 reads are of the steps %v", tallied, reads)
		}
		return issues, fmt.Sprintf("the audit tallies each of the %d steps of the stepped schedule", len(reads))
	})
	firstRead := map[string]time.Time{}
	if v.audit != nil {
		for _, q := range v.audit.QuietPoint {
			if t, ok := firstRead[q.Server]; !ok || q.startedAt().Before(t) {
				firstRead[q.Server] = q.startedAt()
			}
		}
	}
	out.from(v, "audit.readiness", withCluster, func() ([]string, string) {
		var issues issueList
		for _, s := range v.cluster.Servers {
			for _, acc := range v.cluster.Accounts {
				i := slices.IndexFunc(v.audit.Readiness, func(r AuditReadinessRecord) bool { return r.Server == s.Name && r.Account == acc.Name })
				if i < 0 {
					issues.addf("no /subsz readiness read of server %s in account %s", s.Name, acc.Name)
					continue
				}
				r := v.audit.Readiness[i]
				switch first, ok := firstRead[s.Name]; {
				case !r.Listed:
					issues.addf("server %s's /subsz of account %s does not list the audit connection", s.Name, acc.Name)
				case !readDone(r.Read):
					issues.addf("server %s's /subsz of account %s did not complete", s.Name, acc.Name)
				case ok && r.Read.CompletedAt.After(first):
					issues.addf("server %s's /subsz of account %s completed after its first /varz read", s.Name, acc.Name)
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
	out.from(v, "audit.pinned", withCluster, func() ([]string, string) {
		var issues issueList
		ids := map[string]string{}
		for _, s := range v.cluster.Servers {
			ids[s.Name] = s.ServerID
		}
		count := map[string]int{}
		for _, c := range v.audit.Connections {
			count[c.Server]++
			want, ok := ids[c.Server]
			switch {
			case !ok:
				issues.addf("an audit connection to %s, which the cluster lacks", c.Server)
			case c.ServerID != want:
				issues.addf("the audit connection to %s reached server id %s, not %s", c.Server, c.ServerID, want)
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
		for _, s := range v.cluster.Servers {
			if count[s.Name] != 1 {
				issues.addf("server %s has %d audit connections, not 1", s.Name, count[s.Name])
			}
		}
		return issues, "one audit connection to each server, which stays on it with its one subscription"
	})
	out.from(v, "audit.quiet", withCluster, func() ([]string, string) {
		var issues issueList
		var firstProgram time.Time
		for _, p := range v.programs {
			if firstProgram.IsZero() || p.StartedAt.Before(firstProgram) {
				firstProgram = p.StartedAt
			}
		}
		for _, s := range v.cluster.Servers {
			i := slices.IndexFunc(v.audit.QuietPoint, func(q jvAuditQuiet) bool { return q.Server == s.Name })
			if i < 0 {
				issues.addf("server %s has no quiet-point read", s.Name)
				continue
			}
			q := v.audit.QuietPoint[i]
			if q.APIInflight != nil && *q.APIInflight != 0 {
				issues.addf("server %s's quiet-point read shows api.inflight %d", s.Name, *q.APIInflight)
			}
			if !firstProgram.IsZero() && q.readAt().After(firstProgram) {
				issues.addf("server %s's quiet-point read follows the first program's start", s.Name)
			}
		}
		return issues, "each server's first /varz read is at a quiet point, before any program starts"
	})
	drainOf := func(server string) (jvAuditDrain, bool) {
		i := slices.IndexFunc(v.audit.Drain, func(d jvAuditDrain) bool { return d.Server == server })
		if i < 0 {
			return jvAuditDrain{}, false
		}
		return v.audit.Drain[i], true
	}
	out.from(v, "audit.drain", withCluster, func() ([]string, string) {
		var issues issueList
		for _, s := range v.cluster.Servers {
			d, ok := drainOf(s.Name)
			if !ok {
				issues.addf("server %s has no drain", s.Name)
				continue
			}
			if d.TimedOut {
				issues.addf("server %s's drain timed out", s.Name)
			}
			if len(d.EqualReads) < 2 {
				issues.addf("server %s's drain has %d reads, not two", s.Name, len(d.EqualReads))
				continue
			}
			first, last := d.EqualReads[0], d.EqualReads[len(d.EqualReads)-1]
			if first.APITotal != last.APITotal {
				issues.addf("server %s's api.total moved from %d to %d across its drain", s.Name, first.APITotal, last.APITotal)
			}
			if last.Now.Sub(first.Now) < 10*time.Second {
				issues.addf("server %s's equal drain reads lie %v apart, under 10 seconds", s.Name, last.Now.Sub(first.Now))
			}
			for _, p := range d.EqualReads {
				if p.APIInflight != nil && *p.APIInflight != 0 {
					issues.addf("server %s's drain read shows api.inflight %d", s.Name, *p.APIInflight)
				}
			}
			switch sys := d.SystemVarz; {
			case sys.AnsweredAt == nil || sys.APITotal == nil:
				issues.addf("server %s has no system-account /varz answer", s.Name)
			case *sys.APITotal < last.APITotal:
				issues.addf("server %s's system-account answer reads api.total %d, below its drain's %d", s.Name, *sys.APITotal, last.APITotal)
			}
		}
		return issues, "each server's two equal api.total reads 10 seconds apart and its system-account answer, its last read"
	})
	out.from(v, "audit.marker", withCluster, func() ([]string, string) {
		var issues issueList
		for _, s := range v.cluster.Servers {
			d, ok := drainOf(s.Name)
			m := d.Marker
			switch {
			case !ok || m.PublishedAt == nil || m.ReceivedAt == nil:
				issues.addf("server %s's subscription took no marker", s.Name)
			case m.ReceivedAt.Before(*m.PublishedAt):
				issues.addf("server %s's marker arrived before it was published", s.Name)
			case d.SystemVarz.AnsweredAt != nil && m.PublishedAt.Before(*d.SystemVarz.AnsweredAt):
				issues.addf("server %s's marker was published before its system-account answer", s.Name)
			}
		}
		return issues, "each server's tally closes at its marker, after its system-account answer"
	})
	type stepTally struct {
		t    jvAuditTally
		keys map[string]json.RawMessage
		err  error
	}
	var tallies []stepTally
	if v.audit != nil {
		tallies = make([]stepTally, len(v.audit.Steps))
		for i, s := range v.audit.Steps {
			tallies[i].t, tallies[i].keys, tallies[i].err = auditTally(s)
		}
	}
	eachStep := func(f func(s jvAuditStep, t jvAuditTally, keys map[string]json.RawMessage, issues *issueList)) []string {
		var issues issueList
		for i, s := range v.audit.Steps {
			st := tallies[i]
			if st.err != nil {
				issues.addf("step %s/%d: its tally does not read: %v", s.Phase, s.Index, st.err)
				continue
			}
			f(s, st.t, st.keys, &issues)
		}
		return issues
	}
	out.from(v, "audit.dimensions", audit, func() ([]string, string) {
		return eachStep(func(s jvAuditStep, t jvAuditTally, keys map[string]json.RawMessage, issues *issueList) {
			for _, k := range []string{"by_operation", "by_client", "by_server", "by_account", "no_client", "no_jetstream_accounts"} {
				if !presentJSON(keys[k]) {
					issues.addf("step %s/%d tallies no %s", s.Phase, s.Index, k)
				}
			}
			if s.Advisories > 0 && (len(t.ByOperation) == 0 || len(t.ByClient) == 0 || len(t.ByServer) == 0 || len(t.ByAccount) == 0) {
				issues.addf("step %s/%d tallies its advisories by no API subject, client, server or account", s.Phase, s.Index)
			}
		}), "each step's advisories tallied by API subject, client name, server and account, with no client and accounts without JetStream apart"
	})
	out.from(v, "audit.programs", audit, func() ([]string, string) {
		return eachStep(func(s jvAuditStep, t jvAuditTally, _ map[string]json.RawMessage, issues *issueList) {
			if len(t.UnknownClients) > 0 {
				issues.addf("step %s/%d tallies client names no program uses: %v", s.Phase, s.Index, t.UnknownClients)
			}
		}), "each program's calls appear under the connection name that program uses"
	})
	out.from(v, "audit.no-next", audit, func() ([]string, string) {
		return eachStep(func(s jvAuditStep, t jvAuditTally, _ map[string]json.RawMessage, issues *issueList) {
			if t.NextPulls > 0 {
				issues.addf("step %s/%d tallies %d $JS.API.CONSUMER.MSG.NEXT. pulls", s.Phase, s.Index, t.NextPulls)
			}
		}), "no $JS.API.CONSUMER.MSG.NEXT. pull is in the tally"
	})
	out.from(v, "audit.step-volume", audit, func() ([]string, string) {
		var issues issueList
		for _, s := range v.audit.Steps {
			if s.Advisories < 2000 || !s.MinimumMet {
				issues.addf("step %s/%d holds %d advisories, fewer than 2,000", s.Phase, s.Index, s.Advisories)
			}
		}
		return issues, "each step holds at least 2,000 advisories"
	})
	out.from(v, "audit.step-total", audit, func() ([]string, string) {
		var issues issueList
		for _, s := range v.audit.Steps {
			var delta, advisories int64
			for _, sv := range s.Servers {
				if d := sv.Second.APITotal - sv.First.APITotal; d != sv.APITotalDelta {
					issues.addf("step %s/%d server %s: api.total moved %d between its reads, the record says %d", s.Phase, s.Index, sv.Server, d, sv.APITotalDelta)
				}
				delta += sv.APITotalDelta
				advisories += sv.Advisories
			}
			if delta != s.APITotalDelta || advisories != s.Advisories {
				issues.addf("step %s/%d: its servers sum to %d advisories and %d calls, the step says %d and %d", s.Phase, s.Index, advisories, delta, s.Advisories, s.APITotalDelta)
			}
			if r := ratioOf(s.Advisories, s.APITotalDelta); r > 0.05 || !s.WithinTolerance {
				issues.addf("step %s/%d: %d advisories against %d calls differ by %.2f%%, beyond 5%%", s.Phase, s.Index, s.Advisories, s.APITotalDelta, 100*r)
			}
		}
		return issues, "each step's advisories equal the change of api.total within 5%"
	})
	out.from(v, "audit.whole-total", audit, func() ([]string, string) {
		var issues issueList
		w := v.audit.WholeRun
		if r := ratioOf(w.Advisories, w.APITotalDelta); r > 0.01 || !w.WithinTolerance {
			issues.addf("the whole run's %d advisories against %d calls differ by %.3f%%, beyond 1%%", w.Advisories, w.APITotalDelta, 100*r)
		}
		return issues, fmt.Sprintf("the whole run's %d advisories equal the change of api.total within 1%%", w.Advisories)
	})
	out.from(v, "audit.no-drop", audit, func() ([]string, string) {
		var issues issueList
		for _, c := range v.audit.Connections {
			if c.Dropped > 0 || c.SlowConsumerEvents > 0 {
				issues.addf("the audit connection to %s dropped %d messages with %d slow-consumer events", c.Server, c.Dropped, c.SlowConsumerEvents)
			}
		}
		return issues, "no audit connection dropped a message or saw a slow-consumer event"
	})
	out.from(v, "audit.cost-reads", []string{"audit", "steps"}, func() ([]string, string) {
		var issues issueList
		if len(v.steps) == 0 {
			issues.addf("the audit run holds no R4 step reads")
		}
		for _, s := range v.steps {
			if !s.IncludingAuditAdvisories {
				issues.addf("%s is not marked as including the audit advisories", stepName(s))
			}
			issues = append(issues, stepReadIssues(s)...)
			if len(s.Servers) == 0 {
				issues.addf("%s holds no server's reads", stepName(s))
			}
		}
		return issues, fmt.Sprintf("the run's %d R4 steps are marked including_audit_advisories, apart from h-v-memory's", len(v.steps))
	})
	return out, nil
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
	auditControlPerFactor = 2500
	auditControlShutdown  = 30
	auditControlListener  = "envoy-listener machine-0-a"
	auditControlHarness   = "harness-admin"
	auditControlInfo      = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.load-session-00000001"
	auditControlDelete    = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.load-session-00000001"
)

var (
	auditControlT0       = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	auditControlServers  = []string{"nats-0", "nats-1", "nats-2"}
	auditControlAccounts = []string{AccountAUDIT, AccountENVOY, AccountSYS}
	auditControlQuiet    = []int64{1500, 1300, 1200}
	auditControlCycle    = []struct {
		server          int
		subject, client string
	}{
		{0, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", auditControlListener},
		{0, auditControlInfo, auditControlListener},
		{0, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", auditControlHarness},
		{0, auditControlDelete, auditControlListener},
		{1, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", auditControlListener},
		{1, auditControlInfo, auditControlListener},
		{1, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", auditControlHarness},
		{2, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", auditControlListener},
		{2, auditControlInfo, auditControlListener},
		{2, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", auditControlHarness},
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
	for i := range SteppedSchedulePoints {
		bounds = append(bounds, auditControlAt(3*time.Minute+time.Duration(i+1)*10*time.Minute))
	}
	return append(bounds, auditControlAt(64*time.Minute+11*time.Second))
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
			out = append(out, auditControlAdvisory{server: auditControlServers[server], step: step, entry: auditEntry{
				at: auditControlAt(from + spacing*time.Duration(j+1)), subject: subject, op: op, client: client,
				kind: "Client", account: AccountENVOY, next: excluded,
			}})
		}
		return nil
	}
	cycle := func(j int) (int, string, string) {
		c := auditControlCycle[j%len(auditControlCycle)]
		return c.server, c.subject, c.client
	}
	for i, factor := range SteppedSchedulePoints {
		from := 3*time.Minute + time.Duration(i)*10*time.Minute
		if err := add(i, auditControlPerFactor*factor, from, from+10*time.Minute, cycle); err != nil {
			return nil, err
		}
	}
	shutdown := func(j int) (int, string, string) {
		return j % len(auditControlServers), auditControlDelete, auditControlListener
	}
	from := 3*time.Minute + time.Duration(len(SteppedSchedulePoints))*10*time.Minute
	if err := add(len(SteppedSchedulePoints), auditControlShutdown, from, from+30*time.Second, shutdown); err != nil {
		return nil, err
	}
	return out, nil
}

func auditControlLeaveOutLast(n int) auditControlChange {
	return func(advs []auditControlAdvisory) []auditControlAdvisory {
		last := len(SteppedSchedulePoints) - 1
		end := slices.IndexFunc(advs, func(a auditControlAdvisory) bool { return a.step > last })
		if end < 0 {
			end = len(advs)
		}
		return slices.Delete(slices.Clone(advs), end-n, end)
	}
}

func auditControlMovePastStepEnd(step, n int) auditControlChange {
	return func(advs []auditControlAdvisory) []auditControlAdvisory {
		out := slices.Clone(advs)
		end := slices.IndexFunc(out, func(a auditControlAdvisory) bool { return a.step > step })
		for i := end - n; i < end; i++ {
			out[i].entry.at = out[i].entry.at.Add(10 * time.Second)
		}
		return out
	}
}

func apiAuditControlRecord(runID string, change auditControlChange) (*EndRecord, error) {
	stated, err := auditControlAdvisories()
	if err != nil {
		return nil, err
	}
	taken := stated
	if change != nil {
		taken = change(stated)
	}
	at, ptr := auditControlAt, func(t time.Time) *time.Time { return &t }
	bounds := auditControlBounds()
	known := map[string]string{auditControlListener: ProgramListener, auditControlHarness: ProgramHarness}
	audit := AuditRecord{
		Connections: []AuditConnectionRecord{}, Readiness: []AuditReadinessRecord{}, QuietPoint: []AuditQuietRecord{},
		Steps: []AuditStepRecord{}, Drain: []AuditDrainRecord{},
	}
	var clusterServers []any
	servers := map[string]*auditServerState{}
	for i, name := range auditControlServers {
		id := fmt.Sprintf("NAUDITCONTROLSERVER%d", i)
		clusterServers = append(clusterServers, map[string]any{"name": name, "server_id": id})
		audit.Connections = append(audit.Connections, AuditConnectionRecord{
			Server: name, ServerID: id, ConnectedAt: at(time.Minute), Subscriptions: []string{">"},
			PendingLimits: AuditPendingLimitsRecord{Msgs: 1000000, Bytes: 1 << 30},
		})
		for _, account := range auditControlAccounts {
			answer, err := json.Marshal(map[string]any{"now": at(70 * time.Second), "server_id": id,
				"subscriptions_list": []any{map[string]any{"account": AccountAUDIT, "cid": 11 + i, "subject": ">"}}})
			if err != nil {
				return nil, err
			}
			object := ObjectRef{Object: "audit/" + name + "/subsz-" + account + "-1.json", Bytes: uint64(len(answer)), SHA256: sha256Hex(answer), ObjectGeneration: "1"}
			audit.Readiness = append(audit.Readiness, AuditReadinessRecord{Server: name, Account: account, Listed: true,
				Read: TimedRead{StartedAt: at(70 * time.Second), CompletedAt: ptr(at(71 * time.Second)), Object: &object}})
		}
		s := &auditServerState{name: name}
		total := auditControlQuiet[i]
		for k, bound := range bounds {
			for _, a := range stated {
				if k > 0 && a.server == name && a.entry.at.After(bounds[k-1]) && !a.entry.at.After(bound) {
					total++
				}
			}
			if _, err := s.addBound(AuditVarzPoint{Now: bound, APITotal: total}, k == len(bounds)-1); err != nil {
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
		audit.Drain = append(audit.Drain, AuditDrainRecord{
			Server:     name,
			EqualReads: []AuditVarzPoint{{Now: at(64 * time.Minute), APITotal: final}, {Now: at(64*time.Minute + 10*time.Second), APITotal: final}},
			SystemVarz: AuditSystemVarz{RequestedAt: at(64*time.Minute + 11*time.Second), AnsweredAt: ptr(at(64*time.Minute + 12*time.Second)),
				Now: ptr(bounds[len(bounds)-1]), APITotal: &final},
			Marker: AuditMarkerRecord{PublishedAt: ptr(at(64*time.Minute + 13*time.Second)), ReceivedAt: ptr(at(64*time.Minute + 14*time.Second))},
		})
	}
	var steps []any
	for i, factor := range SteppedSchedulePoints {
		step := AuditStepRecord{Phase: "stepped", Index: i, Servers: []AuditStepServer{}, Failures: []FailureRecord{}}
		merged, byServer := newAuditCounts(), map[string]int64{}
		var reads []any
		for _, name := range auditControlServers {
			s := servers[name]
			first, second, counts := s.points[i], s.points[i+1], s.tallies[i]
			delta := second.APITotal - first.APITotal
			step.Servers = append(step.Servers, AuditStepServer{Server: name, First: first, Second: second, APITotalDelta: delta, Advisories: counts.advisories})
			step.Advisories += counts.advisories
			step.APITotalDelta += delta
			merged.merge(counts)
			byServer[name] = counts.advisories
			reads = append(reads, map[string]any{"server": name})
		}
		step.Tally = merged.tally(byServer, known)
		step.checkTotals()
		audit.Steps = append(audit.Steps, step)
		from := 3*time.Minute + time.Duration(i)*10*time.Minute
		steps = append(steps, map[string]any{"phase": "stepped", "index": i, "load_factor": float64(factor), "started_at": at(from),
			"ended_at": at(from + 10*time.Minute), "servers": reads, "including_audit_advisories": true, "failures": []any{}})
	}
	whole := newAuditCounts()
	var delta int64
	for _, name := range auditControlServers {
		s := servers[name]
		for _, t := range s.tallies {
			whole.merge(t)
		}
		delta += s.points[len(s.points)-1].APITotal - s.points[0].APITotal
	}
	ratio := auditRatio(whole.advisories, delta)
	audit.WholeRun = AuditWholeRun{Advisories: whole.advisories, APITotalDelta: delta, DifferenceRatio: ratio,
		WithinTolerance: ratio != nil && *ratio <= auditWholeRunTolerance}
	subjects, err := json.Marshal(whole.subjects)
	if err != nil {
		return nil, err
	}
	audit.Subjects = ObjectRef{Object: auditSubjectsObject, Bytes: uint64(len(subjects)), SHA256: sha256Hex(subjects), ObjectGeneration: "1"}

	var accounts []any
	for _, name := range auditControlAccounts {
		accounts = append(accounts, map[string]any{"name": name, "jetstream": name == AccountENVOY})
	}
	factors := make([]float64, 0, len(SteppedSchedulePoints))
	for _, factor := range SteppedSchedulePoints {
		factors = append(factors, float64(factor))
	}
	sections := &LoadSections{}
	for _, s := range []struct {
		to *json.RawMessage
		v  any
	}{
		{&sections.Cluster, map[string]any{"nats_server_version": "v2.15.3", "servers": clusterServers, "accounts": accounts}},
		{&sections.Programs, []any{map[string]any{"program": programListener, "instance_id": "machine-0-a",
			"connection_names": []string{auditControlListener}, "started_at": at(3 * time.Minute)}}},
		{&sections.Phases, []any{map[string]any{"name": "stepped", "profile": map[string]any{"steps": factors}}}},
		{&sections.Steps, steps},
		{&sections.Audit, audit},
	} {
		if *s.to, err = json.Marshal(s.v); err != nil {
			return nil, err
		}
	}
	return &EndRecord{
		Schema: ResultsSchema, RunID: runID, Status: StatusComplete, Failures: []FailureRecord{},
		Attempt: AttemptRecord{PodUID: runID, StartedAt: at(0), EndedAt: at(70 * time.Minute), DeadlineAt: at(4 * time.Hour)},
		Job:     JobRecord{Namespace: "builds", Name: "envoy-harness-" + runID, UID: runID, PodName: "envoy-harness-" + runID + "-0"},
		Run: RunMeta{File: "runs/h-v-api-audit.yaml", FileSHA256: strings.Repeat("0", 64), Checks: []string{"h-v-api-audit"},
			Variant: VariantNormal, Effective: map[string]any{}, Observers: []string{ObserverCore}, ExpectFail: []string{}, MustPass: true, Knobs: map[string]any{}},
		Harness:     HarnessMeta{Commit: strings.Repeat("0", 40), Controls: []PatchRef{}, LoadgenSHA256: strings.Repeat("0", 64)},
		Builds:      []BuildResult{},
		Execution:   ExecutionRecord{Executor: ExecutorLoad},
		LoadOffered: true, LoadSections: sections,
		EventParts: []ObjectRef{}, ProcessOutput: []ProcessOutput{}, Finalizers: []FinalizerResult{},
	}, nil
}

func apiAuditControlJSON(runID string, change auditControlChange) ([]byte, error) {
	rec, err := apiAuditControlRecord(runID, change)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// MakeAPIAuditControlRecords writes the record made for h-v-api-audit's control and its two
// copies into dir (`loadgen envoy-judge -make-control-record`).
func MakeAPIAuditControlRecords(dir string) error {
	for _, f := range apiAuditControlFiles {
		data, err := apiAuditControlJSON(f.runID, f.change)
		if err != nil {
			return fmt.Errorf("%s: %w", f.file, err)
		}
		if err := os.WriteFile(filepath.Join(dir, f.file), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func judgeReplay(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in.Record)
	var out verdictList
	replay := []string{"replay"}
	out.from(v, "replay.corpus", replay, func() ([]string, string) {
		var issues issueList
		c := v.replay.Corpus
		if c.Name == "" || c.ManifestObject == "" || !sha256Pattern.MatchString(c.ManifestSHA256) || !presentJSON(c.ManifestObjectGeneration) {
			issues.addf("the record does not name its corpus by name, manifest object, SHA-256 and generation")
		}
		if c.Deliveries == 0 {
			issues.addf("the corpus %s holds no delivery", c.Name)
		}
		if !c.FilesVerified {
			issues.addf("the corpus %s's staged files were not each checked against its manifest", c.Name)
		}
		named, _ := in.Record.Run.Effective["corpus"].(map[string]any)
		switch name, sum := named["name"], named["manifest_sha256"]; {
		case named == nil:
			issues.addf("the run names no corpus")
		case name != c.Name || sum != c.ManifestSHA256:
			issues.addf("the run names corpus %v (%v), the replay sent %s (%s)", name, sum, c.Name, c.ManifestSHA256)
		}
		return issues, "the run names its corpus " + c.Name + ", each staged file checked against its manifest"
	})
	out.from(v, "replay.answers", replay, func() ([]string, string) {
		var issues issueList
		r := v.replay
		answered := 0
		for _, n := range r.Answers.ByStatus {
			answered += n
		}
		if r.Sent == 0 {
			issues.addf("the replay sent no delivery")
		}
		if answered != r.Sent || r.Answers.Count != r.Sent || !r.Answers.sampled() {
			issues.addf("the replay sent %d deliveries; %d have an outcome and %d an answer time", r.Sent, answered, r.Answers.Count)
		}
		return issues, fmt.Sprintf("each of %d replayed deliveries has its answer time and outcome", r.Sent)
	})
	out.from(v, "replay.rate", replay, func() ([]string, string) {
		var issues issueList
		r := v.replay
		switch {
		case r.OfferedPerS == nil || r.RatePerS <= 0:
			issues.addf("the record holds no stated and offered rate")
		case relDiff(*r.OfferedPerS, r.RatePerS) > 0.05:
			issues.addf("the offered rate %.3f/s is not within 5%% of the stated %.3f/s", *r.OfferedPerS, r.RatePerS)
		}
		return issues, fmt.Sprintf("the offered rate is within 5%% of the stated %v/s", r.RatePerS)
	})
	out = append(out, publicInputVerdict(v), signatureVerdict(v))
	return out, nil
}

func publicInputVerdict(v *judgeView) ClauseVerdict {
	const id = "replay.public-input"
	if why, absent := v.absent["replay"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	c := v.replay.Corpus
	sum, isFixtures := strings.CutPrefix(c.Name, "fixtures-")
	switch {
	case c.Source == "fixtures" && isFixtures && sha256Pattern.MatchString(sum):
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "the fixture corpus " + c.Name + " holds only the repository's committed test bodies"}
	case c.Source == "fixtures":
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: fmt.Sprintf("the fixture corpus is named %q, not fixtures-<sha256>", c.Name)}
	}
	return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("the %s corpus %s carries no proof that another build may read each delivery", c.Source, c.Name)}
}

func signatureVerdict(v *judgeView) ClauseVerdict {
	const id = "replay.signature"
	if why, absent := v.absent["replay"]; absent {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	r := v.replay
	fs := r.ForeignSecret
	switch unauthorized := r.Answers.ByStatus["401"]; {
	case unauthorized != fs.Refused:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: fmt.Sprintf("%d deliveries were refused with 401, %d of them foreign-secret: the listener refused the run's own signature", unauthorized, fs.Refused)}
	case fs.Sent == 0:
		return ClauseVerdict{ID: id, Status: ClausePass, Detail: "no delivery was signed with a foreign secret"}
	case fs.Refused == fs.Sent:
		return ClauseVerdict{ID: id, Status: ClauseFail, Detail: fmt.Sprintf("the intake refused each of %d foreign-secret deliveries with 401, and the run records the refusals", fs.Sent)}
	}
	return ClauseVerdict{ID: id, Status: ClausePass, Detail: fmt.Sprintf("the intake accepted %d of %d foreign-secret deliveries", fs.Sent-fs.Refused, fs.Sent)}
}

var driveClauses = []struct {
	id, drive string
	reads     []string
}{
	{"drives.registration", "interest_registration", []string{"answers", "interest_record", "interest_keys_after_register", "interest_keys_after_heartbeat",
		"claim_revisions", "second_listener", "interest_keys_after_deregister", "log"}},
	{"drives.first-delivery", "held_first_delivery_mention", []string{"order", "held_delivery", "stored_mention", "log"}},
	{"drives.role-kill", "role_holder_kill", []string{"deliveries_to_next_holder", "log"}},
	{"drives.handback", "takeover_stalled_handback", []string{"client_send_queue", "deliveries", "naks"}},
	{"drives.refused-role", "role_lane_refused_revoked", []string{"self_health_probe", "log"}},
	{"drives.revoked-role", "role_lane_refused_revoked", []string{"rebind", "log"}},
	{"drives.failed-requests", "two_failed_requests", []string{"answers"}},
	{"drives.resends", "resend_in_process", []string{"answers"}},
	{"drives.replay-inflight", "webhook_replay_in_process", []string{"answers", "in_process_lines", "log"}},
	{"drives.bad-envelope", "undecodable_role_envelope", []string{"session_copies", "kept_lane_copy", "log"}},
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
	v := readJudgeView(in.Record)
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
				if d.Outcome != "made" {
					issues.addf("%s reads %s (%s)", at, d.Outcome, cmp.Or(deref(d.Error), "no error"))
				}
				if d.Build == "" {
					issues.addf("%s names no build", at)
				}
				for _, name := range c.reads {
					if _, ok := driveRead(d, name); !ok {
						issues.addf("%s holds no read %s", at, name)
					}
				}
				if log, ok := driveRead(d, "log"); ok {
					if m, _ := log.(map[string]any); m["shown"] != true {
						issues.addf("%s's log does not show the pass read (missing %v, refused %v)", at, m["missing"], m["refused"])
					}
				}
				issues = append(issues, driveSpecificIssues(c.id, at, d)...)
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
		issues := outside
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
		return issues, fmt.Sprintf("each of the %d drive events the run names is in the catalogue and its record", named)
	})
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
		if d.HandbackProxy != "stalling" {
			issues.addf("%s ran behind the %q proxy, not the stalling one", at, d.HandbackProxy)
		}
		if d.BytesHeld == nil || !*d.BytesHeld {
			issues.addf("%s's hand-back bytes left the client's own send queue", at)
		}
	case "drives.refused-role":
		if listLen(read("self_health_probe")) < 2 {
			issues.addf("%s's log holds fewer than two failed self-health probes", at)
		}
	case "drives.revoked-role":
		if listLen(read("rebind")) == 0 {
			issues.addf("%s's log holds no rebind", at)
		}
	case "drives.failed-requests":
		answers, _ := read("answers").([]any)
		subjects := map[any]bool{}
		for _, a := range answers {
			if m, ok := a.(map[string]any); ok {
				subjects[m["subject"]] = true
			}
		}
		if len(answers) < 2 || len(subjects) < 2 {
			issues.addf("%s holds %d answers on %d subjects, not two failed requests on different subjects", at, len(answers), len(subjects))
		}
	case "drives.resends":
		issues = append(issues, resendIssues(at, d)...)
	case "drives.replay-inflight":
		if listLen(read("in_process_lines")) == 0 {
			issues.addf("%s holds no in-process line", at)
		}
		issues = append(issues, webhookReplayIssues(at, d)...)
	case "drives.bad-envelope":
		if n := listLen(read("session_copies")); n > 0 {
			issues.addf("%s's session that does not hold the role received %d copies of the frame", at, n)
		}
		if n := listLen(read("kept_lane_copy")); n != 1 {
			issues.addf("%s's holder received %d copies of the frame from the kept lane, not one", at, n)
		}
	case "drives.unreadable-role":
		if listLen(read("kept_lane_error_line")) == 0 {
			issues.addf("%s's log holds no kept-lane ERROR line", at)
		}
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
	if err != nil {
		return read, fmt.Errorf("read %s: %w", name, err)
	}
	return read, nil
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
		if _, ok := driveRead(d, "interest_record_after_deregister"); !ok {
			issues.addf("%s's deregistration left %s behind with no read of its record", at, driveInterestSession)
		} else if after, err := driveReadAs[InterestRowRead](d, "interest_record_after_deregister"); err != nil {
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
	copies, copiesErr := driveReadAs[[]DriveMessage](d, "stored_mention")
	if err := errors.Join(orderErr, copiesErr); err != nil {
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
		if !slices.ContainsFunc(reads.Received, func(m DriveMessage) bool { return m.EventID == id }) {
			issues.addf("%s's next holder received no copy of owed message %s", at, id)
		}
	}
	return issues
}

func resendIssues(at string, d jvDrive) []string {
	var issues issueList
	answers, err := driveReadAs[[]DriveAnswer](d, "answers")
	if err != nil {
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
		switch {
		case resend.accepted() && resend.Stored && (!resend.Duplicate || first.Status != http.StatusOK || first.EventID == resend.EventID):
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
	if !slices.ContainsFunc(answers, func(a DriveAnswer) bool { return a.Request == "webhook_replay" && a.Status != 0 }) {
		issues.addf("%s holds no answer to its replay", at)
	}
	if !slices.ContainsFunc(answers, func(a DriveAnswer) bool { return a.Request == "delivery_exception" && a.Stored }) {
		issues.addf("%s's delivery exception was not stored", at)
	}
	return issues
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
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

func axisDiffers(a, b map[string]map[string]float64, axis string, scale, tolerance float64) []string {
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
		if want := target * scale; relDiff(a[axis][k], want) > tolerance {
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

func judgeProfiles(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	v := readJudgeView(in.Record)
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
	for _, p := range v.phases {
		if !slices.Contains(versions, p.Profile.Version) {
			versions = append(versions, p.Profile.Version)
		}
	}
	resolve := func(version, scale string, axes map[string]float64) (map[string]map[string]float64, ResolvedProfile, error) {
		r, err := ResolveProfile(pf, version, scale, axes)
		if err != nil {
			return nil, r, err
		}
		return profileComponents(r.Axes), r, nil
	}
	if len(versions) == 0 {
		out.putAll(ClauseIncomplete, "the record holds no phase", ids...)
		return out, nil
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
		for _, axis := range profileAxisNames {
			scaled, _, err := resolve(version, "1", map[string]float64{axis: 1.25})
			if err != nil {
				compare.addf("version %s with %s 25%% above does not resolve: %v", version, axis, err)
				continue
			}
			var named []string
			for _, other := range profileAxisNames {
				if len(axisDiffers(scaled, base, other, 1, 0.20)) > 0 {
					named = append(named, other)
				}
			}
			if !slices.Equal(named, []string{axis}) {
				compare.addf("version %s with %s 25%% above: the 20%% rule names %v, not that axis alone", version, axis, named)
			}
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
				ten = append(ten, axisDiffers(tenTimes, base, axis, 10, 1e-9)...)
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
				*stress.issues = append(*stress.issues, axisDiffers(got, tenTimes, axis, scale, 1e-9)...)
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
	out.rule("profiles.compare", compare, "for each axis of "+all+" 25% above, the 20% rule names that axis alone")
	out.rule("profiles.ten-times", ten, "the ten-times profile of "+all+" is ten times each axis that grows with use")
	out.rule("profiles.recipient-distribution", recipients, "the ten-times profile keeps the recipient distributions")
	out.rule("profiles.topic-distribution", topics, "the ten-times profile keeps the topic distribution")
	out.rule("profiles.stress-fanout", fanout, "the fanout stress profile scales session and service-durable recipients alone and keeps the role distribution")
	out.rule("profiles.stress-topics", topicStress, "the topics stress profile changes the topic axis alone")

	var independent issueList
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
			for _, d := range axisDiffers(measured, base, other, scale, 0.20) {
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
