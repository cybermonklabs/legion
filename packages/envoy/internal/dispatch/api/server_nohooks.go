//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// EveryRouteDeps are the dependencies of a server that serves every route this build has, which
// holds no test hook.
func EveryRouteDeps() core.Deps { return core.Deps{} }

func (*server) wireDeliveryCommitHook() {}
