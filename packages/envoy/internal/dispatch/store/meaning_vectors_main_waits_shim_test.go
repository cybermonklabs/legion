package store

import "context"

// fillMeaningBatch is one fill batch of at most 200 sources, as the baseline tests of
// meaning_vectors_main_waits_test.go send it on either tree.
func fillMeaningBatch(ctx context.Context, db *Store) (written int64, done bool, err error) {
	batch, err := db.FillMeaningVectorsBatch(ctx, 200)
	return batch.Written, batch.Done, err
}
