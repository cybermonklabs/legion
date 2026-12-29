package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchVectorsInstallRetry = time.Minute
	searchVectorsBatchRetry   = time.Second
)

// FillSearchVectors installs the triggers that keep search_vectors equal to embeddings, then copies
// the rows that were there before them, at the pace of the meaning vectors' fill. It answers how
// many copies it wrote or removed, once the copy is whole or where it is switched off. Until then a
// search by meaning at a past time compares embeddings itself.
func FillSearchVectors(ctx context.Context, c clock.Clock, database *store.Store, pacing MeaningVectorsPacing) (int64, error) {
	for {
		paused, err := database.StartSearchVectorsFill(ctx)
		if err == nil {
			if paused {
				slog.Info("dispatch: the search vectors are switched off, so a search at a past time compares embeddings")
				return 0, nil
			}
			break
		}
		if !errors.Is(err, store.ErrSearchVectorsFillHeld) {
			return 0, err
		}
		slog.Info("dispatch: another session holds a lock on embeddings that the search vectors' triggers wait for; trying again", "in", searchVectorsInstallRetry)
		if err := c.Sleep(ctx, searchVectorsInstallRetry); err != nil {
			return 0, err
		}
	}
	var written int64
	for {
		began := c.Now()
		batch, err := database.FillSearchVectorsBatch(ctx)
		wait := pacing.pause(c.Now().Sub(began), batch.WALBytes)
		switch {
		case errors.Is(err, store.ErrSearchVectorsFillHeld):
			wait = searchVectorsBatchRetry
		case err != nil:
			return written, err
		}
		written += batch.Written
		if batch.Done {
			return written, nil
		}
		if err := c.Sleep(ctx, wait); err != nil {
			return written, err
		}
	}
}
