package indexupkeep

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// Run makes the upkeep's leased passes. A stub: the tests beside it fail against it.
func (u *Upkeep) Run(ctx context.Context, leases duty.Leases) {}

// Pass is one pass of the upkeep. A stub: the tests beside it fail against it.
func (u *Upkeep) Pass(ctx context.Context) {}
