//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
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
// reaches has to be one that its drive expects to be refused with 403. The table holds no handler of an operation, so the
// server itself answers that read, and ownStatements takes off what the layers run.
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
		reached, operation := false, route.Ref.NamesOperation()
		requireNone := func(statements []apitest.DrivenStatement) {
			for _, statement := range statements {
				if statement.Sql != access.VisibleProjectsSQL {
					t.Errorf("%s answers from memory (%s), but its handler ran %.200s", name, drive.FromMemory, strings.Join(strings.Fields(statement.Sql), " "))
				}
			}
		}
		chain := testserver.ChainOf(t, served, table, route, func(w http.ResponseWriter, r *http.Request) {
			reached = true
			if operation {
				return
			}
			from := world.Tracer.Count()
			route.Handler(w, r)
			requireNone(world.Tracer.Since(from))
		})
		target := world.Fill(t, testserver.DriveAt(t, table, route, drive).Target)
		for _, sender := range senders {
			send := func(to http.Handler) (statements []apitest.DrivenStatement, status int) {
				response := httptest.NewRecorder()
				statements = world.Tracer.Window(t, name+" as "+sender.Who, func() { to.ServeHTTP(response, sender.Request(t, target)) })
				return statements, response.Code
			}
			layers, _ := send(chain)
			if !operation {
				continue
			}
			first, status := send(api.ServerMountedForTest(served))
			second, _ := send(api.ServerMountedForTest(served))
			if want := max(drive.Status, http.StatusOK); status != want {
				t.Errorf("%s as %s answered %d, want %d", name, sender.Who, status, want)
			}
			requireNone(ownStatements(layers, first, second))
		}
		if !reached && drive.Status != http.StatusForbidden {
			t.Errorf("no request reached the handler of %s, so nothing shows that it runs no statement", name)
		}
		t.Logf("%s: its handler was reached: %t", name, reached)
	}
}

// ownStatements is what the handler of an operation runs: each statement that the server runs for both of two requests and more
// often than the layers alone run it for one. A layer reads its caller again once the last read of them is too old
// (identity.IdentityCacheTTL), which is for one of the two requests at most.
func ownStatements(layers, first, second []apitest.DrivenStatement) []apitest.DrivenStatement {
	times := func(sql string, in []apitest.DrivenStatement) (ran int) {
		for _, statement := range in {
			if statement.Sql == sql {
				ran++
			}
		}
		return ran
	}
	return slices.DeleteFunc(slices.Clone(first), func(statement apitest.DrivenStatement) bool {
		return min(times(statement.Sql, first), times(statement.Sql, second)) <= times(statement.Sql, layers)
	})
}
