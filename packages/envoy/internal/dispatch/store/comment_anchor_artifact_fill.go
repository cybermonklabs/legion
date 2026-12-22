package store

import "context"

// CommentAnchorArtifactFillBatch is how many anchored comments of issues one batch of
// comment_anchor_artifacts' fill passes (comment_anchor_artifacts_fill_batch, migration
// 20261218171514). A batch holds those comments' rows `for share` until it commits, so a write of
// one of them waits for one batch alone.
const CommentAnchorArtifactFillBatch = 1000

// FillCommentAnchorArtifacts fills comment_anchor_artifacts for the comments stored before its
// triggers went live (migration 20261218171513), and answers how many comments it passed. The
// release pass comment-anchor-artifacts-fill runs it after the migrations and before the release
// serves (cmd/dispatch/release_passes.go):
// GET /api/v2/issues/{key}/comments?artifact= reads that table alone, so a process serving with it
// unfilled would answer the list without the comments stored before this release.
//
// A fill already finished costs one read of an empty cursor table: the last batch deleted the row
// 20261218171514 inserts. Otherwise it loops, each batch one statement and so one short
// transaction that passes the next CommentAnchorArtifactFillBatch anchored comments of issues by
// keyset and commits. Each batch writes a comment's row from the comment as it stands once the
// batch holds it, and only where the table does not hold that row as it is, so a row the triggers
// wrote while the fill runs is left as they left it, and two processes filling at once take
// different batches (the cursor row is read `for update`).
func (s *Store) FillCommentAnchorArtifacts(ctx context.Context) (int64, error) {
	return s.fillInBatches(ctx, `comment_anchor_artifacts_fill_batch`, CommentAnchorArtifactFillBatch, "comment_anchor_artifacts", "comments", "passed")
}
