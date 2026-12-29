package people

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock"
)

// Follower keeps the applied list that of Dispatch.
type Follower struct {
	Store Store
	Keys  accesswire.Keys
	Ask   func(ctx context.Context, question accesswire.Question) (accesswire.Answer, error)
	Clock clock.Clock
	Log   *slog.Logger
}

// Run follows Dispatch until ctx ends.
func (f *Follower) Run(ctx context.Context) { <-ctx.Done() }
