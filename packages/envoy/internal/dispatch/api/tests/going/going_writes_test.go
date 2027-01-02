//go:build testhooks

package going_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// TestNoBoundGoingWriteIsUnservedOrLeftOut holds the going catalogue's table to the composed
// server, every module's: each row names a route the server serves at /api/v2, the declaration of
// that route states no reason why the catalogue leaves it out (GoingExempt), and no row binds a
// tool the catalogue leaves out on purpose, whose exclusion stands.
func TestNoBoundGoingWriteIsUnservedOrLeftOut(t *testing.T) {
	t.Parallel()
	exemptions := map[string]string{}
	for _, route := range apptest.New(t, apptest.WithoutTestHooks()).Composed {
		exemptions[route.Key()] = core.RouteRouteForTest(&route.Route).GoingExempt
	}
	for tool, rows := range goingtools.WritesV2() {
		if slices.ContainsFunc(going.GoingToolsLeftOutForTest, func(left struct{ Tool, Reason string }) bool { return left.Tool == tool }) {
			t.Errorf("the table holds %s, and the catalogue leaves the tool out", tool)
		}
		for _, row := range rows {
			write, _, _ := strings.Cut(row.Method+" "+row.Pattern, "?")
			switch exempt, served := exemptions[write]; {
			case !served:
				t.Errorf("%s binds %s, which the composed server does not serve", tool, write)
			case exempt != "":
				t.Errorf("%s binds %s, whose declaration states the going exemption %q", tool, write, exempt)
			}
		}
	}
}
