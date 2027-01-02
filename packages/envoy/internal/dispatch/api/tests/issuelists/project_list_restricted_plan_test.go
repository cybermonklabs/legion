//go:build testhooks

package issuelists_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func projectListStatement(sql string) string {
	trimmed := strings.TrimSpace(sql)
	switch {
	case sql == apiaccess.ProjectListQueryForTest:
		return "v1 project list"
	case strings.HasPrefix(trimmed, "select count(*) from projects p"):
		return "v2 project count"
	case strings.Contains(trimmed, "from projects p") && strings.HasSuffix(trimmed, "limit $2 offset $3"):
		return "v2 project page"
	}
	return ""
}

// The restricted viewer is a signed-in member who may not see a private project: neither list serves a
// restricted member, and for this viewer each statement of the lists filters the projects by access.
func TestTheProjectListsRunNoSubqueryPerProjectForARestrictedViewer(t *testing.T) {
	t.Parallel()
	plain, sent := storetest.Open(t), &storetest.SentStatements{}
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Store: storetest.SentStore(t, plain, sent)})
	const reader = apitest.AccessFull
	for _, key := range []string{"PRIVATE", "PUBLIC", "SHARED"} {
		f.Project(t, key)
	}
	apitest.WantStatus(t, "list the reader on SHARED", f.Send(t, http.MethodPut,
		"/api/v2/projects/SHARED/access/persons/"+reader, nil, apitest.AccessOwner), http.StatusOK)
	f.MakePrivate(t, "PRIVATE")
	f.MakePrivate(t, "SHARED")
	seen := []string{"PUBLIC", "SHARED"}

	type row struct {
		Key string `json:"key"`
	}
	keysOf := func(rows []row) []string {
		keys := make([]string, 0, len(rows))
		for _, row := range rows {
			keys = append(keys, row.Key)
		}
		return keys
	}
	sentOf := map[string]int{}
	read := func(target string) []row {
		t.Helper()
		before := sent.StatementCount()
		answer := apitest.WantStatus(t, "GET "+target, f.Send(t, http.MethodGet, target, nil, reader), http.StatusOK)
		for _, statement := range sent.StatementsSince(before) {
			name := projectListStatement(statement.SQL)
			if name == "" {
				continue
			}
			sentOf[name]++
			bound, _ := statement.Text(0)
			if viewer, err := access.ArgumentViewer([]byte(bound)); err != nil || access.SeesEveryRow(viewer) || slices.Contains(viewer.Sees, "PRIVATE") {
				t.Errorf("the %s ran for the viewer %s (%v), want a restricted viewer who may not see PRIVATE", name, bound, err)
			}
			plan, text := apitest.AnalyzeSent(t, plain, statement)
			for _, node := range plan.EveryNode() {
				if node.Relationship == "SubPlan" {
					t.Errorf("the %s runs %s (%s) as a subplan over %.0f loops for a restricted viewer who sees %d projects, want no read per project:\n%s",
						name, node.SubplanName, node.Name(), node.Loops, len(seen), text)
				}
				if node.RelationName == "asks" && node.Loops > 1 {
					t.Errorf("the %s reads asks at %s over %.0f loops for a restricted viewer, want one:\n%s", name, node.Name(), node.Loops, text)
				}
			}
		}
		if strings.HasPrefix(target, "/api/v1/") {
			return apitest.DecodeBody[[]row](t, answer)
		}
		page := apitest.DecodeBody[struct {
			Items []row `json:"items"`
			Total int   `json:"total"`
		}](t, answer)
		if page.Total != len(seen) {
			t.Errorf("GET %s answers a total of %d, want %d", target, page.Total, len(seen))
		}
		return page.Items
	}

	for _, target := range []string{"/api/v1/projects", "/api/v2/projects"} {
		if keys := keysOf(read(target)); !slices.Equal(keys, seen) {
			t.Errorf("GET %s answers %v, want %v", target, keys, seen)
		}
	}
	for _, name := range []string{"v1 project list", "v2 project page", "v2 project count"} {
		if sentOf[name] != 1 {
			t.Errorf("the project lists sent the %s statement %d times, want once", name, sentOf[name])
		}
	}
}
