//go:build testhooks

package projects_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestProjectListVisibilityAfterRevocation(t *testing.T) {
	t.Parallel()
	for _, grant := range []string{"direct", "group"} {
		t.Run(grant, func(t *testing.T) {
			handler, database := testserver.NewTestHandlerWithStore(t)
			const owner, reader, stranger = "alice", "reader@example.com", "never-authorized@example.com"
			const hiddenName = "Private project list marker"
			var switchPresent bool
			if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.row_security_switch') is not null`).Scan(&switchPresent); err != nil {
				t.Fatal(err)
			}
			t.Logf("PROJECT_LIST_POLICY_SWITCH_PRESENT=%v", switchPresent)

			type row struct {
				Key            string `json:"key"`
				Name           string `json:"name"`
				ProvenSessions bool   `json:"proven_sessions"`
			}
			for key, name := range map[string]string{"HID": hiddenName, "OPEN": "Visible project", "VISIBLE": "Also visible"} {
				response := apitest.WantStatus(t, "create "+key, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects",
					map[string]string{"key": key, "name": name}, owner), http.StatusCreated)
				if created := apitest.DecodeBody[row](t, response); created.Key != key || created.Name != name || created.ProvenSessions {
					t.Fatalf("create readback = %+v, want %s %q without proven sessions", created, key, name)
				}
			}
			edited := apitest.WantStatus(t, "edit OPEN", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/OPEN",
				map[string]bool{"proven_sessions": true}, owner), http.StatusOK)
			if got := apitest.DecodeBody[row](t, edited); got.Key != "OPEN" || got.Name != "Visible project" || !got.ProvenSessions {
				t.Fatalf("edit did not read back the authorized exact row: %+v", got)
			}
			t.Log("PROJECT_LIST_WRITE_READBACK v2 create and v2 edit passed")
			issue := apitest.WantStatus(t, "file private project issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]string{"project": "HID", "title": "Private access witness"}, owner), http.StatusCreated)
			issuePath := "/api/v2/issues/" + apitest.DecodeBody[model.Issue](t, issue).Key + "?exclude=artifacts"
			apitest.SeedExec(t, database, "make only HID private", `update projects set owner = 'alice', visibility = 'private' where key = 'HID'`)
			grantPath := "/api/v2/projects/HID/access/persons/reader%40example.com"
			if grant == "direct" {
				apitest.WantStatus(t, "grant direct access", apitest.DispatchRequest(t, handler, http.MethodPut, grantPath, nil, owner), http.StatusOK)
			} else {
				apitest.SeedExec(t, database, "give the reader its sole group grant", `
					insert into access_groups (name, owner) values ('project-readers', 'alice');
					insert into access_group_members (group_name, person) values ('project-readers', 'reader@example.com');
					insert into project_access (project_key, principal_kind, principal, added_by)
					values ('HID', 'group', 'project-readers', '{"kind":"user","id":"alice"}')`)
			}
			check := func(phase, login string, allowed bool) {
				t.Helper()
				status := http.StatusNotFound
				all := []string{"OPEN", "VISIBLE"}
				if allowed {
					status = http.StatusOK
					all = []string{"HID", "OPEN", "VISIBLE"}
				}
				apitest.WantStatus(t, phase+" agrees with the issue read", apitest.DispatchRequest(t, handler, http.MethodGet, issuePath, nil, login), status)
				for _, probe := range []struct {
					path  string
					keys  []string
					paged bool
				}{
					{"/api/v1/projects", all, false},
					{"/api/v2/projects?limit=1", all[:1], true},
					{"/api/v2/projects?limit=1&offset=1", all[1:2], true},
					{"/api/v2/projects?limit=1&offset=3", nil, true},
				} {
					answer := apitest.WantStatus(t, phase+" "+probe.path, apitest.DispatchRequest(t, handler, http.MethodGet, probe.path, nil, login), http.StatusOK)
					var rows []row
					var total any = "unpaged"
					if probe.paged {
						page := apitest.DecodeBody[struct {
							Items []row `json:"items"`
							Total int   `json:"total"`
						}](t, answer)
						rows, total = page.Items, page.Total
						if page.Total != len(all) {
							t.Errorf("PROJECT_LIST_VISIBILITY %s %s total %d, want %d", phase, probe.path, page.Total, len(all))
						}
					} else {
						rows = apitest.DecodeBody[[]row](t, answer)
					}
					keys := make([]string, 0, len(rows))
					for _, row := range rows {
						keys = append(keys, row.Key)
						if row.Key == "OPEN" && (row.Name != "Visible project" || !row.ProvenSessions) {
							t.Errorf("visible OPEN row changed: %+v", row)
						}
					}
					if !slices.Equal(keys, probe.keys) || strings.Contains(answer.Body.String(), hiddenName) != slices.Contains(probe.keys, "HID") {
						t.Errorf("PROJECT_LIST_VISIBILITY %s %s returned %v, want %v with matching names: %.350s", phase, probe.path, keys, probe.keys, answer.Body)
					}
					t.Logf("PROJECT_LIST_READ %s %s keys=%v total=%v", phase, probe.path, keys, total)
				}
			}
			check("never_authorized", stranger, false)
			check("active_before", reader, true)
			if grant == "direct" {
				apitest.WantStatus(t, "owner removes the direct grant", apitest.DispatchRequest(t, handler, http.MethodDelete, grantPath, nil, owner), http.StatusOK)
			} else {
				apitest.SeedExec(t, database, "remove the member's sole group grant",
					`delete from access_group_members where group_name = 'project-readers' and person = 'reader@example.com'`)
			}
			check("active_after", reader, false)
			check("owner_after", owner, true)
		})
	}
}

func TestTheProjectListCountsOnlyWhereItsPageCanLeaveProjectsOut(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, database := testserver.TracedIssueReadOptions(t, counter)
	handler, _, _ := testserver.NewTestServer(t, options)
	for _, key := range []string{"HID", "ONE", "TWO"} {
		apitest.WantStatus(t, "create "+key, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects",
			map[string]string{"key": key, "name": key}, "alice"), http.StatusCreated)
	}
	apitest.SeedExec(t, database, "make HID private", `update projects set owner = 'alice', visibility = 'private' where key = 'HID'`)
	for _, test := range []struct {
		name, login, query string
		keys               []string
		total, counts      int
	}{
		{"fewer projects than the limit", "alice", "limit=4", []string{"HID", "ONE", "TWO"}, 3, 0},
		{"as many projects as the limit", "alice", "limit=3", []string{"HID", "ONE", "TWO"}, 3, 1},
		{"more projects than the limit", "alice", "limit=2", []string{"HID", "ONE"}, 3, 1},
		{"a later page with room left", "alice", "limit=4&offset=1", []string{"ONE", "TWO"}, 3, 1},
		{"a page past the end", "alice", "limit=4&offset=3", nil, 3, 1},
		{"fewer projects than the limit, one hidden", "bob", "limit=3", []string{"ONE", "TWO"}, 2, 0},
		{"as many projects as the limit, one hidden", "bob", "limit=2", []string{"ONE", "TWO"}, 2, 1},
		{"more projects than the limit, one hidden", "bob", "limit=1", []string{"ONE"}, 2, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := "/api/v2/projects?" + test.query
			apitest.WantStatus(t, "warm "+target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, test.login), http.StatusOK)
			counter.Take()
			request := httptest.NewRequestWithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true), http.MethodGet, target, nil)
			request.Header.Set("X-Dispatch-User", test.login)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			page := apitest.DecodeBody[struct {
				Items []model.Project `json:"items"`
				Total int             `json:"total"`
			}](t, apitest.WantStatus(t, "read "+target, response, http.StatusOK))
			var keys []string
			for _, project := range page.Items {
				keys = append(keys, project.Key)
			}
			if !slices.Equal(keys, test.keys) || page.Total != test.total {
				t.Errorf("%s reads %s as %v of %d, want %v of %d", test.login, target, keys, page.Total, test.keys, test.total)
			}
			var counts int
			for _, statement := range counter.Take() {
				if strings.Contains(statement, "select count(*) from projects") {
					counts++
				}
			}
			if counts != test.counts {
				t.Errorf("%s counted the projects %d times, want %d", target, counts, test.counts)
			}
		})
	}
}
