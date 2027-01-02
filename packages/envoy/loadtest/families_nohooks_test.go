//go:build !testhooks

package main

import dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"

// The production build compiles no test hook, so none of its mounts is one.
func testHookMounts() map[dispatchapi.MountedRoute]bool { return nil }
