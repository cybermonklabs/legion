//go:build !race

package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

type routeXidWindowCase struct {
	name        string
	route       string
	ready       func(t *testing.T, base routeFixture) lockedItemWrite
	window      xidwindowtest.XidShape
	closedIssue bool
}

var routeXidWindowTable = slices.Concat(documentRouteXidWindows, issueRouteXidWindows, messageRouteXidWindows)

// TestXidWindowRouteTable measures every row of routeXidWindowTable.
//
//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process (XidTracer.Measure fails in a parallel test, or in a subtest of one).
func TestXidWindowRouteTable(t *testing.T) {
	for _, row := range routeXidWindowTable {
		t.Run(row.name, func(t *testing.T) { measureRouteXidWindow(t, row) })
	}
}

func measureRouteXidWindow(t *testing.T, row routeXidWindowCase) {
	t.Helper()
	tracer := xidwindowtest.NewXidTracer()
	spec, _ := xidSpec(1)
	write := row.ready(t, routeFixture{options: testServerOptions{tracer: tracer}, spec: spec})
	awaitQuietDatabase(t, write.database, !row.closedIssue)
	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		write.server.ServeHTTP(w, r.WithContext(xidwindowtest.MarkXid(r.Context())))
	})
	var answer *httptest.ResponseRecorder
	report := tracer.Measure(t, write.database.Pool, func() { answer = write.send(marked) })
	write.answered(t, answer)
	t.Logf("route %s", row.route)
	xidwindowtest.AssertXidWindows(t, report, row.window)
}
