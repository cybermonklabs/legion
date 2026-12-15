package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func init() { addTourSteps("ci-head", ciHeadTourSteps) }

// ciHeadTourSteps read one head the copy holds, with a concluded run, a run GitHub gave no App
// slug, conclusion, time or URL, a status with its target URL and creator and one with neither, so
// the answer holds both the members and their nulls, and one head the copy has no record of, which
// answers unread rather than a 404: the path names a commit of GitHub's, not a row the caller made.
func ciHeadTourSteps() []tourStep {
	const held, absent = "tour/ci-heads", "tour/ci-heads-unknown"
	sha := strings.Repeat("c", 40)
	path := func(repo string) map[string]string {
		owner, name, _ := strings.Cut(repo, "/")
		return map[string]string{"owner": owner, "repo": name, "sha": sha}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/ci/heads/{owner}/{repo}/{sha}", Name: "a head the copy holds", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				applyCIRevision(t, tour.database.Pool, delivery.CIHeadRevision{
					Head: delivery.CIHeadOf(held, sha), Revision: 1, Settled: false, Complete: true, RevisionAt: time.Now().UTC(),
					Checks: []delivery.CopiedCheck{
						{CheckRun: cievidence.CheckRun{AppID: ciParityAppID, ID: 7, AppSlug: "github-actions", Name: "go-checks",
							Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: 70,
							WorkflowEvent: "pull_request", StartedAt: ciParityCompletedAt.Add(-time.Minute), CompletedAt: ciParityCompletedAt,
							URL: ciRunURL(7)}},
						{CheckRun: cievidence.CheckRun{AppID: 99, ID: 8, Name: "external", Status: cievidence.RunQueued}},
					},
					Statuses: []delivery.CopiedStatus{
						{Status: cievidence.Status{ID: 21, Context: "ci/legacy", State: cievidence.StateFailure,
							CreatedAt: ciParityCompletedAt, TargetURL: "https://ci.example/legacy/21", CreatorLogin: "ci-bot", CreatorID: 41}},
						{Status: cievidence.Status{ID: 22, Context: "deploy", State: cievidence.StatePending, CreatedAt: ciParityCompletedAt}},
					},
				})
				return tourRequest{Path: path(held), As: tourPerson("alice")}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci/heads/{owner}/{repo}/{sha}", Name: "a head the copy has no record of", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Path: path(absent), As: tourPerson("alice")}
			},
		},
	}
}
