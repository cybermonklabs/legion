package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyWordScores prints one line for each pair of words: the index, the words, how many rows it looked at,
// the score of the last one, how many rows are missing from the index's best and how many stand too low.
//
//go:embed copy-word-scores.sql
var copyWordScores string

const (
	copyWordScoreLines = 16

	copyCheckedWords = 10
	// A word that few rows hold says little of the rows an index lost, and one that many hold is slow to read.
	copyCheckedWordRowsLeast = 100
	copyCheckedWordRowsMost  = 10000
)

// copyRowsInPlace is what the pages of search_items say of its rows before an index is built on them.
type copyRowsInPlace struct {
	UpdatedInPlace int64   `json:"updated_in_place"`
	Redirects      int64   `json:"redirects"`
	Rows           int64   `json:"rows"`
	Seconds        float64 `json:"seconds"`
}

// copyRepairStatus ends a fill that built no index because search_items must be written anew by hand first.
// cluster.sh prepare waits for that and runs the fill again.
const copyRepairStatus = 75

// requireNoRowInPlace refuses a search_items of which pg_textsearch 1.5.1 would lose rows. Its build with
// parallel workers points at the row itself, and where an update left that row in its page, a search finds
// nothing there. Neither the build nor the index's own count of documents says so.
func requireNoRowInPlace(ctx context.Context, pool *store.Pool) (copyRowsInPlace, error) {
	var found copyRowsInPlace
	began := time.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return found, err
	}
	// The rollback takes the extension away again.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `create extension if not exists pageinspect`); err != nil {
		return found, fmt.Errorf("count the rows of search_items that were updated in place: %w", err)
	}
	if err := tx.QueryRow(ctx, `select count(*) filter (where (i.t_infomask2 & 32768) <> 0), count(*) filter (where i.lp_flags = 2), count(*) filter (where i.lp_flags = 1)
		from generate_series(0, pg_relation_size('public.search_items') / current_setting('block_size')::bigint - 1) b,
			lateral (select t_infomask2, lp_flags from heap_page_items(get_raw_page('public.search_items', b))) i`).
		Scan(&found.UpdatedInPlace, &found.Redirects, &found.Rows); err != nil {
		return found, fmt.Errorf("count the rows of search_items that were updated in place: %w", err)
	}
	found.Seconds = time.Since(began).Seconds()
	if found.UpdatedInPlace != 0 || found.Redirects != 0 {
		return found, exitStatusError{copyRepairStatus, fmt.Errorf("rows updated in place: search_items holds %d of them and %d places that lead on to another row, among %d rows. "+
			"A keyword index built with workers would lose such rows, so no index of search_items was built. Only a table written anew (vacuum full) has none",
			found.UpdatedInPlace, found.Redirects, found.Rows)}
	}
	return found, nil
}

// checkCopyWordRows holds the two largest keyword indexes of search_items against a read of the whole table,
// for words that the load's searches can draw. The words are the copy's text, so each goes by its number alone.
func checkCopyWordRows(ctx context.Context, pool *store.Pool, logger *log.Logger, least int) error {
	var apart []error
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select word from (select word, sum(items) as items from public.search_word_counts group by word) w
			where items between $1 and $2 and word ~ '^[a-z]+$' and tsvector_to_array(to_tsvector('pg_catalog.english', word)) = array[word]
			order by md5(word), word limit $3`, least, copyCheckedWordRowsMost, copyCheckedWords)
		if err != nil {
			return err
		}
		words, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(words) != copyCheckedWords {
			return fmt.Errorf("only %d words of search_word_counts are in %d to %d rows, too few for the check", len(words), least, copyCheckedWordRowsMost)
		}
		if err := allowScanWorkers(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select set_config(name, 'off', true) from unnest(array['enable_indexscan', 'enable_indexonlyscan', 'enable_bitmapscan']) name`); err != nil {
			return err
		}
		held := make([]struct{ all, document int64 }, len(words))
		rows, err = tx.Query(ctx, `select w.at, count(*), count(*) filter (where s.kind = 'document')
			from public.search_items s
			cross join lateral (select to_tsvector(public.search_items_bm25_config(), s.text || '') as lexemes offset 0) t
			join (select to_tsquery('pg_catalog.simple', word) as query, at from unnest($1::text[]) with ordinality u (word, at)) w on t.lexemes @@ w.query
			group by w.at`, words)
		if err != nil {
			return err
		}
		var at int
		var all, document int64
		if _, err := pgx.ForEachRow(rows, []any{&at, &all, &document}, func() error {
			held[at-1].all, held[at-1].document = all, document
			return nil
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select set_config('enable_indexscan', 'on', true), set_config('enable_seqscan', 'off', true), set_config('enable_sort', 'off', true)`); err != nil {
			return err
		}
		for i, word := range words {
			for _, index := range []struct {
				name, text, where string
				held              int64
			}{
				{"search_items_bm25", "(s.text || '')", "true", held[i].all},
				{"search_items_bm25_document", "s.text", "s.kind = 'document'", held[i].document},
			} {
				var found int64
				// The extension answers 1,000 rows at most where the statement names no number.
				if err := tx.QueryRow(ctx, fmt.Sprintf(`select count(*) from (select 1 from public.search_items s where %s
					order by %s <@> to_bm25query($1, '%s') limit %d) found`, index.where, index.text, index.name, index.held+1), word).Scan(&found); err != nil {
					return err
				}
				logger.Printf("word %d of %d: %s finds %d rows, and the table holds %d", i+1, len(words), index.name, found, index.held)
				if found != index.held {
					apart = append(apart, fmt.Errorf("%s finds %d rows for word %d, and the table holds %d", index.name, found, i+1, index.held))
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("count rows through the keyword indexes of search_items: %w", withoutRowText(err))
	}
	return errors.Join(apart...)
}

// checkCopyWordScores runs statements, copyWordScores but in a test, and refuses an index that gives a row a
// score which lacks one of its words. They change their session's settings, so they get one of their own.
func checkCopyWordScores(ctx context.Context, pool *store.Pool, logger *log.Logger, statements string) error {
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var apart []error
	// A copy may hold no row with both words of a pair, and such a line proves nothing.
	proven := map[string]bool{"all": false, "document": false, "comment": false, "issue": false}
	lines, began := 0, time.Now()
	results := conn.PgConn().Exec(ctx, statements)
	for results.NextResult() {
		for _, line := range results.ResultReader().Read().Rows {
			lines++
			if len(line) != 6 {
				_ = results.Close()
				return fmt.Errorf("line %d of the check of the keyword indexes' scores has %d values, not 6", lines, len(line))
			}
			index, looked, missing, low := string(line[0]), string(line[2]), string(line[4]), string(line[5])
			nothing := ""
			if looked == "0" {
				nothing = ", so this line proves nothing"
			} else {
				proven[index] = true
			}
			logger.Printf("scores of the keyword index of %s, line %d of %d: %s rows%s, %s missing, %s too low, after %s",
				index, lines, copyWordScoreLines, looked, nothing, missing, low, time.Since(began).Round(time.Second))
			if missing != "0" || low != "0" {
				apart = append(apart, fmt.Errorf("line %d, the keyword index of %s: %s missing and %s too low of %s rows", lines, index, missing, low, looked))
			}
		}
	}
	if err := results.Close(); err != nil {
		return fmt.Errorf("the check of the keyword indexes' scores failed after %d lines: %w", lines, withoutRowText(err))
	}
	if lines != copyWordScoreLines {
		apart = append(apart, fmt.Errorf("the check of the keyword indexes' scores printed %d lines, not %d", lines, copyWordScoreLines))
	}
	for _, index := range slices.Sorted(maps.Keys(proven)) {
		if !proven[index] {
			apart = append(apart, fmt.Errorf("no line of the check looked at a row of the keyword index of %s", index))
		}
	}
	return errors.Join(apart...)
}
