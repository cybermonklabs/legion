//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestACommandBarRunKeepsTheTickedIssuesTheSelectedBlockAndTheAgentOnThePage(t *testing.T) {
	t.Parallel()
	mux, db, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ticked := func(count int) []string {
		keys := make([]string, count)
		for n := range keys {
			keys[n] = fmt.Sprintf("FERRY-%d", n+1)
		}
		return keys
	}
	for name, tc := range map[string]struct {
		context api.GoingContextInputForTest
		refusal string
	}{
		"51 ticked issues":       {api.GoingContextInputForTest{Issues: ticked(51)}, "context.issues holds 51 issues, and one plan changes at most 50; select fewer"},
		"a ticked word":          {api.GoingContextInputForTest{Issues: []string{"FERRY-1", "ferry"}}, "context.issues must hold issue keys only"},
		"a session with a space": {api.GoingContextInputForTest{Session: "ses one"}, "context.session must be an agent session id or empty"},
		"a bare block id":        {api.GoingContextInputForTest{Block: "c1"}, "context.block must be the reference of a block of a document"},
	} {
		res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "close these", Context: &tc.context}, "alice")
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), tc.refusal) {
			t.Errorf("%s: start a run = %d %s, want 400 %q", name, res.Code, res.Body, tc.refusal)
		}
	}
	for name, tc := range map[string]struct {
		context api.GoingContextInputForTest
		want    goingrun.Context
	}{
		"50 ticked issues": {api.GoingContextInputForTest{Issues: ticked(50)}, goingrun.Context{Issues: ticked(50)}},
		"the whole screen": {
			api.GoingContextInputForTest{Project: "FERRY", Issues: []string{" FERRY-2", "FERRY-1", "FERRY-2"}, Block: "dispatch://FERRY-1/spec#b-c1", Session: "ses_01"},
			goingrun.Context{Project: "FERRY", Issues: []string{"FERRY-2", "FERRY-1"}, Block: "dispatch://FERRY-1/spec#b-c1", Session: "ses_01"},
		},
	} {
		res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "close these", Context: &tc.context}, "alice")
		if res.Code != http.StatusCreated {
			t.Errorf("%s: start a run = %d %s, want 201", name, res.Code, res.Body)
			continue
		}
		var raw []byte
		if err := db.Pool.QueryRow(t.Context(), `select context from going_runs where id = $1::uuid`, apitest.DecodeBody[struct{ ID string }](t, res).ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var kept goingrun.Context
		if err := json.Unmarshal(raw, &kept); err != nil {
			t.Fatal(err)
		}
		if kept.Path != tc.want.Path || kept.Project != tc.want.Project || kept.Issue != tc.want.Issue || kept.Block != tc.want.Block ||
			kept.Session != tc.want.Session || !slices.Equal(kept.Issues, tc.want.Issues) {
			t.Errorf("%s: the run keeps %+v, want %+v", name, kept, tc.want)
		}
	}
}

func TestThePlannerReadsTheTickedIssuesAndTheSelectedTextAsThePerson(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	second := apitest.DecodeBody[model.Issue](t, apitest.CreateIssueRequest(t, w.Alice, map[string]any{"project": apitest.CommandWitnessProject, "title": "Pier work"})).Key
	blockOf := func(issue model.Issue) string {
		t.Helper()
		ids := testserver.BlockIDsByText(t, w.Alice, issue.PrimaryArtifactID)
		if len(ids) != 1 {
			t.Fatalf("the spec of %s holds the blocks %v, want one", issue.Key, ids)
		}
		for _, id := range ids {
			return "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(id)
		}
		return ""
	}
	shown := apitest.CreateSpecIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry leaves at noon.\n")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	vault := apitest.CreateSpecIssue(t, w.Alice, "VAULT", "The vault opens at dawn.\n")
	shownBlock, vaultBlock := blockOf(shown), blockOf(vault)
	apitest.SeedExec(t, w.Db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
	apitest.RequireCommandStatus(t, "control: alice cannot read "+vault.Key, apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""), http.StatusNotFound)
	heard := &apitest.ShownStates{}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status", "selected"},
		Picks: map[string]string{"status:" + first: "done", "status:" + second: "done"}, Shown: heard}, "")
	events := func(path string) string {
		t.Helper()
		var told string
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data::text, ' | ' order by sequence), '') from going_run_events where run_id = $1::uuid`,
			strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&told); err != nil {
			t.Fatal(err)
		}
		return told
	}

	path := w.Ask(t, api.GoingRunInputForTest{Words: "close these", Line: "do", Context: &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Issues: []string{first, vault.Key, second}, Block: shownBlock}})
	w.Reaches(t, path, "waiting")
	var planned []string
	for _, row := range w.ReadPlan(t, path).Rows {
		planned = append(planned, row.Issue)
	}
	if want := []string{first, second}; !slices.Equal(planned, want) {
		t.Errorf("the plan changes %v, want the readable ticked issues %v", planned, want)
	}
	told := events(path)
	for _, want := range []string{"Left out: " + vault.Key + ", which you selected and I cannot find", "Read the selected text"} {
		if !strings.Contains(told, want) {
			t.Errorf("the run's events do not say %q:\n%s", want, told)
		}
	}
	if strings.Contains(told, "vault opens") {
		t.Errorf("the run's events tell of %s, which alice cannot read:\n%s", vault.Key, told)
	}
	if states := heard.All(); !strings.Contains(states, "The ferry leaves at noon.") || strings.Contains(states, vault.Key) {
		t.Errorf("the planner was shown %s, want the selected text of %s and nothing of %s", states, shown.Key, vault.Key)
	}

	hidden := w.Ask(t, api.GoingRunInputForTest{Words: "close these", Line: "do", Context: &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Issues: []string{first}, Block: vaultBlock}})
	w.Reaches(t, hidden, "waiting")
	if told := events(hidden); strings.Contains(told, "Read the selected text") || strings.Contains(heard.All(), "vault opens") {
		t.Errorf("the planner read a block of %s, which alice cannot read:\n%s\n%s", vault.Key, told, heard.All())
	}
}
