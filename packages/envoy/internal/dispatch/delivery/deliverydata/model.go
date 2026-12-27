// Package deliverydata holds delivery records and their database-independent rules.
package deliverydata

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// Production names the workflow jobs and optional apply step that count as a production apply.
type Production struct {
	JobNames  []string
	ApplyStep *string
}

// AttributionInputs is what the attribution reads from GitHub, as stored on the pull request's
// row: the issue keys its title and body name, the GitHub issue URLs its body cites, the keys its
// head branch names and the keys its commit messages name, each deduplicated in first-seen order,
//
// HeadRepo is the repository GitHub named for the head branch at the same read, "" where it named
// none (a deleted fork), and nil where it was not read: attributionInputsFrom leaves it nil, and
// the two writers of a delivery row's inputs set it from their read (completePullRequest,
// readAttributionInputs). The walk of the stored rows holds a pull request whose head is in
// another repository to nobody by it, as a read of GitHub does (headInOwnRepository,
// AttributePullRequests).
type AttributionInputs struct {
	TitleOnlyKeys     []string
	TitleKeys         []string
	CitedIssues       []string
	BranchKeys        []string
	CommitKeys        []string
	BodyTrailerKeys   []string
	CommitTrailerKeys []string
	HeadRepo          *string
}

type PullRequestDeploy struct {
	DeployID   int64
	RunID      *int64
	DeployedAt time.Time
	LeadTimed  bool
}

type DeliveryPullRequest struct {
	Repo              string             `json:"repo"`
	Number            int                `json:"number"`
	Title             string             `json:"title"`
	URL               string             `json:"url"`
	Author            string             `json:"author"`
	CreatedAt         *time.Time         `json:"created_at"`
	MergedAt          *time.Time         `json:"merged_at"`
	FirstCommitAt     *time.Time         `json:"first_commit_at"`
	MergeCommitSHA    *string            `json:"merge_commit_sha"`
	Additions         *int               `json:"additions"`
	Deletions         *int               `json:"deletions"`
	Rework            bool               `json:"rework"`
	IssueKey          *string            `json:"issue"`
	Sessions          []string           `json:"sessions"`
	Partial           bool               `json:"partial"`
	UnfetchableAt     *time.Time         `json:"unfetchable_at"`
	UnfetchableReason *string            `json:"unfetchable_reason"`
	UpdatedAt         time.Time          `json:"updated_at"`
	Attribution       *AttributionInputs `json:"-"`
	Deploy            *PullRequestDeploy `json:"-"`
}

type DeliveryRunKind string

const (
	DeliveryRunKindDeploy   DeliveryRunKind = "deploy"
	DeliveryRunKindPRChecks DeliveryRunKind = "pr_checks"
)

var DeliveryRunKinds = []DeliveryRunKind{DeliveryRunKindDeploy, DeliveryRunKindPRChecks}

type DeliveryRunConclusion string

const (
	DeliveryRunConclusionSuccess   = DeliveryRunConclusion(cievidence.ConclusionSuccess)
	DeliveryRunConclusionFailure   = DeliveryRunConclusion(cievidence.ConclusionFailure)
	DeliveryRunConclusionCancelled = DeliveryRunConclusion(cievidence.ConclusionCancelled)
)

var DeliveryRunConclusions = []DeliveryRunConclusion{DeliveryRunConclusionSuccess, DeliveryRunConclusionFailure, DeliveryRunConclusionCancelled}

type DeliveryJobConclusion string

const (
	DeliveryJobConclusionSuccess   = DeliveryJobConclusion(cievidence.ConclusionSuccess)
	DeliveryJobConclusionFailure   = DeliveryJobConclusion(cievidence.ConclusionFailure)
	DeliveryJobConclusionCancelled = DeliveryJobConclusion(cievidence.ConclusionCancelled)
	DeliveryJobConclusionSkipped   = DeliveryJobConclusion(cievidence.ConclusionSkipped)
	DeliveryJobConclusionTimedOut  = DeliveryJobConclusion(cievidence.ConclusionTimedOut)
)

var DeliveryJobConclusions = []DeliveryJobConclusion{
	DeliveryJobConclusionSuccess, DeliveryJobConclusionFailure, DeliveryJobConclusionCancelled, DeliveryJobConclusionSkipped, DeliveryJobConclusionTimedOut,
}

type DeliveryRun struct {
	Repo         string                 `json:"repo"`
	RunID        int64                  `json:"run_id"`
	RunAttempt   *int                   `json:"run_attempt"`
	Kind         DeliveryRunKind        `json:"kind"`
	PRNumber     *int                   `json:"pr_number"`
	HeadSHA      string                 `json:"head_sha"`
	HeadCommitAt time.Time              `json:"head_commit_at"`
	StartedAt    time.Time              `json:"started_at"`
	CreatedAt    *time.Time             `json:"created_at"`
	CompletedAt  *time.Time             `json:"completed_at"`
	Conclusion   *DeliveryRunConclusion `json:"conclusion"`
	URL          string                 `json:"url"`
	HeadBranch   *string                `json:"head_branch"`
	Event        *string                `json:"event"`
}

func (run DeliveryRun) Created() time.Time {
	if run.CreatedAt != nil {
		return *run.CreatedAt
	}
	return run.StartedAt
}

type DeliveryRunJob struct {
	Repo                string                 `json:"repo"`
	RunID               int64                  `json:"run_id"`
	Name                string                 `json:"name"`
	StartedAt           *time.Time             `json:"started_at"`
	CompletedAt         *time.Time             `json:"completed_at"`
	Conclusion          *DeliveryJobConclusion `json:"conclusion"`
	ApplyStep           *string                `json:"apply_step"`
	ApplyStepConclusion *DeliveryJobConclusion `json:"apply_step_conclusion"`
}

type Apply struct {
	RunID       int64
	CompletedAt time.Time
	CreatedAt   time.Time
}

type UnmatchedRun struct {
	Run      DeliveryRun
	JobNames []string
}

type ProductionRuns struct {
	Applies     []Apply
	Unmatched   []UnmatchedRun
	StepMissing []DeliveryRun
}

// DeployedStatus classifies a merged pull request against tracked deploy repositories.
type DeployedStatus string

const (
	DeployedStatusDeployed   DeployedStatus = "deployed"
	DeployedStatusWaiting    DeployedStatus = "waiting"
	DeployedStatusNotTracked DeployedStatus = "not_tracked"
)

func Passed[C ~string](conclusion *C) bool {
	return conclusion != nil && cievidence.Conclusion(*conclusion).Class() == cievidence.ClassPass
}

// Job selects the earliest-finishing passing production job with a completion time,
// or the earliest-started matching job when none passed.
func (p Production) Job(jobs []DeliveryRunJob) *DeliveryRunJob {
	var first, selected *DeliveryRunJob
	for i := range jobs {
		job := &jobs[i]
		if !slices.Contains(p.JobNames, job.Name) {
			continue
		}
		if first == nil || CompareRunJobs(*job, *first) < 0 {
			first = job
		}
		if !Passed(p.Conclusion(*job)) || job.CompletedAt == nil {
			continue
		}
		if selected == nil || FinishesBefore(*job, *selected) {
			selected = job
		}
	}
	if selected != nil {
		return selected
	}
	return first
}

// Conclusion returns the job's effective conclusion, treating a passing job whose configured
// ApplyStep did not pass as skipped.
func (p Production) Conclusion(job DeliveryRunJob) *DeliveryJobConclusion {
	if p.ApplyStep == nil || !Passed(job.Conclusion) || job.ApplyStep == nil || *job.ApplyStep != *p.ApplyStep {
		return job.Conclusion
	}
	if Passed(job.ApplyStepConclusion) {
		return job.Conclusion
	}
	skipped := DeliveryJobConclusionSkipped
	return &skipped
}

func (p Production) JudgedJobNames() []string {
	names := slices.Clone(p.JobNames)
	for _, name := range p.JobNames {
		for i := range len(name) {
			if strings.HasPrefix(name[i:], " / ") {
				names = append(names, name[:i])
			}
		}
	}
	return names
}

// ProductionApplies extracts sorted production applies, unmatched passing runs (excluding
// skipped caller jobs when another run ran that target), and runs missing their configured apply step.
func ProductionApplies(runs []DeliveryRun, jobsByRun map[int64][]DeliveryRunJob, production Production) ProductionRuns {
	var judged ProductionRuns
	type missing struct {
		run        DeliveryRun
		skippedFor []string
	}
	var missed []missing
	real := map[string]bool{}
	for _, run := range runs {
		jobs := jobsByRun[run.RunID]
		for _, job := range jobs {
			if Passed(job.Conclusion) && slices.Contains(production.JobNames, job.Name) {
				real[job.Name] = true
			}
		}
		match := production.Job(jobs)
		if match == nil {
			if Passed(run.Conclusion) {
				m := missing{run: run}
				for _, job := range jobs {
					for _, name := range production.JobNames {
						if SkippedCaller(job, name) {
							m.skippedFor = append(m.skippedFor, name)
						}
					}
				}
				missed = append(missed, m)
			}
			continue
		}
		real[match.Name] = true
		if production.ApplyStep != nil && Passed(match.Conclusion) && match.ApplyStep != nil && *match.ApplyStep == *production.ApplyStep && match.ApplyStepConclusion == nil {
			judged.StepMissing = append(judged.StepMissing, run)
		}
		if !Passed(production.Conclusion(*match)) || match.CompletedAt == nil {
			continue
		}
		judged.Applies = append(judged.Applies, Apply{RunID: run.RunID, CompletedAt: *match.CompletedAt, CreatedAt: run.Created()})
	}
	for _, m := range missed {
		if slices.ContainsFunc(m.skippedFor, func(name string) bool { return real[name] }) {
			continue
		}
		names := make([]string, 0, len(jobsByRun[m.run.RunID]))
		for _, job := range jobsByRun[m.run.RunID] {
			names = append(names, job.Name)
		}
		judged.Unmatched = append(judged.Unmatched, UnmatchedRun{Run: m.run, JobNames: names})
	}
	slices.SortFunc(judged.Applies, CompareApplies)
	return judged
}

func CompareApplies(a, b Apply) int {
	return cmp.Or(a.CompletedAt.Compare(b.CompletedAt), cmp.Compare(a.RunID, b.RunID))
}

func CompareRunJobs(a, b DeliveryRunJob) int {
	return CompareOptionalTime(a.StartedAt, b.StartedAt, a.Name, b.Name)
}

func CompareOptionalTime(aTime, bTime *time.Time, aName, bName string) int {
	switch {
	case aTime == nil && bTime != nil:
		return 1
	case aTime != nil && bTime == nil:
		return -1
	case aTime != nil && !aTime.Equal(*bTime):
		return aTime.Compare(*bTime)
	}
	return cmp.Compare(aName, bName)
}

func FailedJobs(jobs []DeliveryRunJob) []DeliveryRunJob {
	var failed []DeliveryRunJob
	for _, job := range jobs {
		if job.Conclusion != nil && cievidence.Conclusion(*job.Conclusion).Class() == cievidence.ClassFail {
			failed = append(failed, job)
		}
	}
	slices.SortFunc(failed, CompareRunJobs)
	return failed
}

func IsSummaryOrGuardJob(name string) bool {
	lower := strings.ToLower(name)
	segment := lower
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		segment = strings.TrimSpace(lower[idx+1:])
	}
	for _, suffix := range []string{"verdict", "recovered", "rerun-refusal"} {
		if strings.HasSuffix(segment, suffix) {
			return true
		}
	}
	for _, prefix := range []string{"notify-", "page-"} {
		if strings.HasPrefix(segment, prefix) {
			return true
		}
	}
	return false
}

func EarliestFinishing(jobs []DeliveryRunJob) *DeliveryRunJob {
	var best *DeliveryRunJob
	for i := range jobs {
		if best == nil || FinishesBefore(jobs[i], *best) {
			best = &jobs[i]
		}
	}
	return best
}

func FinishesBefore(a, b DeliveryRunJob) bool {
	return CompareOptionalTime(a.CompletedAt, b.CompletedAt, a.Name, b.Name) < 0
}

// RootFailingJob returns the earliest-finishing failed non-guard job, falling back to the
// earliest-finishing failed job when only summary or guard jobs failed.
func RootFailingJob(jobs []DeliveryRunJob) *DeliveryRunJob {
	failed := FailedJobs(jobs)
	if len(failed) == 0 {
		return nil
	}
	var nonGuard []DeliveryRunJob
	for _, job := range failed {
		if !IsSummaryOrGuardJob(job.Name) {
			nonGuard = append(nonGuard, job)
		}
	}
	if len(nonGuard) > 0 {
		return EarliestFinishing(nonGuard)
	}
	return EarliestFinishing(failed)
}

func ComputeDeployedStatus(pr DeliveryPullRequest, deployRepo string, deployedRepos map[string]bool) DeployedStatus {
	if pr.Repo != deployRepo && !deployedRepos[strings.ToLower(pr.Repo)] {
		return DeployedStatusNotTracked
	}
	if pr.Deploy != nil {
		return DeployedStatusDeployed
	}
	return DeployedStatusWaiting
}

// ChangeRetention is the period the delivery change log remains available to readers.
const ChangeRetention = 24 * time.Hour

type Change struct {
	Seq     int64
	At      time.Time
	Kind    string
	RunKind string
	Repo    string
	Ref     string
	TOld    *time.Time
	TNew    *time.Time
}

// ChangeCursor tracks a reader's position in the delivery change log.
type ChangeCursor struct {
	Seq    int64
	At     *time.Time
	ReadAt time.Time
}

// Through advances the cursor to the last change in the batch and updates ReadAt only when
// fewer than limit rows were returned, indicating the read reached the head.
func (c ChangeCursor) Through(changes []Change, limit int, checked time.Time) ChangeCursor {
	if n := len(changes); n > 0 {
		at := changes[n-1].At
		c.Seq, c.At = changes[n-1].Seq, &at
	}
	if len(changes) < limit {
		c.ReadAt = checked
	}
	return c
}

type UnownedIssue struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

type RunsWithJobs struct {
	Runs []DeliveryRun
	Jobs map[int64][]DeliveryRunJob
}

func SkippedCaller(job DeliveryRunJob, productionJobName string) bool {
	return job.Conclusion != nil && *job.Conclusion == DeliveryJobConclusionSkipped &&
		strings.HasPrefix(productionJobName, job.Name+" / ")
}

type RefusedRows string

const (
	RefusedPRChecksRuns        RefusedRows = "PR-checks runs"
	RefusedDeployRuns          RefusedRows = "deploy runs on main"
	RefusedApplyRuns           RefusedRows = "apply runs"
	RefusedEarlierPullRequests RefusedRows = "pull requests the day's deploys shipped"
)

// RefusedWindow describes a time window whose row count exceeded the per-window read bound.
type RefusedWindow struct {
	From, To time.Time
	Repo     string
	Bound    int
	Rows     RefusedRows
}

func (w RefusedWindow) Window() string {
	return fmt.Sprintf("[%s, %s)", w.From.Format(time.RFC3339Nano), w.To.Format(time.RFC3339Nano))
}

func (w RefusedWindow) String() string {
	what, when := "pull requests", "merged in "+w.Window()
	switch w.Rows {
	case RefusedPRChecksRuns, RefusedDeployRuns:
		what, when = string(w.Rows), "started in "+w.Window()
	case RefusedApplyRuns:
		what, when = string(w.Rows), "for "+w.Window()
	case RefusedEarlierPullRequests:
		when += " that the deploys started on the day from " + w.To.Format(time.RFC3339Nano) + " shipped"
	}
	if w.Repo != "" {
		what += " of " + w.Repo
	}
	return fmt.Sprintf("more than %d %s %s, the bound of a window's read", w.Bound, what, when)
}
