//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func reviewFormVersion(t *testing.T, handler http.Handler, artifactID string, version int, state string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPost, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d/reviews", artifactID, version),
		map[string]any{"state": state}, "alice")
}

func answerFormApproval(t *testing.T, handler http.Handler, ask, selected, text string) *httptest.ResponseRecorder {
	t.Helper()
	read := testserver.ReadBlockAsk(t, handler, ask)
	body := map[string]any{"selected": []string{selected}, "expected_edited_at": read.EditedAt}
	if text != "" {
		body["text"] = text
	}
	return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", body, "alice")
}

var procedureFaults = []testserver.FormFault{
	{Name: "a procedure of 21 words", Node: "run-merge", Kind: specform.KindProcedure,
		Clean:  "Run the merge test.",
		Broken: "Run the merge test against a fixture server that holds two approved specs of the same issue and three open requests.",
		Rule:   "sentence-words", Detail: `a sentence has 21 words, and an instruction has at most 20: "Run the merge test against a fixture server"`},
	{Name: "a procedure of two instructions", Node: "read-requests", Kind: specform.KindProcedure,
		Clean:  "Read each open approval request.",
		Broken: "Read each open approval request and record its version.",
		Rule:   "instructions", Detail: `a sentence gives two instructions, and a sentence of a procedure gives one: "record its version"`},
}

const twentyWords = "Run the merge test against a fixture server that holds two approved specs of the same issue and three requests."

func requireFormRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, act specform.Act, want ...core.SpecFormFindingForTest) core.SpecFormErrorForTest {
	t.Helper()
	if response.Code != http.StatusConflict {
		t.Fatalf("%s: status=%d body=%s, want 409 SPEC_FORM", what, response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[core.SpecFormErrorForTest](t, response)
	if body.Code != "SPEC_FORM" || body.FindingsTotal != len(want) || !reflect.DeepEqual(body.Findings, want) {
		t.Fatalf("%s: refusal = code %q, total %d, findings %#v; want SPEC_FORM, %d, %#v", what, body.Code, body.FindingsTotal, body.Findings, len(want), want)
	}
	switch act {
	case specform.ActApproval:
		if body.ChangesReason == "" {
			t.Fatalf("%s: an approval's refusal carries no changes_reason: %s", what, response.Body.String())
		}
	default:
		if strings.Contains(response.Body.String(), `"changes_reason"`) {
			t.Fatalf("%s: a request's refusal carries changes_reason: %s", what, response.Body.String())
		}
	}
	return body
}

type formState struct {
	events, reviews, asks int
}

func readFormState(t *testing.T, database *store.Store, issue string) formState {
	t.Helper()
	var state formState
	if err := database.Pool.QueryRow(context.Background(), `
		select
			(select count(*) from events where issue_key = $1),
			(select count(*) from artifact_reviews r join artifacts d on d.id = r.artifact_id where d.issue_key = $1),
			(select count(*) from asks where issue_key = $1)
	`, issue).Scan(&state.events, &state.reviews, &state.asks); err != nil {
		t.Fatalf("read the state of %s: %v", issue, err)
	}
	return state
}

func requireRestoredOpen(t *testing.T, tree testserver.SpecFormTree, issue string, seq int, ask string) {
	t.Helper()
	if got := testserver.ReadBlockAsk(t, tree.Handler, ask); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the reopen = %s %#v, want open", ask, got.State, got.Resolution)
	}
	if opened := apitest.AskEventsAfter(t, tree.Database, issue, seq, ask, "ask.opened"); opened != 1 {
		t.Fatalf("ask %s has %d ask.opened events after the reopen, want 1", ask, opened)
	}
}
