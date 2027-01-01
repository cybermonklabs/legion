package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchPagesWarmLease  = "search-pages-warm"
	searchPagesWarmEvery  = time.Minute
	searchPagesWarmPeriod = time.Microsecond
	searchPagesWarmBound  = 10 * time.Minute
	searchPagesWarmRate   = 40_000_000
	searchPagesWarmRange  = 2048
	searchPagesWarmTries  = 3
)

const (
	searchPagesWarmLine            = "dispatch: read the pages of search_items into the memory of the database's machine"
	searchPagesWarmFailedLine      = "dispatch: reading the pages of search_items after a start of the database failed; searches read the rest from the disk"
	searchPagesWarmGivenUpLine     = "dispatch: reading the pages of search_items failed too often for this start of the database; this process does not try again before the next one"
	searchPagesWarmUnavailableLine = "dispatch: the pages of search_items cannot be read ahead: pg_prewarm is not installed and this login may not create it"
)

// RunSearchPagesWarm loads the pages that a search with quotes reads from search_items, once after each start of the database server, until ctx ends.
// One process of all loads them, under a lease.
// duty_passes records the pass by the time of the server's start, so a process that starts later does not repeat it.
// A pass in which a read failed is not recorded, and the process tries again a minute later, searchPagesWarmTries times for one start.
func RunSearchPagesWarm(ctx context.Context, database *store.Store) {
	c, warmer := clock.Real(), searchPagesWarmer{logger: slog.Default()}
	for ctx.Err() == nil {
		warmer.turn(ctx, c, database)
		if c.Sleep(ctx, duty.Jittered(searchPagesWarmEvery)) != nil {
			return
		}
	}
}

// searchPagesWarmer is what one process knows of the pass for the server's start at started: that it needs no other one, and how many of its own failed.
type searchPagesWarmer struct {
	logger  *slog.Logger
	started time.Time
	done    bool
	failed  int
}

func (w *searchPagesWarmer) turn(ctx context.Context, c clock.Clock, database *store.Store) (blocks int64) {
	started, err := store.ReadServerStart(ctx, database.Pool)
	if err != nil {
		w.warn(ctx, err)
		return 0
	}
	if !started.Equal(w.started) {
		w.started, w.done, w.failed = started, false, 0
	}
	if w.done || w.failed == searchPagesWarmTries {
		return 0
	}
	w.done, blocks, err = w.pass(ctx, c, database, started)
	if err != nil && ctx.Err() == nil {
		if w.failed++; w.failed == searchPagesWarmTries {
			w.logger.Warn(searchPagesWarmGivenUpLine, "tries", w.failed, "error", err)
		}
	}
	return blocks
}

// pass is one pass for the server's start at started. err is a read of the pages that failed: the pass ends there, and is neither recorded nor logged as ended.
func (w *searchPagesWarmer) pass(ctx context.Context, c clock.Clock, database *store.Store, started time.Time) (done bool, blocks int64, err error) {
	served, err := duty.PeriodServed(ctx, database.Pool, searchPagesWarmLease, started, searchPagesWarmPeriod)
	if err != nil {
		w.warn(ctx, err)
		return false, 0, nil
	}
	if served {
		return true, 0, nil
	}
	if err := database.EnsureMeaningVectorPrewarm(ctx); errors.Is(err, store.ErrMeaningVectorPrewarmUnavailable) {
		w.logger.Warn(searchPagesWarmUnavailableLine, "error", err)
		return true, 0, nil
	} else if err != nil {
		w.warn(ctx, err)
		return false, 0, nil
	}
	passing, leaveUnserved := context.WithCancel(ctx)
	defer leaveUnserved()
	lease := &duty.HeldLease{Leases: database.Pool}
	done = duty.ExclusiveOn(passing, c, w.logger, lease, searchPagesWarmLease, started, searchPagesWarmPeriod, func(ctx context.Context) {
		if blocks, err = loadSearchPages(ctx, c, w.logger, lease.Conn); err != nil {
			w.warn(ctx, err)
			leaveUnserved()
		}
	})
	return done, blocks, err
}

// searchPagesWarmLimit is how long a pass may read blocks pages: 10 minutes, or the time at 40 MB/s where that is longer. One session of pg_prewarm is planned with 92 MB/s, so a pass that is not half as fast takes the disk from the searches, and ends.
func searchPagesWarmLimit(blocks int64) time.Duration {
	return max(searchPagesWarmBound, time.Duration(blocks*8192/searchPagesWarmRate)*time.Second)
}

// loadSearchPages loads the pages and logs at its end how many bytes it read. left_out names each relation that it did not read to its end, with the bytes left. complete is true where there is none.
func loadSearchPages(ctx context.Context, c clock.Clock, logger *slog.Logger, q store.Queryer) (blocks int64, err error) {
	began := c.Now()
	relations, err := store.ReadSearchPages(ctx, q)
	if err != nil {
		return 0, err
	}
	var planned int64
	for _, relation := range relations {
		planned += relation.Blocks
	}
	limit := searchPagesWarmLimit(planned)
	var left []string
	for _, relation := range relations {
		first := int64(0)
		for ; first < relation.Blocks && c.Now().Sub(began) < limit; first += searchPagesWarmRange {
			read, err := store.LoadSearchPages(ctx, q, relation.OID, first, min(first+searchPagesWarmRange, relation.Blocks)-1)
			if err != nil {
				return blocks, fmt.Errorf("load the %s: %w", relation.Name, err)
			}
			blocks += read
		}
		if unread := relation.Left + max(relation.Blocks-first, 0); unread > 0 {
			left = append(left, fmt.Sprintf("%s: %d of %d bytes", relation.Name, unread*8192, (relation.Blocks+relation.Left)*8192))
		}
	}
	logger.Info(searchPagesWarmLine, "bytes", blocks*8192, "seconds", c.Now().Sub(began).Seconds(), "complete", len(left) == 0, "left_out", strings.Join(left, ", "))
	return blocks, nil
}

func (w *searchPagesWarmer) warn(ctx context.Context, err error) {
	if ctx.Err() == nil {
		w.logger.Warn(searchPagesWarmFailedLine, "error", err)
	}
}
