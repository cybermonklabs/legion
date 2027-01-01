//go:build testhooks

package ztester_test

import "github.com/sjawhar/envoy/internal/dispatch/api"

func init() {
	zOwnBeside = func(served *api.ServerForTest) { *api.ServerSearchBesideWaitForTest(served) = 0 }
}
