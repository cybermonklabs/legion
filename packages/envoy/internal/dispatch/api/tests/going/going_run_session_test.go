//go:build testhooks

package going_test

import (
	"encoding/json"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"net/http"
	"strings"
	"testing"
)

func TestACommandBarRunKeepsTheAgentSessionOnThePage(t *testing.T) {
	t.Parallel()
	mux, db, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	refused := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: "tell this agent to stop", Context: &apiMoveGoing.GoingContextInputForTest{Session: "ses one"}}, "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "context.session must be an agent session id or empty") {
		t.Errorf("a run with a session id holding a space started with %d %s, want 400", refused.Code, refused.Body)
	}
	res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: "tell this agent to stop", Context: &apiMoveGoing.GoingContextInputForTest{Path: "/agents/ses_01/live", Session: " ses_01 "}}, "alice")
	if res.Code != http.StatusCreated {
		t.Fatalf("start a run on an agent's page = %d %s, want 201", res.Code, res.Body)
	}
	var raw []byte
	if err := db.Pool.QueryRow(t.Context(), `select context from going_runs where id = $1::uuid`, apitest.DecodeBody[struct{ ID string }](t, res).ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var kept goingrun.Context
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	if kept.Session != "ses_01" || kept.Path != "/agents/ses_01/live" {
		t.Errorf("the run keeps %+v, want the agent's page and its session", kept)
	}
}
