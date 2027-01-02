//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestAReadFromMemoryRunsNoStatement sends each read whose drive says that it answers FromMemory. The other tests of the drives
// excuse such a read from the statement that they want of every other one, so here its handler has to run none, on any pool and
// on any context. The one exception is the read of what the caller may see, which a handler off the request pool makes when it
// first asks. The layers in front of the handler make theirs before it, and those don't count. A read whose handler no request
// reaches has to be one that its drive expects to be refused with 403. The table holds no handler of a read on Huma: what that
// handler runs is what the mounted server runs beyond the layers.
func TestAReadFromMemoryRunsNoStatement(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	served := world.Rig.Served
	table := api.ServerRoutesForTest(served)
	senders := []apitest.DriveSend{
		world.BrokerSend("the machine login's token", world.Writer),
		testserver.PersonalSend("a person's token", world.PersonalWriter),
	}
	for _, route := range core.RoutesAndEntries(table) {
		name := apptest.RouteName(route)
		drive, driven := driveOf(name)
		if route.Method != http.MethodGet || route.AtSecondAddress() || !driven || drive.FromMemory == "" {
			continue
		}
		reached := false
		chain := testserver.ChainOf(t, served, table, route, func(w http.ResponseWriter, r *http.Request) {
			reached = true
			if route.HumaReads {
				return
			}
			from := world.Tracer.Count()
			route.Handler(w, r)
			for _, statement := range world.Tracer.Since(from) {
				if statement.Sql != access.VisibleProjectsSQL {
					t.Errorf("%s answers from memory (%s), but its handler ran %.200s", name, drive.FromMemory, strings.Join(strings.Fields(statement.Sql), " "))
				}
			}
		})
		target := world.Fill(t, testserver.DriveAt(t, table, route, drive).Target)
		for _, sender := range senders {
			world.Tracer.Window(t, name+" as "+sender.Who, func() {
				from := world.Tracer.Count()
				chain.ServeHTTP(httptest.NewRecorder(), sender.Request(t, target))
				if !route.HumaReads {
					return
				}
				ofLayers := map[string]bool{access.VisibleProjectsSQL: true}
				for _, statement := range world.Tracer.Since(from) {
					ofLayers[statement.Sql] = true
				}
				from = world.Tracer.Count()
				world.Rig.Handler.ServeHTTP(httptest.NewRecorder(), sender.Request(t, target))
				for _, statement := range world.Tracer.Since(from) {
					if !ofLayers[statement.Sql] {
						t.Errorf("%s answers from memory (%s), but beyond its layers the server ran %.200s", name, drive.FromMemory, strings.Join(strings.Fields(statement.Sql), " "))
					}
				}
			})
		}
		if !reached && drive.Status != http.StatusForbidden {
			t.Errorf("no request reached the handler of %s, so nothing shows that it runs no statement", name)
		}
		t.Logf("%s: its handler was reached: %t", name, reached)
	}
}
