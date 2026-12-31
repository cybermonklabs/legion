//go:build testhooks

package documents_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type contentWriteProbe struct {
	route, document string
	status          int
	send            func(t *testing.T) *httptest.ResponseRecorder
}

func undeclaredDocumentRoutes() map[string]bool {
	routes := map[string]bool{}
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method == http.MethodGet || route.WritesContent {
			continue
		}
		if slices.ContainsFunc([]string{"/artifacts/{id}", "/artifacts/{slug}", "/asks/{id}", "/comments/{id}"}, func(names string) bool {
			return strings.Contains(route.Pattern, names)
		}) {
			routes[route.Method+" "+route.Pattern] = true
		}
	}
	return routes
}

// The declaration WritesContent is held to what each route's handler does, with no call graph:
// every test server's routes write through contentWriteRecorder, which counts each call of an
// entry point a write of caller content reaches by the route the request came in on. Here each
// route declared WritesContent is sent one valid request (an upload over an existing document,
// so it reaches ReplaceText), which must reach one of them for the document it names; and each
// route undeclaredDocumentRoutes names - a title's correction, a named version, a review, an
// ask's answer, a suggestion's accept, a comment's edit - is sent one valid request, which must
// reach none for the document it acts on. A route of either kind with no request here fails, and
// so does a request to a route the table does not hold. Every other route is held to the same
// rule by the package's whole run, whose requests TestMain reads through the same recorder
// (undeclaredContentWrites), and TestMain names each undeclared mutating route no request of the
// run reached (unreachedUndeclaredWrites). So a content write added later without the declaration
// fails, and the declaration's field is held by TestEveryContentWriteRouteTakesTheDeleteCount.
//
// The server is the route tour's (newRouteTour): a comment's delivery and reply, a subscriber's
// removal and an ask's Rewrite each need the Envoy listener or the model it fakes.
func TestOnlyDeclaredRoutesWriteContent(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	handler := tour.Handler
	const askBlock = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
	issue, askID := apitest.SeedBlockAsk(t, handler, "Routes that write a document's text", "a1", askBlock, "Which one?")
	spec := issue.PrimaryArtifactID
	owner := "/api/v1/issues/" + issue.Key
	notes := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	projectNotes := apitest.UploadDocument(t, handler, "/api/v1/projects/TEST", "project-notes.md", "Project notes.\n").Artifact
	rebuiltV1, rebuiltV2 := tour.UnloadableDocument(t), tour.UnloadableDocument(t)
	removedV1, removedV2 := apitest.EmptyDocument(t, handler, issue.Key, "Removed at v1"), apitest.EmptyDocument(t, handler, issue.Key, "Removed at v2")
	reviewed := apitest.UploadDocument(t, handler, owner, "reviewed.md", "Reviewed.\n").Artifact
	plan := apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nThe plan.\n").Artifact
	premortem := apitest.UploadDocument(t, handler, owner, "premortem.md", apitest.ReadPremortemCapture(t).Document.Markdown).Artifact
	decisions := apitest.SessionRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
		"name": "choices.md", "content": apitest.KeptDocument, "actor": apitest.SessionActor(),
	})
	apitest.RequireAgentWrite(t, "the agent's decisions", decisions, http.StatusCreated)
	choices := apitest.DecodeBody[apitest.UploadedArtifact](t, decisions).Artifact
	questionBlocks := func(blocks ...string) string {
		markdown := "# Questions\n"
		for _, block := range blocks {
			markdown += "\n:::ask{#" + block + " urgency=\"med\" multiple=\"false\"}\nWhich store keeps " + block + "?\n\n" +
				"- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"
		}
		return markdown
	}
	questions := apitest.UploadDocument(t, handler, owner, "questions.md", questionBlocks(
		"answered", "declined", "resolved", "handed_on", "followed_v1", "followed_v2", "moved_v2", "snoozed")).Artifact
	rewrites := apitest.UploadDocument(t, handler, owner, "rewrites.md",
		questionBlocks("rewritten_v1", "rewritten_v2", "instructed_v1", "instructed_v2")).Artifact
	threads := apitest.UploadDocument(t, handler, owner, "threads.md", "Threads.\n\nA passage the comments quote.\n").Artifact
	testserver.AwaitSettled(t, tour.Database, removedV1.ID, removedV2.ID, reviewed.ID, plan.ID, premortem.ID, choices.ID, questions.ID, rewrites.ID, threads.ID)
	question := func(block string) string { return askOfBlock(t, handler, owner+"/asks", questions.ID, block) }
	rewritten := func(block string) string { return askOfBlock(t, handler, owner+"/asks", rewrites.ID, block) }
	followedV1, followedV2, snoozed := question("followed_v1"), question("followed_v2"), question("snoozed")

	request := func(method, target string, body any) func(t *testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, method, target, body, "alice")
		}
	}
	instructedRewrite := func(version, id string) func(t *testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/asks/"+id+"/instructed-rewrites",
				askroutes.AskRewriteInput{Instructions: apitest.TourContentWriteInstructions}, "alice")
			if response.Code != http.StatusAccepted {
				return response
			}
			apitest.WaitAskRewrite(t, tour.Database, id, model.RewriteRewritten)
			var question, instructions string
			if err := tour.Database.Pool.QueryRow(t.Context(), `
				select asks.question, ask_rewrites.instructions from asks
				join ask_rewrites on ask_rewrites.ask_id = asks.id where asks.id = $1`, id).Scan(&question, &instructions); err != nil {
				t.Fatalf("%s: read the rewritten ask and run: %v", version, err)
			}
			const wantQuestion = "Which store keeps these records?"
			if question != wantQuestion || instructions != apitest.TourContentWriteInstructions {
				t.Errorf("%s: question = %q, instructions = %q; want model wording %q and run instructions %q",
					version, question, instructions, wantQuestion, apitest.TourContentWriteInstructions)
			}
			return response
		}
	}
	insert := func(words string) map[string]any {
		return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": words}}}
	}
	suggest := func(t *testing.T, quote, replaceWith string) string {
		t.Helper()
		created := apitest.SessionRequest(t, handler, http.MethodPost, owner+"/comments", map[string]any{
			"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": quote},
			"suggestion": map[string]string{"replace_with": replaceWith}, "actor": apitest.SessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("suggest a replacement of %q: status=%d body=%s", quote, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[model.Comment](t, created).ID
	}
	comment := func(t *testing.T, input map[string]any) string {
		t.Helper()
		input["anchor"] = map[string]any{"artifact": threads.Slug, "quote": "A passage the comments quote."}
		created := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/comments", input, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("comment on %s: status=%d body=%s", threads.Slug, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[model.Comment](t, created).ID
	}
	remark := func(t *testing.T) string { return comment(t, map[string]any{"body": "A remark on the passage."}) }
	mentioned := func(t *testing.T) string {
		t.Helper()
		id := comment(t, map[string]any{
			"body": "Can the passage ship?", "mentions": []map[string]any{{"target": "session:" + apitest.TourRecipient}}, "delivery": "btw",
		})
		testserver.SettledCommentDeliveries(t, tour.Database, id)
		return id
	}
	directPost := func(t *testing.T) string {
		t.Helper()
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/"+apitest.TourRecipient+"/comments",
			map[string]any{"body": "Can the tour ship?", "delivery": "steer"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("post to %s: status=%d body=%s", apitest.TourRecipient, created.Code, created.Body.String())
		}
		id := apitest.DecodeBody[model.Comment](t, created).ID
		testserver.SettledCommentDeliveries(t, tour.Database, id)
		return id
	}
	reply := map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "attempt": 1, "body": "It can ship."}
	take := map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "state": "accepted"}
	followedThread := remark(t)
	const threadFollower, askFollowerV1, askFollowerV2 = "session-probe-thread", "session-probe-follows-v1", "session-probe-follows-v2"
	risks := make([]documents.PremortemEntry, 0, 11)
	for risk := range 11 {
		risks = append(risks, documents.PremortemEntry{Risk: risk, Checks: []string{}, Reason: fmt.Sprintf("No check of this issue covers risk %d.", risk)})
	}
	snoozedUntil := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano)

	probes := []contentWriteProbe{
		{"POST /api/v1/issues/{key}/artifacts", notes.ID, http.StatusCreated,
			request(http.MethodPost, owner+"/artifacts", map[string]string{"name": "notes.md", "content": "Notes, uploaded at v1.\n"})},
		{"POST /api/v2/issues/{key}/artifacts", notes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.md", "content": "Notes, uploaded at v2.\n"})},
		{"POST /api/v1/projects/{key}/artifacts", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]string{"name": "project-notes.md", "content": "Project notes at v1.\n"})},
		{"POST /api/v2/projects/{key}/artifacts", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/projects/TEST/artifacts", map[string]string{"name": "project-notes.md", "content": "Project notes at v2.\n"})},
		{"POST /api/v1/artifacts/{id}/edits", spec, http.StatusOK,
			request(http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", insert("Added at v1."))},
		{"POST /api/v2/artifacts/{id}/edits", spec, http.StatusOK,
			request(http.MethodPost, "/api/v2/artifacts/"+spec+"/edits", insert("Added at v2."))},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/edits", notes.ID, http.StatusOK,
			request(http.MethodPost, owner+"/artifacts/"+notes.Slug+"/edits", insert("Added by the issue's slug."))},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/edits", projectNotes.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/projects/TEST/artifacts/"+projectNotes.Slug+"/edits", insert("Added by the project's slug."))},
		{"POST /api/v1/artifacts/{id}/rebuild", rebuiltV1, http.StatusOK,
			request(http.MethodPost, "/api/v1/artifacts/"+rebuiltV1+"/rebuild", map[string]any{"markdown": "Rebuilt at v1.\n"})},
		{"POST /api/v2/artifacts/{id}/rebuilds", rebuiltV2, http.StatusOK,
			request(http.MethodPost, "/api/v2/artifacts/"+rebuiltV2+"/rebuilds", map[string]any{"markdown": "Rebuilt at v2.\n"})},
		{"PATCH /api/v1/asks/{id}", spec, http.StatusOK,
			request(http.MethodPatch, "/api/v1/asks/"+askID, map[string]string{"question": "Which one, at v1?"})},
		{"PATCH /api/v2/asks/{id}", spec, http.StatusOK,
			request(http.MethodPatch, "/api/v2/asks/"+askID, map[string]string{"question": "Which one, at v2?"})},

		{"PATCH /api/v1/artifacts/{id}", notes.ID, http.StatusOK,
			request(http.MethodPatch, "/api/v1/artifacts/"+notes.ID, map[string]string{"name": "Field notes"})},
		{"PATCH /api/v2/artifacts/{id}", notes.ID, http.StatusOK,
			request(http.MethodPatch, "/api/v2/artifacts/"+notes.ID, map[string]string{"name": "Notes again"})},
		{"DELETE /api/v1/artifacts/{id}", removedV1.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v1/artifacts/"+removedV1.ID, nil)},
		{"DELETE /api/v2/artifacts/{id}", removedV2.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v2/artifacts/"+removedV2.ID, nil)},
		{"POST /api/v1/artifacts/{id}/versions", spec, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+spec+"/versions", map[string]string{"summary": "Named at v1"})},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/versions", notes.ID, http.StatusCreated,
			request(http.MethodPost, owner+"/artifacts/"+notes.Slug+"/versions", map[string]string{"summary": "Named by the issue's slug"})},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/versions", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/projects/TEST/artifacts/"+projectNotes.Slug+"/versions", map[string]string{"summary": "Named by the project's slug"})},
		{"POST /api/v2/artifacts/{id}/versions", spec, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+spec+"/versions", map[string]string{"summary": "Named at v2"})},
		{"POST /api/v1/artifacts/{id}/approval-requests", spec, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
		}},
		{"POST /api/v2/artifacts/{id}/approval-requests", notes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+notes.ID+"/approval-requests", map[string]any{"summary": "Approve the notes."})},
		{"POST /api/v1/artifacts/{id}/asks", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+projectNotes.ID+"/asks", map[string]any{"question": "Which way do the notes go, at v1?"})},
		{"POST /api/v2/artifacts/{id}/asks", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+projectNotes.ID+"/asks", map[string]any{"question": "Which way do the notes go, at v2?"})},
		{"POST /api/v1/artifacts/{id}/comments", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+projectNotes.ID+"/comments", map[string]any{"body": "The notes read well at v1."})},
		{"POST /api/v2/artifacts/{id}/comments", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+projectNotes.ID+"/comments", map[string]any{"body": "The notes read well at v2."})},
		{"POST /api/v1/artifacts/{id}/reviews", reviewed.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+reviewed.ID+"/reviews", map[string]any{"state": "approved", "reason": "It reads well."})},
		{"POST /api/v1/artifacts/{id}/versions/{number}/reviews", reviewed.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+reviewed.ID+"/versions/1/reviews", map[string]any{"state": "approved"})},
		{"POST /api/v2/artifacts/{id}/reviews", reviewed.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+reviewed.ID+"/reviews", map[string]any{"state": "approved"})},
		{"POST /api/v1/artifacts/{id}/plan-reviews", plan.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})},
		{"POST /api/v2/artifacts/{id}/plan-reviews", plan.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})},
		{"POST /api/v1/artifacts/{id}/restores", notes.ID, http.StatusConflict,
			request(http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/restores", nil)},
		{"POST /api/v2/artifacts/{id}/restores", notes.ID, http.StatusConflict,
			request(http.MethodPost, "/api/v2/artifacts/"+notes.ID+"/restores", nil)},
		{"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}", projectNotes.ID, http.StatusAccepted, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+projectNotes.ID+"/subscribers/"+tour.SubscribeToDocument(t, projectNotes.ID), nil, "alice")
		}},
		{"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}", projectNotes.ID, http.StatusAccepted, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+projectNotes.ID+"/subscribers/"+tour.SubscribeToDocument(t, projectNotes.ID), nil, "alice")
		}},
		{"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", choices.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/artifacts/"+choices.ID+"/blocks/d1/keep",
				map[string]any{"text_sha256": decisionread.TextSum(":::decision{#d1 replaced=\"false\"}\n" + apitest.KeptWords + "\n:::\n")})},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", premortem.ID, http.StatusOK,
			request(http.MethodPost, owner+"/artifacts/"+premortem.Slug+"/premortem-convert", map[string]any{"prevented_by": risks, "dry_run": false})},

		{"POST /api/v1/asks/{id}/answer", questions.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/asks/"+question("answered")+"/answer", map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil})},
		{"PUT /api/v1/asks/{id}/agreement", questions.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			answered := question("answered")
			events := apitest.AnswerEventIDsOf(t, tour.Database, answered)
			if len(events) == 0 {
				t.Fatalf("ask %s holds no answer event to agree with", answered)
			}
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+answered+"/agreement",
				map[string]any{"answer_event_id": events[len(events)-1], "agreed": true}, "alice")
		}},
		{"POST /api/v1/asks/{id}/decline", questions.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/asks/"+question("declined")+"/decline", map[string]any{"note": "Not mine to say."})},
		{"POST /api/v1/asks/{id}/resolve", questions.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/asks/"+question("resolved")+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled on the issue."})},
		{"PUT /api/v1/asks/{id}/asked-of", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v1/asks/"+question("handed_on")+"/asked-of", map[string]any{"asked_of": "bob"})},
		{"PUT /api/v1/asks/{id}/followers/{session_id}", questions.ID, http.StatusNoContent, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPut, "/api/v1/asks/"+followedV1+"/followers/"+askFollowerV1,
				map[string]any{"actor": map[string]any{"kind": "session", "id": askFollowerV1}})
		}},
		{"DELETE /api/v1/asks/{id}/followers/{session_id}", questions.ID, http.StatusNoContent, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodDelete, "/api/v1/asks/"+followedV1+"/followers/"+askFollowerV1,
				map[string]any{"actor": map[string]any{"kind": "session", "id": askFollowerV1}})
		}},
		{"PUT /api/v2/asks/{id}/followers/{session_id}", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v2/asks/"+followedV2+"/followers/"+askFollowerV2, nil)},
		{"DELETE /api/v2/asks/{id}/followers/{session_id}", questions.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v2/asks/"+followedV2+"/followers/"+askFollowerV2, nil)},
		{"PUT /api/v2/asks/{id}/state", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v2/asks/"+question("moved_v2")+"/state", map[string]any{"state": "answered", "selected": []string{"Postgres"}, "expected_edited_at": nil})},
		{"PUT /api/v1/me/asks/{id}/snooze", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v1/me/asks/"+snoozed+"/snooze", map[string]any{"snoozed_until": snoozedUntil})},
		{"DELETE /api/v1/me/asks/{id}/snooze", questions.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v1/me/asks/"+snoozed+"/snooze", nil)},
		{"PATCH /api/v2/me/marks/{kind}/{id}", questions.ID, http.StatusOK,
			request(http.MethodPatch, "/api/v2/me/marks/ask/"+snoozed, map[string]any{"snoozed_until": snoozedUntil})},
		{"POST /api/v1/asks/{id}/rewrites", rewrites.ID, http.StatusAccepted,
			request(http.MethodPost, "/api/v1/asks/"+rewritten("rewritten_v1")+"/rewrites", nil)},
		{"POST /api/v2/asks/{id}/rewrites", rewrites.ID, http.StatusAccepted,
			request(http.MethodPost, "/api/v2/asks/"+rewritten("rewritten_v2")+"/rewrites", nil)},
		{"POST /api/v1/asks/{id}/instructed-rewrites", rewrites.ID, http.StatusAccepted,
			instructedRewrite("v1", rewritten("instructed_v1"))},
		{"POST /api/v2/asks/{id}/instructed-rewrites", rewrites.ID, http.StatusAccepted,
			instructedRewrite("v2", rewritten("instructed_v2"))},

		{"POST /api/v1/comments/{id}/accept", spec, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggest(t, "Context", "Background")+"/accept", map[string]any{}, "alice")
		}},
		{"PUT /api/v2/comments/{id}/state", spec, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/comments/"+suggest(t, "Background", "Setting")+"/state", map[string]string{"state": "accepted"}, "alice")
		}},
		{"PATCH /api/v1/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+remark(t), map[string]any{"body": "A remark, edited at v1."}, "alice")
		}},
		{"DELETE /api/v1/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+remark(t), nil, "alice")
		}},
		{"POST /api/v1/comments/{id}/resolve", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+remark(t)+"/resolve", map[string]any{}, "alice")
		}},
		{"POST /api/v1/comments/{id}/reopen", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			id := remark(t)
			if resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, "alice"); resolved.Code != http.StatusOK {
				t.Fatalf("resolve the comment to reopen: status=%d body=%s", resolved.Code, resolved.Body.String())
			}
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/reopen", map[string]any{}, "alice")
		}},
		{"POST /api/v1/comments/{id}/reject", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			id := comment(t, map[string]any{"body": "Say it plainer.", "suggestion": map[string]any{"replace_with": "A paragraph the comments quote."}})
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/reject", map[string]any{}, "alice")
		}},
		{"PUT /api/v1/comments/{id}/followers/{session_id}", threads.ID, http.StatusNoContent,
			request(http.MethodPut, "/api/v1/comments/"+followedThread+"/followers/"+threadFollower, nil)},
		{"DELETE /api/v1/comments/{id}/followers/{session_id}", threads.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v1/comments/"+followedThread+"/followers/"+threadFollower, nil)},
		{"PUT /api/v2/comments/{id}/followers/{session_id}", threads.ID, http.StatusOK,
			request(http.MethodPut, "/api/v2/comments/"+followedThread+"/followers/"+threadFollower, nil)},
		{"DELETE /api/v2/comments/{id}/followers/{session_id}", threads.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v2/comments/"+followedThread+"/followers/"+threadFollower, nil)},
		{"POST /api/v1/comments/{id}/deliveries", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mentioned(t)+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
		}},
		{"POST /api/v1/comments/{id}/reply", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mentioned(t)+"/reply", reply)
		}},
		{"PATCH /api/v2/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+remark(t), map[string]any{"body": "A remark, edited at v2."}, "alice")
		}},
		{"DELETE /api/v2/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/comments/"+remark(t), nil, "alice")
		}},
		{"PUT /api/v2/comments/{id}/body", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			id := remark(t)
			_, etag := testserver.CommentBodyRead(t, handler, id)
			saved := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/comments/"+id+"/body", map[string]any{"body": "A remark, saved over the body it read."}, "alice")
			saved.Header.Set("If-Match", etag)
			answered := httptest.NewRecorder()
			handler.ServeHTTP(answered, saved)
			return answered
		}},
		{"POST /api/v2/comments/{id}/deliveries", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+mentioned(t)+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
		}},
		{"POST /api/v2/comments/{id}/replies", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+mentioned(t)+"/replies", reply)
		}},
		{"POST /api/v1/comments/{id}/direct-replies", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+directPost(t)+"/direct-replies", reply)
		}},
		{"POST /api/v2/comments/{id}/direct-replies", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+directPost(t)+"/direct-replies", reply)
		}},
		{"PUT /api/v2/comments/{id}/deliveries/{attempt}/state", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/comments/"+directPost(t)+"/deliveries/1/state", take)
		}},
	}

	table := map[string]bool{}
	for _, route := range api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))) {
		table[route.Method+" "+route.Pattern] = true
	}
	declared, undeclared := testserver.DeclaredContentWriteRoutes(), undeclaredDocumentRoutes()
	if len(undeclared) == 0 {
		t.Fatal("UNKNOWN: the route table holds no undeclared mutating route of a document, an ask or a comment, so no route was held to writing none")
	}
	probed := map[string]bool{}
	reached := 0
	for _, probe := range probes {
		if !table[probe.route] {
			t.Errorf("a request is sent to %s, which the route table does not hold", probe.route)
			continue
		}
		probed[probe.route] = true
		before, requests := contentWritesUnder(probe.route, probe.document), tour.RouteRequests.RequestsTo(probe.route)
		answered := probe.send(t)
		if answered.Code != probe.status {
			t.Errorf("%s answered %d %s, want %d", probe.route, answered.Code, answered.Body.String(), probe.status)
			continue
		}
		if tour.RouteRequests.RequestsTo(probe.route) == requests {
			t.Errorf("%s answered %d and the tour server's count of requests by route (routeCounting) stayed at %d", probe.route, answered.Code, requests)
		}
		wrote := contentWritesUnder(probe.route, probe.document) - before
		switch {
		case declared[probe.route] && wrote == 0:
			t.Errorf("%s is declared WritesContent and its request reached none of ReplaceText, ApplyOps, RebuildDocument and SetAskBlockText", probe.route)
		case !declared[probe.route] && wrote > 0:
			t.Errorf("%s writes caller content (%d calls of the document service's content writes) and is not declared WritesContent", probe.route, wrote)
		case declared[probe.route]:
			reached++
		}
	}
	for _, route := range slices.Sorted(maps.Keys(declared)) {
		if !probed[route] {
			t.Errorf("%s is declared WritesContent and this test sends it no request", route)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(undeclared)) {
		if !probed[route] {
			t.Errorf("%s is a mutating route of a document, an ask or a comment, not declared WritesContent, and this test sends it no request", route)
		}
	}
	if reached == 0 {
		t.Fatal("UNKNOWN: no declared route's request was counted, so the recorder saw nothing to judge the others by")
	}
	t.Logf("%d of %d routes declared WritesContent reached a content write of the document service; %d undeclared routes of a document, an ask or a comment were each sent a request",
		reached, len(declared), len(undeclared))
}

func contentWritesUnder(route, document string) int {
	apitest.RecordedContentWrites.Lock()
	defer apitest.RecordedContentWrites.Unlock()
	total := 0
	for call, count := range apitest.RecordedContentWrites.Calls {
		if call.Route == route && call.Document == document && call.Entry != apitest.SeedEntry {
			total += count
		}
	}
	return total
}
