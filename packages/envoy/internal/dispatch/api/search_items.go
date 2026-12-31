package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BM25CountsFillLease is the lease of the BM25 counts fill. The build before this one runs the fill
// under the same name, so the two builds of a roll take one lease.
const BM25CountsFillLease = "search-items-fill"

// SearchWordCountsFillLease is the lease of the search word counts' walk.
const SearchWordCountsFillLease = "search-word-counts-fill"

// RunSearchCounts walks for the search word counts and makes the BM25 counts fill's passes until ctx
// ends. Every process whose roles include worker runs it, in one job on one lease caller
// (cmd/dispatch/roles.go), so in one process only one of the two takes the search items lock at a
// time.
//
// The walk (store.FillSearchWordCounts) runs under SearchWordCountsFillLease at each look that finds a
// project on the counts' list: the migration lists every project once, and a recount by hand or a
// statement that finds a count wrong lists one while the server runs. A failed walk is logged, and the
// next look goes on from the cursors its committed batches left. The first look that finds the list
// empty, at the start and after each walk, writes searchWordCountsListEmptyLine with how many times in
// all a statement listed a project again, so that line says whether the triggers ever kept a count
// wrong.
//
// It reopens the fill once, at its start, where the stored counts carry another fingerprint. After
// each look the job reads the fill's record and, while the record reads open, tries
// BM25CountsFillLease once for a pass (store.FillBM25CountsWhen, which calls pause before each batch).
// So a fill that another process holds does not hold up the walk, and a process takes over at its next
// look a fill that a killed one left. A pass can last for days, since pause holds it while the database
// is busy, so the looks go on between its batches and during the pause: one that finds a project listed
// ends the pass, the walk runs, and the next pass goes on from the fill's cursor.
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving). So it writes nothing in a process the registry refuses or still waits to admit.
// ctx ending before serving closes returns at once.
//
// interval, jittered, is the time between looks (search.SearchWordCountsFillInterval when it is zero); only a
// test gives one (the server's DISPATCH_TEST_LEASE_INTERVAL).
func RunSearchCounts(ctx context.Context, database *store.Store, leases duty.Leases, pause func(context.Context) error, serving <-chan struct{}, interval time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	runSearchCountsOn(ctx, clock.Real(), database, leases, pause, interval)
}

var errSearchWordCountsWalkOwed = errors.New("a project is on the search word counts' list, and its walk goes before the BM25 count fill")

func runSearchCountsOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pause func(context.Context) error, interval time.Duration) {
	interval = cmp.Or(interval, search.SearchWordCountsFillInterval)
	sayEmpty := true
	walkOwed := func(ctx context.Context) bool {
		listed, relists, err := database.SearchWordCountsOwed(ctx)
		switch {
		case ctx.Err() != nil:
			return false
		case err != nil:
			slog.Error("dispatch: the search word counts walk could not read whether it is owed", "error", err)
		case listed:
			sayEmpty = true
		case sayEmpty:
			sayEmpty = false
			slog.Info(search.SearchWordCountsListEmptyLine, "relists", relists)
		}
		return listed
	}
	var nextLook time.Time
	setNextLook := func() { nextLook = c.Now().Add(duty.Jittered(interval)) }
	pauseUntilWalkOwed := func(ctx context.Context) error {
		for {
			if !c.Now().Before(nextLook) {
				if walkOwed(ctx) {
					return errSearchWordCountsWalkOwed
				}
				setNextLook()
			}
			if pause == nil {
				return nil
			}
			untilLook, end := c.WithDeadline(ctx, nextLook)
			err := pause(untilLook)
			cut := untilLook.Err() != nil && ctx.Err() == nil
			end()
			if !cut {
				return err
			}
		}
	}
	fill := search.FillLoop{
		Fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pauseUntilWalkOwed) },
		Done:           database.BM25CountsFillDone,
		Gone:           store.ErrBM25CountsFillGone,
		Table:          "search_items_bm25_terms_fill",
		ExpectedRetry:  errSearchWordCountsWalkOwed,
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
	warned := map[string]int{}
	for {
		if walkOwed(ctx) {
			duty.Exclusive(ctx, nil, leases, SearchWordCountsFillLease, time.Time{}, 0, func(ctx context.Context) {
				rows, err := database.FillSearchWordCounts(ctx, warned)
				if err != nil && ctx.Err() == nil {
					slog.Error("dispatch: the search word counts walk failed", "error", err, "rows", rows)
				}
			})
		}
		setNextLook()
		if !gone {
			var owed bool
			if owed, gone = fill.Owed(ctx); owed {
				_, gone = search.TryLeasedFill(ctx, leases, BM25CountsFillLease, fill)
			}
		}
		if c.Sleep(ctx, nextLook.Sub(c.Now())) != nil {
			return
		}
	}
}
