package api

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// BM25CountsFillLease is the lease of the BM25 counts fill. The build before this one runs the fill
// under the same name, so the two builds of a roll take one lease.
const BM25CountsFillLease = "search-items-fill"

// SearchWordCountsFillLease is the lease of the search word counts' walk.
const SearchWordCountsFillLease = "search-word-counts-fill"

// RunSearchCounts makes the BM25 counts fill's pass and then walks for the search word counts until
// ctx ends. Every process whose roles include worker runs it, in one job on one lease caller
// (cmd/dispatch/roles.go), so in one process only one of the two takes the search items lock at a
// time.
//
// It reopens the fill once, at its start, where the stored counts carry another fingerprint. Each
// look of the walk then reads the fill's record and, while the record reads open, tries
// BM25CountsFillLease once for a pass (store.FillBM25CountsWhen, which calls pause before each batch).
// So a fill that another process holds does not hold up the walk, and a process takes over at its next
// look a fill that a killed one left.
//
// The walk (store.FillSearchWordCounts) runs under SearchWordCountsFillLease at each look that finds a
// project on the counts' list: the migration lists every project once, and a recount by hand or a
// statement that finds a count wrong lists one while the server runs. A failed walk is logged, and the
// next look goes on from the cursors its committed batches left. The first look that finds the list
// empty, at the start and after each walk, writes searchWordCountsListEmptyLine with how many times in
// all a statement listed a project again, so that line says whether the triggers ever kept a count
// wrong.
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving). So it writes nothing in a process the registry refuses or still waits to admit.
// ctx ending before serving closes returns at once.
//
// interval, jittered, is the wait between looks (searchWordCountsFillInterval when it is zero); only a
// test gives one (the server's DISPATCH_TEST_LEASE_INTERVAL).
func RunSearchCounts(ctx context.Context, database *store.Store, leases duty.Leases, pause func(context.Context) error, serving <-chan struct{}, interval time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	runSearchCountsOn(ctx, clock.Real(), database, leases, pause, interval)
}

func runSearchCountsOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pause func(context.Context) error, interval time.Duration) {
	fill := search.FillLoop{
		Fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pause) },
		Done:           database.BM25CountsFillDone,
		Gone:           store.ErrBM25CountsFillGone,
		Table:          "search_items_bm25_terms_fill",
		FailedLine:     "dispatch: BM25 count fill failed",
		DoneFailedLine: "dispatch: reading BM25 count fill progress failed",
		GoneLine:       "dispatch: BM25 count fill cannot read its progress row, or a table or function it uses is missing, so it cannot resume",
	}
	gone := false
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil && ctx.Err() == nil {
		if gone = fill.ProgressRowGone(err); !gone {
			slog.Error("dispatch: reopening the BM25 count fill for counts of another fingerprint failed", "error", err)
		}
	}
	interval = cmp.Or(interval, search.SearchWordCountsFillInterval)
	sayEmpty := true
	warned := map[string]int{}
	for {
		if !gone {
			var owed bool
			if owed, gone = fill.Owed(ctx); owed {
				_, gone = search.TryLeasedFill(ctx, leases, BM25CountsFillLease, fill)
			}
		}
		listed, relists, err := database.SearchWordCountsOwed(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error("dispatch: the search word counts walk could not read whether it is owed", "error", err)
		case listed:
			sayEmpty = true
			duty.Exclusive(ctx, nil, leases, SearchWordCountsFillLease, time.Time{}, 0, func(ctx context.Context) {
				rows, err := database.FillSearchWordCounts(ctx, warned)
				if err != nil && ctx.Err() == nil {
					slog.Error("dispatch: the search word counts walk failed", "error", err, "rows", rows)
				}
			})
		case sayEmpty:
			sayEmpty = false
			slog.Info(search.SearchWordCountsListEmptyLine, "relists", relists)
		}
		if c.Sleep(ctx, duty.Jittered(interval)) != nil {
			return
		}
	}
}
