//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAReadersReferencesAreTaggedAsThatReaderReadsThem(t *testing.T) {
	t.Parallel()
	const writer = "writer-of-the-private-project"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	cited := rig.Issue(t, apitest.BrokerTestProject, "Cited issue", nil)
	citing := rig.Issue(t, apitest.BrokerTestProject, "Citing issue", nil)
	actor := map[string]any{"kind": "session", "id": writer}
	apitest.RequireTaken(t, "cite the issue", apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+citing+"/comments",
		map[string]any{"body": "See dispatch://" + cited, "actor": actor}), http.StatusCreated)
	document := testserver.CreateIssueDocument(t, rig.Handler, citing, "notes.md", "# Notes\n\nThe work.\n")
	requested := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/approval-requests",
		map[string]any{"summary": "It now follows dispatch://" + cited + ".", "actor": actor})
	apitest.RequireTaken(t, "ask for an approval that cites the issue", requested, http.StatusCreated)
	approval := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask.ID
	placeAgent(t, rig.Database, writer, apitest.PrivateTestProject)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")

	read := func(login, validator string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+cited+"/references?relation=linked_from", nil, login)
		if validator != "" {
			request.Header.Set("If-None-Match", validator)
		}
		return rig.Serve(request)
	}
	inside := read("carol@example.com", "")
	apitest.RequireTaken(t, "read the references as a member of the private project", inside, http.StatusOK)
	if !strings.Contains(inside.Body.String(), writer) || !strings.Contains(inside.Body.String(), approval) {
		t.Fatalf("the member's references do not name %s or the approval %s: %s", writer, approval, inside.Body)
	}
	outside := read("bob", inside.Header().Get("ETag"))
	apitest.RequireTaken(t, "read the references with the member's validator", outside, http.StatusOK)
	if body := outside.Body.String(); strings.Contains(body, writer) || !strings.Contains(body, citing) || !strings.Contains(body, approval) {
		t.Errorf("the outsider's references name %s or lack %s or the approval %s: %s", writer, citing, approval, body)
	}
	for login, validator := range map[string]string{"carol@example.com": inside.Header().Get("ETag"), "bob": outside.Header().Get("ETag")} {
		if again := read(login, validator); validator == "" || again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Errorf("%s asks again with the validator %q: %d %s, want 304", login, validator, again.Code, again.Body)
		}
	}
}

func placeAgent(t *testing.T, database *store.Store, session, project string) {
	t.Helper()
	apitest.SeedExec(t, database, "place the agent "+session+" in "+project, `
		with pair as (
			insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing)
		insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true`, session, project)
}
