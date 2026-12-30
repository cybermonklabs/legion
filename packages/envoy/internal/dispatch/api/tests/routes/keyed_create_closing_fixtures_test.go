//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func closingCreateProofFixtures() []createProofFixture {
	return slices.Concat(questionBlockCreateProofFixtures(), issueCloseCreateProofFixtures(), commentDecisionCreateProofFixtures())
}

func createProofEventList(events ...createProofExpectedEvent) createProofEventBuilder {
	return func(*testing.T, *httptest.ResponseRecorder, []createProofRow) []createProofExpectedEvent {
		return events
	}
}

func createProofAskState(t *testing.T, tour *testserver.RouteTour, id string) (model.Ask, string, string) {
	t.Helper()
	served := createProofEventServer(t, tour)
	ask, err := api.ServerLoadAskForTest(served, t.Context(), tour.Database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	owner, scope, err := api.ServerLoadAskOwnerAndScopeForTest(served, t.Context(), tour.Database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if owner.IssueKey != nil {
		return ask, "issue:" + *owner.IssueKey, scope
	}
	return ask, "artifact:" + core.DerefForTest(owner.ArtifactID), scope
}

func questionBlockCreateProofFixtures() []createProofFixture {
	answer := map[string]map[string]any{
		"POST /api/v1/asks/{id}/answer": {"selected": []string{"Left"}, "text": "West it is.", "expected_edited_at": nil},
		"PUT /api/v2/asks/{id}/state":   {"state": "answered", "selected": []string{"Left"}, "text": "West it is.", "expected_edited_at": nil},
	}
	answered := map[string]any{"state": "answered", "answer.user": "alice", "answer.selected": []string{"Left"}, "answer.text": "West it is."}
	resolved := func(kind, reason string) map[string]any {
		return map[string]any{"state": "resolved", "resolution.kind": kind, "resolution.reason": reason, "resolution.actor.kind": "user", "resolution.actor.id": "alice"}
	}
	var fixtures []createProofFixture
	for _, closing := range []struct {
		variant, arm, event string
		replaces            bool
		fields              map[string]any
		bodies              map[string]map[string]any
	}{
		{variant: "answered", arm: "answered", event: "ask.answered", fields: answered, bodies: answer},
		{variant: "answer-changed", arm: "answered", event: "ask.answered", fields: answered, bodies: answer, replaces: true},
		{variant: "declined", arm: "declined", event: "ask.resolved", fields: resolved(model.AskResolutionDeclined, "Decide without me."), bodies: map[string]map[string]any{
			"POST /api/v1/asks/{id}/decline": {"note": "Decide without me."},
			"PUT /api/v2/asks/{id}/state":    {"state": "declined", "reason": "Decide without me."},
		}},
		{variant: "resolved", arm: "resolved", event: "ask.resolved", fields: resolved("resolved", "The page answers it."), bodies: map[string]map[string]any{
			"POST /api/v1/asks/{id}/resolve": {"kind": "resolved", "reason": "The page answers it."},
			"PUT /api/v2/asks/{id}/state":    {"state": "resolved", "reason": "The page answers it."},
		}},
		{variant: "retracted", arm: "retracted", event: "ask.resolved", fields: resolved("retracted", "Asked in the wrong place."), bodies: map[string]map[string]any{
			"POST /api/v1/asks/{id}/resolve": {"kind": "retracted", "reason": "Asked in the wrong place."},
			"PUT /api/v2/asks/{id}/state":    {"state": "retracted", "reason": "Asked in the wrong place."},
		}},
	} {
		for route, body := range closing.bodies {
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: "question-block-" + closing.variant, Arm: closing.arm, Status: http.StatusOK,
				Stores: map[string]int{"artifact_versions": 1, "doc_updates": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					issue := tour.Issue(t)
					id, body := tour.QuestionBlock(t, issue), maps.Clone(body)
					if closing.replaces {
						tour.Answer(t, id, "East, at first.")
						testserver.AwaitSettled(t, tour.Database, issue.Document)
						ask, _, _ := createProofAskState(t, tour, id)
						body["expected_answer_at"] = ask.Answer.At
					}
					return tour, testserver.TourRequest{Path: map[string]string{"id": id}, Body: body, As: testserver.TourPerson("alice")}
				},
				ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
					t.Helper()
					ask, owner, scope := createProofAskState(t, tour, request.Path["id"])
					if ask.BlockArtifactID == nil || ask.BlockID == nil || (ask.Answer != nil) != closing.replaces {
						t.Fatalf("the question does not stand in a document in the state its case needs: %+v", ask)
					}
					document := createProofCaptureDocument(t, tour, *ask.BlockArtifactID, ask.ID, "")
					fields := map[string]any{"id": ask.ID, "kind": "question", "scope_artifact_id": scope,
						"block_artifact.id": document.Artifact.ID, "block_id": *ask.BlockID}
					maps.Copy(fields, closing.fields)
					if closing.replaces {
						fields["previous_answer"] = ask.Answer
					}
					return createProofEventList(createProofEventFields(closing.event, owner, fields), createProofVersionEvent(document, false, nil))
				},
			})
		}
	}
	return fixtures
}

func issueCloseCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range []string{
		"PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}", "POST /api/v1/issues/{key}/status-change",
		"POST /api/v1/issues/{key}/status-writes", "POST /api/v2/issues/{key}/status-writes",
	} {
		stores, marked := map[string]int{"artifact_versions": 1, "doc_updates": 1}, strings.HasSuffix(route, "/status-writes")
		if marked {
			stores["event_write_ids"] = 1
		}
		for _, move := range []struct{ variant, status string }{{"closed-with-question-block", "done"}, {"reopened-with-question-block", "todo"}} {
			reopens := move.status == "todo"
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: move.variant, Status: http.StatusOK, Stores: stores,
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					issue := tour.Issue(t)
					tour.QuestionBlock(t, issue)
					if reopens {
						apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
						testserver.AwaitSettled(t, tour.Database, issue.Document)
					}
					body := map[string]any{"status": move.status}
					if marked {
						body["expected_sequence"], body["write_id"] = apitest.IssueLastSeq(t, tour.Database, issue.Key), uuid.NewString()
					}
					return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: testserver.TourPerson("alice")}
				},
				ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
					t.Helper()
					issue, err := api.ServerLoadIssueForTest(createProofEventServer(t, tour), t.Context(), tour.Database.Pool, request.Path["key"])
					if err != nil {
						t.Fatal(err)
					}
					var id string
					if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, issue.Key).Scan(&id); err != nil {
						t.Fatal(err)
					}
					ask, owner, scope := createProofAskState(t, tour, id)
					document := createProofCaptureDocument(t, tour, *ask.BlockArtifactID, ask.ID, "")
					asked := map[string]any{"id": ask.ID, "block_artifact.id": document.Artifact.ID, "block_id": *ask.BlockID, "scope_artifact_id": scope}
					moved := map[string]any{"key": issue.Key, "status": move.status, "changed": []string{"status", "closed_at"}, "last_seq": issue.LastSeq + 2}
					if marked {
						moved["write_id"] = createProofObject(t, request.Body)["write_id"]
					}
					version := createProofVersionEvent(document, false, nil)
					if reopens {
						asked["state"], moved["closed_at"] = "open", nil
						return createProofEventList(createProofEventFields("ask.opened", owner, asked), createProofEventFields("issue.updated", owner, moved),
							createProofRankOrderEvent(issue.Project, createProofRankRevision(t, tour, issue.Project), []string{issue.Key}), version)
					}
					maps.Copy(asked, map[string]any{"state": "resolved", "resolution.kind": "withdrawn", "resolution.reason": "Withdrawn by the close of " + issue.Key + "."})
					moved["closed_by_person"] = true
					return createProofEventList(createProofEventFields("ask.resolved", owner, asked), createProofEventFields("issue.closed", owner, moved), version)
				},
			})
		}
	}
	return fixtures
}

func commentDecisionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, decision := range []struct {
		action, state, event string
		updates              int
		anchors              []string
		fields               map[string]any
	}{
		{"reject", "rejected", "suggestion.rejected", 2, []string{"replace", "insert", "delete"},
			map[string]any{"resolved": true, "resolved_by.id": "alice", "suggestion.accepted": false}},
		{"resolve", "resolved", "comment.resolved", 1, []string{"comment", "replace"},
			map[string]any{"resolved": true, "resolved_by.id": "alice"}},
		{"reopen", "open", "comment.reopened", 1, []string{"comment", "replace"},
			map[string]any{"resolved": false, "resolved_by": nil, "resolved_at": nil}},
	} {
		for route, body := range map[string]map[string]any{
			"POST /api/v1/comments/{id}/" + decision.action: {},
			"PUT /api/v2/comments/{id}/state":               {"state": decision.state},
		} {
			for _, anchor := range decision.anchors {
				versions := 0
				if decision.action == "reject" && anchor == "insert" {
					versions = 1
				}
				fixtures = append(fixtures, createProofFixture{
					Route: route, Variant: "anchored-" + anchor + "-" + decision.state, Arm: decision.state, Status: http.StatusOK,
					Stores: map[string]int{"doc_updates": decision.updates, "artifact_versions": versions},
					Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
						document, id := createProofAnchoredComment(t, tour, anchor)
						if decision.action == "reopen" {
							apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v1/comments/"+id+"/resolve", nil, http.StatusOK)
							testserver.AwaitSettled(t, tour.Database, document)
						}
						return tour, testserver.TourRequest{Path: map[string]string{"id": id}, Body: body, As: testserver.TourPerson("alice")}
					},
					ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
						t.Helper()
						comment, err := api.ServerLoadCommentForTest(createProofEventServer(t, tour), t.Context(), tour.Database.Pool, request.Path["id"])
						if err != nil {
							t.Fatal(err)
						}
						if comment.Anchor == nil || comment.Anchor.Orphaned || comment.IssueKey == nil || comment.Resolved != (decision.action == "reopen") {
							t.Fatalf("the comment is not anchored in the state its case needs: %+v", comment)
						}
						fields := map[string]any{"id": comment.ID, "anchor.artifact_id": comment.Anchor.ArtifactID, "anchor.mark_id": comment.Anchor.MarkID}
						maps.Copy(fields, decision.fields)
						expected := []createProofExpectedEvent{createProofEventFields(decision.event, "issue:"+*comment.IssueKey, fields)}
						if versions > 0 {
							document := createProofCaptureDocument(t, tour, comment.Anchor.ArtifactID, "", comment.ID)
							expected = append(expected, createProofVersionEvent(document, false, nil))
						}
						return createProofEventList(expected...)
					},
				})
			}
		}
	}
	return fixtures
}

func createProofAnchoredComment(t *testing.T, tour *testserver.RouteTour, kind string) (document, id string) {
	t.Helper()
	issue := tour.Issue(t)
	switch kind {
	case "replace":
		return issue.Document, tour.Suggestion(t, issue, true)
	case "comment":
		comment := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
			"body": "Say where this passage comes from.", "anchor": map[string]any{"artifact": "spec", "quote": "A passage"},
		}, "alice")
		testserver.AwaitSettled(t, tour.Database, issue.Document)
		return issue.Document, comment.ID
	}
	service, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(tour.Served).Docs)
	if !ok {
		t.Fatalf("browser suggestion setup needs a document service, got %T", api.ServerDepsForTest(tour.Served).Docs)
	}
	apitest.WriteBrowserMark(t, tour.Database, service, issue.Document, docs.MarkSpec{
		Kind: docs.MarkSuggestion, ID: "m-browser",
		Attrs: apitest.BrowserSuggestionAttrs("m-browser", "user:alice", kind),
	}, "A passage")
	replacement := "A passage"
	if kind == "delete" {
		replacement = ""
	}
	comment := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
		"body":       "Decide this browser suggestion.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-browser"},
		"suggestion": map[string]string{"replace_with": replacement},
	}, "alice")
	testserver.AwaitSettled(t, tour.Database, issue.Document)
	return issue.Document, comment.ID
}
