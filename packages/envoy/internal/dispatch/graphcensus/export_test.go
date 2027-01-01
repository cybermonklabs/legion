package graphcensus

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ProjectComplete(ctx context.Context, q store.Queryer) ([]string, error) {
	return ProjectIncomplete(ctx, q, nil)
}
