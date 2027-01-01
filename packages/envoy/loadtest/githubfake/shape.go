package githubfake

import (
	"net/http"
	"slices"
	"strings"
)

// unservedPatterns are patterns of GitHub's REST API that routes does not serve, for pathShape.
var unservedPatterns = strings.Fields(`
/app/hook/config
/app/hook/deliveries/{delivery}
/app/installations/{installation}/suspended
/apps/{app_slug}
/events
/installation/token
/meta
/notifications/threads/{thread}
/orgs/{org}/installation
/orgs/{org}/installations
/orgs/{org}/members/{username}
/orgs/{org}/memberships/{username}
/orgs/{org}/repos
/orgs/{org}/rulesets/{id}
/orgs/{org}/teams/{team_slug}/members
/orgs/{org}/teams/{team_slug}/memberships/{username}
/orgs/{org}/teams/{team_slug}/repos/{owner}/{repo}
/repositories/{repository}
/search/code
/search/commits
/search/issues
/search/labels
/search/repositories
/search/topics
/search/users
/teams/{team}/members
/user/emails
/user/installations/{installation}/repositories
/user/memberships/orgs/{org}
/user/orgs
/user/repos
/user/teams
/users/{username}/events
/users/{username}/installation
/users/{username}/orgs
/users/{username}/repos
/repos/{owner}/{repo}/actions/artifacts
/repos/{owner}/{repo}/actions/caches
/repos/{owner}/{repo}/actions/jobs/{job}/logs
/repos/{owner}/{repo}/actions/jobs/{job}/rerun
/repos/{owner}/{repo}/actions/permissions
/repos/{owner}/{repo}/actions/runners
/repos/{owner}/{repo}/actions/runs/{run}/approvals
/repos/{owner}/{repo}/actions/runs/{run}/approve
/repos/{owner}/{repo}/actions/runs/{run}/cancel
/repos/{owner}/{repo}/actions/runs/{run}/logs
/repos/{owner}/{repo}/actions/runs/{run}/pending_deployments
/repos/{owner}/{repo}/actions/runs/{run}/rerun
/repos/{owner}/{repo}/actions/runs/{run}/rerun-failed-jobs
/repos/{owner}/{repo}/actions/runs/{run}/timing
/repos/{owner}/{repo}/actions/secrets/{name}
/repos/{owner}/{repo}/actions/variables/{name}
/repos/{owner}/{repo}/actions/workflows/{workflow}/dispatches
/repos/{owner}/{repo}/activity
/repos/{owner}/{repo}/assignees/{username}
/repos/{owner}/{repo}/check-runs/{id}/rerequest
/repos/{owner}/{repo}/check-suites/{suite}/rerequest
/repos/{owner}/{repo}/codeowners/errors
/repos/{owner}/{repo}/collaborators/{username}/permission
/repos/{owner}/{repo}/comments/{id}
/repos/{owner}/{repo}/commits/{sha}/branches-where-head
/repos/{owner}/{repo}/commits/{sha}/comments
/repos/{owner}/{repo}/contributors
/repos/{owner}/{repo}/deployments/{id}/statuses/{status}
/repos/{owner}/{repo}/dispatches
/repos/{owner}/{repo}/environments/{name}
/repos/{owner}/{repo}/events
/repos/{owner}/{repo}/forks
/repos/{owner}/{repo}/git/matching-refs/heads/{branch...}
/repos/{owner}/{repo}/git/matching-refs/tags/{tag...}
/repos/{owner}/{repo}/git/refs/heads/{branch...}
/repos/{owner}/{repo}/git/refs/tags/{tag...}
/repos/{owner}/{repo}/git/tags/{sha}
/repos/{owner}/{repo}/hooks/{id}/deliveries
/repos/{owner}/{repo}/issues/comments/{id}/reactions
/repos/{owner}/{repo}/issues/events/{id}
/repos/{owner}/{repo}/issues/{number}/assignees/{username}
/repos/{owner}/{repo}/issues/{number}/lock
/repos/{owner}/{repo}/issues/{number}/reactions
/repos/{owner}/{repo}/issues/{number}/sub_issues
/repos/{owner}/{repo}/issues/{number}/timeline
/repos/{owner}/{repo}/keys/{id}
/repos/{owner}/{repo}/labels/{name}
/repos/{owner}/{repo}/languages
/repos/{owner}/{repo}/license
/repos/{owner}/{repo}/merge-upstream
/repos/{owner}/{repo}/merges
/repos/{owner}/{repo}/milestones/{number}/labels
/repos/{owner}/{repo}/properties/values
/repos/{owner}/{repo}/pulls/comments/{id}/reactions
/repos/{owner}/{repo}/pulls/{number}/comments/{id}/replies
/repos/{owner}/{repo}/pulls/{number}/requested_reviewers
/repos/{owner}/{repo}/pulls/{number}/reviews/{review}/comments
/repos/{owner}/{repo}/pulls/{number}/reviews/{review}/dismissals
/repos/{owner}/{repo}/pulls/{number}/reviews/{review}/events
/repos/{owner}/{repo}/pulls/{number}/update-branch
/repos/{owner}/{repo}/readme
/repos/{owner}/{repo}/releases/{id}/assets
/repos/{owner}/{repo}/releases/latest
/repos/{owner}/{repo}/releases/tags/{tag...}
/repos/{owner}/{repo}/rulesets/rule-suites/{id}
/repos/{owner}/{repo}/stargazers
/repos/{owner}/{repo}/statuses/{sha}
/repos/{owner}/{repo}/subscribers
/repos/{owner}/{repo}/subscription
/repos/{owner}/{repo}/tags
/repos/{owner}/{repo}/tarball/{ref...}
/repos/{owner}/{repo}/teams
/repos/{owner}/{repo}/topics
/repos/{owner}/{repo}/zipball/{ref...}
`)

var shapePatterns = func() [][]string {
	var patterns [][]string
	for _, served := range routes {
		patterns = append(patterns, served.segments)
	}
	for _, pattern := range unservedPatterns {
		patterns = append(patterns, strings.Split(strings.TrimPrefix(pattern, "/"), "/"))
	}
	return patterns
}()

// pathShape is path with each part replaced by a placeholder, except a part that is a fixed word of
// GitHub's API at that place: an owner or a repository named like a fixed word is replaced too. A part
// that no pattern reaches is {other}. So it holds no text that is not in this package.
func pathShape(path string) string {
	var shape strings.Builder
	reached := shapePatterns
	for i, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		var fixed, named [][]string
		for _, pattern := range reached {
			switch {
			case i == len(pattern):
			case pattern[i] == part:
				fixed = append(fixed, pattern)
			case strings.HasPrefix(pattern[i], "{"):
				named = append(named, pattern)
			}
		}
		shape.WriteByte('/')
		switch {
		case len(fixed) > 0:
			shape.WriteString(part)
			reached = fixed
		case len(named) > 0:
			name, rest := strings.CutSuffix(named[0][i], "...}")
			if rest {
				shape.WriteString(name + "}")
				return shape.String()
			}
			if part != "" {
				shape.WriteString(name)
			}
			reached = named
		default:
			if part != "" {
				shape.WriteString("{other}")
			}
			reached = nil
		}
	}
	return shape.String()
}

// methodShape is method where HTTP defines it, and a placeholder where it does not.
func methodShape(method string) string {
	known := []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace,
	}
	if slices.Contains(known, method) {
		return method
	}
	return "{method}"
}
