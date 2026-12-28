//go:build !testhooks

package apptest

import "github.com/sjawhar/envoy/internal/dispatch/api"

func testHooks(bool) api.TestHooks { return api.TestHooks{} }
