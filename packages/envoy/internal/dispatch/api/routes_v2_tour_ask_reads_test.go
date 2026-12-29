//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func init() { addTourSteps("ask-reads", comparedAlone(askReadTourSteps)) }

// askReadTourSteps read what the reads of the callers' drives find empty: an agreement with an answer,
// and an approval request whose document has a newer version than the one handed over, whose turn is
// then its agent's. Their Setup reads on /api/v1 what /api/v2 has no route for, and the Inbox and the
// lists of asks by each of their filters, whatever a filter's value is answered.
func askReadTourSteps() []tourStep {
	reads := func(t *testing.T, tour *routeTour, login string, targets ...string) {
		t.Helper()
		for _, target := range targets {
			outsidePerson(login).must(t, tour.handler, http.MethodGet, target, nil, http.StatusOK)
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Name: "an answer that another person agreed with", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				ask := tour.ask(t, issue)
				tour.answer(t, ask, "By the west.")
				answers := answerEventIDsOf(t, tour.database, ask)
				outsidePerson("bob").must(t, tour.handler, http.MethodPut, "/api/v1/asks/"+ask+"/agreement",
					map[string]any{"answer_event_id": answers[len(answers)-1], "agreed": true}, http.StatusOK)
				for _, login := range []string{"alice", "bob"} {
					reads(t, tour, login, "/api/v1/me/agreements", "/api/v1/asks/"+ask, "/api/v2/asks/"+ask, "/api/v1/issues/"+issue.Key+"/decisions")
				}
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("bob")}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}", Name: "an approval request whose document moved on", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.ask(t, issue)
				tour.comment(t, issue)
				ask := tour.approvalRequest(t, issue)
				tour.edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": "A later line."})
				project, _, _ := strings.Cut(issue.Key, "-")
				for _, login := range []string{"alice", "bob"} {
					reads(t, tour, login, "/api/v1/asks/"+ask, "/api/v1/asks/open?project="+project, "/api/v1/asks/open?author_session="+tourSession,
						"/api/v1/projects/"+project+"/asks/waiting-count", "/api/v2/projects/"+project+"/asks/waiting-count", "/api/v1/inbox?assignee=me", "/api/v2/me/inbox",
						"/api/v1/me/asks/waiting-count", "/api/v2/me/asks/waiting-count", "/api/v2/asks?state=open", "/api/v1/artifacts/"+issue.Document,
						"/api/v2/artifacts/"+issue.Document, "/api/v1/issues/"+issue.Key+"/asks", "/api/v2/issues/"+issue.Key+"/asks",
						"/api/v1/issues/"+issue.Key+"/decisions", "/api/v2/issues/"+issue.Key+"/decisions", "/api/v1/issues/"+issue.Key)
					span := url.Values{"from": {driveClock(-time.Hour, time.RFC3339)}, "to": {driveClock(time.Minute, time.RFC3339)}, "state": {"all"}}
					for _, target := range []string{
						"/api/v2/me/inbox?type=question", "/api/v2/me/inbox?type=approval", "/api/v2/me/inbox?type=thread", "/api/v2/me/inbox?type=decision",
						"/api/v2/me/inbox?issue=" + issue.Key, "/api/v2/me/inbox?artifact=" + issue.Document, "/api/v2/me/inbox?shape=counts",
						"/api/v2/me/inbox?waiting_on=me", "/api/v2/me/inbox?waiting_on=agent", "/api/v2/me/inbox?waiting_on=" + login, "/api/v1/inbox?assignee=all",
						"/api/v1/inbox?assignee=" + login, "/api/v1/inbox?project=" + project, "/api/v2/asks?state=all&author_session=" + tourSession,
						"/api/v2/asks?waiting_on=" + login, "/api/v2/asks?waiting_on=none", "/api/v2/asks?" + span.Encode(),
					} {
						outsidePerson(login).send(t, tour.handler, http.MethodGet, target, nil)
					}
				}
				return tourRequest{Path: map[string]string{"id": ask}, As: tourPerson("alice")}
			},
		},
	}
}
