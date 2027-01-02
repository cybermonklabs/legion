package refs

import "context"

type Pending interface {
	PendingIssue(key string) bool
	PendingArtifact(refKey string) (id, ref string, ok bool)
	PendingMarkdown(artifactID string) (string, bool)
	PendingBlockAsks(artifactID string) []PendingBlockAsk
	PendingAsk(id string) (PendingBlockAsk, bool)
	// PendingCopies answers, by block id, the ask that each question block of the pending version was copied from,
	// and "" for a block that is no copy.
	PendingCopies(artifactID string) map[string]string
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
