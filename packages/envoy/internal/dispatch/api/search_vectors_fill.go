package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchVectorsPassTime = 15 * time.Second
	searchVectorsPassWAL  = 120 << 20
)

func fillSearchVectorsPass(ctx context.Context, pool *store.Pool, within time.Duration, wal int64) error {
	filling, err := store.StartSearchVectorsFill(ctx, pool)
	if err != nil || !filling {
		return err
	}
	var written int64
	for began := time.Now(); !sweepStopped(ctx) && time.Since(began) < within && wal > 0; {
		batch, err := store.FillSearchVectorsBatch(ctx, pool)
		if err != nil {
			return err
		}
		written += batch.Written
		wal -= batch.WALBytes
		if batch.Done {
			slog.Info("dispatch: the search vectors are filled", "written", written)
			return nil
		}
	}
	slog.Info("dispatch: the fill of the search vectors goes on in the next maintenance pass", "written", written)
	return nil
}
