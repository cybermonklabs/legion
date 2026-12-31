//go:build testhooks

package issues_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func newStoredTextWorld(t *testing.T, timings ...func(string, time.Time)) *testserver.DriveWorld {
	t.Helper()
	measure := func(phase string, start time.Time) {
		if len(timings) != 0 {
			timings[0](phase, start)
		}
	}
	start := time.Now()
	world := testserver.NewDriveRig(t)
	measure("fixture-rig", start)
	start = time.Now()
	world.Seed(t)
	measure("fixture-common", start)
	start = time.Now()
	world.SeedWorkflowReads(t)
	measure("fixture-workflow-reads", start)
	start = time.Now()
	world.SeedWorkflowStoredTexts(t)
	measure("fixture-workflow-text", start)
	start = time.Now()
	world.SeedStoredTexts(t)
	measure("fixture-stored-text", start)
	start = time.Now()
	testserver.AwaitSettledDocuments(t, world.Raw)
	measure("fixture-settle", start)
	start = time.Now()
	apitest.DrainSearchItems(t, t.Context(), world.Raw)
	measure("fixture-drain", start)
	return world
}
