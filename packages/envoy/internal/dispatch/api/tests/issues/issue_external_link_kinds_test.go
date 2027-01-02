//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func externalLinksIn(t *testing.T, value any) [][]model.ExternalLink {
	t.Helper()
	var found [][]model.ExternalLink
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			found = append(found, externalLinksIn(t, item)...)
		}
	case map[string]any:
		for name, item := range value {
			if name != "external_links" {
				found = append(found, externalLinksIn(t, item)...)
				continue
			}
			raw, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			var links []model.ExternalLink
			if err := json.Unmarshal(raw, &links); err != nil || links == nil {
				t.Fatalf("external_links = %s, want a list (%v)", raw, err)
			}
			if len(links) > 0 {
				found = append(found, links)
			}
		}
	}
	return found
}

func TestEveryAnswerTakesTheKindOfAnAddressFromTheAddress(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.ArchitectureAppOptions(t, &apitest.FakeGitHubApp{
		Installations: map[string]string{"acme/widgets": "read"},
		Repos: map[string]*apitest.FakeArchitectureRepo{"acme/widgets": {
			Commit: apitest.ShaArch, Files: map[string]string{"store.md": "---\ntitle: Store\n---\nThe store.\n"},
		}},
	}))
	apitest.CreateTestProject(t, handler, "ACME")
	testserver.PutSource(t, handler, "ACME", "acme/widgets", "main")
	if synced := testserver.SyncSource(t, handler, "ACME", "acme/widgets"); synced.LastError != nil {
		t.Fatalf("the sync refused the component: %s", *synced.LastError)
	}
	parent := apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": "Parent"}, "alice").Key
	issue := apitest.CreateIssue(t, handler, map[string]any{
		"project": "ACME", "title": "Linked", "parent": parent,
		"components": map[string]any{"mode": "explicit", "ids": []string{"store"}},
	}, "alice").Key
	apitest.SeedExec(t, database, "link four addresses with the kinds of an earlier build", `
		insert into issue_external_links (issue_key, url, kind) values
			($1, 'https://github.com/acme/widgets/pull/1', 'url'),
			($1, 'https://github.com/acme/widgets/issues/2', 'url'),
			($1, 'https://github.com/acme/widgets/issues/3', 'github_issue'),
			($1, 'https://widgets.example/4', 'github_pr')`, issue)
	apitest.WantStatus(t, "save the issue with its addresses", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+issue, map[string]string{"title": "Linked four times"}, "alice"), http.StatusOK)
	apitest.SeedExec(t, database, "store the kinds of an earlier build in the issue's events", `
		update events set payload = jsonb_set(payload, '{external_links}', (
			select jsonb_agg(link || '{"kind": "url"}') from jsonb_array_elements(payload->'external_links') link))
		where issue_key = $1 and jsonb_array_length(payload->'external_links') > 0`, issue)
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	want := []model.ExternalLink{
		{URL: "https://github.com/acme/widgets/issues/2", Kind: "github_issue"},
		{URL: "https://github.com/acme/widgets/issues/3", Kind: "github_issue"},
		{URL: "https://github.com/acme/widgets/pull/1", Kind: "github_pr"},
		{URL: "https://widgets.example/4", Kind: "url"},
	}
	for _, read := range []struct {
		target string
		atCut  bool
	}{
		{"/api/v1/issues/" + issue, true},
		{"/api/v2/issues/" + issue, true},
		{"/api/v1/issues/" + parent, true},
		{"/api/v2/issues/" + parent + "?include=children", true},
		{"/api/v1/projects/ACME/architecture", false},
		{"/api/v2/projects/ACME/architecture", false},
	} {
		targets := []string{read.target}
		if read.atCut {
			targets = append(targets, testserver.WithAsOf(t, read.target, cut))
		}
		for _, target := range targets {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Errorf("GET %s: HTTP %d %s", target, response.Code, response.Body)
				continue
			}
			got := externalLinksIn(t, apitest.DecodeBody[any](t, response))
			if len(got) == 0 || slices.ContainsFunc(got, func(links []model.ExternalLink) bool { return !slices.Equal(links, want) }) {
				t.Errorf("GET %s: external links = %+v, want %+v", target, got, want)
			}
		}
	}
}

func TestASavedAddressTakesItsKindFromTheAddress(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "ACME")
	const pull = "https://github.com/acme/widgets/pull/1"
	want := []model.ExternalLink{{URL: pull, Kind: "github_pr"}}
	for _, route := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
		for name, link := range map[string]map[string]string{
			"no kind":       {"url": pull},
			"a wrong kind":  {"url": pull, "kind": "github_issue"},
			"no known kind": {"url": pull, "kind": "ticket"},
		} {
			issue := apitest.CreateIssue(t, handler, map[string]any{
				"project": "ACME", "title": "Linked with " + name + " on " + route, "force": true,
			}, "alice").Key
			saved := apitest.DispatchRequest(t, handler, http.MethodPatch, route+issue,
				map[string]any{"external_links": []map[string]string{link}}, "alice")
			apitest.WantStatus(t, "link with "+name, saved, http.StatusOK)
			if got := externalLinksIn(t, apitest.DecodeBody[any](t, saved)); len(got) != 1 || !slices.Equal(got[0], want) {
				t.Errorf("PATCH %s with %s answers %+v, want %+v once", route, name, got, want)
			}
			var payload []byte
			if err := database.Pool.QueryRow(t.Context(), `select payload->'external_links' from events
				where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, issue).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			var recorded []model.ExternalLink
			if err := json.Unmarshal(payload, &recorded); err != nil || !slices.Equal(recorded, want) {
				t.Errorf("the event of PATCH %s with %s holds %s (%v), want %+v", route, name, payload, err, want)
			}
			apitest.WantStatus(t, "unlink", apitest.DispatchRequest(t, handler, http.MethodPatch, route+issue,
				map[string]any{"external_links": []map[string]string{}}, "alice"), http.StatusOK)
		}
	}
}
