package workflowstore

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

type taskPullWindowReadiness struct {
	Head                string                `json:"head"`
	BaseRef             string                `json:"base_ref"`
	Review              string                `json:"review"`
	Conflict            string                `json:"conflict"`
	RepositoryID        int64                 `json:"repository_id"`
	PullID              int64                 `json:"pull_id"`
	ReadAt              time.Time             `json:"read_at"`
	NonCandidate        bool                  `json:"non_candidate"`
	HeadApprovals       int                   `json:"head_approvals"`
	AllApprovalsCurrent bool                  `json:"all_approvals_current"`
	OpenReviewRequests  *int                  `json:"open_review_requests"`
	Rules               *taskPullReviewPolicy `json:"rules"`
	HeadChecks          *struct {
		Commit   string          `json:"commit"`
		Contexts []taskPullCheck `json:"contexts"`
	} `json:"head_checks"`
}

type taskPullReviewPolicy struct {
	Required []string `json:"required"`
	Checks   struct {
		Read      bool
		CheckApps map[string][]int64
	} `json:"checks"`
	Reviews *struct {
		Approvals                                      int
		CodeOwners, LastPushApproval, ThreadResolution bool
		RequiredReviewers                              bool
	} `json:"reviews"`
}

type taskPullCheck struct {
	Name  string    `json:"name"`
	App   int64     `json:"app"`
	Run   int64     `json:"run"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

func (o *taskPullWindowReadiness) forPull(p TaskPull, configured, sameSubject, baseCurrent, policyCurrent, handLayer bool) *report.GitHubReadiness {
	if !configured {
		return nil
	}
	if o == nil {
		return &report.GitHubReadiness{State: report.GitHubReadinessUnknown}
	}
	fact := &report.GitHubReadiness{Head: o.Head, State: report.GitHubReadinessUnknown}
	review := o.Review
	if handLayer {
		review = o.handReview()
	}
	switch {
	case o.Head != p.Head || o.BaseRef != p.Base:
		fact.State = report.GitHubReadinessStale
	case sameSubject && (review == "REVIEW_REQUIRED" || review == "CHANGES_REQUESTED" ||
		o.OpenReviewRequests != nil && *o.OpenReviewRequests > 0 || baseCurrent && o.Conflict == "CONFLICTING"):
		fact.State = report.GitHubReadinessNo
	case sameSubject && !o.NonCandidate && baseCurrent && policyCurrent && o.Conflict == "MERGEABLE" &&
		o.OpenReviewRequests != nil && *o.OpenReviewRequests == 0 && o.reviewPolicyMet(review) && o.requiredChecksEnded():
		fact.State = report.GitHubReadinessYes
	}
	return fact
}

func (o *taskPullWindowReadiness) handReview() string {
	if o.Rules == nil || o.Rules.Reviews == nil || o.Rules.Reviews.Approvals > 0 || o.Rules.Reviews.CodeOwners || o.Rules.Reviews.RequiredReviewers {
		return ""
	}
	return "NONE"
}

func (o *taskPullWindowReadiness) reviewPolicyMet(review string) bool {
	if o.Rules == nil || !o.Rules.Checks.Read || o.Rules.Reviews == nil {
		return false
	}
	reviews := o.Rules.Reviews
	if review == "NONE" {
		return reviews.Approvals == 0 && !reviews.CodeOwners && !reviews.LastPushApproval &&
			!reviews.ThreadResolution && !reviews.RequiredReviewers
	}
	if (reviews.CodeOwners || reviews.RequiredReviewers || reviews.LastPushApproval) && !o.AllApprovalsCurrent {
		return false
	}
	return review == "APPROVED" && o.HeadApprovals >= max(1, reviews.Approvals)
}

func (o *taskPullWindowReadiness) requiredChecksEnded() bool {
	return len(o.unfinishedRequiredChecks(nil)) == 0
}

func (o *taskPullWindowReadiness) unfinishedRequiredChecks(observed []taskPullCheck) []string {
	checks := observed
	if o.HeadChecks != nil && o.HeadChecks.Commit == o.Head {
		checks = append(slices.Clone(observed), o.HeadChecks.Contexts...)
	}
	var unfinished []string
	for _, name := range o.Rules.Required {
		if !checknames.DispatchWritten(name) && !requiredCheckEnded(name, o.Rules.Checks.CheckApps[name], checks) {
			unfinished = append(unfinished, name)
		}
	}
	return unfinished
}

func requiredCheckEnded(name string, pins []int64, checks []taskPullCheck) bool {
	type source struct {
		app    int64
		status bool
	}
	latest := make(map[source]taskPullCheck)
	for _, check := range checks {
		if check.Name != name || len(pins) != 0 && (check.Run == 0 || !slices.Contains(pins, check.App)) {
			continue
		}
		key := source{check.App, check.Run == 0}
		if prior, ok := latest[key]; !ok || check.Run > prior.Run || key.status && check.At.After(prior.At) {
			latest[key] = check
		}
	}
	if len(latest) < max(1, len(pins)) {
		return false
	}
	for _, check := range latest {
		switch check.State {
		case "COMPLETED", "SUCCESS", "FAILURE", "ERROR":
		default:
			return false
		}
	}
	return true
}
