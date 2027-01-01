//go:build testhooks

package issues_test

import (
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func newStoredTextWorld(t *testing.T) *testserver.DriveWorld {
	t.Helper()
	world := testserver.NewDriveRig(t)
	world.Seed(t)
	world.SeedReportReads(t)
	world.SeedWorkflowReads(t)
	world.SeedWorkflowStoredTexts(t)
	world.SeedPlanStoredTexts(t)
	world.SeedStoredTexts(t)
	run, err := api.ServerRecordGoingRequestForTest(world.Rig.Served, t.Context(), model.Actor{Kind: "user", ID: apitest.DrivePerson}, "",
		"Which ledger does the **page** draw its rows from?")
	if err != nil {
		t.Fatalf("seed a command-bar run, whose node carries its words: %v", err)
	}
	world.Values["runRef"] = url.QueryEscape("dispatch://interaction/" + run.ID)
	testserver.AwaitSettledDocuments(t, world.Raw)
	apitest.DrainSearchItems(t, t.Context(), world.Raw)
	return world
}
