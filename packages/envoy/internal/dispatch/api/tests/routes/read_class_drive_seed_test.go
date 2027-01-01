//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func newDriveWorld(t *testing.T) *testserver.DriveWorld {
	t.Helper()
	began := time.Now()
	probe := func(step string) { t.Logf("PROBE drive world %s at %.2f s", step, time.Since(began).Seconds()) }
	world := testserver.NewDriveRigServing(t, apptest.RegisterModules)
	probe("rig")
	world.Seed(t)
	probe("seed")
	world.SeedReportReads(t)
	probe("report reads")
	world.SeedWorkflowReads(t)
	probe("workflow reads")
	world.SeedOutsideGrantRead(t)
	probe("outside grant")
	testserver.AwaitSettledDocuments(t, world.Raw)
	world.As(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	testserver.AwaitSettledDocuments(t, world.Raw)
	probe("settled")
	apitest.DrainSearchItems(t, t.Context(), world.Raw)
	probe("drained")
	world.Tracer.Checked = world.Tracer.Count()
	world.Tracer.CheckGaps = true
	return world
}
