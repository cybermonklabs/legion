//go:build testhooks

package going_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/inventoryhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/inventoryops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func TestAScratchModuleRouteNeedsNoCentralList(t *testing.T) {
	t.Parallel()
	module := apptest.Serving(inventoryops.Module, inventoryhandlers.Bindings(nil, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "", false, nil },
	})...)
	t.Log("the inventory test called over the composed routes: TestEveryGoingWriteIsBoundOrExcluded")
	everyGoingWriteIsBoundOrExcluded(t, apptest.WithModule(module), apptest.WithSet(inventoryops.Operations))
}
