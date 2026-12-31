//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestAPrivateProjectsNearCopyChecksReadAsAMissingProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.NearCopyVerdictOptions(t))
	const planted = "Quillwort"
	title := planted + " calibration drifts after a reseat"
	refusedIn := func(project string) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "spec": planted + ". " + apitest.DuplicateSpecAstrolabe}
		apitest.RequireCreatedIssue(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body))
		apitest.RequireDuplicateRefusal(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body))
		var id string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from near_copy_checks where project_key = $1 and outcome = $2`,
			project, core.NearCopyRefusedForTest).Scan(&id); err != nil {
			t.Fatalf("read the refused create of %s: %v", project, err)
		}
		return id
	}
	public, private := refusedIn(apitest.BrokerTestProject), refusedIn(apitest.PrivateTestProject)
	absent := uuid.NewString()
	rig.MakePrivate(t)
	read := func(login, path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
	}
	const list = "/api/v1/near-copy-checks?project="
	for _, route := range []struct{ name, private, missing, public string }{
		{"the list", list + apitest.PrivateTestProject, list + apitest.MissingProject, list + apitest.BrokerTestProject},
		{"the list after a row", list + apitest.PrivateTestProject + "&after=" + private, list + apitest.MissingProject + "&after=" + absent, ""},
		{"v1 by id", "/api/v1/near-copy-checks/" + private, "/api/v1/near-copy-checks/" + absent, "/api/v1/near-copy-checks/" + public},
		{"v2 by id", "/api/v2/near-copy-checks/" + private, "/api/v2/near-copy-checks/" + absent, "/api/v2/near-copy-checks/" + public},
	} {
		t.Run(route.name, func(t *testing.T) {
			hidden := read(apitest.UnlistedPerson, route.private)
			if differences := apitest.AnswerDifferences(hidden, read(apitest.UnlistedPerson, route.missing),
				strings.NewReplacer(apitest.MissingProject, apitest.PrivateTestProject, absent, private)); len(differences) > 0 {
				t.Errorf("%s: %s", route.private, strings.Join(differences, "; "))
			}
			if strings.Contains(hidden.Body.String(), planted) {
				t.Errorf("%s gives the private project's text: %s", route.private, hidden.Body)
			}
			owner := read(apitest.BrokerTestPerson, route.private)
			if owner.Code != http.StatusOK || route.public != "" && !strings.Contains(owner.Body.String(), planted) {
				t.Errorf("%s for the project's owner: %d %s, want 200 with the text", route.private, owner.Code, owner.Body)
			}
			if route.public == "" {
				return
			}
			if open := read(apitest.UnlistedPerson, route.public); open.Code != http.StatusOK || !strings.Contains(open.Body.String(), planted) {
				t.Errorf("%s: %d %s, want 200 with the public project's text", route.public, open.Code, open.Body)
			}
		})
	}
}

func TestRelatedCheckCountsLeaveOutAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const window = "from=2026-01-10T00:00:00Z&to=2026-01-11T00:00:00Z"
	for project, checks := range map[string]int{apitest.BrokerTestProject: 2, apitest.PrivateTestProject: 3} {
		issue := rig.Issue(t, project, "Records of "+project, nil)
		apitest.SeedExec(t, rig.Database, "the related checks of "+project, `
			insert into related_checks (created_at, project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, search, total_ms)
			select '2026-01-10T01:00:00Z', $1, 'issue', $2, 'user', 'alice', 'none', 'keywords_only', 100 from generate_series(1, $3::int)`,
			project, issue, checks)
	}
	total := func(login, path string) int {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, path, response, http.StatusOK)
		return apitest.DecodeBody[struct{ Total int }](t, response).Total
	}
	for _, path := range []string{"/api/v1/related-checks?" + window, "/api/v2/related-check-stats?" + window} {
		if got := total(apitest.UnlistedPerson, path); got != 5 {
			t.Fatalf("%s before a project is private counts %d checks, want 5", path, got)
		}
	}
	rig.MakePrivate(t)
	for _, read := range []struct {
		path          string
		outsider, own int
	}{
		{"/api/v1/related-checks?" + window, 2, 5},
		{"/api/v1/related-checks?" + window + "&project=" + apitest.PrivateTestProject, 0, 3},
		{"/api/v1/related-checks?" + window + "&project=" + apitest.BrokerTestProject, 2, 2},
		{"/api/v2/related-check-stats?" + window, 2, 5},
		{"/api/v2/related-check-stats?" + window + "&project=" + apitest.PrivateTestProject, 0, 3},
		{"/api/v2/related-check-stats?" + window + "&project=" + apitest.PrivateTestProject + "&project=" + apitest.BrokerTestProject, 2, 5},
	} {
		if got := []int{total(apitest.UnlistedPerson, read.path), total(apitest.BrokerTestPerson, read.path)}; !slices.Equal(got, []int{read.outsider, read.own}) {
			t.Errorf("%s counts %v checks for an outsider and the owner, want %v", read.path, got, []int{read.outsider, read.own})
		}
	}
	for _, path := range []string{"/api/v1/related-checks?project=", "/api/v2/related-check-stats?project="} {
		read := func(project string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path+project, nil, apitest.UnlistedPerson)
		}
		if differences := apitest.AnswerDifferences(read(apitest.PrivateTestProject), read(apitest.MissingProject),
			strings.NewReplacer(apitest.MissingProject, apitest.PrivateTestProject)); len(differences) > 0 {
			t.Errorf("%s%s: %s", path, apitest.PrivateTestProject, strings.Join(differences, "; "))
		}
	}
}
