// Package relay stands in for a package that hands a callback on to another package's
// constructor.
package relay

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/lane"
)

// Forward is the package's first function, as lane.New, which it hands send, is lane's.
func Forward(send func(ctx context.Context) error) *lane.Lane {
	return lane.New(send)
}
