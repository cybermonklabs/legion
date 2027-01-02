//go:build testhooks

package routes_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestAReadFromMemoryRunsNoStatement sends each read whose drive says that it answers FromMemory. The other tests of the drives
// excuse such a read from the statement that they want of every other one, so here its handler has to run none, on any pool.
// The layers in front of the handler read the caller and what they see, and their statements don't count. A read whose
// handler no request reaches has to be one that its drive expects to be refused.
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
			r, _, _, err := served.RequestViewerOf(r)
			if err != nil && !errors.Is(err, core.ErrNoAdmittedCaller) {
				t.Errorf("read the caller of %s: %v", name, err)
			}
			from := world.Tracer.Count()
			route.Handler(w, r)
			for _, statement := range world.Tracer.Since(from) {
				if statement.Marked {
					t.Errorf("%s answers from memory (%s), but its handler ran %.200s", name, drive.FromMemory, strings.Join(strings.Fields(statement.Sql), " "))
				}
			}
		})
		target := world.Fill(t, testserver.DriveAt(t, table, route, drive).Target)
		for _, sender := range senders {
			world.Tracer.Window(t, name+" as "+sender.Who, func() {
				chain.ServeHTTP(httptest.NewRecorder(), sender.Request(t, target))
			})
		}
		if !reached && drive.Status < http.StatusBadRequest {
			t.Errorf("no request reached the handler of %s, so nothing shows that it runs no statement", name)
		}
		t.Logf("%s: its handler was reached: %t", name, reached)
	}
}
