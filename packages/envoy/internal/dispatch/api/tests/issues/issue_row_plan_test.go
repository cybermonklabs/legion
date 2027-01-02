//go:build testhooks

package issues_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheIssueReadPlansItsRowOnceOnEachConnection: the issue read's row statement, the costliest
// of the read's statements to plan, runs its generic plan from its first run on a connection. So a
// connection that has not run it yet plans it once, not five times with its key and once more
// without it, as Postgres does before it keeps a statement's generic plan; and a read that lands
// on such a connection, as reads beside a server's background runs do, costs one plan (check
// c29). Both forms of the row, v1's and v2's with the issue's unmet blockers, are held.
func TestTheIssueReadPlansItsRowOnceOnEachConnection(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	fixture := testserver.BuildFullIssueRead(t, handler)
	deps.Store = storetest.SingleConnection(t, database)
	served := testserver.DirectServer(deps)
	const reads = 3
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		ctx := context.WithValue(t.Context(), core.MountKeyForTest{}, &core.Mount{Version: version})
		form := issuekit.IssueRowFormAt(ctx, true)
		for range reads {
			if _, err := api.ServerReadIssueForTest(served, ctx, model.Actor{}, fixture.Key, false, apiissues.EveryIssueReadPartForTest); err != nil {
				t.Fatalf("read %s on API v%d: %v", fixture.Key, version, err)
			}
		}
		var custom, generic int64
		if err := deps.Store.Pool.QueryRow(ctx, `select custom_plans, generic_plans from pg_prepared_statements where statement = $1`,
			issuekit.IssueRowStatements[form]).Scan(&custom, &generic); err != nil {
			t.Fatalf("read the plans of the row statement of API v%d's issue read: %v", version, err)
		}
		if custom != 0 || generic != reads {
			t.Errorf("API v%d's issue read ran its row statement %d times with a custom plan and %d with the generic plan over %d reads on one connection, want the generic plan each time",
				version, custom, generic, reads)
		}
	}
}
