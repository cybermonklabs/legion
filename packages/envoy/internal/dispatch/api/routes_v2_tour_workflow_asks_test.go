//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("workflow-asks", comparedAlone(workflowAskTourSteps)) }

// workflowAskTourSteps meet an ask where the task engine reads it: on the page of an issue's workflow,
// in the readiness of a task that waits on the spec's approval, and in a close that keeps a record of
// its request.
func workflowAskTourSteps() []tourStep {
	alice := tourPerson("alice")
	line := func(text string) map[string]any {
		return map[string]any{"op": "insert", "after": "end", "markdown": text}
	}
	// The daemon is handed on, since a second one of its project has the same token under another key, which
	// the server refuses while it holds the broker's answer on the first.
	gated := func(t *testing.T, tour *routeTour) (tourIssue, tourCaller) {
		t.Helper()
		issue := tour.issue(t)
		project := legionProjectOf(issue.Key)
		rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, project, nil).As}
		rig.setPlan(t, map[string]any{"id": "take", "role": "implementer"})
		publishGatedSteps(t, tour.handler, project, []string{model.GatedStepSpec})
		return issue, rig.daemon
	}
	openAsks := func(t *testing.T, tour *routeTour, issue tourIssue) string {
		t.Helper()
		ask := tour.ask(t, issue)
		tour.questionBlock(t, issue)
		tour.approvalRequest(t, issue)
		return ask
	}
	reply := func(t *testing.T, tour *routeTour, issue tourIssue, ask string) {
		t.Helper()
		outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"ask_id": ask, "body": "Which of the two is it?"}, http.StatusCreated)
	}
	architectOf := func(t *testing.T, tour *routeTour, issue tourIssue) (string, tourCaller) {
		t.Helper()
		session := "session-" + uuid.NewString()
		return session, peopleSession(t, tour, issue, session)
	}
	page := func(name string, header http.Header) tourStep {
		return tourStep{
			Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue, daemon := gated(t, tour)
				session, architect := architectOf(t, tour, issue)
				publishPeopleArchitect(t, tour, issue.Key, session, daemon)
				people := peopleReviewFixture{tour: tour, issue: issue, architect: architect, daemon: daemon, person: alice, path: "/api/v2/issues/" + issue.Key}
				people.wait(t)
				answered, _ := people.wait(t)
				people.answer(t, answered, people.person, "The release branch.", nil)
				reply(t, tour, issue, openAsks(t, tour, issue))
				tour.edit(t, issue, line("A line that the approval request does not name."))
				return tourRequest{Path: map[string]string{"key": issue.Key}, Header: header, As: alice}
			},
		}
	}
	approval := func(name string, before func(*testing.T, *routeTour, tourIssue)) tourStep {
		return tourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Name: name, Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue, _ := gated(t, tour)
				before(t, tour, issue)
				return tourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"summary": "The spec as it stands now."}, As: alice}
			},
		}
	}
	// A joint request names the spec and its Verification document, which its answer lists. The Setup of a
	// step sends the same request to /api/v1 too, for another issue brought to the same place.
	jointly := map[string]any{"include_verification": true}
	asked := func(t *testing.T, tour *routeTour, version, document string, body map[string]any, status int) {
		t.Helper()
		outsidePerson("alice").must(t, tour.handler, http.MethodPost, approvalRequestsAt(version, document), body, status)
	}
	approved := func(t *testing.T, tour *routeTour, document string) {
		t.Helper()
		outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v2/artifacts/"+document+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	}
	joint := func(name string, status int, before func(t *testing.T, tour *routeTour, issue tourIssue, verification string)) tourStep {
		return tourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Name: name, Status: status,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				placed := func() string {
					issue := tour.issue(t)
					before(t, tour, issue, tour.issueDocument(t, issue.Key, "verification.md", "# Verification\n\nThe tour ends where it began.\n").ID)
					return issue.Document
				}
				asked(t, tour, "v1", placed(), jointly, status)
				return tourRequest{Path: map[string]string{"id": placed()}, Body: jointly, As: alice}
			},
		}
	}
	later := func(t *testing.T, tour *routeTour, document string) {
		t.Helper()
		tour.edit(t, tourIssue{Document: document}, line("A line after the request."))
	}
	closeOf := func(t *testing.T, tour *routeTour, issue tourIssue, as tourCaller, extra map[string]any) tourRequest {
		t.Helper()
		awaitSettled(t, tour.database, issue.Document)
		awaitBackgroundWrites(t, tour.served)
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": readMarkedIssueState(t, tour.database, issue.Key).lastSeq}
		for name, value := range extra {
			body[name] = value
		}
		return tourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: as}
	}
	verifiedClose := func(name string, status int, before func(*testing.T, *routeTour, tourIssue)) tourStep {
		return tourStep{
			Method: http.MethodPost, Pattern: "/issues/{key}/close", Name: name, Status: status,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				before(t, tour, issue)
				seedExec(t, tour.database, "the default branch of the toured repository",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, tourCloseRepo)
				writeKnownMergeOnBase(t, tour.database, tourCloseRepo, 1000+int(tour.keys.Add(1)), headCommit, issue.Key, "main", mergeCommit)
				return closeOf(t, tour, issue, alice, nil)
			},
		}
	}
	return []tourStep{
		page("with asks open, answered, replied to and moved on from", nil),
		page("with asks and their display trees", http.Header{"Dispatch-Trees": {"1"}}),
		approval("for a spec that a task waits on", func(*testing.T, *routeTour, tourIssue) {}),
		approval("renewed for a newer version of a spec that a task waits on", func(t *testing.T, tour *routeTour, issue tourIssue) {
			approveAdviceDocument(t, tour.handler, issue.Document)
			tour.edit(t, issue, line("A second deliverable."))
			reply(t, tour, issue, tour.approvalRequest(t, issue))
			tour.edit(t, issue, line("The second deliverable is the report."))
		}),
		joint("first, for a spec and its Verification document", http.StatusCreated, func(*testing.T, *routeTour, tourIssue, string) {}),
		joint("adding the Verification document to an open request that a person replied to", http.StatusCreated, func(t *testing.T, tour *routeTour, issue tourIssue, _ string) {
			reply(t, tour, issue, tour.approvalRequest(t, issue))
		}),
		joint("for two documents, renewed after the spec changed", http.StatusCreated, func(t *testing.T, tour *routeTour, issue tourIssue, _ string) {
			asked(t, tour, "v2", issue.Document, jointly, http.StatusCreated)
			later(t, tour, issue.Document)
		}),
		joint("for two documents, renewed after the Verification document changed", http.StatusCreated, func(t *testing.T, tour *routeTour, issue tourIssue, verification string) {
			asked(t, tour, "v2", issue.Document, jointly, http.StatusCreated)
			later(t, tour, verification)
		}),
		joint("for two documents, repeated unchanged over an approved spec and a revised Verification document", http.StatusOK,
			func(t *testing.T, tour *routeTour, issue tourIssue, verification string) {
				approved(t, tour, issue.Document)
				approved(t, tour, verification)
				later(t, tour, verification)
				asked(t, tour, "v2", issue.Document, jointly, http.StatusCreated)
			}),
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}", Name: "on an ask that no row holds", Status: http.StatusNotFound,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				session, architect := architectOf(t, tour, issue)
				peopleReviewFixtureFor(t, tour, issue, session, architect)
				return tourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()},
					Body: map[string]any{"ask_id": uuid.NewString(), "ask_revision": 1}, As: architect}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}", Name: "on an open ask", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				session, architect := architectOf(t, tour, issue)
				ask := peopleReviewFixtureFor(t, tour, issue, session, architect).open(t)
				return tourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()},
					Body: map[string]any{"ask_id": ask.ID, "ask_revision": peopleAskEvent(t, tour, issue.Key, ask.ID, "ask.opened").Seq}, As: architect}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/close", Name: "with open asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				openAsks(t, tour, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
		},
		verifiedClose("with open asks", http.StatusConflict, func(t *testing.T, tour *routeTour, issue tourIssue) { openAsks(t, tour, issue) }),
		verifiedClose("with an answered ask", http.StatusOK, func(t *testing.T, tour *routeTour, issue tourIssue) {
			tour.answer(t, tour.ask(t, issue), "By the west.")
		}),
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/close", Name: "by the parent's architect, with open asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				// A session manages a child's close as the architect of a parent that Legion works on.
				parent := tour.issue(t)
				outsidePerson("alice").must(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK)
				child := decodeBody[tourIssue](t, outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": tour.projectOf(t, parent), "parent": parent.Key, "title": "A child that its parent cancels", "spec": "# Spec\n\nWork that is no longer wanted.",
				}, http.StatusCreated))
				awaitSettled(t, tour.database, child.Document)
				openAsks(t, tour, child)
				session, architect := architectOf(t, tour, parent)
				publishPeopleArchitect(t, tour, parent.Key, session, outageByItsDaemon(t, tour, legionProjectOf(parent.Key), nil).As)
				return closeOf(t, tour, child, architect, map[string]any{"reason": "The parent no longer wants this work."})
			},
		},
	}
}
