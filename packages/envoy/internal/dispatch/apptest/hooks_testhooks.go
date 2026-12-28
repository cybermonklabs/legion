//go:build testhooks

package apptest

import "github.com/sjawhar/envoy/internal/dispatch/api"

func testHooks(on bool) api.TestHooks { return api.TestHooks{Enabled: on} }
