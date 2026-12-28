package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/roworders"
)

// TestARestampTakesRowsInTheOrderOfTheServersStatements: a table whose rows a statement of the server locks in an order,
// and that takes its keys from another table, is restamped in the same order, or the registry says why the two meet in
// one row at most.
func TestARestampTakesRowsInTheOrderOfTheServersStatements(t *testing.T) {
	t.Parallel()
	passes := func(parent, child string) bool {
		return RowSecurityClasses[parent].installed() && RowSecurityClasses[child].installed() && len(RowSecurityClasses.passesTo(parent, child)) != 0
	}
	names := slices.Sorted(maps.Keys(RowSecurityClasses))
	for table, orders := range roworders.Orders {
		class := RowSecurityClasses[table]
		if !class.installed() || !slices.ContainsFunc(names, func(parent string) bool { return passes(parent, table) }) {
			continue
		}
		ordered := class.OrdersRestamp || slices.ContainsFunc(names, func(child string) bool { return passes(table, child) })
		switch held := strings.Join(class.KeyOrder, ", "); {
		case ordered && !slices.Contains(orders, held):
			t.Errorf("a propagation locks rows of %s by %q, and the server's statements by %q: want one order", table, held, orders)
		case !ordered && class.MeetsInOneRow == "":
			t.Errorf("the server's statements lock rows of %s by %q, and a propagation writes them in no order: want OrdersRestamp, or MeetsInOneRow with the reason", table, orders)
		}
	}
	for _, name := range names {
		if class := RowSecurityClasses[name]; (class.OrdersRestamp || class.MeetsInOneRow != "") && roworders.Orders[name] == nil {
			t.Errorf("%s says how a propagation meets a statement that locks several of its rows, and roworders.Orders knows no such statement", name)
		}
	}
}
