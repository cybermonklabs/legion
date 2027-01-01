//go:build testhooks

package routes_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestScratchKeyedNames(t *testing.T) {
	table := productKeyedTable(t)
	cases := 0
	for at := range table.served {
		if table.served[at].HasCases() {
			cases++
		}
	}
	for class, of := range map[string]func(core.ApiRouteForTest) bool{"writes": keyedWrite, "computations": keyedComputation} {
		before := routeNames(slices.DeleteFunc(apptest.Table(false), func(route core.ApiRouteForTest) bool { return !of(route) }))
		after := routeNames(table.routes(of))
		slices.Sort(before)
		slices.Sort(after)
		t.Errorf("NAMES %s: %d before, %d after, the same names %t", class, len(before), len(after), slices.Equal(before, after))
	}
	t.Errorf("NAMES routes of the product with cases: %d of %d", cases, len(table.served))
}
