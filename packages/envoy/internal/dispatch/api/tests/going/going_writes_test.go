//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestNoBoundGoingWriteIsUnservedOrLeftOut holds the going catalogue's table to the composed
// server, every module's: each row names a route the server serves at /api/v2, the declaration of
// that route states no reason why the catalogue leaves it out (GoingExempt), and no row binds a
// tool the catalogue leaves out on purpose, whose exclusion stands.
func TestNoBoundGoingWriteIsUnservedOrLeftOut(t *testing.T) {
	t.Parallel()
	for _, fault := range boundGoingWriteFaults(apptest.New(t, apptest.WithoutTestHooks()).Composed, goingtools.WritesV2()) {
		t.Error(fault)
	}
}

func TestNoToolIsBoundToAnOperationThatStatesAGoingExemption(t *testing.T) {
	t.Parallel()
	const reason = "only the signed-in person paints"
	paint := testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
		operation.Policy.Versions, operation.Policy.GoingExempt = routing.OnlyV2, reason
	})
	composition := app.Build(append(app.Modules(), apptest.Serving("scratch", routing.Bind(paint, testserver.Paints, routing.Hooks{}))), core.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the operation: %s", strings.Join(composition.Faults, "; "))
	}
	bound := map[string][]goingtools.Route{"made-up-tool": {{Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/paints"}}}
	want := []string{fmt.Sprintf("made-up-tool binds POST /api/v2/projects/{key}/paints, whose declaration states the going exemption %q", reason)}
	if got := boundGoingWriteFaults(composition.Routes, bound); !slices.Equal(got, want) {
		t.Errorf("a tool bound to an exempt operation gives %q, want %q", got, want)
	}
}

func boundGoingWriteFaults(composed []app.ComposedRoute, table map[string][]goingtools.Route) []string {
	exemptions := map[string]string{}
	for _, route := range composed {
		exemptions[route.Key()] = core.RouteRouteForTest(&route.Route).GoingExempt
	}
	var faults []string
	for tool, rows := range table {
		if slices.ContainsFunc(going.GoingToolsLeftOutForTest, func(left struct{ Tool, Reason string }) bool { return left.Tool == tool }) {
			faults = append(faults, fmt.Sprintf("the table holds %s, and the catalogue leaves the tool out", tool))
		}
		for _, row := range rows {
			write := row.Method + " " + row.Pattern
			switch exempt, served := exemptions[write]; {
			case !served:
				faults = append(faults, fmt.Sprintf("%s binds %s, which the composed server does not serve", tool, write))
			case exempt != "":
				faults = append(faults, fmt.Sprintf("%s binds %s, whose declaration states the going exemption %q", tool, write, exempt))
			}
		}
	}
	return faults
}
