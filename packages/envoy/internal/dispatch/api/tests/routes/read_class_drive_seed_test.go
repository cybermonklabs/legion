//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func newDriveWorld(t *testing.T, inventory routeInventory) *testserver.DriveWorld {
	t.Helper()
	world := testserver.NewDriveRigServing(t, inventory.register)
	world.Rows = testserver.GetRowsOf(inventory.routes)
	world.Seed(t)
	world.SeedReportReads(t)
	world.SeedWorkflowReads(t)
	world.SeedOutsideGrantRead(t)
	testserver.AwaitSettledDocuments(t, world.Raw)
	world.As(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	testserver.AwaitSettledDocuments(t, world.Raw)
	apitest.DrainSearchItems(t, t.Context(), world.Raw)
	world.Tracer.Checked = world.Tracer.Count()
	world.Tracer.CheckGaps = true
	return world
}
