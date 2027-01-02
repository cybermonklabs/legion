//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func namedPersonRoutes(version string, targets apitest.NamedPersonTargets) []apitest.NamedPersonRoute {
	linked := apitest.NamedPersonRefusedTarget{Name: "linked document", Id: targets.LinkedDocument, Code: "ARTIFACT_LINKED", Status: http.StatusBadRequest, BeforeName: true}
	closedIssue := apitest.NamedPersonRefusedTarget{Name: "closed issue", Id: targets.ClosedIssue, Code: "ISSUE_CLOSED", Status: http.StatusConflict, BeforeName: false}
	closedIssueMention := closedIssue
	closedIssueMention.BeforeName = true
	closedIssueAsk := apitest.NamedPersonRefusedTarget{Name: "ask on closed issue", Id: targets.ClosedAsk, Code: "ISSUE_CLOSED", Status: http.StatusConflict, BeforeName: false}
	closedIssueAnswer := closedIssueAsk
	closedIssueAnswer.BeforeName = true
	answeredHandoff := apitest.NamedPersonRefusedTarget{Name: "answered ask", Id: targets.AnsweredAsk, Code: "ASK_NOT_OPEN", Status: http.StatusConflict, BeforeName: false}
	answeredAnswer := apitest.NamedPersonRefusedTarget{Name: "answered ask", Id: targets.AnsweredAsk, Code: "ASK_CLOSED", Status: http.StatusConflict, BeforeName: true}

	assignee := func(login string) map[string]any { return map[string]any{"assignee": login} }
	askedOf := func(login string) map[string]any { return map[string]any{"asked_of": login} }
	createAskedOf := func(login string) map[string]any {
		return map[string]any{"question": "Can you review the notes?", "asked_of": login}
	}
	link := func(login string) string { return "For [@Reader](dispatch://person/" + login + ")." }
	mentionBody := func(login string) map[string]any { return map[string]any{"body": link(login)} }
	mentionQuestion := func(login string) map[string]any {
		return map[string]any{"question": "Can you review the notes? " + link(login)}
	}
	mentionExplicit := func(login string) map[string]any {
		return map[string]any{"body": "The notes are ready.", "mentions": []map[string]string{{"target": "person:" + login}}}
	}

	handoff := apitest.NamedPersonRoute{Name: "hand off ask", Method: http.MethodPut, Path: "/asks/{id}/asked-of", Input: askedOf,
		Ok: http.StatusOK, Refused: []apitest.NamedPersonRefusedTarget{answeredHandoff, closedIssueAsk}}
	answer := apitest.NamedPersonRoute{Name: "mention in answer", Method: http.MethodPost, Path: "/asks/{id}/answer",
		Ok: http.StatusOK, Refused: []apitest.NamedPersonRefusedTarget{answeredAnswer, closedIssueAnswer}, MentionEvent: "ask.answered"}
	if version == "/api/v2" {
		handoff.Method, handoff.Path = http.MethodPatch, "/asks/{id}"
		answer.Method, answer.Path = http.MethodPut, "/asks/{id}/state"
		answer.Refused[0].Code = "ASK_ANSWERED"
	}
	answer.Input = func(login string) map[string]any {
		input := map[string]any{"text": link(login), "expected_edited_at": nil}
		if version == "/api/v2" {
			input["state"] = "answered"
		}
		return input
	}
	routes := []apitest.NamedPersonRoute{
		handoff,
		{Name: "assign issue", Method: http.MethodPatch, Path: "/issues/{id}", Id: targets.Issue, Input: assignee,
			Ok: http.StatusOK, Refused: []apitest.NamedPersonRefusedTarget{closedIssue}},
		{Name: "ask on issue", Method: http.MethodPost, Path: "/issues/{id}/asks", Id: targets.Issue, Input: createAskedOf,
			Ok: http.StatusCreated, Refused: []apitest.NamedPersonRefusedTarget{closedIssue}},
		{Name: "ask on document", Method: http.MethodPost, Path: "/artifacts/{id}/asks", Id: targets.Document, Input: createAskedOf,
			Ok: http.StatusCreated, Refused: []apitest.NamedPersonRefusedTarget{linked}},
		{Name: "mention in issue ask", Method: http.MethodPost, Path: "/issues/{id}/asks", Id: targets.Issue, Input: mentionQuestion,
			Ok: http.StatusCreated, Refused: []apitest.NamedPersonRefusedTarget{closedIssueMention}, MentionEvent: "ask.opened"},
		{Name: "mention in document ask", Method: http.MethodPost, Path: "/artifacts/{id}/asks", Id: targets.Document, Input: mentionQuestion,
			Ok: http.StatusCreated, Refused: []apitest.NamedPersonRefusedTarget{linked}, MentionEvent: "ask.opened"},
		answer,
		{Name: "mention in issue comment", Method: http.MethodPost, Path: "/issues/{id}/comments", Id: targets.Issue, Input: mentionBody,
			Ok: http.StatusCreated, MentionEvent: "comment.created"},
		{Name: "explicit mention in issue comment", Method: http.MethodPost, Path: "/issues/{id}/comments", Id: targets.Issue, Input: mentionExplicit,
			Ok: http.StatusCreated, MentionEvent: "comment.created", ExplicitMention: true},
		{Name: "mention in document comment", Method: http.MethodPost, Path: "/artifacts/{id}/comments", Id: targets.Document, Input: mentionBody,
			Ok: http.StatusCreated, Refused: []apitest.NamedPersonRefusedTarget{linked}, MentionEvent: "comment.created"},
		{Name: "explicit mention in document comment", Method: http.MethodPost, Path: "/artifacts/{id}/comments", Id: targets.Document, Input: mentionExplicit,
			Ok: http.StatusCreated, Refused: []apitest.NamedPersonRefusedTarget{linked}, MentionEvent: "comment.created", ExplicitMention: true},
	}
	if version == "/api/v1" {
		routes = append(routes, apitest.NamedPersonRoute{Name: "mention in issue message", Method: http.MethodPost, Path: "/issues/{id}/messages", Id: targets.Issue, Input: mentionBody,
			Ok: http.StatusCreated, MentionEvent: "comment.created"})
	}
	return routes
}

func TestARestrictedMemberNamesOnlyPeopleItSeesOnV1(t *testing.T) {
	t.Parallel()
	checkNamedPersonRoutes(t, "/api/v1")
}

func TestARestrictedMemberNamesOnlyPeopleItSeesOnV2(t *testing.T) {
	t.Parallel()
	checkNamedPersonRoutes(t, "/api/v2")
}

func checkNamedPersonRoutes(t *testing.T, version string) {
	t.Helper()
	f := testserver.NewNamedPersonFixture(t)
	for _, route := range namedPersonRoutes(version, f.SeedTargets(t)) {
		t.Run(route.Name, func(t *testing.T) { f.CheckNamedPersonRoute(t, version, route) })
	}
}

func TestAMarkdownMentionHidesWhetherAPersonExistsOnV1(t *testing.T) {
	t.Parallel()
	compareMarkdownMentions(t, "/api/v1")
}

func TestAMarkdownMentionHidesWhetherAPersonExistsOnV2(t *testing.T) {
	t.Parallel()
	compareMarkdownMentions(t, "/api/v2")
}

func compareMarkdownMentions(t *testing.T, version string) {
	t.Helper()
	f := testserver.NewNamedPersonFixture(t)
	compared := 0
	for _, route := range namedPersonRoutes(version, apitest.NamedPersonTargets{}) {
		if !route.MarkdownMention() {
			continue
		}
		compared++
		t.Run(route.Name, func(t *testing.T) {
			unknown := f.MarkdownMentionResponse(t, version, route, apitest.NamedPersonUnknown)
			for _, named := range []string{apitest.NamedPersonUnlisted, apitest.NamedPersonInvited, apitest.NamedPersonSilent} {
				if known := f.MarkdownMentionResponse(t, version, route, named); known != unknown {
					t.Errorf("Markdown write naming %s changed the response relative to an unknown person:\ngot  %s\nwant %s", named, known, unknown)
				}
			}
		})
	}
	if compared == 0 {
		t.Fatal("no route takes a Markdown mention, so nothing was compared")
	}
}
