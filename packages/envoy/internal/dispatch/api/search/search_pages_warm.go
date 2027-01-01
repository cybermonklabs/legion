package search

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	searchPagesWarmLease  = "search-pages-warm"
	searchPagesWarmEvery  = time.Minute
	searchPagesWarmPeriod = time.Microsecond
	searchPagesWarmBound  = 10 * time.Minute
	searchPagesWarmRange  = 2048
)

const (
	searchPagesWarmLine            = "dispatch: read the pages of search_items into the memory of the database's machine"
	searchPagesWarmFailedLine      = "dispatch: reading the pages of search_items after a start of the database failed; searches read the rest from the disk"
	searchPagesWarmUnavailableLine = "dispatch: the pages of search_items cannot be read ahead: pg_prewarm is not installed and this login may not create it"
)

// RunSearchPagesWarm loads the pages that a search with quotes reads from search_items, once after each start of the database server, until ctx ends.
// One process of all loads them, under a lease.
// duty_passes records the pass by the time of the server's start, so a process that starts later does not repeat it.
func RunSearchPagesWarm(ctx context.Context, database *store.Store) {
	runSearchPagesWarmOn(ctx, clock.Real(), database)
}

func runSearchPagesWarmOn(ctx context.Context, c clock.Clock, database *store.Store) {
	var warm time.Time
	for ctx.Err() == nil {
		started, err := store.ReadServerStart(ctx, database.Pool)
		if err != nil {
			warnSearchPages(ctx, err)
		} else if !started.Equal(warm) {
			if done, _ := warmSearchPages(ctx, c, database, started); done {
				warm = started
			}
		}
		if c.Sleep(ctx, duty.Jittered(searchPagesWarmEvery)) != nil {
			return
		}
	}
}

func warmSearchPages(ctx context.Context, c clock.Clock, database *store.Store, started time.Time) (done bool, blocks int64) {
	served, err := duty.PeriodServed(ctx, database.Pool, searchPagesWarmLease, started, searchPagesWarmPeriod)
	if err != nil {
		warnSearchPages(ctx, err)
		return false, 0
	}
	if served {
		return true, 0
	}
	if err := database.EnsureMeaningVectorPrewarm(ctx); errors.Is(err, store.ErrMeaningVectorPrewarmUnavailable) {
		slog.Warn(searchPagesWarmUnavailableLine, "error", err)
		return true, 0
	} else if err != nil {
		warnSearchPages(ctx, err)
		return false, 0
	}
	lease := &duty.HeldLease{Leases: database.Pool}
	done = duty.ExclusiveOn(ctx, c, nil, lease, searchPagesWarmLease, started, searchPagesWarmPeriod, func(ctx context.Context) {
		blocks = loadSearchPages(ctx, c, lease.Conn)
	})
	return done, blocks
}

func loadSearchPages(ctx context.Context, c clock.Clock, q store.Queryer) (blocks int64) {
	began := c.Now()
	relations, err := store.ReadSearchPages(ctx, q)
	if err != nil {
		warnSearchPages(ctx, err)
		return 0
	}
	for _, relation := range relations {
		for first := int64(0); first < relation.Blocks && c.Now().Sub(began) < searchPagesWarmBound; first += searchPagesWarmRange {
			read, err := store.LoadSearchPages(ctx, q, relation.OID, first, first+searchPagesWarmRange-1)
			if err != nil {
				warnSearchPages(ctx, err, "pages", relation.Name)
				break
			}
			blocks += read
		}
	}
	if ctx.Err() == nil {
		slog.Info(searchPagesWarmLine, "relations", len(relations), "bytes", blocks*8192, "seconds", c.Now().Sub(began).Seconds())
	}
	return blocks
}

func warnSearchPages(ctx context.Context, err error, attrs ...any) {
	if ctx.Err() == nil {
		slog.Warn(searchPagesWarmFailedLine, append(attrs, "error", err)...)
	}
}
