//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func everyRouteDeps() core.Deps { return core.Deps{} }

func (*server) wireDeliveryCommitHook() {}
