package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type Pending interface {
	PendingIssue(key string) bool
	PendingArtifact(refKey string) (id, ref, project string, ok bool)
	PendingMarkdown(artifactID string) (string, bool)
	PendingBlockAsks(artifactID string) []PendingBlockAsk
	PendingAsk(id string) (PendingBlockAsk, bool)
}

type PendingBlockAsk struct {
	BlockID    string
	ID         string
	IssueKey   *string
	ArtifactID *string
	Project    *string
}

type pendingContextKey struct{}

func WithPending(ctx context.Context, pending Pending) context.Context {
	if pending == nil {
		return ctx
	}
	return context.WithValue(ctx, pendingContextKey{}, pending)
}

func pendingOf(ctx context.Context) Pending {
	pending, _ := ctx.Value(pendingContextKey{}).(Pending)
	return pending
}

type writersContextKey struct{}

// WithWriters names the writers of the text whose references a transaction counts as the server itself, which sees
// every item (CountedChanges). A request needs none: CountedChanges asks the request's own role what its caller sees.
func WithWriters(ctx context.Context, writers []model.Actor) context.Context {
	return context.WithValue(ctx, writersContextKey{}, writers)
}

func writersOf(ctx context.Context) []model.Actor {
	writers, _ := ctx.Value(writersContextKey{}).([]model.Actor)
	return writers
}
