package search

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchItemLengthsLease = "search-item-lengths"
	// SearchItemLengthsInterval is the least pause between two counts of RunSearchItemLengths.
	SearchItemLengthsInterval = time.Minute
	// searchItemLengthsRest is how many times as long as a count took the pause after it lasts.
	searchItemLengthsRest = 20
)

// RunSearchItemLengths counts the lengths of the search items (store.CountSearchItemLengths) for as
// long as ctx lasts, and returns at once where live is false: only the keyword read with
// DISPATCH_SEARCH_KEYWORD_MEAN=live reads the count. Between two counts it waits for interval, or for
// searchItemLengthsRest times what the count took. Files written one after the other at full speed
// move the mean by under 3% in SearchItemLengthsInterval.
func RunSearchItemLengths(ctx context.Context, database *store.Store, interval time.Duration, leases duty.Leases, live bool) {
	if !live {
		return
	}
	duty.RunLeasedAfterEachPassTo(ctx, slog.Default(), leases, searchItemLengthsLease, interval, func(ctx context.Context, _ time.Duration) time.Duration {
		started := time.Now()
		if err := database.CountSearchItemLengths(ctx); err != nil && ctx.Err() == nil {
			slog.Error("dispatch: counting the lengths of the search items failed; an hour after the last count the keyword list ranks by the mean length of its index", "error", err)
		}
		return max(interval, searchItemLengthsRest*time.Since(started))
	})
}
