//go:build testhooks

package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

// These names go when their last user names them in platform/routing.
type (
	ReadWritesForTest         = routing.ReadWrites
	RequestPartForTest        = routing.RequestPart
	RouteIndexPositionForTest = routing.RouteIndexPosition
)

const (
	DocumentOwnerNoneForTest = routing.DocumentOwnerNone
	IncludedPageMaxForTest   = routing.IncludedPageMax
)
