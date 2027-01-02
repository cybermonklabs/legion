package architecture

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// Run marks, as the process starts and then each hour, each source no answer of GitHub reached for
// a day or that the release before marked by clearing succeeded_at, but, while the push intake's
// hold is live, no source whose last read refused its notes at the tree it read (markStale), and
// wakes the reads at each mark and each UTC minute boundary, until ctx ends. The database clock
// sets the minute phase so a worker clock that leads it does not miss the boundary. A wake makes
// no GitHub request without a claim. Each process can mark since the statement marks only sources
// that are not owed already. A missed push or grant, or a GitHub outage, leaves a source stale
// for a day after its last answer, plus the hour to the next mark, the minute to the next claim
// and the read. While the hold is live, refused notes stay stale until the next event, as
// the release before leaves it; with no live hold no push reaches the importer, and the mark reads
// that source a day after its last answer, where the release before reads it at each pass. Pushes,
// saves in Settings, a person's sync and a grant on a source whose last answer refused the App's
// access start a read before the scheduled mark. Saves in one five-minute window share a read at
// the next boundary. The end of the App's access starts no read.
func Run(ctx context.Context, importer *Importer) {
	if !importer.HasApp() {
		slog.Info("dispatch architecture: no GitHub App key — the architecture importer is idle")
		return
	}
	ticks := cmp.Or[clock.Clock](importer.Clock, clock.Real())
	importer.markStale(ctx)
	importer.Wake()
	claims := ticks.NewTimer(importer.claimDelay(ctx))
	defer claims.Stop()
	marks := clock.NewTicker(ticks, staleCheckEvery, false)
	defer marks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-claims.C():
			importer.Wake()
			claims.Reset(importer.claimDelay(ctx))
		case <-marks.C():
			marks.Took()
			importer.markStale(ctx)
			importer.Wake()
			marks.Next()
		}
	}
}

func (i *Importer) claimDelay(ctx context.Context) time.Duration {
	var now time.Time
	if i.Clock != nil {
		now = i.Clock.Now()
	} else if err := i.store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		now = time.Now()
	}
	return now.Truncate(claimEvery).Add(claimEvery).Sub(now)
}
