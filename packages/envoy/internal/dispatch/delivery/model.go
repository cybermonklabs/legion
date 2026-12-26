package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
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

func (s DeliverySettings) Production() deliverydata.Production {
	return deliverydata.Production{JobNames: s.ProductionJobNames, ApplyStep: s.ProductionApplyStepName}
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

type DeliveryRunJobView struct {
	Name        string     `json:"name"`
	CompletedAt *time.Time `json:"completed_at"`
}

type DeliveryPRView struct {
	ID                string                      `json:"id"`
	Repo              string                      `json:"repo"`
	Number            int                         `json:"number"`
	Title             string                      `json:"title"`
	URL               string                      `json:"url"`
	Author            string                      `json:"author"`
	CreatedAt         *time.Time                  `json:"created_at"`
	MergedAt          *time.Time                  `json:"merged_at"`
	FirstCommitAt     *time.Time                  `json:"first_commit_at"`
	Additions         *int                        `json:"additions"`
	Deletions         *int                        `json:"deletions"`
	Partial           bool                        `json:"partial"`
	Rework            bool                        `json:"rework"`
	Issue             *string                     `json:"issue"`
	IssueTitle        *string                     `json:"issue_title"`
	Priority          *string                     `json:"priority"`
	PriorityFrom      *string                     `json:"priority_from"`
	Components        []string                    `json:"components"`
	Sessions          []string                    `json:"sessions"`
	ParentAgent       *string                     `json:"parent_agent"`
	DeployRun         *int64                      `json:"deploy_run"`
	DeployedAt        *time.Time                  `json:"deployed_at"`
	DeployedStatus    deliverydata.DeployedStatus `json:"deployed_status"`
	UnfetchableReason *string                     `json:"unfetchable_reason"`
	LeadTimed         *bool                       `json:"lead_timed,omitempty"`
}

type DeliveryRunProductionView struct {
	Conclusion  *deliverydata.DeliveryJobConclusion `json:"conclusion"`
	CompletedAt *time.Time                          `json:"completed_at"`
}

type DeliveryShippedPRView struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type DeliveryRunView struct {
	ID             int64                               `json:"id"`
	URL            string                              `json:"url"`
	HeadSHA        string                              `json:"head_sha"`
	HeadAt         time.Time                           `json:"head_at"`
	StartedAt      time.Time                           `json:"started_at"`
	CompletedAt    *time.Time                          `json:"completed_at"`
	Conclusion     *deliverydata.DeliveryRunConclusion `json:"conclusion"`
	Production     *DeliveryRunProductionView          `json:"production"`
	FailedJobs     []DeliveryRunJobView                `json:"failed_jobs"`
	RootFailingJob *DeliveryRunJobView                 `json:"root_failing_job"`
	PRs            []DeliveryShippedPRView             `json:"prs"`
}

type DeliveryFreshnessView struct {
	LastEventAt      *time.Time `json:"last_event_at"`
	LastReconcileAt  *time.Time `json:"last_reconcile_at"`
	LastError        *string    `json:"last_error"`
	UnfetchableCount int        `json:"unfetchable_count"`
}

type DeliveryWindowView struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type DeliveryComponentView struct {
	Title  string  `json:"title"`
	Parent *string `json:"parent"`
}

type DeliveryWaitingPRView struct {
	MergedAt   time.Time  `json:"merged_at"`
	DeployedAt *time.Time `json:"deployed_at"`
}

type DeliveryTimelineResponse struct {
	Window          DeliveryWindowView               `json:"window"`
	PRs             []DeliveryPRView                 `json:"prs"`
	Waiting         []DeliveryWaitingPRView          `json:"waiting"`
	Runs            []DeliveryRunView                `json:"runs"`
	FacetCounts     map[string]map[string]int        `json:"facet_counts"`
	ColorCounts     map[string]map[string]int        `json:"color_counts"`
	Components      map[string]DeliveryComponentView `json:"components"`
	IssueTitles     map[string]string                `json:"issue_titles"`
	Freshness       DeliveryFreshnessView            `json:"freshness"`
	SessionGroups   []SessionGroup                   `json:"session_groups"`
	SessionTitles   map[string]string                `json:"session_titles"`
	SessionPRCounts map[string]int                   `json:"session_pr_counts"`
}

type DeliveryRunJobDetailView struct {
	Name        string                              `json:"name"`
	StartedAt   *time.Time                          `json:"started_at"`
	CompletedAt *time.Time                          `json:"completed_at"`
	Conclusion  *deliverydata.DeliveryJobConclusion `json:"conclusion"`
}

type DeliveryRunDetailView struct {
	ID   int64                      `json:"id"`
	URL  string                     `json:"url"`
	Jobs []DeliveryRunJobDetailView `json:"jobs"`
}
