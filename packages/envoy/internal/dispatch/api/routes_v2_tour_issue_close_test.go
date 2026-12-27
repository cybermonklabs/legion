package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("issue-close", issueCloseTourSteps) }

const tourCloseRepo = "acme/tour"

func issueCloseTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/issues/{key}/close", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: tourPerson("alice")}
		},
		Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}, {
		Method: http.MethodPost, Pattern: "/issues/{key}/close", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			seedExec(t, tour.database, "the default branch of the toured repository",
				`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, tourCloseRepo)
			number := 1000 + int(tour.keys.Add(1))
			writeKnownMergeOnBase(t, tour.database, tourCloseRepo, number, headCommit, issue.Key, "main", mergeCommit)
			verifyFixturePullRepository(t, tour.database, tourCloseRepo, number)
			return tourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"request_id": uuid.NewString(), "expected_revision": readMarkedIssueState(t, tour.database, issue.Key).lastSeq,
			}, As: tourPerson("alice")}
		},
		Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}
