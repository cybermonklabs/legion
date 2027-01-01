//go:build testhooks

package issues_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// A template of a project that the reader does not see is in neither items nor total, and the
// filter answers for that project as for one that does not exist.
func TestIssueTemplatesAreListedToEachCallerAsItMaySeeTheirProjects(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "CORE", "INFRA")
	apitest.SeedExec(t, database, "INFRA made private", `update projects set owner = 'alice', visibility = 'private' where key = 'INFRA'`)
	for _, read := range []struct {
		login, query string
		listed       []string
		total        int
	}{
		{"alice", "", []string{"bug-report", "incident"}, 2},
		{"alice", "?project=INFRA", []string{"incident"}, 1},
		{"alice", "?limit=1&offset=1", []string{"incident"}, 2},
		{"alice", "?limit=0", nil, 2},
		{"bob", "", []string{"bug-report"}, 1},
		{"bob", "?project=INFRA", nil, 0},
		{"bob", "?project=NOSUCH", nil, 0},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issue-templates"+read.query, nil, read.login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %q = %d %s", read.login, read.query, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Total int `json:"total"`
		}](t, response)
		var listed []string
		for _, item := range page.Items {
			listed = append(listed, item.ID)
		}
		if !slices.Equal(listed, read.listed) || page.Total != read.total {
			t.Errorf("%s's read of %q = %v of %d, want %v of %d", read.login, read.query, listed, page.Total, read.listed, read.total)
		}
	}
}
