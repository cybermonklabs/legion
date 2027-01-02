//go:build testhooks

package asks_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestThePatchOfAnAskClosesItAsItsStateDoes sends each close to two asks alike, to one at PUT
// /asks/{id}/state and to the other at PATCH /asks/{id}. Both answer the same and leave the same ask.
func TestThePatchOfAnAskClosesItAsItsStateDoes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CLOSE", "Two addresses that close an ask", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, []string{model.ScopePerson}).Token
	bySession := func(t *testing.T, method, target string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, method, target, body)
	}
	byPerson := func(t *testing.T, method, target string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, method, target, body, "alice")
	}
	byToken := func(t *testing.T, method, target string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, handler, method, target, body, token)
	}
	question := func(t *testing.T) string {
		return testserver.OpenAskAs(t, handler, issue.Key, closeAuthorityAsker, "Which transport?")
	}
	documents := 0
	approval := func(t *testing.T) string {
		documents++
		document := testserver.CreateIssueDocument(t, handler, issue.Key, fmt.Sprintf("request-%d.md", documents), "# Request\n\nA passage the person approves.\n")
		return apitest.RequestApproval(t, handler, document.ID).ID
	}
	answered := func(t *testing.T) string {
		id := question(t)
		apitest.RequireTaken(t, "alice's answer", byPerson(t, http.MethodPut, "/api/v2/asks/"+id+"/state",
			map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}), http.StatusOK)
		return id
	}
	asker, other := apitest.SessionActor(), map[string]any{"kind": "session", "id": closeAuthorityOther}
	because := func(reason string) map[string]any {
		return map[string]any{"state": "resolved", "reason": reason, "actor": asker}
	}

	for _, row := range []struct {
		name   string
		open   func(t *testing.T) string
		send   func(t *testing.T, method, target string, body map[string]any) *httptest.ResponseRecorder
		closes []map[string]any
		status int
	}{
		{"its asker retracts a question", question, bySession, []map[string]any{closeOnV2("retracted", asker)}, http.StatusOK},
		{"another session resolves a question", question, bySession, []map[string]any{closeOnV2("resolved", other)}, http.StatusOK},
		{"a person's token that names a session resolves a question", question, byToken, []map[string]any{closeOnV2("resolved", other)}, http.StatusOK},
		{"its asker retracts an approval request", approval, bySession, []map[string]any{closeOnV2("retracted", asker)}, http.StatusOK},
		{"another session resolves an approval request", approval, bySession, []map[string]any{closeOnV2("resolved", other)}, http.StatusForbidden},
		{"a person resolves an approval request", approval, byPerson, []map[string]any{closeOnV2("resolved", nil)}, http.StatusOK},
		{"the same close again", question, bySession, []map[string]any{closeOnV2("resolved", asker), closeOnV2("resolved", asker)}, http.StatusOK},
		{"the same close by another session", question, bySession, []map[string]any{closeOnV2("resolved", asker), closeOnV2("resolved", other)}, http.StatusConflict},
		{"a close of an answered question", answered, bySession, []map[string]any{closeOnV2("resolved", asker)}, http.StatusConflict},
		{"a blank reason", question, bySession, []map[string]any{because(" \n")}, http.StatusBadRequest},
		{"a reason past its bound", question, bySession, []map[string]any{because(strings.Repeat("x", contracts.DispatchEventBodyMax+1))}, http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			type left struct {
				status      int
				code, error string
				state       string
				resolution  *model.AskResolution
				events      map[string]int
			}
			closed := func(method, address string) left {
				id := row.open(t)
				var last *httptest.ResponseRecorder
				for _, body := range row.closes {
					last = row.send(t, method, "/api/v2/asks/"+id+address, body)
				}
				ask := testserver.ReadBlockAsk(t, handler, id)
				found := left{status: last.Code, state: ask.State, events: apitest.AskEventCounts(t, handler, issue.Key, id)}
				if ask.Resolution != nil {
					stored := apitest.StoredAskResolution(t, database, id)
					stored.At = time.Time{}
					found.resolution = &stored
				}
				if last.Code != http.StatusOK {
					refused := apitest.DecodeBody[struct{ Code, Error string }](t, last)
					found.code, found.error = refused.Code, strings.ReplaceAll(refused.Error, id, "{id}")
					return found
				}
				if answer := apitest.DecodeBody[struct{ ID, State string }](t, last); answer.ID != id || answer.State != ask.State {
					t.Errorf("%s answers the ask %s in state %q, want %s in state %q", method, answer.ID, answer.State, id, ask.State)
				}
				return found
			}
			put, patch := closed(http.MethodPut, "/state"), closed(http.MethodPatch, "")
			if put.status != row.status {
				t.Fatalf("the close at PUT answers %d %s %s, want %d", put.status, put.code, put.error, row.status)
			}
			if !maps.Equal(put.events, patch.events) {
				t.Errorf("the events of the ask are %v by PUT and %v by PATCH, want the same", put.events, patch.events)
			}
			put.events, patch.events = nil, nil
			if !reflect.DeepEqual(put, patch) {
				t.Errorf("the close leaves %+v by PUT and %+v by PATCH, want the same", put, patch)
			}
		})
	}
}

// TestAPatchOfAnAskClosesItOrEditsIt refuses a body that closes an ask beside an edit of it, and one
// that says only half of a close.
func TestAPatchOfAnAskClosesItOrEditsIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CLOSE", "One act at a time", "A spec")
	ask := testserver.OpenAskAs(t, handler, issue.Key, closeAuthorityAsker, "Which transport?")
	for _, row := range []struct {
		name string
		with map[string]any
		code apicode.Code
	}{
		{"a close and a reword", map[string]any{"question": "Which one?"}, apicode.InvalidAsk},
		{"a close and a hand-on", map[string]any{"asked_of": "alice"}, apicode.InvalidAsk},
		{"a close over a revision of the words", map[string]any{"words_revision": "1"}, apicode.InvalidAsk},
		{"a close over a count of deletes", map[string]any{"delete_count": 0}, apicode.InvalidAsk},
		{"a reason without a state", map[string]any{"state": nil}, apicode.InvalidAsk},
		{"a state without a reason", map[string]any{"reason": nil}, apicode.InvalidResolution},
		{"a blank reason", map[string]any{"reason": " \n"}, apicode.InvalidResolution},
		{"an answer", map[string]any{"state": "answered"}, apicode.InvalidResolution},
		{"a decline", map[string]any{"state": "declined"}, apicode.InvalidResolution},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := closeOnV2("resolved", nil)
			maps.Copy(body, row.with)
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask, body, "alice"), http.StatusBadRequest, row.code.Name())
			apitest.RequireAskState(t, database, "the ask after the refused "+row.name, ask, "open")
		})
	}
}

// TestACloseByPatchAnswersItsKeptAnswerAgain sends one close twice under one Idempotency-Key.
func TestACloseByPatchAnswersItsKeptAnswerAgain(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CLOSE", "A close that is sent twice", "A spec")
	ask := testserver.OpenAskAs(t, handler, issue.Key, closeAuthorityAsker, "Which transport?")
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask, closeOnV2("resolved", nil), "alice", "one-close")
	}
	first := send()
	apitest.RequireTaken(t, "the close", first, http.StatusOK)
	apitest.RequireAnswerAgain(t, "the close sent again", first, send())
	if resolved := apitest.AskEventCounts(t, handler, issue.Key, ask)["ask.resolved"]; resolved != 1 {
		t.Errorf("the ask has %d ask.resolved events after the close was sent twice, want 1", resolved)
	}
}

// TestAnApproveOnlyTokenChangesNoAsk sends each change of an ask with a token that may only approve, each
// under a key of its own.
func TestAnApproveOnlyTokenChangesNoAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	target := "/api/v2/asks/" + testserver.OpenApproveOnlyAsks(t, rig, testserver.ApproveV2).Question
	read := func() string {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
		apitest.RequireTaken(t, "the read of the ask", answer, http.StatusOK)
		return answer.Body.String()
	}
	before, keys := read(), apitest.CountRequestKeys(t, rig.Database)
	closing := map[string]any{"state": "resolved", "reason": "Settled elsewhere."}
	for name, body := range map[string]map[string]any{
		"reword":  {"question": "Another question for the person?"},
		"hand-on": {"asked_of": "alice"},
		"close":   closing,
	} {
		request := rig.Caller.Presenting(t, http.MethodPatch, target, rig.ApproveOnly, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, "one-"+name)
		apitest.RequireRefused(t, rig.Serve(request), http.StatusForbidden, "APPROVE_ONLY_TOKEN")
	}
	if after := read(); after != before {
		t.Errorf("after the refused changes the ask reads %s, want it as before: %s", after, before)
	}
	if now := apitest.CountRequestKeys(t, rig.Database); now != keys {
		t.Errorf("the refused changes left %d request keys, want the %d from before", now, keys)
	}
	apitest.RequireTaken(t, "alice's close", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, target, closing, "alice"), http.StatusOK)
}
