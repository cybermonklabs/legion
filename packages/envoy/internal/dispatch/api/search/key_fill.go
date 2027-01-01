package search

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const keyFillRetry = 5 * time.Minute

// RunKeyFill runs store.FillKeysInBackground under one lease while a step of the fill has not ended, and looks again after
// retry each time or, where that is zero, five minutes, plus up to 10% of that (duty.Jittered). It looks again also once
// every step has ended, because an operator begins steps again (store.KeyFillStepsToBeginAgain). At its start it names
// every step in key_fills, without the lease, since a server of another release can hold that for days.
func RunKeyFill(ctx context.Context, database *store.Store, leases duty.Leases, retry time.Duration) {
	runKeyFillOn(ctx, clock.Real(), database, leases, retry)
}

func runKeyFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, retry time.Duration) {
	if err := database.NameKeyFillSteps(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: the steps of the key fill are not all in key_fills, so whoever watches the fill cannot see them", "error", err)
	}
	saidPaused := false
	wait := func(share float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration {
		saidPaused = false
		return KeyFillWait(share, walBytesPerSecond, elapsed, walBytes)
	}
	RunLeasedFill(ctx, c, leases, store.KeyFillLease, cmp.Or(retry, keyFillRetry), FillLoop{
		Fill: func(ctx context.Context) (int64, error) {
			err := database.FillKeysInBackground(ctx, slog.Default(), c, wait)
			if errors.Is(err, store.ErrKeyFillPaused) && !saidPaused {
				if errors.Is(err, store.ErrKeyFillUnwatched) {
					// The alert key-fill-unwatched of agent-infra (legion/keyfillalert.go) finds this line by its words up to the colon.
					slog.Warn("dispatch: the key fill is paused because its watch has ended: repair or restart the program that watches it, " +
						"which moves key_fill_control.watched_until on, and the fill then goes on by itself " +
						"(\"Running the key fill\" in docs/site/src/content/docs/dispatch/server/backfills.md)")
				} else {
					slog.Info("dispatch: the key fill is paused; it runs once key_fill_control.paused is false")
				}
				saidPaused = true
			}
			return 0, err
		},
		Done:           database.KeyFillStepsEnded,
		Again:          true,
		Gone:           store.ErrKeyFillsGone,
		Table:          "key_fills",
		ExpectedRetry:  store.ErrKeyFillPaused,
		FailedLine:     "dispatch: the key fill failed",
		DoneFailedLine: "dispatch: reading whether the key fill is finished failed",
		GoneLine:       "dispatch: the key fill cannot read its progress or its pause, so this process will not try to fill again",
	})
}
