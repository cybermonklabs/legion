package workflowstore

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

type taskPullWindowReadiness struct {
	Head               string                `json:"head"`
	BaseRef            string                `json:"base_ref"`
	Review             string                `json:"review"`
	Conflict           string                `json:"conflict"`
	RepositoryID       int64                 `json:"repository_id"`
	PullID             int64                 `json:"pull_id"`
	ReadAt             time.Time             `json:"read_at"`
	NonCandidate       bool                  `json:"non_candidate"`
	OpenReviewRequests *int                  `json:"open_review_requests"`
	Rules              *taskPullReviewPolicy `json:"rules"`
	HeadChecks         *struct {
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

func (o *taskPullWindowReadiness) forPull(p TaskPull, configured, sameSubject, baseCurrent, policyCurrent bool) *report.GitHubReadiness {
	if !configured {
		return nil
	}
	if o == nil {
		return &report.GitHubReadiness{State: report.GitHubReadinessUnknown}
	}
	fact := &report.GitHubReadiness{Head: o.Head, State: report.GitHubReadinessUnknown}
	switch {
	case o.Head != p.Head || o.BaseRef != p.Base:
		fact.State = report.GitHubReadinessStale
	case sameSubject && (o.Review == "REVIEW_REQUIRED" || o.Review == "CHANGES_REQUESTED" ||
		o.OpenReviewRequests != nil && *o.OpenReviewRequests > 0 || baseCurrent && o.Conflict == "CONFLICTING"):
		fact.State = report.GitHubReadinessNo
	case sameSubject && !o.NonCandidate && baseCurrent && policyCurrent && o.Conflict == "MERGEABLE" &&
		o.OpenReviewRequests != nil && *o.OpenReviewRequests == 0 && o.reviewPolicyMet() && o.requiredChecksEnded():
		fact.State = report.GitHubReadinessYes
	}
	return fact
}

// reviewPolicyMet reports whether GitHub's review decision meets the target branch's review rules.
// GitHub's decision is the whole review fact: Dispatch reads no review. APPROVED meets the rules and
// NONE meets them only where no rule asks for a review. Where a rule asks for an approval after the
// last push, the answer stays unknown (false here, which forPull leaves Unknown), as no source shows
// that GitHub's decision applies that rule.
func (o *taskPullWindowReadiness) reviewPolicyMet() bool {
	if o.Rules == nil || !o.Rules.Checks.Read || o.Rules.Reviews == nil {
		return false
	}
	reviews := o.Rules.Reviews
	if reviews.LastPushApproval {
		return false
	}
	switch o.Review {
	case "APPROVED":
		return true
	case "NONE":
		return reviews.Approvals == 0 && !reviews.CodeOwners && !reviews.ThreadResolution && !reviews.RequiredReviewers
	}
	return false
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
