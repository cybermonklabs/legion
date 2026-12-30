//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAReadersReferencesAreTaggedAsThatReaderReadsThem(t *testing.T) {
	t.Parallel()
	const writer = "writer-of-the-private-project"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	cited := rig.Issue(t, apitest.BrokerTestProject, "Cited issue", nil)
	citing := rig.Issue(t, apitest.BrokerTestProject, "Citing issue", nil)
	apitest.RequireTaken(t, "cite the issue", apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+citing+"/comments",
		map[string]any{"body": "See dispatch://" + cited, "actor": map[string]any{"kind": "session", "id": writer}}), http.StatusCreated)
	apitest.SeedExec(t, rig.Database, "the writer is an agent of the private project", `insert into agent_sessions (id, project_key, placed_by_broker)
		values ($1, $2, true) on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true`, writer, apitest.PrivateTestProject)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")

	read := func(login, validator string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+cited+"/references?relation=linked_from", nil, login)
		if validator != "" {
			request.Header.Set("If-None-Match", validator)
		}
		return rig.Serve(request)
	}
	inside := read("carol", "")
	apitest.RequireTaken(t, "read the references as a member of the private project", inside, http.StatusOK)
	if !strings.Contains(inside.Body.String(), writer) {
		t.Fatalf("the member's references do not name %s: %s", writer, inside.Body)
	}
	outside := read("bob", inside.Header().Get("ETag"))
	apitest.RequireTaken(t, "read the references with the member's validator", outside, http.StatusOK)
	if strings.Contains(outside.Body.String(), writer) || !strings.Contains(outside.Body.String(), citing) {
		t.Errorf("the outsider's references name %s or lack %s: %s", writer, citing, outside.Body)
	}
	for login, validator := range map[string]string{"carol": inside.Header().Get("ETag"), "bob": outside.Header().Get("ETag")} {
		if again := read(login, validator); validator == "" || again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Errorf("%s asks again with the validator %q: %d %s, want 304", login, validator, again.Code, again.Body)
		}
	}
}
