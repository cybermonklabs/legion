package searchkit

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	pageLoadBound = 10 * time.Minute
	pageLoadRate  = 40_000_000
	pageLoadRange = 2048
)

// PageLoadLimit is how long LoadPages may take for blocks: 10 minutes, or the time that they take at 40 MB/s where that is longer.
func PageLoadLimit(blocks int64) time.Duration {
	return max(pageLoadBound, time.Duration(blocks*8192/pageLoadRate)*time.Second)
}

// LoadPages reads relations, in their order, into the memory of the database's machine (store.LoadSearchPages) and answers how many blocks it read.
// It reads each range of blocks in a statement of its own and holds no lock between two of them.
// It reads at most rate bytes in a second, wherever they come from, and as fast as it can where rate is 0.
// At its end it logs line with the bytes, the seconds, the relations that it left out and why, and how many of the seconds it waited for the reads.
func LoadPages(ctx context.Context, c clock.Clock, logger *slog.Logger, q store.Queryer, line string, relations []store.SearchPages, rate int64) (blocks int64, err error) {
	began := c.Now()
	var planned int64
	total := map[string]int64{}
	for _, relation := range relations {
		planned += relation.Blocks
		total[relation.Name] += relation.Blocks + relation.Left
	}
	limit := PageLoadLimit(planned)
	type leftOut struct{ name, why string }
	var order []leftOut
	left := map[leftOut]int64{}
	var reading time.Duration
	for _, relation := range relations {
		first := int64(0)
		for ; first < relation.Blocks && c.Now().Sub(began) < limit; first += pageLoadRange {
			asked := c.Now()
			read, err := store.LoadSearchPages(ctx, q, relation.OID, first, min(first+pageLoadRange, relation.Blocks)-1)
			if err != nil {
				return blocks, fmt.Errorf("load the %s: %w", relation.Name, err)
			}
			blocks += read
			took := c.Now().Sub(asked)
			reading += took
			if rate == 0 {
				continue
			}
			if rest := time.Duration(read*8192*int64(time.Second)/rate) - took; rest > 0 {
				if err := c.Sleep(ctx, rest); err != nil {
					return blocks, err
				}
			}
		}
		for _, unread := range []struct {
			blocks int64
			why    string
		}{{relation.Blocks - first, "out of time"}, {relation.Left, "no room in memory"}} {
			if unread.blocks > 0 {
				key := leftOut{relation.Name, unread.why}
				if _, ok := left[key]; !ok {
					order = append(order, key)
				}
				left[key] += unread.blocks
			}
		}
	}
	lines := make([]string, len(order))
	for i, key := range order {
		lines[i] = fmt.Sprintf("%s: %d of %d bytes, %s", key.name, left[key]*8192, total[key.name]*8192, key.why)
	}
	logger.Info(line, "bytes", blocks*8192, "seconds", c.Now().Sub(began).Seconds(), "complete", len(lines) == 0, "left_out", strings.Join(lines, "; "),
		"read_seconds", reading.Seconds())
	return blocks, nil
}

const (
	meaningPagesWarmLease = "meaning-pages-warm"
	// meaningPagesWarmPeriod is how often the pages are read again. In production they had left memory 49
	// minutes after they were read, with nobody reading them. A load of 46 GB takes 10 minutes at
	// meaningPagesWarmRate, so it ends within the period.
	meaningPagesWarmPeriod = 15 * time.Minute
	// meaningPagesWarmRate is the bytes that the load reads in a second: with the 92 MB/s of one session
	// that reads graphs that are not recorded, a quarter of the disk of DefaultMeaningVectorPrewarm.
	meaningPagesWarmRate = 80_000_000
)

const (
	meaningPagesWarmLine       = "dispatch: read the pages of meaning_vectors into the memory of the database's machine"
	meaningPagesWarmFailedLine = "dispatch: reading the pages of meaning_vectors into memory failed; searches by meaning read them from the disk until the next load"
)

// keepMeaningPages reads the pages that a search by meaning reads into the memory of the database's machine, again in every meaningPagesWarmPeriod and after each start of the database server, until ctx ends.
// One process of all reads them each time, under a lease.
//
// It reads every page each time and looks at no sign of whether the page is still there: no statistic of
// PostgreSQL tells a page in the machine's memory from one on the disk, and to read the page is what
// keeps it. A page that the machine's memory holds is not read from the disk.
// It writes no meaning_vectors_residency, so a graph stays recorded warm while it is read again.
func keepMeaningPages(ctx context.Context, c clock.Clock, database *store.Store, prewarm MeaningVectorPrewarm) {
	for ctx.Err() == nil {
		warmMeaningPages(ctx, c, slog.Default(), database, prewarm)
		if c.Sleep(ctx, duty.Jittered(meaningVectorPrewarmEvery)) != nil {
			return
		}
	}
}

func warmMeaningPages(ctx context.Context, c clock.Clock, logger *slog.Logger, database *store.Store, prewarm MeaningVectorPrewarm) (blocks int64) {
	failed := func(err error) {
		if err != nil && ctx.Err() == nil {
			logger.Warn(meaningPagesWarmFailedLine, "scope", prewarm.Scope.String(), "error", err)
		}
	}
	started, err := store.ReadServerStart(ctx, database.Pool)
	if err != nil {
		failed(err)
		return 0
	}
	due := c.Now().Truncate(meaningPagesWarmPeriod)
	if started.After(due) {
		due = started
	}
	served, err := duty.PeriodServed(ctx, database.Pool, meaningPagesWarmLease, due, time.Microsecond)
	if err != nil || served {
		failed(err)
		return 0
	}
	indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool)
	if err != nil {
		failed(err)
		return 0
	}
	if slices.ContainsFunc(indexes, func(index store.MeaningVectorIndex) bool { return !index.Resident }) {
		return 0
	}
	lease := &duty.HeldLease{Leases: database.Pool}
	duty.ExclusiveOn(ctx, c, logger, lease, meaningPagesWarmLease, due, time.Microsecond, func(ctx context.Context) {
		err := database.EnsureMeaningVectorPrewarm(ctx)
		var relations []store.SearchPages
		if err == nil {
			relations, err = store.ReadMeaningPages(ctx, lease.Conn, prewarm.Scope == MeaningPrewarmRerank, prewarm.Room)
		}
		if err == nil {
			blocks, err = LoadPages(ctx, c, logger, lease.Conn, meaningPagesWarmLine, relations, meaningPagesWarmRate)
		}
		failed(err)
	})
	return blocks
}
