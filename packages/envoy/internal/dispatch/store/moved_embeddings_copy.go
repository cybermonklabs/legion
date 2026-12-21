package store

import (
	"context"
	"fmt"
)

// settleMovedEmbeddingsCopy sets embeddings_copy.done once the vector pass has recorded its end
// (ended) and answers done as the row then holds. A row already done, or not yet ended, is read and
// not written, so a caller that settles on every run writes the row once.
const settleMovedEmbeddingsCopy = `
	with settled as (
		update embeddings_copy set done = true where singleton and ended and not done
		returning done
	)
	select coalesce((select done from settled), (select done from embeddings_copy where singleton))`

// SettleMovedEmbeddingsCopy records that release 1's copy of the moved posts' windows to their
// comments is done (embeddings_copy.done) once the copy's pass has recorded its end
// (embeddings_copy.ended), and answers whether it is done. It reads the stored record alone and no
// message-kind row, so the build that deletes the message tables reads done from the record this
// sets (select done from embeddings_copy). The vector pass calls it at its end (docs'
// CopyMovedEmbeddings) and on every run while done is unset.
func SettleMovedEmbeddingsCopy(ctx context.Context, q Queryer) (done bool, err error) {
	if err := q.QueryRow(ctx, settleMovedEmbeddingsCopy).Scan(&done); err != nil {
		return false, fmt.Errorf("settle the copy of the moved posts' windows: %w", err)
	}
	return done, nil
}
