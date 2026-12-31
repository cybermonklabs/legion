package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const copyStepFillIndexes = "indexes set aside for the fill"

// copyFillTextTables are the tables of the key fill whose text has a GIN index, without search_items, which the
// scrub empties.
var copyFillTextTables = []string{"asks", "comments", "document_search", "issues", "messages", "search_text_versions"}

// copyFillIndexSets are the indexes into which an update of a row's keys enters its whole text or its vector
// again, a page for almost each word. No statement or trigger of the key fill finds a row by one of them: they
// answer a search alone. The btree and hash indexes stay, since the fill reads by those. So do the indexes of
// graph_tuples and of the partitions of meaning_vectors, which the fill does not write.
func copyFillIndexSets(opts copyOptions) []copyIndexSet {
	tuples, vectors := copyIndexSets(opts)
	sets := []copyIndexSet{vectors}
	for _, table := range copyFillTextTables {
		set := tuples
		set.table = table
		set.where = `a.amname = 'gin' and exists (select from pg_attribute held where held.attrelid = x.indrelid and held.attnum = any(x.indkey) and held.atttypid = 'tsvector'::regtype)`
		sets = append(sets, set)
	}
	for i := range sets {
		sets[i].step = copyStepFillIndexes
		sets[i].kept = fmt.Sprintf(`(select held.name, held.definition, held.bytes
			from public.loadtest_copy_progress p cross join lateral jsonb_to_recordset(p.record) held (of_table text, name text, definition text, bytes bigint)
			where p.copy_id = %s and p.step = %s and held.of_table = %s)`,
			store.QuoteLiteral(opts.CopyID), store.QuoteLiteral(copyStepFillIndexes), store.QuoteLiteral(sets[i].table))
	}
	return sets
}

type copyFillIndex struct {
	Table      string `json:"of_table"`
	Name       string `json:"name"`
	Definition string `json:"definition"`
	Removal    string `json:"-"`
	Bytes      int64  `json:"bytes"`
}

// setFillIndexesAside drops the indexes of copyFillIndexSets. The record of their definitions stands exactly as long
// as they are away, in a dump too.
func (mp *copyMultiplier) setFillIndexesAside(ctx context.Context, opts copyOptions) error {
	if _, err := mp.runRecordedStep(ctx, copyStepFillIndexes, "", 0, func(tx pgx.Tx) ([]byte, error) {
		kept := []copyFillIndex{}
		for _, set := range copyFillIndexSets(opts) {
			rows, err := tx.Query(ctx, `select $1::text, name, definition, removal, bytes from (`+set.catalogSQL()+`) c order by name`, set.table)
			if err != nil {
				return nil, err
			}
			indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[copyFillIndex])
			if err != nil {
				return nil, err
			}
			kept = append(kept, indexes...)
		}
		for _, index := range kept {
			if _, err := tx.Exec(ctx, index.Removal); err != nil {
				return nil, fmt.Errorf("%s: %w", index.Removal, err)
			}
		}
		return json.Marshal(kept)
	}); err != nil {
		return fmt.Errorf("set aside the indexes that only a search reads: %w", err)
	}
	return nil
}

// putFillIndexesBack builds them again and forgets the record and each build's step, by whose names the multiply
// tells which of its own builds are done.
func (mp *copyMultiplier) putFillIndexesBack(ctx context.Context, logger *log.Logger, opts copyOptions) error {
	aside, err := mp.progress.done(ctx, copyStepFillIndexes, "", 0)
	if err != nil || !aside {
		return err
	}
	sets := copyFillIndexSets(opts)
	if err := mp.buildIndexesLeft(ctx, logger, time.Time{}, sets...); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error {
		for _, set := range sets {
			if err := set.checkBuilt(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = $1 and (step = $2 or starts_with(step, $3))`,
			mp.progress.copyID, copyStepFillIndexes, copyStepBuildIndex+" "); err != nil {
			return fmt.Errorf("forget the indexes that the fill set aside: %w", err)
		}
		return nil
	})
}
