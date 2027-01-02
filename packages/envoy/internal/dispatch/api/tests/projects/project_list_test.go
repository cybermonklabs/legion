//go:build testhooks

package projects_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// configReadsProjects is the address that `dispatch config` reads the default assignees from.
const configReadsProjects = "/api/v2/projects?include=default_assignee&limit=200&offset=0"

type listedProjects struct {
	Items  []map[string]json.RawMessage `json:"items"`
	Total  int                          `json:"total"`
	Limit  int                          `json:"limit"`
	Offset int                          `json:"offset"`
}

func (list listedProjects) keys() []string {
	keys := []string{}
	for _, item := range list.Items {
		keys = append(keys, strings.Trim(string(item["key"]), `"`))
	}
	return keys
}

// TestAProjectIsTheSameInTheListAsAtItsAddress gives a project each value that it can have. A full member reads the same
// members with the same values in both answers. A limited member reads no list, and the project's own answer names
// each of those members as left out.
func TestAProjectIsTheSameInTheListAsAtItsAddress(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const limited = "limited@example.com"
	apitest.CreateTestProject(t, handler, "LISTED")
	apitest.WantStatus(t, "give the project each value", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/LISTED", map[string]any{
		"default_assignee": "alice", "default_repository": "acme/app", "gated_steps": []string{"spec"}, "proven_sessions": true,
	}, "alice"), http.StatusOK)
	testserver.SeedMember(t, database, deps, limited, "restricted", "LISTED")

	list := apitest.DecodeBody[listedProjects](t, apitest.WantStatus(t, "a full member lists",
		apitest.DispatchRequest(t, handler, http.MethodGet, configReadsProjects, nil, "bob"), http.StatusOK))
	if len(list.Items) != 1 {
		t.Fatalf("the list holds %d projects, want the one", len(list.Items))
	}
	one := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "a full member reads the project",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LISTED", nil, "bob"), http.StatusOK))
	same := func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }
	if item := list.Items[0]; !maps.EqualFunc(item, one, same) || len(item) != 8 {
		t.Errorf("the list gives the project as %s, and its address as %s, want the same eight members", item, one)
	}

	refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects", nil, limited)
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), `"RESTRICTED_MEMBER"`) {
		t.Errorf("a limited member lists the projects: %d %s, want 403 RESTRICTED_MEMBER", refused.Code, refused.Body)
	}
	leftOut := apitest.DecodeBody[struct {
		LeftOut []string `json:"left_out"`
	}](t, apitest.WantStatus(t, "a limited member reads the project",
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LISTED", nil, limited), http.StatusOK)).LeftOut
	want := slices.DeleteFunc(slices.Sorted(maps.Keys(list.Items[0])), func(name string) bool { return name == "key" })
	if slices.Sort(leftOut); !slices.Equal(leftOut, want) {
		t.Errorf("the project's address leaves out %v for a limited member, want each member of the list but the key: %v", leftOut, want)
	}
}

// TestTheListOfProjectsHoldsNothingOfAHiddenOne reads the list as one who sees a private project and as one who does not.
// The second finds neither its key nor its name, and it does not count. No answer names a project's daemon.
func TestTheListOfProjectsHoldsNothingOfAHiddenOne(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for key, name := range map[string]string{"HID": "The secret one", "OPEN": "The open one"} {
		apitest.WantStatus(t, "create "+key, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": name}, "alice"), http.StatusCreated)
		apitest.SeedExec(t, database, "the daemon of "+key, `
			insert into legion_settings (project, state_url, created_by, updated_at) values ($1, 'http://daemon.example:8080', '{"kind":"user","id":"alice"}', now())`, key)
	}
	testserver.MakeProjectPrivate(t, database, deps, "HID")
	for _, reader := range []struct {
		login string
		sees  []string
	}{{"alice", []string{"HID", "OPEN"}}, {"bob", []string{"OPEN"}}} {
		for path, page := range map[string][]string{
			"/api/v2/projects":                          reader.sees,
			configReadsProjects:                         reader.sees,
			"/api/v2/projects?limit=0":                  {},
			"/api/v2/projects?limit=1":                  reader.sees[:1],
			"/api/v2/projects?limit=1&offset=1":         reader.sees[1:],
			"/api/v2/projects?limit=200&offset=2":       {},
			"/api/v2/projects?include=default_assignee": reader.sees,
		} {
			answer := apitest.WantStatus(t, reader.login+" reads "+path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, reader.login), http.StatusOK)
			list := apitest.DecodeBody[listedProjects](t, answer)
			if !slices.Equal(list.keys(), page) || list.Total != len(reader.sees) {
				t.Errorf("%s reads %s: %v of %d, want %v of %d", reader.login, path, list.keys(), list.Total, page, len(reader.sees))
			}
			if body := answer.Body.String(); strings.Contains(body, "The secret one") != slices.Contains(page, "HID") || strings.Contains(body, "daemon") {
				t.Errorf("%s reads %s: %s", reader.login, path, body)
			}
			for _, item := range list.Items {
				if _, named := item["default_assignee"]; named != strings.Contains(path, "include") {
					t.Errorf("%s reads %s: the item %s names its default assignee: %t", reader.login, path, item["key"], named)
				}
			}
			if path == configReadsProjects && (list.Limit != 200 || list.Offset != 0) {
				t.Errorf("the page that dispatch config reads states limit %d and offset %d", list.Limit, list.Offset)
			}
		}
	}
}

func TestTheListOfProjectsCountsAndListsInOneSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads("select count(*) from projects p")
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.CreateTestProject(t, writer, "STAYS", "TURNS")
	read := func(what string) listedProjects {
		t.Helper()
		return apitest.DecodeBody[listedProjects](t, apitest.WantStatus(t, what, apitest.DispatchRequest(t, reader, http.MethodGet, "/api/v2/projects", nil, "bob"), http.StatusOK))
	}
	commits.Arm(func() { testserver.MakeProjectPrivate(t, database, deps, "TURNS") })
	during := read("read while a project turns private")
	if !commits.Fired() {
		t.Fatal("nothing was committed between the count and the page")
	}
	if during.Total != 2 || !slices.Equal(during.keys(), []string{"STAYS", "TURNS"}) {
		t.Errorf("the list holds %v of %d while a project turns private, want both of 2, as they stood at the count", during.keys(), during.Total)
	}
	if after := read("read after it turned private"); after.Total != 1 || !slices.Equal(after.keys(), []string{"STAYS"}) {
		t.Errorf("the list holds %v of %d after a project turned private, want the other one of 1", after.keys(), after.Total)
	}
}
