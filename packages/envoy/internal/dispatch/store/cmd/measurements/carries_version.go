package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/carriesversionfixture"
)

// measureCarriesVersionSize applies the shipped migration with asks first one 8 KiB page above
// 1 GiB and then exactly 1 GiB. The refusal must leave no changes; the size at the bound must
// admit the migration and fill the copied approval.
func measureCarriesVersionSize(ctx context.Context, stdout io.Writer, database *store.Store) error {
	const (
		version  = carriesversionfixture.Version
		limit    = carriesversionfixture.LimitBytes
		page     = 8192
		padPages = 16
		maxPads  = 64
		refused  = limit + page
	)
	if err := migrateFixture(ctx, database, version-1, nil); err != nil {
		return fmt.Errorf("migrate to just below the carries_version migration: %w", err)
	}
	// Keep autovacuum from adding a page between the size reading and the migration.
	if _, err := database.Pool.Exec(ctx, `alter table asks set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
		return fmt.Errorf("disable autovacuum on asks: %w", err)
	}
	artifactID, err := carriesversionfixture.SeedReviews(ctx, database.Pool)
	if err != nil {
		return err
	}
	carried, err := carriesversionfixture.InsertRequest(ctx, database.Pool, artifactID, "carried", 2, carriesversionfixture.At2)
	if err != nil {
		return err
	}

	// The wide questions approach the goal, then the narrower questions close the gap. Each
	// empty partial index adds exactly one page, so the last pages reach the exact size refused.
	if _, err := fillAsks(ctx, database, 32768, refused-padPages*page); err != nil {
		return err
	}
	sizes, err := fillAsks(ctx, database, 248, refused-padPages*page)
	if err != nil {
		return err
	}
	pads := (refused - sizes.total) / page
	if sizes.total >= limit || (refused-sizes.total)%page != 0 || pads > maxPads {
		return fmt.Errorf("the questions filled asks to %+v: want it below the %d-byte bound by a whole number of %d-byte pages, and no more than %d pages below %d bytes",
			sizes, limit, page, maxPads, refused)
	}
	for pad := range pads {
		if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`create index asks_size_pad_%d on asks (id) where false`, pad)); err != nil {
			return fmt.Errorf("create empty index %d of %d on asks: %w", pad+1, pads, err)
		}
	}

	before, err := carriesversionfixture.StoredApprovals(ctx, database.Pool)
	if err != nil {
		return err
	}
	sizes, err = readAsksSizes(ctx, database)
	if err != nil {
		return err
	}
	if sizes.total != refused {
		return fmt.Errorf("asks reads %+v with %d empty indexes, want exactly %d bytes, one page above the %d-byte bound", sizes, pads, refused, limit)
	}
	err = database.MigrateThrough(ctx, version)
	wantBytes := fmt.Sprintf("asks is %d bytes by pg_total_relation_size", sizes.total)
	wantLimit := fmt.Sprintf("above the %d bytes", limit)
	if !store.ReadSQLState(err).Is(pgerrcode.ProgramLimitExceeded) || !strings.Contains(err.Error(), wantBytes) || !strings.Contains(err.Error(), wantLimit) {
		return fmt.Errorf("the migration over asks of %+v answered %v, want its refusal (SQLSTATE %s) saying %q and %q", sizes, err, pgerrcode.ProgramLimitExceeded, wantBytes, wantLimit)
	}
	failures, err := carriesversionfixture.RollbackFailures(ctx, database.Pool, before)
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	got, err := carriesversionfixture.StoredVersion(ctx, database.Pool, carried)
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	if got != "absent" {
		failures = append(failures, fmt.Errorf("after the refusal the carried request stores carries_version %s, want it absent: the backfill ran", got))
	}
	if len(failures) != 0 {
		return errors.Join(failures...)
	}
	fmt.Fprintf(stdout, "carries-version-size: asks %d bytes (heap %d, indexes %d, toast %d), above the %d-byte bound; refused with SQLSTATE %s and left nothing\n",
		sizes.total, sizes.heap, sizes.indexes, sizes.toast, limit, pgerrcode.ProgramLimitExceeded)

	if _, err := database.Pool.Exec(ctx, `drop index asks_size_pad_0`); err != nil {
		return fmt.Errorf("drop an empty index of asks: %w", err)
	}
	sizes, err = readAsksSizes(ctx, database)
	if err != nil {
		return err
	}
	if sizes.total != limit {
		return fmt.Errorf("asks reads %+v with %d empty indexes, want exactly the %d-byte bound", sizes, pads-1, limit)
	}
	if err := database.MigrateThrough(ctx, version); err != nil {
		return fmt.Errorf("the migration over asks of exactly its %d-byte bound answered %w, want it applied", limit, err)
	}
	got, err = carriesversionfixture.StoredVersion(ctx, database.Pool, carried)
	if err != nil {
		return err
	}
	if got != "1" {
		return fmt.Errorf("after the migration at the bound the carried request stores carries_version %s, want 1", got)
	}
	fmt.Fprintf(stdout, "carries-version-size: asks %d bytes (heap %d, indexes %d, toast %d), exactly the %d-byte bound; applied and filled the carried request\n",
		sizes.total, sizes.heap, sizes.indexes, sizes.toast, limit)
	return nil
}

type asksSizes struct {
	total, heap, indexes, toast int64
}

func readAsksSizes(ctx context.Context, database *store.Store) (asksSizes, error) {
	var sizes asksSizes
	if err := database.Pool.QueryRow(ctx, `
		select pg_total_relation_size(c.oid), pg_relation_size(c.oid), pg_indexes_size(c.oid),
		       pg_total_relation_size(c.reltoastrelid)
		from pg_class c where c.oid = 'asks'::regclass
	`).Scan(&sizes.total, &sizes.heap, &sizes.indexes, &sizes.toast); err != nil {
		return asksSizes{}, fmt.Errorf("read the size of asks: %w", err)
	}
	return sizes, nil
}

// fillAsks uses the largest observed growth per question to select each batch, no more than
// half the remaining room or 64 questions. Each batch commits and checkpoints to bound the log.
// A question is made from hex digests that the PostgreSQL compressor cannot shrink by a quarter.
func fillAsks(ctx context.Context, database *store.Store, digests int, goal int64) (asksSizes, error) {
	const maxBatches = 48
	sizes, err := readAsksSizes(ctx, database)
	if err != nil {
		return asksSizes{}, err
	}
	perQuestion := int64(32 * digests)
	for batch := 0; ; batch++ {
		questions := min(64, (goal-sizes.total)/(2*perQuestion))
		if questions <= 0 {
			return sizes, nil
		}
		if batch == maxBatches {
			return asksSizes{}, fmt.Errorf("asks reads %+v after %d batches of %d-digest questions, still %d bytes below %d", sizes, batch, digests, goal-sizes.total, goal)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into asks (issue_key, author, question)
			select 'CVR-1', '{"kind":"session","id":"session-cvr"}', wide.question
			from generate_series(1, $2::integer),
			     (select string_agg(md5($1::text || ':' || g), '') as question from generate_series(1, $3::integer) g) wide
		`, fmt.Sprintf("%d-%d", digests, batch), questions, digests); err != nil {
			return asksSizes{}, fmt.Errorf("write batch %d of %d %d-digest questions: %w", batch, questions, digests, err)
		}
		if _, err := database.Pool.Exec(ctx, `checkpoint`); err != nil {
			return asksSizes{}, fmt.Errorf("checkpoint after batch %d of %d-digest questions: %w", batch, digests, err)
		}
		grown, err := readAsksSizes(ctx, database)
		if err != nil {
			return asksSizes{}, err
		}
		perQuestion = max(perQuestion, (grown.total-sizes.total+questions-1)/questions)
		sizes = grown
	}
}
