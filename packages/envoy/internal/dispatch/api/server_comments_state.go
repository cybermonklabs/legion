package api

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// serverCommentsState holds comment-write and comment-delivery state.
type serverCommentsState struct {
	// beforeDeliveryCommit is the seam of a write that makes a delivery: such a write runs it once
	// its write batch has run and before its transaction commits - a write through the document
	// ledger as a step registered to follow its writes (docs.Ledger.AfterWrites), one through
	// store.RunWrite after RunWrite returns and before tx.Commit - with that transaction, which
	// it may query, and the write (deliveryWrite). Its error stands in for the commit failing, so
	// the route answers it and rolls the write back. Only a test sets it: it is how a case reads
	// what a write holds in its transaction before the commit (its events, its delivery
	// intents), holds the write open there, ends it in a rollback, or kills the process there.
	beforeDeliveryCommit func(ctx context.Context, tx pgx.Tx, write deliveryWrite) error
	// afterDeliveryCommit is the seam of a write whose request waits for the relay's outcome of
	// the attempt it opened (a message's create to a target, a Retry of a mention or of a
	// message): such a write runs it once its transaction has committed and before its wait
	// begins, with the write. Only a test sets it: it is how a case has the relay settle the
	// attempt before the request first reads it.
	afterDeliveryCommit func(ctx context.Context, write deliveryWrite)
	// settleNotices holds this process's requests waiting for the relay to settle the delivery
	// intent their write committed (delivery_intent_wait.go), and register registers its
	// dispatch_delivery_settled handler on Deps.Notices. Nil on a server with no hub, whose
	// requests answer the attempt their write committed and wait for nothing.
	settleNotices *settleNotices
	// commentListBounds replaces what one transaction or statement of a kept comment list's update
	// reads at most (updateBounds); zero bounds, which every server the deployment builds holds,
	// keep their defaults. Only a test sets it, so a list of a few comments reads in slices.
	commentListBounds commentListUpdateBounds
	// afterCommentListSnapshot runs in a kept comment list's update once its snapshot's
	// transaction has committed and before it reads the slices left to it (readCommentListUpdate);
	// nil, which every server the deployment builds leaves it, runs nothing. Only a test sets it,
	// to write the list between the snapshot and the slices.
	afterCommentListSnapshot func()
}

// deliveryWrite is a write that makes a delivery, as its seams name it (server.beforeDeliveryCommit,
// server.afterDeliveryCommit): the kind of its post (model.IntentPostComment and its kin), the
// post it wrote - the comment, the message, the broadcast - and the delivery intents it committed
// in its transaction, by id.
type deliveryWrite struct {
	PostKind  string
	PostID    string
	IntentIDs []string
}
