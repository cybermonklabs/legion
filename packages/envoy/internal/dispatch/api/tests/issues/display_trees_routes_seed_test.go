//go:build testhooks

package issues_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func newStoredTextWorld(t *testing.T) *testserver.DriveWorld {
	t.Helper()
	world := testserver.NewDriveRigServing(t, apptest.RegisterModules)
	world.Seed(t)
	world.SeedWorkflowReads(t)
	world.SeedWorkflowStoredTexts(t)
	world.SeedStoredTexts(t)
	testserver.AwaitSettledDocuments(t, world.Raw)
	apitest.DrainSearchItems(t, t.Context(), world.Raw)
	return world
}
