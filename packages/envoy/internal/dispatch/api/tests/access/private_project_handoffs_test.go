//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func TestAPrivateProjectsHandoffAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	const word = "cobaltlantern"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	hidden := apitest.RecordedHandoff(t, rig.Handler, rig.Issue(t, apitest.PrivateTestProject, "A private build", nil), "implement", `{"note":"`+word+`"}`).ID
	public := apitest.RecordedHandoff(t, rig.Handler, rig.Issue(t, apitest.BrokerTestProject, "A public build", nil), "implement", `{"note":"`+word+`"}`).ID
	read := func(version, id, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/handoffs/"+id, nil, login)
	}
	requireRead := func(stage, version, id, login string) {
		t.Helper()
		if answer := read(version, id, login); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
			t.Errorf("%s, %s as %s: status=%d body=%s, want the handoff's body", stage, version, login, answer.Code, answer.Body.String())
		}
	}
	versions := []string{"/api/v1", "/api/v2"}
	for _, version := range versions {
		requireRead("while no project is private", version, hidden, apitest.UnlistedPerson)
	}
	rig.MakePrivate(t)
	for _, version := range versions {
		requireRead("the private project's handoff", version, hidden, apitest.BrokerTestPerson)
		requireRead("the private project's handoff", version, hidden, apitest.ListedPerson)
		requireRead("the public project's handoff", version, public, apitest.UnlistedPerson)
		unseen, missing := read(version, hidden, apitest.UnlistedPerson), read(version, apitest.MissingDocument, apitest.UnlistedPerson)
		if unseen.Code != http.StatusNotFound {
			t.Errorf("%s: the private project's handoff answers %d %s, want 404", version, unseen.Code, unseen.Body.String())
		}
		for _, difference := range apitest.AnswerDifferences(unseen, missing, strings.NewReplacer(apitest.MissingDocument, hidden)) {
			t.Errorf("%s: the private project's handoff %s", version, difference)
		}
	}
}

func TestADefineOfADeletedAgentUploadNamesNoFile(t *testing.T) {
	t.Parallel()
	const word = "cobaltlantern"
	stand := modeltest.New(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		RewriteDefine: api.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	upload := func(name string) (id string) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ('vaulted', $1::text || '-png', $1::text || '.png', 'image', '{"kind":"session","id":"vaulted"}')
			returning id::text`, name).Scan(&id); err != nil {
			t.Fatalf("store the session's file %s: %v", name, err)
		}
		return id
	}
	standing, deleted := upload("standing"), upload(word)
	apitest.SeedExec(t, rig.Database, "mark the file deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, deleted)
	apitest.SeedExec(t, rig.Database, "place the session in the private project",
		`insert into session_projects (session_id, project_key) values ('vaulted', $1)`, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	define := func(version, document string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, version+"/definitions",
			map[string]any{"document": document, "words": []string{"build"}}, apitest.UnlistedPerson)
	}
	versions := []string{"/api/v1", "/api/v2"}
	for _, version := range versions {
		if open := define(version, deleted); open.Code != http.StatusGone || !strings.Contains(open.Body.String(), word) {
			t.Errorf("%s: while no project is private a deleted file answers %d %s, want 410 with its name", version, open.Code, open.Body.String())
		}
	}
	rig.MakePrivate(t)
	for _, version := range versions {
		gone, live := define(version, deleted), define(version, standing)
		if live.Code != http.StatusBadRequest {
			t.Fatalf("%s: a standing file answers %d %s, want 400", version, live.Code, live.Body.String())
		}
		for _, difference := range apitest.AnswerDifferences(gone, live, strings.NewReplacer(standing, deleted)) {
			t.Errorf("%s: the deleted file, against a standing one, %s", version, difference)
		}
	}
	if asked := len(stand.Requests()); asked != 0 {
		t.Errorf("the refused definitions asked the model %d times, want none", asked)
	}
}
