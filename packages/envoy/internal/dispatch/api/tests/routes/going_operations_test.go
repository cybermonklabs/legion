//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestTheV2GoingTableHoldsWhereAModuleServesItsRoutes: the /api/v2 going catalogue builds on the
// composed routes where a module serves routes that the table names
// (theV2GoingTableIsTheSuccessorsOfTheV1Table).
//
//nolint:paralleltest // it changes rows of the going table (MoveGoingRoutes), which every server of the process reads as it starts.
func TestTheV2GoingTableHoldsWhereAModuleServesItsRoutes(t *testing.T) {
	bindings, rows := testserver.MoveGoingRoutes(t)
	TheV2GoingTableIsTheSuccessorsOfTheV1Table(t, apptest.Composed(t, apptest.Replacing(bindings, rows...)))
}
