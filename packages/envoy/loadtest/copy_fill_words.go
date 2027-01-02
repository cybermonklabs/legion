package main

import (
	"context"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Each range commits by itself: a build of a walk graph beside the fill waits for every open snapshot, and a fill that
// was stopped loses only the ranges under way.
const (
	copySearchTermsPages         = 500
	copySearchTermsSessions      = 16
	copySearchTermsRangesLogStep = 200
)

const (
	copySearchTermsRangesDDL = `create table loadtest_fills.search_terms_ranges (first_page bigint primary key)`

	copySearchTermsCutSQL = `insert into loadtest_fills.search_terms_ranges (first_page)
		select generate_series(0::bigint, pg_relation_size('public.search_items') / current_setting('block_size')::bigint, $1::bigint)`

	copySearchTermsRangeSQL = `insert into public.search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
		select s.kind, s.id, c.lexemes, c.counts, c.length, (select public.search_items_bm25_fingerprint(public.search_items_bm25_config()))
		from public.search_items s cross join lateral public.search_items_bm25_terms_of(s.text) c
		where s.ctid >= $1::text::tid and s.ctid < $2::text::tid and octet_length(s.text) > public.search_items_bm25_min_bytes()`
)

// writeCopySearchWords writes the word counts and the stored words of long texts at the same time: both only read
// search_items, and they write different tables.
func (mp *copyMultiplier) writeCopySearchWords(ctx context.Context, logger *log.Logger) error {
	return inParallel(ctx, 2, []func(context.Context, *log.Logger) error{mp.writeCopySearchCounts, mp.writeCopySearchTerms},
		func(ctx context.Context, write func(context.Context, *log.Logger) error) error {
			return write(ctx, logger)
		})
}

func (mp *copyMultiplier) writeCopySearchCounts(ctx context.Context, logger *log.Logger) error {
	began := time.Now()
	wrote, err := mp.runStep(ctx, copyStepSearchFillCounts, "", 0, func(tx pgx.Tx) error {
		// allowScanWorkers lets a statement take as many workers as the session's limit says by then.
		if _, err := tx.Exec(ctx, copySearchOwnWorkers); err != nil {
			return err
		}
		if err := allowScanWorkers(ctx, tx); err != nil {
			return err
		}
		return execCopySearchStatements(ctx, tx, copySearchCountsStatements)
	})
	if err != nil {
		return fmt.Errorf("%s: %w", copyStepSearchFillCounts, err)
	}
	if wrote {
		logger.Printf("%s: wrote them in %s", copyStepSearchFillCounts, time.Since(began).Round(time.Millisecond))
	}
	return nil
}

// writeCopySearchTerms cuts search_items by its pages, which stand still while the fill is its only writer.
func (mp *copyMultiplier) writeCopySearchTerms(ctx context.Context, logger *log.Logger) error {
	done, err := mp.progress.done(ctx, copyStepSearchFillStored, "", 0)
	if err != nil || done {
		return err
	}
	if err := pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error {
		var cut bool
		if err := tx.QueryRow(ctx, `select to_regclass('loadtest_fills.search_terms_ranges') is not null`).Scan(&cut); err != nil || cut {
			return err
		}
		if _, err := tx.Exec(ctx, copySearchTermsRangesDDL); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, copySearchTermsCutSQL, copySearchTermsPages)
		return err
	}); err != nil {
		return fmt.Errorf("%s: cut the pages of search_items into ranges: %w", copyStepSearchFillStored, err)
	}
	rows, err := mp.db.Pool.Query(ctx, `select first_page from loadtest_fills.search_terms_ranges order by 1`)
	if err != nil {
		return fmt.Errorf("%s: read the ranges left: %w", copyStepSearchFillStored, err)
	}
	ranges, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("%s: read the ranges left: %w", copyStepSearchFillStored, err)
	}
	began := time.Now()
	logger.Printf("%s: writing %d ranges of search_items with %d sessions", copyStepSearchFillStored, len(ranges), copySearchTermsSessions)
	var written atomic.Int64
	if err := inParallel(ctx, copySearchTermsSessions, ranges, func(ctx context.Context, first int64) error {
		if err := pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error { return writeCopySearchTermsRange(ctx, tx, first) }); err != nil {
			return fmt.Errorf("%s: the %d pages from page %d: %w", copyStepSearchFillStored, copySearchTermsPages, first, err)
		}
		if n := written.Add(1); n%copySearchTermsRangesLogStep == 0 {
			logger.Printf("%s: %d of %d ranges in %s", copyStepSearchFillStored, n, len(ranges), time.Since(began).Round(time.Second))
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := mp.runStep(ctx, copyStepSearchFillStored, "", 0, func(tx pgx.Tx) error {
		return execCopySearchStatements(ctx, tx, []string{
			`drop table loadtest_fills.search_terms_ranges`,
			copySearchNotesEmptySQL,
			`alter table public.search_items enable trigger search_items_word_counts_insert, enable trigger search_items_bm25_terms_insert`,
		})
	}); err != nil {
		return fmt.Errorf("%s: %w", copyStepSearchFillStored, err)
	}
	logger.Printf("%s: wrote them in %s", copyStepSearchFillStored, time.Since(began).Round(time.Millisecond))
	return nil
}

func writeCopySearchTermsRange(ctx context.Context, tx pgx.Tx, first int64) error {
	// A plan that does not know the pages can read the whole table for each range.
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_custom_plan"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, copySearchTermsRangeSQL, fmt.Sprintf("(%d,0)", first), fmt.Sprintf("(%d,0)", first+copySearchTermsPages)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `delete from loadtest_fills.search_terms_ranges where first_page = $1`, first)
	return err
}

func execCopySearchStatements(ctx context.Context, tx pgx.Tx, statements []string) error {
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", firstLine(statement), err)
		}
	}
	return nil
}
