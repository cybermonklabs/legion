//go:build testhooks

package going_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAnswerFromEveryReadOfSessionsIsWithheldOnceItsReaderLosesTheSessionsProject(t *testing.T) {
	t.Parallel()
	const session = "ses_rekeys_the_harbour"
	page := func(row string) string { return `{"items":[` + row + `],"total":1,"limit":50,"offset":0}` }
	titled := `{"session_id":"` + session + `","title":"Rekey the harbour"}`
	for _, tc := range []struct{ name, path, body string }{
		{"the list of sessions", "/api/v2/agents", page(titled)},
		{"the states of sessions", "/api/v2/agents/states?id=" + session, page(`{"session_id":"` + session + `","title":"Rekey the harbour","state":"live"}`)},
		{"the sessions Dispatch knows", "/api/v2/known-sessions?id=" + session, page(titled)},
		{"the pods of sessions", "/api/v2/agents/pods?id=" + session, page(`{"session_id":"` + session + `","pod":"rekey-harbour-0","state":"running"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, withheld, loseVault := newVaultReader(t)
			apitest.SeedExec(t, w.Db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
			apitest.SeedExec(t, w.Db, "list the session for VAULT", `insert into route_roster (answered, sessions, sent_at, expires_at)
				values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array('VAULT'))), now(), now() + interval '1 minute')
				on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
					sent_at = excluded.sent_at, expires_at = excluded.expires_at`, session)
			apitest.SeedExec(t, w.Db, "pair the session with VAULT", `insert into session_projects (session_id, project_key) values ($1, 'VAULT')`, session)
			sources := withheld.record(t, tc.path, []byte(tc.body))
			if withheld.of(t, sources) {
				t.Fatalf("%s: an answer about a session of VAULT is withheld from bob while he sees VAULT", tc.path)
			}
			loseVault(t)
			if !withheld.of(t, sources) {
				t.Errorf("%s: after bob lost VAULT an answer about its session is still given to him", tc.path)
			}
		})
	}
}

func TestAnAnswerFromTheReadOfManyRecordsIsWithheldOnceItsReaderLosesTheirProject(t *testing.T) {
	t.Parallel()
	w, withheld, loseVault := newVaultReader(t)
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+withheld.issue+"/comments",
		map[string]any{"body": "The harbour code is " + apitest.HarbourCode}, "")).ID
	path := "/api/v2/reference-reads?read=" + url.QueryEscape("/api/v1/comments/"+comment)
	read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), apitest.HarbourCode) {
		t.Fatalf("bob reads the comment through the read of many records: %d %s", read.Code, read.Body.String())
	}
	sources := withheld.record(t, path, read.Body.Bytes())
	if withheld.of(t, sources) {
		t.Fatal("an answer from a comment on VAULT is withheld from bob while he sees VAULT")
	}
	loseVault(t)
	if !withheld.of(t, sources) {
		t.Error("after bob lost VAULT an answer from its comment, read through the read of many records, is still given to him")
	}
}

type vaultSources struct {
	server   *api.ServerForTest
	listener *going.AgentListener
	reader   model.Actor
	issue    string
}

func newVaultReader(t *testing.T) (testserver.CommandWitness, vaultSources, func(*testing.T)) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	issue := testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	bobInVault := "/api/v2/projects/VAULT/access/persons/" + apitest.CommandWitnessBob
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	apitest.RequireCommandStatus(t, "let bob see VAULT", apitest.DispatchRequest(t, w.Alice, http.MethodPut, bobInVault, nil, ""), http.StatusOK)
	var listener *going.AgentListener
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", func(_ *goingagent.Agent, a *going.AgentListener) { listener = a })
	reader := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}
	lose := func(t *testing.T) {
		t.Helper()
		apitest.RequireCommandStatus(t, "take VAULT from bob", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, bobInVault, nil, ""), http.StatusOK)
	}
	return w, vaultSources{server: w.Server, listener: listener, reader: reader, issue: issue}, lose
}

func (v vaultSources) record(t *testing.T, path string, body []byte) *going.GoingSourceListForTest {
	t.Helper()
	before, err := api.ServerViewerOfForTest(v.server, t.Context(), v.reader)
	if err != nil {
		t.Fatal(err)
	}
	var sources going.GoingSourceListForTest
	if err := going.AgentListenerRecordReadForTest(v.listener, t.Context(), &sources, v.reader, before, path,
		agentwire.CallAnswer{Status: http.StatusOK, Body: body}); err != nil {
		t.Fatal(err)
	}
	return &sources
}

func (v vaultSources) of(t *testing.T, sources *going.GoingSourceListForTest) bool {
	t.Helper()
	lost, err := api.ServerHiddenSourcesForTest(v.server, t.Context(), v.reader, going.GoingSourceListAllForTest(sources))
	if err != nil {
		t.Fatal(err)
	}
	return len(lost) != 0
}
