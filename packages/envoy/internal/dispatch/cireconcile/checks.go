package cireconcile

import (
	"cmp"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/contracts"
)

// githubCheckRunObservation maps one check run GitHub's REST listing answered to the observation
// the CI store records under owner/repo and pull request number, through
// contracts.NormalizeCIObservation. It takes each field from the field the webhook's mapping
// (contracts.GithubCIObservation) takes it from, the run's check_suite.id included, so a listed
// run and the same run a webhook carried record one observation.
func githubCheckRunObservation(run *github.CheckRun, owner, repo, number string) (contracts.CIObservation, bool) {
	return contracts.NormalizeCIObservation(contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: run.GetHeadSHA(), AppID: restGitHubID(run.GetApp().GetID()),
		Status: run.GetStatus(), Conclusion: run.GetConclusion(), CheckName: run.GetName(),
		CheckRunID: uint64(run.GetID()), SuiteID: restGitHubID(run.GetCheckSuite().GetID()), URL: run.GetHTMLURL(),
		ObservedAt: restGitHubTime(cmp.Or(run.CompletedAt, run.StartedAt)),
	}, true)
}

// githubCheckSuiteObservation is githubCheckRunObservation for a check suite.
func githubCheckSuiteObservation(suite *github.CheckSuite, owner, repo, number string) (contracts.CIObservation, bool) {
	return contracts.NormalizeCIObservation(contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: suite.GetHeadSHA(), AppID: restGitHubID(suite.GetApp().GetID()),
		Status: suite.GetStatus(), Conclusion: suite.GetConclusion(), SuiteID: restGitHubID(suite.GetID()),
		SuiteListsNoPullRequest: suite.PullRequests != nil && len(suite.PullRequests) == 0,
		ObservedAt:              restGitHubTime(suite.UpdatedAt),
	}, false)
}

// restGitHubID is a GitHub id as the webhook's mapping writes it, in decimal, and "" for an id
// GitHub did not give.
func restGitHubID(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// restGitHubTime is a GitHub time in RFC 3339, in the zone GitHub wrote it in, which for GitHub's
// whole-second UTC times is the text the webhook's mapping copies; "" for a time GitHub did not
// give.
func restGitHubTime(at *github.Timestamp) string {
	if at == nil {
		return ""
	}
	return at.Format(time.RFC3339Nano)
}
