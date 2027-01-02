//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachOperationOnTheAsksIsCalledWithItsOwnTypes calls the change, the read and the list of asks on a
// composed server, each with the input and the output that its operation declares.
func TestEachOperationOnTheAsksIsCalledWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	handler := apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux
	issue := apitest.CreateInteractionIssue(t, handler, "ACME", "A plan", "The plan.")
	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": "Ship it?"}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("opening an ask answered %d %s, want 201", opened.Code, opened.Body)
	}
	id := apitest.DecodeBody[apitest.EditableAsk](t, opened).ID
	client, address := calledAs(t, "alice", handler)
	refusedWith := func(err error) string {
		if problem := (*routing.Problem)(nil); errors.As(err, &problem) {
			return problem.Code()
		}
		return ""
	}

	question, login := "Ship it now?", "alice"
	changed, err := apptest.Call(t.Context(), asks.Change, client, address, asks.ChangeInput{ID: id, Body: asks.EditAskV2Input{Question: &question}})
	if err != nil || changed.Status != http.StatusOK || changed.Output.Body.Question != question || changed.Output.Body.WordsRevision == "" {
		t.Fatalf("the change answered %d %+v, %v, want 200, the new words and their revision", changed.Status, changed.Output, err)
	}
	both := asks.ChangeInput{ID: id, Body: asks.EditAskV2Input{Question: &question, AskedOf: &login}}
	if _, err := apptest.Call(t.Context(), asks.Change, client, address, both); refusedWith(err) != "INVALID_ASK" {
		t.Errorf("a change of the words and of the person at once answered %v, want INVALID_ASK", err)
	}

	read, err := apptest.Call(t.Context(), asks.Read, client, address, asks.ReadInput{ID: id[:8], Include: []string{"thread", "mark"}})
	if err != nil || read.Output.Body.ID != id || read.Output.Body.Question != question || read.Output.Body.Thread == nil || read.Output.Body.Mark == nil {
		t.Errorf("the read answered %d %+v, %v, want the ask with its thread and the caller's mark", read.Status, read.Output, err)
	}
	if _, err := apptest.Call(t.Context(), asks.Read, client, address, asks.ReadInput{ID: issue.PrimaryArtifactID}); refusedWith(err) != "ASK_NOT_FOUND" {
		t.Errorf("the read of an id that no ask has answered %v, want ASK_NOT_FOUND", err)
	}

	listed, err := apptest.Call(t.Context(), asks.List, client, address, asks.ListInput{Project: []string{"ACME"}, Sort: "-created_at"})
	if err != nil || len(listed.Output.Body.Items) != 1 || listed.Output.Body.Items[0].ID != id || listed.Output.Body.Count != 1 || listed.Output.Body.Limit != 50 {
		t.Errorf("the list answered %d %+v, %v, want a page of 50 with the one ask", listed.Status, listed.Output, err)
	}
	unknown := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?no_such_key=1", nil, "alice")
	apitest.RequireRefused(t, unknown, http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	if got := listed.Header.Get("Dispatch-As-Of"); got == "" || got != listed.Output.Body.AsOf {
		t.Errorf("the list gives the time %q in its header and %q in its body, want one time", got, listed.Output.Body.AsOf)
	}
}
