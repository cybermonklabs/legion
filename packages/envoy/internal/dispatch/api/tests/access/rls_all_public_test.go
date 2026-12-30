//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func newAllPublicPair(t *testing.T, world *testserver.DriveWorld) testserver.AllPublicPair {
	t.Helper()
	return testserver.NewAllPublicPairOn(t, world.Rig.Deps, world.Raw)
}

func TestAllPublicDeploymentUnchanged(t *testing.T) {
	t.Parallel()
	world := testserver.NewDriveWorld(t)
	writer := world.BrokerSend("the drive's writing token", world.Writer)
	pair := newAllPublicPair(t, world)
	drives := maps.Clone(testserver.ReadRowDrives)
	maps.Copy(drives, apitest.GetWriteDrives)
	var names []string
	for _, route := range api.ServerRoutesForTest(pair.Request.Served) {
		if route.Method != http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		if _, driven := drives[name]; !driven {
			t.Errorf("%s has no drive in readRowDrives or getWriteDrives", name)
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		t.Fatal("the server mounts no GET row with a drive")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			drive := drives[name]
			target := world.Fill(t, drive.Target)
			caller := writer
			if drive.ProvenDaemon {
				caller = world.OutsideGrantPair[1]
			}
			baseline := pair.Owner.Serve(t, caller.Request(t, target))
			pair.Owner.AwaitWork(t)
			request := pair.Request.Serve(t, caller.Request(t, target))
			pair.Request.AwaitWork(t)
			if want := max(drive.Status, http.StatusOK); baseline.Code != want {
				t.Fatalf("%s: current-source owner arm answered %d %s, want %d", target, baseline.Code, apitest.CutBody(baseline.Body.String()), want)
			}
			if difference := apitest.AllPublicDifference(request, baseline, drive.Volatile); difference != "" {
				t.Error(difference)
			}
		})
	}
	t.Logf("compared all %d GET rows for current-source owner/request RLS parity; this is not an earlier-source compatibility oracle", len(names))
}
