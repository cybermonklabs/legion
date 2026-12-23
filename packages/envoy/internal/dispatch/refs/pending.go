package refs

import "context"

// Pending is what one transaction's write phase writes and no read of it can answer yet
// (INFRA-636: a route decides everything in its read phase and sends every statement at Commit).
// A write that indexes text naming a row it creates in the same transaction - the issue it opens,
// the document it seeds, the ask settlement makes for a new question block, the version it writes
// over a document - answers for that row here, so the reference resolves exactly as it will once
// the batch has run. It is the ledger's overlays read from this side: docs.Ledger is the one
// implementation, and the context a transaction queues its writes on is the context its reads
// run under (docs.withLedger): a write registers a row it queues in one place, and every read
// of that transaction answers for it. The callers that hand a ledger over as an argument
// rather than on a context take their reading context from it (docs.Ledger.ReadContext), so
// the contract holds whichever context a route passes its indexing helpers.
//
// A read with no pending rows - a read-only route, a background pass, a transaction that joined
// no ledger - sees none of this and reads the stored rows alone.
type Pending interface {
	PendingIssue(key string) bool
	PendingArtifact(refKey string) (id, ref string, ok bool)
	PendingMarkdown(artifactID string) (string, bool)
	PendingBlockAsks(artifactID string) []PendingBlockAsk
	PendingAsk(id string) (PendingBlockAsk, bool)
}

// PendingBlockAsk is one question block's ask whose row a transaction has queued, named by the
// columns its readers read of it: the block it is the ask of, its id, the issue it is on, and
// the document that owns it where no issue does (resolveAskTargets, QuestionMap). IssueKey and
// ArtifactID are the owner columns of the row, one of them nil as the stored row has them.
type PendingBlockAsk struct {
	BlockID    string
	ID         string
	IssueKey   *string
	ArtifactID *string
}

type pendingContextKey struct{}

// WithPending marks ctx with the rows pending writes, so every reference read made under it
// answers for the rows this transaction has queued as well as for the stored ones. A nil pending
// leaves ctx as it is.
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
