package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type writersContextKey struct{}

// WithWriters names the writers of the text whose references a transaction counts as the server itself, which sees
// every item (CountedChanges). A request's own role shows it only what its caller may see, and it needs none.
func WithWriters(ctx context.Context, writers []model.Actor) context.Context {
	return context.WithValue(ctx, writersContextKey{}, writers)
}
