//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func inboxSnoozes(t *testing.T, handler http.Handler, login string) map[string]*string {
	t.Helper()
	rows := inboxAsks[struct {
		ID           string  `json:"id"`
		SnoozedUntil *string `json:"snoozed_until"`
	}](t, handler, login)
	snoozes := map[string]*string{}
	for _, row := range rows {
		snoozes[row.ID] = row.SnoozedUntil
	}
	return snoozes
}

func TestAskSnoozeSurfacesOnTheSnoozersInboxOnly(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, issueResponse)
	issueAsk := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Issue question")
	artifact := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	documentAsk := apitest.CreateSnoozeAsk(t, handler, "/api/v2/artifacts/"+artifact.ID+"/asks", "Document question")

	before := inboxSnoozes(t, handler, "alice")
	if got, listed := before[issueAsk]; !listed || got != nil {
		t.Fatalf("issue ask before any snooze: listed=%t snoozed_until=%v, want listed and null", listed, got)
	}

	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	for _, askID := range []string{issueAsk, documentAsk} {
		saved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+askID, map[string]any{
			"snoozed_until": until.Format(time.RFC3339Nano),
		}, "alice")
		if saved.Code != http.StatusOK {
			t.Fatalf("snooze %s: status=%d body=%s", askID, saved.Code, saved.Body.String())
		}
		if got := apitest.DecodeBody[inbox.MarkV2ForTest](t, saved).SnoozedUntil; got == nil || !apitest.ParseTimestamp(t, *got).Equal(until) {
			t.Fatalf("snooze %s answered %s, want snoozed_until %s", askID, saved.Body.String(), until.Format(time.RFC3339Nano))
		}
	}

	snoozed := inboxSnoozes(t, handler, "alice")
	for _, askID := range []string{issueAsk, documentAsk} {
		got, listed := snoozed[askID]
		if !listed {
			t.Fatalf("snoozed ask %s left Alice's inbox; a snooze is surfaced, never filtered", askID)
		}
		if got == nil || !apitest.ParseTimestamp(t, *got).Equal(until) {
			t.Fatalf("inbox snoozed_until for %s = %v, want %s", askID, got, until.Format(time.RFC3339Nano))
		}
	}

	later := until.Add(24 * time.Hour)
	if moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+issueAsk, map[string]any{
		"snoozed_until": later.Format(time.RFC3339Nano),
	}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("re-snooze: status=%d body=%s", moved.Code, moved.Body.String())
	}
	moved := inboxSnoozes(t, handler, "alice")
	if len(moved) != 2 {
		t.Fatalf("Alice's inbox has %d rows after a re-snooze, want 2", len(moved))
	}
	if got := moved[issueAsk]; got == nil || !apitest.ParseTimestamp(t, *got).Equal(later) {
		t.Fatalf("inbox snoozed_until after a re-snooze = %v, want %s", got, later.Format(time.RFC3339Nano))
	}

	for id, got := range inboxSnoozes(t, handler, "bob") {
		if got != nil {
			t.Fatalf("Alice's snooze reached Bob's inbox on %s: %q", id, *got)
		}
	}

	cleared := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+issueAsk, map[string]any{"snoozed_until": nil}, "alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("un-snooze: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if got := inboxSnoozes(t, handler, "alice")[issueAsk]; got != nil {
		t.Fatalf("inbox snoozed_until after an un-snooze = %q, want null", *got)
	}
	if repeated := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+issueAsk, map[string]any{"snoozed_until": nil}, "alice"); repeated.Code != http.StatusOK {
		t.Fatalf("repeated un-snooze: status=%d body=%s", repeated.Code, repeated.Body.String())
	}
}

func TestAskSnoozeHoldsOnePersonUnderAnyCasing(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Casing", "spec")
	askID := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Which approach?")
	until := time.Now().UTC().Add(4 * time.Hour).Truncate(time.Millisecond)

	if saved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+askID, map[string]any{
		"snoozed_until": until.Format(time.RFC3339Nano),
	}, "Alice"); saved.Code != http.StatusOK {
		t.Fatalf("snooze as Alice: status=%d body=%s", saved.Code, saved.Body.String())
	}
	for _, login := range []string{"Alice", "alice"} {
		got, listed := inboxSnoozes(t, handler, login)[askID]
		if !listed {
			t.Fatalf("%s's inbox does not list the ask", login)
		}
		if got == nil || !apitest.ParseTimestamp(t, *got).Equal(until) {
			t.Fatalf("snoozed_until read back as %s = %v, want %s", login, got, until.Format(time.RFC3339Nano))
		}
	}

	if cleared := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+askID, map[string]any{"snoozed_until": nil}, "Alice"); cleared.Code != http.StatusOK {
		t.Fatalf("un-snooze as Alice: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if got := inboxSnoozes(t, handler, "alice")[askID]; got != nil {
		t.Fatalf("snoozed_until after an un-snooze under the mixed-case header = %q, want null", *got)
	}
}

func TestAskSnoozeAnnouncesItselfToItsWriterAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	issueAsk := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Issue question")
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Runbook", "# Runbook\n")
	documentAsk := apitest.CreateSnoozeAsk(t, handler, "/api/v2/artifacts/"+document.ID+"/asks", "Document question")
	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	snooze := func(askID, login string, at time.Time) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+askID, map[string]any{
			"snoozed_until": at.Format(time.RFC3339Nano),
		}, login); response.Code != http.StatusOK {
			t.Fatalf("%s snoozes %s: status=%d body=%s", login, askID, response.Code, response.Body.String())
		}
	}
	unsnooze := func(askID string) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+askID, map[string]any{"snoozed_until": nil}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("alice un-snoozes %s: status=%d body=%s", askID, response.Code, response.Body.String())
		}
	}
	snooze(issueAsk, "bob", until.Add(time.Hour))
	snooze(documentAsk, "bob", until.Add(time.Hour))
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/issue/"+issue.Key, map[string]any{"pinned": true}, "bob"); response.Code != http.StatusOK {
		t.Fatalf("bob pins the issue: status=%d body=%s", response.Code, response.Body.String())
	}

	requireAnnounced := func(write, askID string) {
		t.Helper()
		var project string
		var issueKey *string
		var payload []byte
		if err := database.Pool.QueryRow(context.Background(), `
			select project_key, issue_key, payload from events where type = 'user_state.updated' order by id desc limit 1
		`).Scan(&project, &issueKey, &payload); err != nil {
			t.Fatalf("read the %s event: %v", write, err)
		}
		var event map[string]any
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatalf("decode the %s event %s: %v", write, payload, err)
		}
		changed, _ := event["changed"].([]any)
		if len(event) != 2 || event["login"] != "alice" || len(changed) != 1 || changed[0] != "snoozed" {
			t.Fatalf("%s of %s announced %s, want exactly alice's login and changed [snoozed]", write, askID, payload)
		}
		payloadcases.Require(t, apitest.RecordedPayloads+"user_state.updated-writer-snooze.json", payload, map[string]any{"login": "alice"})
		if strings.Contains(string(payload), askID) {
			t.Fatalf("%s of %s names the ask: %s", write, askID, payload)
		}
		if project != "CORE" || issueKey != nil {
			t.Fatalf("%s of %s is owned by project %q issue %v, want project CORE as every user_state.updated", write, askID, project, issueKey)
		}
		if strings.Contains(string(payload), "bob") {
			t.Fatalf("%s of %s names another person: %s", write, askID, payload)
		}
	}
	for _, askID := range []string{issueAsk, documentAsk} {
		before := apitest.CountEvents(t, database, "user_state.updated")
		snooze(askID, "alice", until)
		requireAnnounced("a snooze", askID)
		snooze(askID, "alice", until)
		if got := apitest.CountEvents(t, database, "user_state.updated"); got != before+1 {
			t.Fatalf("a snooze to the moment %s already holds appended an event: %d events, want %d", askID, got, before+1)
		}
		unsnooze(askID)
		requireAnnounced("an un-snooze", askID)
		unsnooze(askID)
		if got := apitest.CountEvents(t, database, "user_state.updated"); got != before+2 {
			t.Fatalf("an un-snooze of %s nobody holds appended an event: %d events, want %d", askID, got, before+2)
		}
	}
}

func TestAgentReplyLeavesASnoozeIntact(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Snoozed", "spec")
	askID := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Which approach?")
	if noted := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Working on it.", "ask_id": askID, "turn": "agent", "actor": apitest.SessionActor(),
	}); noted.Code != http.StatusCreated {
		t.Fatalf("progress note: status=%d body=%s", noted.Code, noted.Body.String())
	}
	until := time.Now().UTC().Add(6 * time.Hour).Truncate(time.Millisecond)
	if saved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+askID, map[string]any{
		"snoozed_until": until.Format(time.RFC3339Nano),
	}, "alice"); saved.Code != http.StatusOK {
		t.Fatalf("snooze: status=%d body=%s", saved.Code, saved.Body.String())
	}

	if reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Here is what I found.", "ask_id": askID, "actor": apitest.SessionActor(),
	}); reply.Code != http.StatusCreated {
		t.Fatalf("agent reply: status=%d body=%s", reply.Code, reply.Body.String())
	}

	rows := inboxAsks[struct {
		ID           string  `json:"id"`
		WaitingOn    string  `json:"waiting_on"`
		SnoozedUntil *string `json:"snoozed_until"`
	}](t, handler, "alice")
	if len(rows) != 1 || rows[0].ID != askID {
		t.Fatalf("inbox rows = %#v, want the one snoozed ask", rows)
	}
	if rows[0].WaitingOn != "human" {
		t.Fatalf("waiting_on after the agent's reply = %q, want human", rows[0].WaitingOn)
	}
	if rows[0].SnoozedUntil == nil || !apitest.ParseTimestamp(t, *rows[0].SnoozedUntil).Equal(until) {
		t.Fatalf("snoozed_until after the agent's reply = %v, want the unchanged %s",
			rows[0].SnoozedUntil, until.Format(time.RFC3339Nano))
	}
}

func TestInboxSurfacesASnoozeWhoseMomentHasPassed(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, issueResponse)
	askID := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Issue question")

	lapsed := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	storetest.PutAside(t, database.Pool, "alice", askID, lapsed)

	got, listed := inboxSnoozes(t, handler, "alice")[askID]
	if !listed {
		t.Fatal("a row whose snooze has passed left the inbox; the server never filters on the snooze")
	}
	if got == nil || !apitest.ParseTimestamp(t, *got).Equal(lapsed) {
		t.Fatalf("inbox snoozed_until for a lapsed snooze = %v, want %s", got, lapsed.Format(time.RFC3339Nano))
	}
}

func TestAskSnoozeRefusesBadInputAndACredentialWithoutThePersonScope(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, issueResponse)
	askID := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Issue question")
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)

	for _, probe := range []struct {
		name   string
		askID  string
		body   any
		status int
		code   string
	}{
		{"a non-uuid ask id", "CORE-1", map[string]any{"snoozed_until": future}, http.StatusNotFound, "ASK_NOT_FOUND"},
		{"an ask that does not exist", "00000000-0000-4000-8000-000000000000", map[string]any{"snoozed_until": future}, http.StatusNotFound, "ASK_NOT_FOUND"},
		{"null on a non-uuid ask id", "CORE-1", map[string]any{"snoozed_until": nil}, http.StatusNotFound, "ASK_NOT_FOUND"},
		{"no snoozed_until", askID, map[string]any{}, http.StatusBadRequest, "SNOOZE_INPUT"},
		{"a blank snoozed_until", askID, map[string]any{"snoozed_until": ""}, http.StatusBadRequest, "SNOOZE_INPUT"},
		{"a malformed snoozed_until", askID, map[string]any{"snoozed_until": "tomorrow"}, http.StatusBadRequest, "SNOOZE_INPUT"},
		{"a snoozed_until in the past", askID, map[string]any{
			"snoozed_until": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
		}, http.StatusBadRequest, "SNOOZE_INPUT"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+probe.askID, probe.body, "alice")
		if response.Code != probe.status {
			t.Fatalf("snooze with %s: status=%d body=%s, want %d", probe.name, response.Code, response.Body.String(), probe.status)
		}
		if got := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, response); got.Code != probe.code {
			t.Fatalf("snooze with %s: code=%q, want %q", probe.name, got.Code, probe.code)
		}
	}

	for _, until := range []any{future, nil} {
		response := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+askID, map[string]any{
			"snoozed_until": until,
		})
		if response.Code != http.StatusForbidden {
			t.Fatalf("a session's snoozed_until of %v: status=%d body=%s, want 403", until, response.Code, response.Body.String())
		}
	}
}

func myMark(t *testing.T, handler http.Handler, login, kind, id string) inbox.MarkV2ForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/"+kind+"/"+id, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's %s mark of %s: status=%d body=%s", login, kind, id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[inbox.MarkV2ForTest](t, response)
}

func markAsk(t *testing.T, handler http.Handler, login, id string, until *time.Time) {
	t.Helper()
	body := map[string]any{"snoozed_until": nil}
	if until != nil {
		body["snoozed_until"] = until.Format(time.RFC3339Nano)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+id, body, login); response.Code != http.StatusOK {
		t.Fatalf("%s sets the snooze of %s to %v: status=%d body=%s", login, id, until, response.Code, response.Body.String())
	}
}

func commentOnAsk(t *testing.T, handler http.Handler, login, issue, ask, body string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body, "ask_id": ask}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s writes on %s: status=%d body=%s", login, ask, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Comment](t, response).ID
}

func TestAMentionInASnoozedQuestionIsUnreadAndKeepsTheSnooze(t *testing.T) {
	t.Parallel()
	const carol = "carol@example.com"
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mentioned", "spec")
	ask := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Which approach?")
	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	markAsk(t, handler, carol, ask, &until)
	if unread := apitest.UnreadThreads(t, handler, carol); len(unread) != 0 {
		t.Fatalf("carol's unread threads before the mention are %v, want none", unread)
	}

	commentOnAsk(t, handler, "bob", issue.Key, ask, "[@Carol](dispatch://person/"+carol+") what do you say?")

	if unread := apitest.UnreadThreads(t, handler, carol); !slices.Equal(unread, []string{ask}) {
		t.Errorf("carol's unread threads after the mention are %v, want the question %s", unread, ask)
	}
	if got := myMark(t, handler, carol, "ask", ask).SnoozedUntil; got == nil || !apitest.ParseTimestamp(t, *got).Equal(until) {
		t.Errorf("carol's snooze after the mention is %v, want %s", got, until.Format(time.RFC3339Nano))
	}
}

func TestASecondMentionKeepsHowFarThePersonRead(t *testing.T) {
	t.Parallel()
	const carol = "carol@example.com"
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mentioned twice", "spec")
	ask := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Which approach?")
	if unread := apitest.UnreadThreads(t, handler, carol); len(unread) != 0 {
		t.Fatalf("carol's unread threads before the mention are %v, want none", unread)
	}
	commentOnAsk(t, handler, "bob", issue.Key, ask, "[@Carol](dispatch://person/"+carol+") what do you say?")
	first := myMark(t, handler, carol, "thread", ask).ReadThrough
	if first == nil {
		t.Fatal("the first mention gave carol no part in the thread")
	}

	commentOnAsk(t, handler, "bob", issue.Key, ask, "[@Carol](dispatch://person/"+carol+") and by when?")

	if second := myMark(t, handler, carol, "thread", ask).ReadThrough; second == nil {
		t.Error("the second mention ended carol's part in the thread")
	} else if *second != *first {
		t.Errorf("after the second mention carol has read up to %s, want %s as before it, since the first one is unread", *second, *first)
	}
	if unread := apitest.UnreadThreads(t, handler, carol); !slices.Equal(unread, []string{ask}) {
		t.Errorf("carol's unread threads after the second mention are %v, want the question %s", unread, ask)
	}
}

func TestTheEndOfASnoozeLeavesTheThreadAsItWas(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ended", "spec")
	ask := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Which approach?")
	commentOnAsk(t, handler, "carol", issue.Key, ask, "The first.")
	commentOnAsk(t, handler, "bob", issue.Key, ask, "The second.")
	before := myMark(t, handler, "carol", "thread", ask)
	if before.Version == nil || before.ReadThrough == nil {
		t.Fatalf("carol's thread mark before the snooze is %+v, want her part in the thread", before)
	}

	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	markAsk(t, handler, "carol", ask, &until)
	markAsk(t, handler, "carol", ask, nil)

	if after := myMark(t, handler, "carol", "thread", ask); !reflect.DeepEqual(after, before) {
		t.Errorf("carol's thread mark after the snooze is %+v, want it as it was, %+v", after, before)
	}
	dismissed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/thread/"+ask, map[string]any{
		"dismissed": true, "version": *before.Version,
	}, "carol")
	if dismissed.Code != http.StatusOK {
		t.Fatalf("carol dismisses the thread at the version from before the snooze: status=%d body=%s", dismissed.Code, dismissed.Body.String())
	}
	if got := myMark(t, handler, "carol", "thread", ask).Dismissed; got == nil || !*got {
		t.Error("the dismissal with the version from before the snooze left the thread in carol's Inbox")
	}
}

func TestASnoozeAloneGivesNoPart(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Alone", "spec")
	ask := apitest.CreateSnoozeAsk(t, handler, "/api/v2/issues/"+issue.Key+"/asks", "Which approach?")
	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	markAsk(t, handler, "carol", ask, &until)

	for kind, want := range map[string][]string{"ask": {ask}, "thread": nil} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?kind="+kind, nil, "carol")
		if response.Code != http.StatusOK {
			t.Fatalf("list carol's %s marks: status=%d body=%s", kind, response.Code, response.Body.String())
		}
		var listed []string
		for _, mark := range apitest.DecodeBody[core.PageForTest[inbox.MarkV2ForTest]](t, response).Items {
			listed = append(listed, mark.ID)
		}
		if !slices.Equal(listed, want) {
			t.Errorf("carol's %s marks list %v, want %v", kind, listed, want)
		}
	}

	comment := commentOnAsk(t, handler, "bob", issue.Key, ask, "No name in here.")
	if logins, _ := apitest.ThreadLoginsOf(t, database, "comment.created", comment); slices.Contains(logins, "carol") {
		t.Errorf("the event of bob's comment names %v, and carol has no part in the thread", logins)
	}
}
