//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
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
	listV2 := func(project string) string { return "/api/v2/projects/" + project + "/near-copy-checks" }
	for _, route := range []struct{ name, private, missing, public string }{
		{"the list", list + apitest.PrivateTestProject, list + apitest.MissingProject, list + apitest.BrokerTestProject},
		{"the list after a row", list + apitest.PrivateTestProject + "&after=" + private, list + apitest.MissingProject + "&after=" + absent, ""},
		{"the v2 list", listV2(apitest.PrivateTestProject), listV2(apitest.MissingProject), listV2(apitest.BrokerTestProject)},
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
		apitest.SeedExec(t, rig.Database, "an offer to an ask of "+project, `
			insert into write_suggestions (created_at, source_kind, source_issue_key, source_ask_id, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
			values ('2026-01-10T01:00:00Z', 'ask', $1, $2::uuid, 'user', 'alice', 'other_project', 0, 'ask', 'offered')`,
			issue, rig.OpenAsk(t, issue))
	}
	type counts struct {
		Total  int
		Offers int `json:"other_project_offers"`
	}
	countsOf := func(login, path string) counts {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, path, response, http.StatusOK)
		return apitest.DecodeBody[counts](t, response)
	}
	for _, path := range []string{"/api/v1/related-checks?" + window, "/api/v2/related-check-stats?" + window} {
		if got := countsOf(apitest.UnlistedPerson, path); got != (counts{5, 2}) {
			t.Fatalf("%s before a project is private counts %+v, want 5 checks and 2 offers", path, got)
		}
	}
	rig.MakePrivate(t)
	for _, read := range []struct {
		path          string
		outsider, own counts
	}{
		{"/api/v1/related-checks?" + window, counts{2, 1}, counts{5, 2}},
		{"/api/v1/related-checks?" + window + "&project=" + apitest.PrivateTestProject, counts{}, counts{3, 1}},
		{"/api/v1/related-checks?" + window + "&project=" + apitest.BrokerTestProject, counts{2, 1}, counts{2, 1}},
		{"/api/v2/related-check-stats?" + window, counts{2, 1}, counts{5, 2}},
		{"/api/v2/related-check-stats?" + window + "&project=" + apitest.PrivateTestProject, counts{}, counts{3, 1}},
		{"/api/v2/related-check-stats?" + window + "&project=" + apitest.PrivateTestProject + "&project=" + apitest.BrokerTestProject, counts{2, 1}, counts{5, 2}},
	} {
		if outsider, own := countsOf(apitest.UnlistedPerson, read.path), countsOf(apitest.BrokerTestPerson, read.path); outsider != read.outsider || own != read.own {
			t.Errorf("%s counts %+v for an outsider and %+v for the owner, want %+v and %+v", read.path, outsider, own, read.outsider, read.own)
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
