package architecture

import (
	"cmp"
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
)

// Run marks, as the process starts and then each hour, each source no answer of GitHub reached for
// a day (markStale), and wakes the reads at each mark and each minute, until ctx ends. Neither the
// mark nor the wake asks GitHub anything: a read starts only with a claim of an owed source, and
// each process may make the mark, since the statement marks only a source not owed already. A
// push, a grant or an end of the App's access that never reached the importer, or a GitHub outage,
// so leaves a source stale for a day after its last answer, plus the hour to the next mark, the
// minute to the next claim and the read. The scheduled mark also picks up idle Settings saves.
// Pushes, grants, loss of App access, a Settings save during an existing read and a person's sync
// can start a read before the scheduled mark.
func Run(ctx context.Context, importer *Importer) {
	if !importer.HasApp() {
		slog.Info("dispatch architecture: no GitHub App key — the architecture importer is idle")
		return
	}
	ticks := cmp.Or[clock.Clock](importer.Clock, clock.Real())
	importer.markStale(ctx)
	importer.Wake()
	claims := clock.NewTicker(ticks, claimEvery, false)
	defer claims.Stop()
	marks := clock.NewTicker(ticks, staleCheckEvery, false)
	defer marks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-claims.C():
			claims.Took()
			importer.Wake()
			claims.Next()
		case <-marks.C():
			marks.Took()
			importer.markStale(ctx)
			importer.Wake()
			marks.Next()
		}
	}
}
