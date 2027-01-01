//go:build testhooks

package delivery_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func TestASaveStagesItsProjectOnceWhateverTheSettingSays(t *testing.T) {
	t.Parallel()
	for _, planned := range []bool{false, true} {
		t.Run(map[bool]string{false: "planned deliveries off", true: "planned deliveries on"}[planned], func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			if planned {
				apitest.EnablePlannedBlockerDelivery(t, database)
			}
			issue := apitest.RankOrderIssues(t, handler, database, "CORE", "m")[0]
			apitest.SeedExec(t, database, "the issue to do", `update issues set status = 'todo' where key = $1`, issue)
			revision := func() int64 {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/rank-order", nil, "alice")
				apitest.RequireTaken(t, "read the rank order of CORE", response, http.StatusOK)
				return apitest.DecodeBody[apiissues.ProjectRankOrderAnswerForTest](t, response).Revision
			}
			before := revision()
			apitest.PatchRankOrderIssue(t, handler, issue, map[string]any{"status": "in_progress"})
			waiting := apitest.CountRows(t, database, `select count(*) from delivery_rank_order_wakes where project_key = 'CORE'`)
			if after := revision(); waiting != 1 || after != before+1 {
				t.Errorf("the save staged %d rows and took the revision from %d to %d, want one row and one step", waiting, before, after)
			}
		})
	}
}
