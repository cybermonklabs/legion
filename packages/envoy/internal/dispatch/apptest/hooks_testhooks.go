//go:build testhooks

package apptest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func testHooks(on bool) core.TestHooks { return core.TestHooks{Enabled: on} }
