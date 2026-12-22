package store

import (
	"context"
	"fmt"
)

// movedCommentVectorsOwed is true while a project's copies above the bound ($1) cannot be walked:
// its partition holds no valid index, or it is still in the default partition, which is never
// indexed.
var movedCommentVectorsOwed = `exists (
	select from (` + movedCommentVectorFacts(`select key from public.projects`, `$1 + 1`) + `) f(project, partition, copies, indexed)
	 where f.copies > $1 and not (f.partition is not null and f.indexed))`

// settleMovedEmbeddingsCopy sets embeddings_copy.done once the vector pass has recorded its end
// (ended) and no project above the bound ($1) is owed its index (movedCommentVectorsOwed), and
// answers done as the row then holds. A row already done, or not yet settled, is read and not
// written, so a caller that settles on every run writes the row once.
var settleMovedEmbeddingsCopy = `
	with settled as (
		update embeddings_copy set done = true
		 where singleton and ended and not done and not ` + movedCommentVectorsOwed + `
		returning done
	)
	select coalesce((select done from settled), (select done from embeddings_copy where singleton))`

// SettleMovedEmbeddingsCopy records that release 1's copy of the moved posts' windows to their
// comments is done (embeddings_copy.done) once the copy's pass has recorded its end
// (embeddings_copy.ended) and every project holding more copies than bound has its partition and a
// valid index of it, and answers whether it is done. It reads the stored record, the catalog and
// moved_comment_vectors, and no message-kind row, so the build that deletes the message tables reads
// done from the record this sets (select done from embeddings_copy). The vector pass (docs'
// CopyMovedEmbeddings) and the index pass (api's runMovedCommentVectorPass) call it on every run
// while done is unset, so an index that a build which outlived its process made valid still sets
// done on the next run.
func SettleMovedEmbeddingsCopy(ctx context.Context, q Queryer, bound int) (done bool, err error) {
	if err := q.QueryRow(ctx, settleMovedEmbeddingsCopy, bound).Scan(&done); err != nil {
		return false, fmt.Errorf("settle the copy of the moved posts' windows: %w", err)
	}
	return done, nil
}
