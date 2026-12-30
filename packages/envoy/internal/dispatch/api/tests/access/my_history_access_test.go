//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const historyOutsider = "outsider@example.com"

var hiddenIssueKey = regexp.MustCompile(`\b` + answersHiddenProject + `-\d+\b`)

func historyIssue(t *testing.T, handler http.Handler) func(project, parent string) model.Issue {
	return func(project, parent string) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": project + " work under its parent", "spec": "A spec", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return apitest.CreatedIssue(t, "file "+project+"'s issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"))
	}
}

func TestTheV2AnswersReadNamesNoHiddenAncestor(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, answersOpenProject, answersHiddenProject)
	issue := historyIssue(t, handler)
	hiddenRoot := issue(answersHiddenProject, "")
	openUnder := issue(answersOpenProject, hiddenRoot.Key)
	openLeaf := issue(answersOpenProject, openUnder.Key)
	openTop := issue(answersOpenProject, "")
	hiddenMiddle := issue(answersHiddenProject, openTop.Key)
	openBelow := issue(answersOpenProject, hiddenMiddle.Key)
	testserver.MakeProjectPrivate(t, database, deps, answersHiddenProject)
	testserver.SeedMember(t, database, deps, historyOutsider, "full", "")
	for _, issueKey := range []string{openLeaf.Key, openBelow.Key} {
		ask := testserver.OpenAskAs(t, handler, issueKey, answersAskingSession, "Which way under "+issueKey+"?")
		event := answerForAccess(t, handler, database, historyOutsider, ask)
		markAnswerForAccess(t, handler, historyOutsider, ask, event)
	}
	outsider := answersBrowser(handler, historyOutsider)
	items, total := answersAccessPage(t, outsider, answersAccessPath+"?limit=200")
	joined, _ := json.Marshal(items)
	if keys := hiddenIssueKey.FindAllString(string(joined), -1); len(keys) != 0 || len(items) != 2 || total != 2 {
		t.Errorf("the outsider reads %d items with total %d naming HUSH issues %v, want its 2 and none: %s",
			len(items), total, keys, joined)
	}
}

func TestTheHistoryReadsAreServedToNoRestrictedMember(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, answersOpenProject)
	const restricted = "restricted@example.com"
	testserver.SeedMember(t, database, deps, restricted, "restricted", answersOpenProject)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, answersAccessPath, nil, restricted)
	if response.Code != http.StatusForbidden || apitest.GateRefusalOf(response).Code != "RESTRICTED_MEMBER" {
		t.Errorf("GET %s as a restricted member answered %d %s, want 403 RESTRICTED_MEMBER",
			answersAccessPath, response.Code, response.Body.String())
	}
}
