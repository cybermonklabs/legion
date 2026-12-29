//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("ask-flows", askFlowTourSteps) }

const tourQuestionBlock = ":::ask{#tour-way}\nWhich way does the block go?\n\n- Left: West.\n- Right: East.\n:::\n"

func askFlowTourSteps() []tourStep {
	alice := tourPerson("alice")
	artifactMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	askMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}}
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	edit := func(name string, before func(*testing.T, *routeTour, tourIssue), op map[string]any) tourStep {
		return tourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Name: name, Status: http.StatusOK, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				before(t, tour, issue)
				return tourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"ops": []map[string]any{op}}, As: alice}
			},
		}
	}
	status := func(name, status string, before func(*testing.T, *routeTour, tourIssue)) tourStep {
		return tourStep{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: name, Status: http.StatusOK, Missing: issueMissing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				before(t, tour, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{"status": status}, As: alice}
			},
		}
	}
	written := func(t *testing.T, tour *routeTour, issue tourIssue) { tour.questionBlock(t, issue) }
	decided := func(t *testing.T, tour *routeTour, issue tourIssue) {
		tour.answer(t, tour.questionBlock(t, issue), "Left.")
		awaitSettled(t, tour.database, issue.Document)
	}
	insert := map[string]any{"op": "insert", "after": "end", "markdown": tourQuestionBlock}
	remove := map[string]any{"op": "delete", "block": "tour-way"}
	openAsks := func(t *testing.T, tour *routeTour, issue tourIssue) {
		tour.ask(t, issue)
		tour.questionBlock(t, issue)
		tour.approvalRequest(t, issue)
	}
	steps := []tourStep{
		edit("a question block written", func(*testing.T, *routeTour, tourIssue) {}, insert),
		edit("a question block reworded", written, map[string]any{"op": "replace", "find": "Which way does the block go?", "with": "Which way does the block go now?"}),
		edit("an answered question block taken out", decided, remove),
		edit("an answered question block put back", func(t *testing.T, tour *routeTour, issue tourIssue) {
			decided(t, tour, issue)
			tour.edit(t, issue, remove)
		}, insert),
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: "the answer of a question block", Status: http.StatusOK, Missing: askMissing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.questionBlock(t, tour.issue(t))}, Body: map[string]any{
					"state": "answered", "selected": []string{"Left"}, "text": "West it is.", "expected_edited_at": nil,
				}, As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: "the change of an answer", Status: http.StatusOK, Missing: askMissing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				asked := tour.ask(t, tour.issue(t))
				tour.answer(t, asked, "Left.")
				first := outsideRead[struct {
					Answer struct {
						At string `json:"at"`
					} `json:"answer"`
				}](t, tour.handler, "/api/v2/asks/"+asked).Answer.At
				return tourRequest{Path: map[string]string{"id": asked}, Body: map[string]any{
					"state": "answered", "text": "Right.", "expected_edited_at": nil, "expected_answer_at": first,
				}, As: alice}
			},
		},
		status("closed with an open question, block and approval request", "done", openAsks),
		status("reopened with what its close withdrew", "todo", func(t *testing.T, tour *routeTour, issue tourIssue) {
			openAsks(t, tour, issue)
			outsidePerson("alice").must(t, tour.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			awaitSettled(t, tour.database, issue.Document)
		}),
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Name: "the answer of an open request", Status: http.StatusCreated, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.approvalRequest(t, issue)
				return tourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"state": "approved"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/approval-review-corrections",
			Status: http.StatusCreated, Missing: askMissing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				fixture := closedApprovalForCorrection(t, tour.handler, false)
				return tourRequest{Path: map[string]string{"id": fixture.ask.ID}, Body: fixture.body, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Name: "a hand-back", Status: http.StatusCreated, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.approvalRequest(t, issue)
				tour.edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": "A later line."})
				return tourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"summary": "The spec with its later line."}, As: alice}
			},
		},
	}
	limited := func(name string, as func(t *testing.T, tour *routeTour, public string) tourCaller) tourStep {
		return tourStep{
			Method: http.MethodGet, Pattern: "/asks", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				hidden, seen := tour.issue(t), tour.issue(t)
				openAsks(t, tour, hidden)
				openAsks(t, tour, seen)
				private, _, _ := strings.Cut(hidden.Key, "-")
				public, _, _ := strings.Cut(seen.Key, "-")
				madePrivateUntilHeld(t, tour, private)
				return tourRequest{Query: url.Values{"state": {"all"}, "sort": {"-created_at"}}, As: as(t, tour, public)}
			},
		}
	}
	steps = append(steps,
		limited("read by a person who does not see a private project", func(*testing.T, *routeTour, string) tourCaller { return tourPerson("bob") }),
		limited("read by a token that does not name a private project", func(t *testing.T, tour *routeTour, public string) tourCaller {
			caller, token := newBrokerCaller(t), "a-tour-token-of-one-public-project-"+uuid.NewString()
			answer := liveNamedToken(caller.jkt)
			answer.Projects = []string{public}
			tour.brokerSays(token, answer)
			return tourCaller{Token: token, Broker: caller}
		}),
	)
	answered := func(t *testing.T, tour *routeTour) string {
		asked := tour.ask(t, tour.issue(t))
		tour.answer(t, asked, "Left.")
		return asked
	}
	refused := func(method, pattern, name string, status int, missing []tourMissing, setup func(t *testing.T, tour *routeTour) (id string, body map[string]any)) tourStep {
		return tourStep{
			Method: method, Pattern: pattern, Name: name, Status: status, Missing: missing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				id, body := setup(t, tour)
				return tourRequest{Path: map[string]string{missing[0].Param: id}, Body: body, As: alice}
			},
		}
	}
	return append(steps,
		refused(http.MethodPut, "/asks/{id}/state", "the second answer of an answered ask", http.StatusConflict, askMissing, func(t *testing.T, tour *routeTour) (string, map[string]any) {
			return answered(t, tour), map[string]any{"state": "answered", "text": "Right.", "expected_edited_at": nil}
		}),
		refused(http.MethodPatch, "/asks/{id}", "the reword of an answered ask", http.StatusConflict, askMissing, func(t *testing.T, tour *routeTour) (string, map[string]any) {
			return answered(t, tour), map[string]any{"question": "Which way did it go?"}
		}),
		refused(http.MethodPost, "/issues/{key}/asks", "on a closed issue", http.StatusConflict, issueMissing, func(t *testing.T, tour *routeTour) (string, map[string]any) {
			issue := tour.issue(t)
			outsidePerson("alice").must(t, tour.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			return issue.Key, map[string]any{"question": "Does a closed issue take asks?"}
		}),
		refused(http.MethodPost, "/issues/{key}/asks", "with two equal labels", http.StatusBadRequest, issueMissing, func(t *testing.T, tour *routeTour) (string, map[string]any) {
			return tour.issue(t).Key, map[string]any{"question": "Which?", "options": []map[string]string{{"label": "Yes"}, {"label": " Yes "}}}
		}),
		refused(http.MethodPost, "/artifacts/{id}/approval-requests", "another summary while the human has the request", http.StatusConflict, artifactMissing,
			func(t *testing.T, tour *routeTour) (string, map[string]any) {
				issue := tour.issue(t)
				tour.approvalRequest(t, issue)
				return issue.Document, map[string]any{"summary": "Another summary."}
			}),
		refused(http.MethodPost, "/artifacts/{id}/edits", "a question block with an option of no label", http.StatusBadRequest, artifactMissing,
			func(t *testing.T, tour *routeTour) (string, map[string]any) {
				return tour.issue(t).Document, outsideInsert(outsideAskBlock("tour-broken", "Which?\n\n- Ship: Now.\n- : No label."))
			}),
		refused(http.MethodPost, "/artifacts/{id}/edits", "an open question block taken out", http.StatusBadRequest, artifactMissing,
			func(t *testing.T, tour *routeTour) (string, map[string]any) {
				issue := tour.issue(t)
				written(t, tour, issue)
				return issue.Document, map[string]any{"ops": []map[string]any{remove}}
			}),
	)
}

func (tour *routeTour) edit(t *testing.T, issue tourIssue, op map[string]any) {
	t.Helper()
	outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Document+"/edits",
		map[string]any{"ops": []map[string]any{op}}, http.StatusOK)
	awaitSettled(t, tour.database, issue.Document)
}

func (tour *routeTour) answer(t *testing.T, ask, text string) {
	t.Helper()
	outsidePerson("alice").must(t, tour.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
		map[string]any{"state": "answered", "text": text, "expected_edited_at": nil}, http.StatusOK)
}

func (tour *routeTour) questionBlock(t *testing.T, issue tourIssue) string {
	t.Helper()
	tour.edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": tourQuestionBlock})
	id, _, _ := strings.Cut(strings.TrimPrefix(tourQuestionBlock, ":::ask{#"), "}")
	return outsideAskOfBlock(t, outsideAsksOf(t, tour.handler, issue.Key, "all"), id).ID
}

func (tour *routeTour) approvalRequest(t *testing.T, issue tourIssue) string {
	t.Helper()
	return decodeBody[outsideApprovalAnswer](t, outsideSession(tourSession).must(t, tour.handler, http.MethodPost,
		approvalRequestsAt("v2", issue.Document), map[string]any{"summary": "The tour's spec as it stands."}, http.StatusCreated)).Ask.ID
}
