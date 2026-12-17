package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
)

func init() { addTourSteps("head-approvals", headApprovalsTourSteps) }

// tourApprovedHead is the head of the pull request each POST step approves.
const tourApprovedHead = "cccccccccccccccccccccccccccccccccccccccc"

// headApprovalsTourSteps are a role pod's session's approval of a pull request's current head and
// the read of both kinds of approval. Each send of the POST approves pull request 7 of a
// repository of its own, which the tour's GitHub answers with that head and one commit another
// session wrote, so the approval is new and answers 201.
func headApprovalsTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodPost, Pattern: "/head-approvals", Status: http.StatusCreated,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			repo := "tour/approve-" + uuid.NewString()[:8]
			tourPullRequestOf(tour, repo, 7, tourApprovedHead, "widgets: change\n\nOmp-Session: ses_tour_author")
			caller := newBrokerCaller(t)
			token := "a-tour-token-of-a-role-pod-" + uuid.NewString()
			tour.brokerTokens.Says(token, liveNamedToken(caller.jkt))
			return tourRequest{
				Body: map[string]any{"repo": repo, "number": 7, "head_sha": tourApprovedHead},
				As:   tourCaller{Token: token, Broker: caller},
			}
		},
	}, {
		Method: http.MethodGet, Pattern: "/head-approvals", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{Query: url.Values{"repo": {"acme/widgets"}, "number": {"7"}}, As: tourPerson("alice")}
		},
	}}
}

// tourPullRequestOf tells the tour's GitHub to answer repo's pull request number as open at head,
// with one commit whose message is message, through an App installation of the repository.
func tourPullRequestOf(tour *routeTour, repo string, number int, head, message string) {
	answer := func(status int, body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
	}
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/installation", answer(http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read", "pull_requests": "read"},
	}))
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		answer(http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), answer(http.StatusOK, map[string]any{
		"number": number, "state": "open", "body": "Change the widgets.", "commits": 1,
		"head": map[string]any{"sha": head, "ref": "change", "repo": map[string]any{"full_name": repo}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": repo}},
	}))
	tour.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/commits", repo, number), answer(http.StatusOK, []any{
		map[string]any{"sha": head, "commit": map[string]any{"message": message}},
	}))
}
