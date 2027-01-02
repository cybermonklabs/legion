package main

import (
	"context"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	copySearchRangeRows = copySearchFillBatch
	// A file's text is up to 1 MiB, and each session holds the texts and words of its whole range in memory.
	copySearchRangeFiles    = 20
	copySearchRangesLogStep = 1000
)

// share is the part of its kind's rows that lie before the range: the fill by one session takes its next
// batch from the kind where that part is smallest.
const copySearchRangesDDL = `create table loadtest_fills.search_items_ranges (
 kind text not null,
 number bigint not null,
 share double precision not null,
 after text,
 upto text,
 primary key (kind, number)
)`

// fillSearchRows writes the rows of search_items with this many sessions. A fill that was stopped goes on in
// the way in which it began, since each way keeps its own account of the keys that are written.
func (mp *copyMultiplier) fillSearchRows(ctx context.Context, logger *log.Logger, files bool, workers int) error {
	var begun, ranged bool
	if err := mp.db.Pool.QueryRow(ctx, `select exists (select from loadtest_fills.search_items_kinds), to_regclass('loadtest_fills.search_items_ranges') is not null`).Scan(&begun, &ranged); err != nil {
		return fmt.Errorf("read how the fill of search_items began: %w", err)
	}
	if !ranged && (begun || workers < 2) {
		return fillCopySearchItems(ctx, mp.db, mp.progress, logger, files)
	}
	form, err := versions.ReadForm(ctx, mp.db.Pool)
	if err != nil {
		return err
	}
	sources := copySearchSources(form, files)
	if !ranged {
		if err := pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error {
			if err := listCopySearchKinds(ctx, tx, sources); err != nil {
				return err
			}
			return cutCopySearchRanges(ctx, tx, sources)
		}); err != nil {
			return fmt.Errorf("cut the rows of search_items into ranges: %w", err)
		}
	}
	ranges, err := copySearchRangesLeft(ctx, mp.db.Pool, sources)
	if err != nil {
		return err
	}
	began := time.Now()
	logger.Printf("%s: writing %d ranges of search_items with %d sessions", copyStepSearchFill, len(ranges), workers)
	var written atomic.Int64
	if err := inParallel(ctx, workers, ranges, func(ctx context.Context, shard copySearchShard) error {
		var leftOut map[string]string
		if err := pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) (err error) {
			if leftOut, err = writeCopySearchRange(ctx, tx, form, files, shard); err != nil {
				return err
			}
			return mp.progress.markFilesLeftOut(ctx, tx, leftOut)
		}); err != nil {
			return fmt.Errorf("write range %d of the %s rows of search_items: %w", shard.number, shard.source.label(), err)
		}
		logFilesLeftOut(logger, leftOut)
		if n := written.Add(1); n%copySearchRangesLogStep == 0 {
			logger.Printf("%s: %d of %d ranges in %s", copyStepSearchFill, n, len(ranges), time.Since(began).Round(time.Second))
		}
		return nil
	}); err != nil {
		return err
	}
	logger.Printf("%s: wrote %d ranges in %s", copyStepSearchFill, len(ranges), time.Since(began).Round(time.Millisecond))
	return pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`update loadtest_fills.search_items_kinds set done = true`,
			`update loadtest_fills.search_items_fill set done = true, completed_at = now()`,
			`drop table loadtest_fills.search_items_ranges`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("end the rows of search_items: %w", err)
			}
		}
		return nil
	})
}

func cutCopySearchRanges(ctx context.Context, tx pgx.Tx, sources []copySearchSource) error {
	if _, err := tx.Exec(ctx, copySearchRangesDDL); err != nil {
		return err
	}
	for _, source := range sources {
		size := copySearchRangeRows
		if source.files {
			size = copySearchRangeFiles
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into loadtest_fills.search_items_ranges (kind, number, share, after, upto)
			with bounds as (select n / $2::bigint as number, id from (select %[1]s::text as id, row_number() over (order by %[1]s) as n from %[2]s) numbered where n %% $2::bigint = 0),
			starts as (select 0::bigint as number, null::text as id union all select number, id from bounds)
			select k.kind, s.number, (s.number * $2::bigint)::float8 / greatest(k.total, 1), s.id, b.id
			from loadtest_fills.search_items_kinds k cross join starts s left join bounds b on b.number = s.number + 1 where k.kind = $1`,
			source.key, source.from), source.label(), size); err != nil {
			return fmt.Errorf("%s: %w", source.label(), err)
		}
	}
	return nil
}

// copySearchRangesLeft reads the ranges left in the order in which the fill by one session would write them,
// since the parallel builds of the word indexes need the long texts spread over the whole table.
func copySearchRangesLeft(ctx context.Context, pool *store.Pool, sources []copySearchSource) ([]copySearchShard, error) {
	byKind := make(map[string]copySearchSource, len(sources))
	for _, source := range sources {
		byKind[source.label()] = source
	}
	rows, err := pool.Query(ctx, `select r.kind, r.number, r.after, r.upto from loadtest_fills.search_items_ranges r
		join loadtest_fills.search_items_kinds k on k.kind = r.kind order by r.share, k.place`)
	if err != nil {
		return nil, fmt.Errorf("read the ranges of search_items left to write: %w", err)
	}
	var ranges []copySearchShard
	var kind string
	var shard copySearchShard
	if _, err := pgx.ForEachRow(rows, []any{&kind, &shard.number, &shard.after, &shard.upto}, func() error {
		source, ok := byKind[kind]
		if !ok {
			return fmt.Errorf("the fill lists the kind %q, which this copy does not fill", kind)
		}
		shard.source = source
		ranges = append(ranges, shard)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the ranges of search_items left to write: %w", err)
	}
	return ranges, nil
}

func writeCopySearchRange(ctx context.Context, tx pgx.Tx, form versions.Form, files bool, shard copySearchShard) (leftOut map[string]string, err error) {
	began := time.Now()
	source, kind := shard.source, shard.source.label()
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_custom_plan"); err != nil {
		return nil, err
	}
	where, args := shard.where()
	rows, err := tx.Query(ctx, fmt.Sprintf("select %[1]s::text from %[2]s where %[3]s order by %[1]s", source.key, source.from, where), args...)
	if err != nil {
		return nil, fmt.Errorf("read its keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read its keys: %w", err)
	}
	if len(keys) > 0 {
		if _, err := tx.Exec(ctx, copySearchUnqueueSQL, source.kind, keys); err != nil {
			return nil, fmt.Errorf("clear its items from the search queue: %w", err)
		}
		write := func(ctx context.Context, tx pgx.Tx, keys []string) error {
			return store.WriteSearchItemsIn(ctx, tx, form, files, source.kind, keys)
		}
		if source.files {
			leftOut, err = writeTextFiles(ctx, tx, keys, write)
		} else {
			err = write(ctx, tx, keys)
		}
		if err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `delete from loadtest_fills.search_items_ranges where kind = $1 and number = $2`, kind, shard.number); err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `update loadtest_fills.search_items_kinds set taken = taken + $2, rows = rows + $3, seconds = seconds + $4 where kind = $1`,
		kind, len(keys), len(keys)-len(leftOut), time.Since(began).Seconds())
	return leftOut, err
}
