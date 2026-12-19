package store

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// readRetry is how soon a periodic reader reads again after a read that failed or was
// incomplete: the database sampler's interval. Without it, a failed read of the size read, which
// reads once a day, would leave its series unserved until the next day or the next restart.
const readRetry = time.Minute

// runReads runs read at once and then every interval until ctx ends, for each reader that serves
// on /metrics what it last read of the database (DBSampler, DBSizes). A read that fails, or that
// answers incomplete, is read again after min(readRetry, interval), until one read is complete;
// only then does the next wait take the whole interval. Each failure is logged at WARN under
// failed. Each reader serves the time of its last complete read, which a reader of its series
// waits on.
func runReads(ctx context.Context, c clock.Clock, interval time.Duration, failed string, read func(context.Context) (complete bool, err error)) {
	retry := min(readRetry, interval)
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
