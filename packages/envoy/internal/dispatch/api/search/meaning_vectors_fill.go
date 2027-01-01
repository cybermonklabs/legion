package search

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var DefaultMeaningVectorsPacing = duty.FillPacing{Duty: 0.25, WALBytesPerSecond: 2 << 20}

const meaningVectorsFillRetry = time.Minute

func RunMeaningVectorsFill(ctx context.Context, database *store.Store, leases duty.Leases, pacing duty.FillPacing, retry time.Duration) {
	runMeaningVectorsFillOn(ctx, clock.Real(), database, leases, pacing, retry)
}

func runMeaningVectorsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pacing duty.FillPacing, retry time.Duration) {
	retry = cmp.Or(retry, meaningVectorsFillRetry)
	saidPaused := false
	RunLeasedFill(ctx, c, leases, "meaning-vectors-fill", retry, FillLoop{
		Fill: func(ctx context.Context) (int64, error) {
			var written int64
			began, lastLog := c.Now(), c.Now()
			var batches, walBytes int64
			var work time.Duration
			started := false
			for ctx.Err() == nil {
				start := c.Now()
				batch, err := database.FillMeaningVectorsBatch(ctx)
				elapsed := c.Now().Sub(start)
				work += elapsed
				if err != nil {
					if errors.Is(err, store.ErrMeaningVectorsFillPaused) {
						switch {
						case !batch.Paused:
							slog.Info("dispatch: meaning vector fill yielded to a writer; retrying", "written", written)
						case !saidPaused:
							slog.Info("dispatch: meaning vector fill is paused; resume its progress row when ready")
							saidPaused = true
						}
					}
					return written, err
				}
				written += batch.Written
				batches++
				walBytes += batch.WALBytes
				if batch.Done {
					slog.Info("dispatch: meaning vector fill finished", "written", written,
						"batches", batches, "duration", c.Now().Sub(began))
					return written, nil
				}
				saidPaused = false
				if !started {
					slog.Info("dispatch: meaning vector fill began", "duty", pacing.Duty,
						"wal_bytes_per_second", pacing.WALBytesPerSecond)
					started = true
				}
				if now := c.Now(); now.Sub(lastLog) >= 30*time.Second {
					span := now.Sub(lastLog)
					slog.Info("dispatch: meaning vector fill is running", "written", written, "batches", batches,
						"wal_bytes_per_second", float64(walBytes)/span.Seconds(), "duty", work.Seconds()/span.Seconds())
					lastLog, walBytes, work = now, 0, 0
				}
				if err := c.Sleep(ctx, pacing.Pause(elapsed, batch.WALBytes)); err != nil {
					return written, err
				}
			}
			return written, ctx.Err()
		},
		Done:           database.MeaningVectorsFillDone,
		Gone:           store.ErrMeaningVectorsFillProgressGone,
		Table:          "meaning_vectors_fill",
		ExpectedRetry:  store.ErrMeaningVectorsFillPaused,
		FailedLine:     "dispatch: meaning vector fill failed",
		DoneFailedLine: "dispatch: reading whether the meaning vector fill is finished failed",
		GoneLine:       "dispatch: the meaning vector fill cannot read its progress row, or a table or function it uses is missing, so this process will not try again",
	})
}
