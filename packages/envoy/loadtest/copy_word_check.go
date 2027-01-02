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

const copyWordScoreLines = 16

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
