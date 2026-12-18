package store

import "context"

// CommentAnchorArtifactFillBatch is how many comments one batch of comments.anchor_artifact_id's
// fill passes (comments_anchor_artifact_fill_batch, migration 20261218171514). It is small because
// a batch holds the rows it updates, and at its commit each list's comment_watermarks row, until
// it commits (that migration's comment): a comment write that meets either waits for one batch.
const CommentAnchorArtifactFillBatch = 500

// FillCommentAnchorArtifacts fills comments.anchor_artifact_id for the comments stored before its
// trigger went live (migration 20261218171513), and answers how many comments it passed. The boot
// runs it after the migrations and before the server listens (cmd/dispatch/startup_database.go):
// GET /api/v2/issues/{key}/comments?artifact= reads that column alone, so a process serving with
// it unfilled would answer the list without the comments stored before this release.
//
// A fill already finished costs one read of an empty cursor table: the last batch deleted the row
// 20261218171514 inserts. Otherwise it loops, each batch one statement and so one short
// transaction that passes the next CommentAnchorArtifactFillBatch comments by keyset and commits,
// so a comment's row lock is held for one batch alone and a concurrent write of it waits only for
// that batch. Each batch writes the value from the row it updates and only where it differs, so a
// row the trigger wrote while the fill runs is left as the trigger left it, and two processes
// filling at once take different batches (the cursor row is read `for update`).
func (s *Store) FillCommentAnchorArtifacts(ctx context.Context) (int64, error) {
	return s.fillInBatches(ctx, `comments_anchor_artifact_fill_batch`, CommentAnchorArtifactFillBatch, "comments.anchor_artifact_id", "comments", "passed")
}
