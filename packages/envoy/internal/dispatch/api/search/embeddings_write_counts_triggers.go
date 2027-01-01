package search

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// installWriteCountsTriggers is the maintenance pass's attempt to install the write counts'
// triggers on embeddings (store.InstallEmbeddingsWriteCountsTriggers): one transaction under a
// 500 ms lock_timeout, made once a minute across the processes while the triggers are not there,
// and a read of the catalog once they are. It rides this pass, which every serving process
// already runs a minute after its boot and each minute after under one lease, rather than a task
// of its own: the attempt costs milliseconds, and it needs no lease connection of its own. A lock
// on embeddings that no migration could wait out, a vacuum to prevent wraparound, the HNSW freeze's
// VACUUM or an index build, then delays the counts and never the boot; so does a routine
// autovacuum, which Postgres cancels only after deadlock_timeout, past the attempt's 500 ms.
//
// It logs each attempt that waited for the lock and gave up at INFO, and one that failed at WARN.
// It logs the triggers in place once in each process that runs the maintenance pass, with their
// coverage start, from which the counts hold every committed write of a transaction that started
// at or after it, and whether this process changed them.
func InstallWriteCountsTriggers(ctx context.Context, pool *store.Pool) {
	coverageStart, created, err := store.InstallEmbeddingsWriteCountsTriggers(ctx, pool)
	switch {
	case errors.Is(err, store.ErrEmbeddingsWriteCountsTriggersHeld):
		slog.Info(writeCountsTriggersHeldLine)
	case err != nil:
		if ctx.Err() == nil {
			slog.Warn(writeCountsTriggersFailedLine, "error", err)
		}
	case created || writeCountsTriggersSeen.CompareAndSwap(false, true):
		writeCountsTriggersSeen.Store(true)
		slog.Info(writeCountsTriggersInPlaceLine, "coverage_start", coverageStart.Format(time.RFC3339Nano), "installed_here", created)
	}
}

// writeCountsTriggersSeen records that this process logged the triggers in place.
var writeCountsTriggersSeen atomic.Bool

// The lines installWriteCountsTriggers writes: the triggers in place, an attempt another session's
// lock held off, and an attempt that failed.
const (
	writeCountsTriggersInPlaceLine = "dispatch: the write counts' triggers are on embeddings; the counts hold every committed write from their coverage start"
	writeCountsTriggersHeldLine    = "dispatch: another session holds a lock on embeddings that the write counts' triggers wait for (an autovacuum, a manual VACUUM or an index build); the next maintenance pass tries again"
	writeCountsTriggersFailedLine  = "dispatch: installing the write counts' triggers on embeddings failed; the next maintenance pass tries again"
)
