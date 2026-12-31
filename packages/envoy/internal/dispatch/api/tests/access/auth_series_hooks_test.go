//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func issueTreeNeedsCreatableSince(t *testing.T) int {
	t.Helper()
	var shipped pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &shipped); err != nil {
		t.Fatal(err)
	}
	creates := 0
	for _, typ := range shipped.Types {
		if needs, declared := typ.Attributes.Lookup("needs"); typ.Name == "plan_task" && declared {
			creates = needs.IssueTreeCreatableSince
		}
	}
	if creates <= pmdoc.BuiltSchemaVersion() {
		t.Fatalf("plan_task.needs creates issue-tree needs from %d, want a version above this build's %d", creates, pmdoc.BuiltSchemaVersion())
	}
	return creates
}

// A document write that names a block of another document by its qualified address reads its
// writer's grants inside the write's transaction (refs.BlockTargets), in a package that knows no
// timer. That read is in the write's one observation, and the read of the named blocks after it,
// which those grants bound, is not. Each row holds one of the two, as the transaction sends it: the
// route's gates read the same grants before the transaction begins, so no table's lock holds the
// one read alone. The other row's bound is the time the write took less that hold.
//
// Control: Resolve that calls no hook is observed under the hold in the first row, still once.
//
//nolint:paralleltest // it swaps pmdoc's schema manifest (pmdoc.SetBlockSchemaForTest), since this build's introduces no qualified need.
func TestADocumentWritesReadOfItsWritersGrantsIsInItsObservedAuthTime(t *testing.T) {
	for _, row := range []struct {
		name, matches string
		access        bool
	}{
		{"the writer's grants", access.VisibleProjectsSQL, true},
		{"the blocks the write names", "membership as materialized", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			held := apitest.NewHeldStatement(t, row.matches)
			held.When = func(_ context.Context, conn *pgx.Conn) bool { return conn.PgConn().TxStatus() == 'T' }
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry, Tracer: held, Settle: time.Hour})
			apitest.CreateReferenceAPIProject(t, handler, "CORE")
			parent := apitest.CreateSpecIssue(t, handler, "CORE", "# Scope")
			child := apitest.CreateChildIssue(t, handler, "CORE", parent.Key, "# Part")
			for _, issue := range []model.Issue{parent, child} {
				path := "/api/v1/issues/" + issue.Key + "/artifacts"
				if response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
					"name": "plan.md", "precondition": apitest.UploadBaseNamed(t, handler, path, "plan.md"),
					"content": ":::plan_task{#build}\nBuild the part.\n:::\n",
				}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("seed %s's plan: %d %s", issue.Key, response.Code, response.Body.String())
				}
			}
			var writer pmdoc.BlockSchema
			if err := json.Unmarshal(apitest.ManifestAsOf(t, issueTreeNeedsCreatableSince(t)), &writer); err != nil {
				t.Fatal(err)
			}
			restore, err := pmdoc.SetBlockSchemaForTest(writer)
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+parent.Key+"/artifacts/plan-md/edits", map[string]any{
				"summary": "Add a task", "delete_count": 0,
				"ops": []map[string]any{{"op": "insert", "after": "end",
					"markdown": ":::plan_task{#after-build needs=\"dispatch://" + child.Key + "/artifact/plan-md#b-build\"}\nUse the build.\n:::\n"}},
			}, "alice")
			before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)

			held.Armed.Store(true)
			began := time.Now()
			answered := apitest.StartResultRequest(handler, request)
			testwait.Receive(t, "the write's transaction to read "+row.name, held.Reached)
			testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			held.Let()
			if response := testwait.Receive(t, "the write's answer", answered); response.Code != http.StatusOK {
				t.Fatalf("the write naming %s's block: %d %s, want 200", child.Key, response.Code, response.Body.String())
			}
			took := time.Since(began)
			testserver.RequireAuthMoved(t, "the write", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
			observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent
			if row.access && observed < apitest.AccessHeld.Seconds() {
				t.Errorf("observed %.3f s, want at least the %s the test held the read", observed, apitest.AccessHeld)
			}
			if !row.access && observed > (took-apitest.AccessHeld).Seconds() {
				t.Errorf("observed %.3f s, want no more than the %s the write took without the read the test held", observed, took-apitest.AccessHeld)
			}
		})
	}
}
