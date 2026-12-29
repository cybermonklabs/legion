package store

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const readRetry = time.Minute

func runReads(ctx context.Context, c clock.Clock, interval, retry time.Duration, failed string, read func(context.Context) (complete bool, err error)) {
	retry = min(retry, interval)
	for {
		complete, err := read(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn(failed, "error", err)
		}
		wait := interval
		if err != nil || !complete {
			wait = retry
		}
		if c.Sleep(ctx, wait) != nil {
			return
		}
	}
}
