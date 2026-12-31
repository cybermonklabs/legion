package search

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchVectorsPassTime = 15 * time.Second
	searchVectorsPassWAL  = 120 << 20
)

// FillSearchVectors writes the search vectors that one maintenance pass may write.
func FillSearchVectors(ctx context.Context, pool *store.Pool) error {
	return fillSearchVectorsPass(ctx, pool, searchVectorsPassTime, searchVectorsPassWAL)
}

func fillSearchVectorsPass(ctx context.Context, pool *store.Pool, within time.Duration, wal int64) error {
	filling, err := store.StartSearchVectorsFill(ctx, pool)
	if err != nil || !filling {
		return err
	}
	var written int64
	for began := time.Now(); !core.SweepStopped(ctx) && time.Since(began) < within && wal > 0; {
		batch, err := store.FillSearchVectorsBatch(ctx, pool)
		if err != nil {
			return err
		}
		written += batch.Written
		wal -= batch.WALBytes
		if batch.Done {
			slog.Info("dispatch: the rounded copy of the search vectors is ready: a search at a past time compares it", "written", written)
			return nil
		}
	}
	slog.Info("dispatch: the fill of the search vectors goes on in the next maintenance pass", "written", written)
	return nil
}
