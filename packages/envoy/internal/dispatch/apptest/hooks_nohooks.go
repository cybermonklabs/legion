//go:build !testhooks

package apptest

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func testHooks(bool) core.TestHooks { return core.TestHooks{} }
