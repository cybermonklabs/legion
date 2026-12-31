//go:build testhooks

package issues_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func newStoredTextWorld(t *testing.T) *testserver.DriveWorld {
	t.Helper()
	world := testserver.NewDriveRig(t)
	world.Seed(t)
	world.SeedWorkflowReads(t)
	world.SeedWorkflowStoredTexts(t)
	world.SeedStoredTexts(t)
	testserver.AwaitSettledDocuments(t, world.Raw)
	apitest.DrainSearchItems(t, t.Context(), world.Raw)
	return world
}
