package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	copyStepScrubStatistics = "scrub-statistics"
	copyStepStatistics      = "statistics"
)

// renewStatistics empties PostgreSQL's statistics of every table and analyzes it. The statistics hold
// values of the rows, which the tables' owner reads in pg_stats. ANALYZE writes none for a table with no
// rows, nor for an index whose condition no row of its sample meets, so the values that the scrub and
// the shift took out of the rows would stay there. It follows the last write of a part of the copy.
func (mp *copyMultiplier) renewStatistics(ctx context.Context, step string, logger *log.Logger) error {
	if done, err := mp.progress.done(ctx, step, "", 0); err != nil || done {
		return err
	}
	rows, err := mp.db.Pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p', 'm') and n.nspname <> 'information_schema' and n.nspname not like 'pg\_%'
		order by pg_total_relation_size(c.oid) desc`)
	if err != nil {
		return fmt.Errorf("list the tables that have statistics: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the tables that have statistics: %w", err)
	}
	began := time.Now()
	if err := inParallel(ctx, copyVacuumWorkers, tables, func(ctx context.Context, table string) error {
		if _, err := mp.runStep(ctx, step, table, 0, func(tx pgx.Tx) error { return renewTableStatistics(ctx, tx, table) }); err != nil {
			return fmt.Errorf("renew the statistics of %s: %w", table, err)
		}
		return nil
	}); err != nil {
		return err
	}
	logger.Printf("%s: %d tables in %s", step, len(tables), time.Since(began).Round(time.Millisecond))
	_, err = mp.runStep(ctx, step, "", 0, func(pgx.Tx) error { return nil })
	return err
}

// renewTableStatistics reads the columns and not pg_stats, which hides a table whose row security binds
// its owner. PostgreSQL 18 has no function that empties an extended statistics object, so each is made
// anew.
func renewTableStatistics(ctx context.Context, tx pgx.Tx, table string) error {
	if _, err := tx.Exec(ctx, `select pg_clear_attribute_stats(n.nspname::text, c.relname::text, a.attname::text, i.inherited)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace join pg_attribute a on a.attrelid = c.oid
			cross join (values (false), (true)) i (inherited)
		where (c.oid = $1::text::regclass or c.oid in (select indexrelid from pg_index where indrelid = $1::text::regclass))
			and a.attnum > 0 and not a.attisdropped and false`, table); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select unnest(array[format('drop statistics %I.%I', n.nspname, s.stxname), pg_get_statisticsobjdef(s.oid)])
		from pg_statistic_ext s join pg_namespace n on n.oid = s.stxnamespace where s.stxrelid = $1::text::regclass`, table)
	if err != nil {
		return err
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, statement := range append(statements, "analyze only "+table) {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
