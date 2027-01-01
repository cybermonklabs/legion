//go:build testhooks

package routes_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// The numbered tests send a case at its old address alone while the server still has that one
// (core.RoutesAndEntries), so here the table of the walk leaves the old address out.
func TestAKeyedWriteLandsOnceAtItsNewAddressWhileItsOldOneStands(t *testing.T) {
	t.Parallel()
	whole := productKeyedTable(t)
	replaced := map[string]string{
		"POST /api/v2/handoffs": "POST /api/v2/issues/{key}/handoffs",
	}
	for _, address := range slices.Sorted(maps.Keys(replaced)) {
		t.Run(address, func(t *testing.T) {
			old := replaced[address]
			atOld := func(route core.ApiRouteForTest) bool { return apptest.RouteName(route) == old }
			table := whole
			table.served = slices.DeleteFunc(slices.Clone(whole.served), atOld)
			if len(table.served) != len(whole.served)-1 {
				t.Fatalf("the server has no %s any more: its case is in the numbered tests, so take it out here", old)
			}
			routes := table.routes(func(route core.ApiRouteForTest) bool { return keyedWrite(route) && atOld(route) })
			if len(routes) != 1 {
				t.Fatalf("the walk takes %q for %s, want its one case, %s", routeNames(routes), address, old)
			}
			plain, twin, failing := &keyedServers{}, &keyedServers{}, &keyedServers{}
			sent, err := holdToOneLanding(t, routes[0], table.inputs(t, routes, plain, twin, failing)[old], plain, twin, failing, t.Errorf)
			if err != nil {
				t.Fatal(err)
			}
			if step := "the tour's " + address; !slices.Contains(sent, step) {
				t.Errorf("the walk sends %q, want %q among them", sent, step)
			}
		})
	}
}
