//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func everyRouteDeps() core.Deps { return core.Deps{} }

func (*server) wireDeliveryCommitHook() {}

func (*server) refuseUnmountedTestRouteHooks([]core.ApiRoute) {}
