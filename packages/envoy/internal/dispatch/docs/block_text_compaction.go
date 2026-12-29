package docs

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// BlockTextCompactionLease keeps one process scanning past block texts at a time.
const BlockTextCompactionLease = "block-text-compaction"

const blockTextCompactionPeriod = 6 * time.Hour

// RunBlockTextCompaction shortens past block texts at pacing's time and WAL bounds. The database's
// pause row is read before each batch; an operator can pause a pass without losing its place.
func (s *Service) RunBlockTextCompaction(ctx context.Context, leases duty.Leases, pacing duty.Pacing, retry time.Duration) {
	s.runBlockTextCompaction(ctx, clock.Real(), leases, pacing, retry)
}

func (s *Service) runBlockTextCompaction(ctx context.Context, c clock.Clock, leases duty.Leases, pacing duty.Pacing, retry time.Duration) {
	retry = cmp.Or(retry, time.Minute)
	for ctx.Err() == nil {
		completed := false
		duty.ExclusiveFenced(ctx, s.logger, leases, BlockTextCompactionLease, c.Now(), blockTextCompactionPeriod, func(ctx context.Context) {
			completed = s.blockTextCompactionPass(ctx, c, pacing, retry)
		})
		wait := retry
		if completed {
			wait = blockTextCompactionPeriod
		}
		if err := c.Sleep(ctx, wait); err != nil {
			return
		}
	}
}

type blockTextCompactionProgress struct {
	cursor                         refs.BlockTextCompactionCursor
	scanned, rowsSkipped, versions int
	shortened, batches             int64
}

func (p blockTextCompactionProgress) fields() []any {
	return []any{"shortened", p.shortened, "rows_skipped", p.rowsSkipped, "versions_skipped", p.versions,
		"scanned", p.scanned, "batches", p.batches,
		"artifact", p.cursor.Artifact, "block", p.cursor.Block, "version", p.cursor.Version}
}

func (s *Service) blockTextCompactionPass(ctx context.Context, c clock.Clock, pacing duty.Pacing, retry time.Duration) bool {
	var progress blockTextCompactionProgress
	lastLog := c.Now()
	saidPaused := false
	for ctx.Err() == nil {
		began := c.Now()
		batch, err := refs.CompactBlockTextsBatch(ctx, s.store.Pool, progress.cursor)
		elapsed := c.Now().Sub(began)
		if ctx.Err() != nil {
			return false
		}
		wait := retry
		switch {
		case err != nil:
			s.log().Error("dispatch: block text compaction batch failed", append(progress.fields(), "error", err)...)
		case batch.Paused:
			if !saidPaused {
				s.log().Info("dispatch: block text compaction is paused", progress.fields()...)
				saidPaused = true
			}
		case batch.Busy:
		default:
			saidPaused = false
			progress.cursor = batch.Next
			progress.scanned += batch.Scanned
			progress.shortened += batch.Shortened
			progress.rowsSkipped += batch.SkippedRows
			progress.batches++
			if batch.Skipped != nil {
				progress.versions++
				s.log().Warn("dispatch: block text compaction skipped a version that ran out of time",
					slog.String("skipped_document", batch.Skipped.Artifact), slog.Int("version", batch.Skipped.Number),
					slog.Int("rows_skipped", batch.SkippedRows))
			}
			if batch.Done {
				s.log().Info("dispatch: block text compaction pass finished", progress.fields()...)
				return true
			}
			if now := c.Now(); now.Sub(lastLog) >= 30*time.Second {
				s.log().Info("dispatch: block text compaction progress", progress.fields()...)
				lastLog = now
			}
			wait = pacing.Pause(elapsed, batch.WALBytes)
		}
		if err := c.Sleep(ctx, wait); err != nil {
			return false
		}
	}
	return false
}
