package lanerepair

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ObjectsPerPage is the most objects that GitHub gives on one page of a List.
const ObjectsPerPage = 100

// List is one of GitHub's lists of a commit's CI objects. Kind is the kind of its objects.
type List struct {
	Kind, member string
	path         func(repository, sha string) string
}

// ListedObject is one object of a list's page: its id, and its body as GitHub gave it. Attempt and SuiteID are
// those of a workflow run, and 0 for an object of another kind.
type ListedObject struct {
	ID      int64
	Attempt int
	SuiteID int64
	Body    json.RawMessage
}

// CheckRuns is the list of a commit's check runs: with the filter "latest" those of each suite's newest
// attempt, with "all" every one.
func CheckRuns(filter string) List {
	return List{contracts.GithubCheckRun, "check_runs", func(repository, sha string) string {
		return repository + "/commits/" + url.PathEscape(sha) + "/check-runs?filter=" + filter
	}}
}

// CheckSuites is the list of a commit's check suites.
func CheckSuites() List {
	return List{contracts.GithubCheckSuite, "check_suites", func(repository, sha string) string {
		return repository + "/commits/" + url.PathEscape(sha) + "/check-suites"
	}}
}

// WorkflowRuns is the list of a commit's workflow runs, each at its newest attempt.
func WorkflowRuns() List {
	return List{contracts.GithubWorkflowRun, "workflow_runs", func(repository, sha string) string {
		return repository + "/actions/runs?head_sha=" + url.QueryEscape(sha)
	}}
}

// Statuses is the newest commit status of each context of a commit.
func Statuses() List {
	return List{contracts.GithubStatusKind, "statuses", func(repository, sha string) string {
		return repository + "/commits/" + url.PathEscape(sha) + "/status"
	}}
}

func (l List) String() string { return l.member }

// Path is the list's path for the commit sha of owner/name.
func (l List) Path(owner, name, sha string) string {
	return l.path(githubapp.RepoPath(owner, name), sha)
}

// Objects are the objects of a page of the list.
func (l List) Objects(page []byte) ([]ListedObject, error) {
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(page, &answer); err != nil {
		return nil, fmt.Errorf("decode the page: %w", err)
	}
	raw, held := answer[l.member]
	if !held {
		return nil, fmt.Errorf("the page holds no %s", l.member)
	}
	var bodies []json.RawMessage
	if err := json.Unmarshal(raw, &bodies); err != nil {
		return nil, fmt.Errorf("decode the page's %s: %w", l.member, err)
	}
	objects := make([]ListedObject, 0, len(bodies))
	for i, body := range bodies {
		var named struct {
			ID      int64 `json:"id"`
			Attempt int   `json:"run_attempt"`
			SuiteID int64 `json:"check_suite_id"`
		}
		if err := json.Unmarshal(body, &named); err != nil || named.ID <= 0 {
			return nil, fmt.Errorf("the page's %s holds an object %d with no id", l.member, i+1)
		}
		objects = append(objects, ListedObject{ID: named.ID, Attempt: named.Attempt, SuiteID: named.SuiteID, Body: body})
	}
	return objects, nil
}
