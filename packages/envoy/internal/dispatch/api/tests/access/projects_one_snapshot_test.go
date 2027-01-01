//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheListOfProjectsHoldsOneSnapshotForTheAccessAndTheRows(t *testing.T) {
	t.Parallel()
	for _, moment := range []struct {
		name, after string
		private     bool
		want        []string
	}{
		{"a project turns private after the read of the access", access.Marker + "VisibleProjectsSQL", true, []string{"GOES", "STAYS"}},
		{"a project goes after the count", "select count(*) from projects p", false, []string{"GOES", "STAYS", "TURNS"}},
	} {
		t.Run(moment.name, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(moment.after)
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, "STAYS", "TURNS")
			apitest.SeedExec(t, database, "create a project that nothing refers to", `insert into projects (key, name, default_assignee) values ('GOES', 'Goes', 'alice')`)
			commits.Arm(func() {
				if moment.private {
					testserver.MakeProjectPrivate(t, database, deps, "TURNS")
					return
				}
				apitest.SeedExec(t, database, "remove a project", `delete from projects where key = 'GOES'`)
			})
			response := apitest.DispatchRequest(t, reader, http.MethodGet, "/api/v2/projects", nil, "bob")
			if !commits.Fired() {
				t.Fatal("nothing was committed between two reads of the request")
			}
			apitest.RequireTaken(t, "a person reads the list", response, http.StatusOK)
			page := apitest.DecodeBody[struct {
				Items []struct {
					Key string `json:"key"`
				} `json:"items"`
				Total int `json:"total"`
			}](t, response)
			var keys []string
			for _, project := range page.Items {
				keys = append(keys, project.Key)
			}
			if !slices.Equal(keys, moment.want) || page.Total != len(moment.want) {
				t.Errorf("the list holds %v and a total of %d, want %v and their number", keys, page.Total, moment.want)
			}
		})
	}
}
