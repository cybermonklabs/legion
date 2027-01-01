package delivery

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DeliverySettings struct {
	DeployRepo              string      `json:"deploy_repo"`
	DeployWorkflowPath      string      `json:"deploy_workflow_path"`
	ProductionJobNames      []string    `json:"production_job_names"`
	ProductionApplyStepName *string     `json:"production_apply_step_name"`
	PRChecksWorkflowPath    string      `json:"pr_checks_workflow_path"`
	PopulationAuthors       []string    `json:"population_authors"`
	ExcludedRepos           []string    `json:"excluded_repos"`
	StagingE2EJobName       *string     `json:"staging_e2e_job_name"`
	StagingApplyJobName     *string     `json:"staging_apply_job_name"`
	PRChecksRollupJobName   *string     `json:"pr_checks_rollup_job_name"`
	LastEventAt             *time.Time  `json:"last_event_at"`
	LastReconcileAt         *time.Time  `json:"last_reconcile_at"`
	LastError               *string     `json:"last_error"`
	UpdatedBy               model.Actor `json:"updated_by"`
	UpdatedAt               time.Time   `json:"updated_at"`
}

type Production struct {
	JobNames  []string
	ApplyStep *string
}

func (s DeliverySettings) Production() Production {
	return Production{JobNames: s.ProductionJobNames, ApplyStep: s.ProductionApplyStepName}
}

func (p Production) Job(jobs []DeliveryRunJob) *DeliveryRunJob {
	var first, selected *DeliveryRunJob
	for i := range jobs {
		job := &jobs[i]
		if !slices.Contains(p.JobNames, job.Name) {
			continue
		}
		if first == nil || compareRunJobs(*job, *first) < 0 {
			first = job
		}
		if !passed(p.Conclusion(*job)) || job.CompletedAt == nil {
			continue
		}
		if selected == nil || finishesBefore(*job, *selected) {
			selected = job
		}
	}
	if selected != nil {
		return selected
	}
	return first
}

func (p Production) Conclusion(job DeliveryRunJob) *DeliveryJobConclusion {
	if p.ApplyStep == nil || !passed(job.Conclusion) || job.ApplyStep == nil || *job.ApplyStep != *p.ApplyStep {
		return job.Conclusion
	}
	if passed(job.ApplyStepConclusion) {
		return job.Conclusion
	}
	skipped := DeliveryJobConclusionSkipped
	return &skipped
}

func passed[C ~string](conclusion *C) bool {
	return conclusion != nil && cievidence.Conclusion(*conclusion).Class() == cievidence.ClassPass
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
	completionHead    completionHeadObservation
}

type completionHeadObservation struct {
	repositoryID int64
	pullID       int64
	eventAt      *time.Time
	before       *storedHead
}

type DeliveryRunKind string

const (
	DeliveryRunKindDeploy   DeliveryRunKind = "deploy"
	DeliveryRunKindPRChecks DeliveryRunKind = "pr_checks"
)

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

const CICaseNotCompleted = "not_completed"

type CheckRunProof struct {
	Verdict string
	Case    string
}

func ProofOfCheckRun(conclusion string) CheckRunProof {
	switch cievidence.Conclusion(conclusion).Class() {
	case cievidence.ClassPass:
		return CheckRunProof{Verdict: model.CIStatePass}
	case cievidence.ClassFail:
		return CheckRunProof{Verdict: model.CIStateFail}
	case cievidence.ClassNotCompleted:
		return CheckRunProof{Case: CICaseNotCompleted}
	default:
		return CheckRunProof{Case: conclusion}
	}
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

type DeliveryWindowView struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}
