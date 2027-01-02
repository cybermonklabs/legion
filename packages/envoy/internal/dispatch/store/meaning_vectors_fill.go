package store

import (
	"context"
	"errors"
	"fmt"
)

var ErrMeaningVectorsFillProgressGone = errors.New("the progress row of the meaning vector fill, or its table, is missing")

func (s *Store) MeaningVectorsFillDone(ctx context.Context) (bool, error) {
	return ReadMeaningVectorsFillDone(ctx, s.Pool)
}

// ReadMeaningVectorsFillDone is MeaningVectorsFillDone read on q, such as a search's own
// transaction.
func ReadMeaningVectorsFillDone(ctx context.Context, q Queryer) (bool, error) {
	var done bool
	if err := q.QueryRow(ctx, `select done from public.meaning_vectors_fill where singleton`).Scan(&done); err != nil {
		return false, fmt.Errorf("read meaning vector fill completion: %w", ProgressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return done, nil
}
