package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type Pending interface {
	PendingIssue(key string) bool
	PendingArtifact(refKey string) (id, ref string, ok bool)
	PendingMarkdown(artifactID string) (string, bool)
	PendingQuestionBlocks(artifactID string) ([]pmdoc.QuestionBlock, bool)
	PendingBlockAsks(artifactID string) []PendingBlockAsk
	PendingAsk(id string) (PendingBlockAsk, bool)
}

type PendingBlockAsk struct {
	BlockID    string
	ID         string
	IssueKey   *string
	ArtifactID *string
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
