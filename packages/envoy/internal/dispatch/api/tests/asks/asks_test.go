//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAskCreationWordingLimit(t *testing.T) {
	t.Parallel()
	atLimit := strings.Repeat("x", 998) + "😀"
	for _, version := range []string{"v1", "v2"} {
		for _, route := range []struct {
			scope string
			field string
		}{
			{"issues", "question"},
			{"artifacts", "question"},
			{"artifacts", "summary"},
		} {
			t.Run(version+"/"+route.scope+"/"+route.field, func(t *testing.T) {
				for _, test := range []struct {
					name    string
					wording string
					status  int
				}{
					{"at_limit", atLimit, http.StatusCreated},
					{"over_limit", atLimit + "x", http.StatusBadRequest},
				} {
					t.Run(test.name, func(t *testing.T) {
						handler := testserver.NewTestHandler(t)
						var id string
						action := "asks"
						switch {
						case route.field == "summary":
							id = apitest.CreateInteractionIssue(t, handler, "TEST", t.Name(), "A spec").PrimaryArtifactID
							action = "approval-requests"
						case route.scope == "artifacts":
							project := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
								map[string]string{"key": "TEST", "name": "Test"}, "alice")
							if project.Code != http.StatusCreated {
								t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
							}
							id = testserver.CreateProjectDocument(t, handler, "TEST", "Notes", "Notes").ID
						default:
							id = apitest.CreateInteractionIssue(t, handler, "TEST", t.Name(), "A spec").Key
						}
						path := "/api/" + version + "/" + route.scope + "/" + id + "/" + action
						response := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{
							route.field: test.wording,
							"actor":     apitest.SessionActor(),
						})
						if response.Code != test.status {
							t.Fatalf("%s: status=%d, want %d; body %.200s", path, response.Code, test.status, response.Body.String())
						}
						if test.status == http.StatusBadRequest {
							body := response.Body.String()
							if !strings.Contains(body, `"code":"CAP_EXCEEDED"`) {
								t.Fatalf("missing CAP_EXCEEDED in refusal: %s", body)
							}
							if !strings.Contains(body, "Shorten the "+route.field+" to 1,000 characters or fewer") ||
								!strings.Contains(body, "Put supporting facts in the issue or in a document it links to.") {
								t.Fatalf("missing instructions in refusal: %s", body)
							}
						}
					})
				}
			})
		}
	}
}

// A to-do handed to a human is an ordinary question whose asker chose Done / Can't; no option
// label carries a server rule of its own.
func TestDoneCantQuestionAnswersLikeAnyQuestion(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Human to-do", "A spec")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Confirm the release is deployed.",
		"options":  []map[string]string{{"label": "Done"}, {"label": "Can't"}},
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create Done / Can't question: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)
	if ask.Kind != "question" {
		t.Fatalf("ask kind = %q, want question", ask.Kind)
	}

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"options": []map[string]string{{"label": "Done"}, {"label": "Can't"}, {"label": "Later"}},
		"actor":   apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"label":"Later"`) {
		t.Fatalf("edit Done / Can't options: status=%d body=%s", edited.Code, edited.Body.String())
	}
	current := apitest.DecodeBody[struct {
		EditedAt *string `json:"edited_at"`
	}](t, edited)

	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state":              "answered",
		"selected":           []string{"Can't"},
		"expected_edited_at": current.EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer Can't without text: status=%d body=%s", answered.Code, answered.Body.String())
	}
	result := apitest.DecodeBody[model.Ask](t, answered)
	if result.State != "answered" || result.Answer == nil || len(result.Answer.Selected) != 1 || result.Answer.Selected[0] != "Can't" || result.Answer.Text != nil {
		t.Fatalf("answered Done / Can't question = %#v", result)
	}
}

func TestSingleSelectAnswerKeepsOptionalText(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Annotated answer", "A spec")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"actor":    apitest.SessionActor(),
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		"question": "Should we ship?",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create single-select ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)

	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil,
		"selected": []string{"Ship"},
		"text":     "After the release note is published.",
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer single-select ask with note: status=%d body=%s", answered.Code, answered.Body.String())
	}
	result := apitest.DecodeBody[model.Ask](t, answered)
	if result.Answer == nil || len(result.Answer.Selected) != 1 || result.Answer.Selected[0] != "Ship" || result.Answer.Text == nil || *result.Answer.Text != "After the release note is published." {
		t.Fatalf("single-select answer = %#v", result)
	}
}

func TestCreateAskRefusesUnsupportedKinds(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask kinds", "A spec")
	path := "/api/v2/issues/" + issue.Key + "/asks"
	post := func(kind string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"question": "Which option?",
			"kind":     kind,
			"options":  []map[string]string{{"label": "A"}, {"label": "B"}},
			"actor":    apitest.SessionActor(),
		})
	}

	for _, kind := range []string{"unknown-kind", "approval", "action"} {
		t.Run(kind, func(t *testing.T) {
			apitest.ExpectRefusal(t, kind, post(kind), http.StatusBadRequest, "ASK_KIND_INPUT")
			if rows := listIssueAskRows(t, handler, issue.Key, ""); len(rows) != 0 {
				t.Fatalf("refused kind left %d asks, want none", len(rows))
			}
		})
	}
	response := post("question")
	if response.Code != http.StatusCreated {
		t.Fatalf("create question: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[model.Ask](t, response)
	if rows := listIssueAskRows(t, handler, issue.Key, ""); len(rows) != 1 || created.ID == "" || rows[0].ID != created.ID {
		t.Fatalf("admitted kind left %+v, want the created question %q", rows, created.ID)
	}
}

type issueAskListThread struct {
	Replies     []model.Comment     `json:"replies"`
	Edits       []model.AskEdit     `json:"edits"`
	Answers     []model.AskAnswer   `json:"answers"`
	Followers   []model.AskFollower `json:"followers"`
	Claimant    *string             `json:"claimant"`
	Route       *string             `json:"route"`
	RouteStatus *string             `json:"route_status"`
	RouteHolder *string             `json:"route_holder"`
}

type issueAskListRow struct {
	ID            string              `json:"id"`
	State         string              `json:"state"`
	Question      string              `json:"question"`
	OpenedEventID *int64              `json:"opened_event_id"`
	LastReply     *model.AskLastReply `json:"last_reply"`
	Thread        *issueAskListThread `json:"thread"`
}

func listIssueAskRows(t *testing.T, handler http.Handler, issueKey, query string) []issueAskListRow {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"/asks"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list issue asks %q: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.PageForTest[issueAskListRow]](t, response).Items
}

func inboxAsks[T any](t *testing.T, handler http.Handler, login string) []T {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's Inbox: status=%d body=%s", login, response.Code, response.Body.String())
	}
	var asks []T
	for _, item := range apitest.DecodeBody[struct {
		Items []struct {
			Ask *T `json:"ask"`
		} `json:"items"`
	}](t, response).Items {
		if item.Ask != nil {
			asks = append(asks, *item.Ask)
		}
	}
	return asks
}

// An issue's ask list always carries the newest reply a client orders by; `?include=thread` adds what
// a client would otherwise fetch once per ask, the thread to render. Every state is listed,
// each row is still the ask it was before, and each thread - its answers among them - is the
// one the single-ask read hands back.
func TestIssueAskListCarriesLastReplyAndThreadOnRequest(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Issue ask rows", "A spec")

	open := apitest.CreateEditableAsk(t, handler, issue.Key)
	apitest.ReplyToAskAs(t, handler, issue.Key, open.ID, "session-open-replier", "Still deciding.")
	if edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+open.ID, map[string]any{
		"question": "Which transport should we implement?",
		"actor":    apitest.SessionActor(),
	}); edited.Code != http.StatusOK {
		t.Fatalf("reword the open ask: status=%d body=%s", edited.Code, edited.Body.String())
	}

	answeredID := testserver.OpenAskAs(t, handler, issue.Key, "session-answered", "Ship it?")
	apitest.ReplyToAskAs(t, handler, issue.Key, answeredID, "session-answer-replier", "The release note is ready.")
	if answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+answeredID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Yes"},
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	retractedID := testserver.OpenAskAs(t, handler, issue.Key, "session-retracted", "Rename the component?")
	if retracted := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+retractedID+"/state", map[string]any{
		"state": "retracted", "reason": "No longer needed",
		"actor": map[string]any{"kind": "session", "id": "session-retracted"},
	}); retracted.Code != http.StatusOK {
		t.Fatalf("retract ask: status=%d body=%s", retracted.Code, retracted.Body.String())
	}

	rowsByID := func(query string) map[string]issueAskListRow {
		rows := listIssueAskRows(t, handler, issue.Key, query)
		byID := make(map[string]issueAskListRow, len(rows))
		for _, row := range rows {
			byID[row.ID] = row
		}
		if len(rows) != 3 || len(byID) != 3 {
			t.Fatalf("issue ask list %q = %#v, want the open, answered and retracted asks", query, rows)
		}
		return byID
	}

	byID := rowsByID("")
	openRow, answeredRow, retractedRow := byID[open.ID], byID[answeredID], byID[retractedID]
	if openRow.State != "open" || openRow.Question != "Which transport should we implement?" || openRow.OpenedEventID == nil {
		t.Fatalf("open ask row = %#v, want the ask's own fields at the row's top level", openRow)
	}
	if answeredRow.State != "answered" || retractedRow.State != "resolved" {
		t.Fatalf("listed states = %q and %q, want answered and resolved", answeredRow.State, retractedRow.State)
	}

	if openRow.LastReply == nil || openRow.LastReply.Author.ID != "session-open-replier" || openRow.LastReply.CreatedAt == "" {
		t.Fatalf("open ask last_reply = %#v, want the replying session's reply", openRow.LastReply)
	}
	if answeredRow.LastReply == nil || answeredRow.LastReply.Author.ID != "session-answer-replier" {
		t.Fatalf("answered ask last_reply = %#v, want the replying session's reply", answeredRow.LastReply)
	}
	if retractedRow.LastReply != nil {
		t.Fatalf("retracted ask last_reply = %#v, want null on an ask nobody replied to", retractedRow.LastReply)
	}

	for _, row := range []issueAskListRow{openRow, answeredRow, retractedRow} {
		if row.Thread != nil {
			t.Fatalf("thread on %q without ?include= = %#v, want no thread key at all", row.ID, row.Thread)
		}
	}

	threaded := rowsByID("?include=thread")
	openThread, answeredThread := threaded[open.ID].Thread, threaded[answeredID].Thread
	retractedThread := threaded[retractedID].Thread
	if openThread == nil || answeredThread == nil || retractedThread == nil {
		t.Fatalf("?include=thread threads = %#v, want every row to carry one", threaded)
	}
	if len(openThread.Replies) != 1 || openThread.Replies[0].Body != "Still deciding." {
		t.Fatalf("open ask replies = %#v, want the one reply", openThread.Replies)
	}
	if len(openThread.Edits) != 1 || openThread.Edits[0].Previous.Question != "Which implementation?" {
		t.Fatalf("open ask edits = %#v, want the rewording it went through", openThread.Edits)
	}
	if got := apitest.FollowerSessions(openThread.Followers); !strings.Contains(strings.Join(got, ","), "session-open-replier") {
		t.Fatalf("open ask followers = %v, want the replying session among them", got)
	}
	if len(answeredThread.Answers) != 1 || answeredThread.Answers[0].User != "alice" ||
		len(answeredThread.Answers[0].Selected) != 1 || answeredThread.Answers[0].Selected[0] != "Yes" {
		t.Fatalf("answered ask answers = %#v, want Alice's one answer", answeredThread.Answers)
	}
	if openThread.Answers == nil || retractedThread.Replies == nil ||
		retractedThread.Edits == nil || retractedThread.Answers == nil || retractedThread.Followers == nil {
		t.Fatalf("empty thread parts = %#v and %#v, want arrays rather than null", openThread, retractedThread)
	}

	for _, askID := range []string{open.ID, answeredID, retractedID} {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read ask %q: status=%d body=%s", askID, read.Code, read.Body.String())
		}
		if expected := *apitest.DecodeBody[issueAskListRow](t, read).Thread; !reflect.DeepEqual(*threaded[askID].Thread, expected) {
			t.Fatalf("listed thread for %q = %#v, want the ask read's %#v", askID, *threaded[askID].Thread, expected)
		}
	}

	if filtered := listIssueAskRows(t, handler, issue.Key, "?state=open"); len(filtered) != 1 || filtered[0].ID != open.ID {
		t.Fatalf("?state=open = %#v, want the open ask alone", filtered)
	}
	if filtered := listIssueAskRows(t, handler, issue.Key, "?state=answered"); len(filtered) != 1 || filtered[0].ID != answeredID {
		t.Fatalf("?state=answered = %#v, want the answered ask alone", filtered)
	}

	invalid := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks?include=yes", nil, "alice")
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"INVALID_QUERY"`) {
		t.Fatalf("list asks with invalid include: status=%d body=%s", invalid.Code, invalid.Body.String())
	}
}

func TestIssueAskListWithoutAsksIsAnEmptyArray(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "No asks", "A spec")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks", nil, "alice")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"items":[]`) || !strings.Contains(response.Body.String(), `"total":0`) {
		t.Fatalf("list an issue with no asks: status=%d body=%s, want no items of a total of 0", response.Code, response.Body.String())
	}
}
