package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func copySearchExpectedCounts(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `select 'issue',count(*) from public.issues
	 union all select 'document',count(*) from public.artifacts a join public.projects p on p.key=a.project_key
	 join public.document_search d on d.artifact_id=a.id join public.artifact_versions v on v.artifact_id=a.id and v.number=d.number where a.kind='doc'
	 union all select 'comment',count(*) from public.comments
	 union all select 'ask',count(*) from public.asks
	 union all select 'message',count(*) from public.messages m join public.issues i on i.key=m.issue_key`)
	if err != nil {
		return nil, err
	}
	return collectCopySearchCounts(rows)
}

// copySearchBefore is what search_items holds before the multiply, by kind, beside the items that
// ought to have a row. The dump's index is the only record of what production's server searches that
// the harness did not make: copy-fills checks its own rows by its own rules after the multiply, and
// passes a kind or a rule that it lacks.
type copySearchBefore struct {
	// Unjudged says why the counts are held to nothing, "" where they are.
	Unjudged string           `json:"unjudged,omitempty"`
	Rows     map[string]int64 `json:"rows,omitempty"`
	Eligible map[string]int64 `json:"eligible,omitempty"`
	Queued   map[string]int64 `json:"queued,omitempty"`
}

func readCopySearchBefore(ctx context.Context, pool *store.Pool) (copySearchBefore, error) {
	var out copySearchBefore
	var table, fill bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.search_items') is not null, to_regclass('public.search_items_fill') is not null`).Scan(&table, &fill); err != nil {
		return out, err
	}
	if !table {
		out.Unjudged = "the database's server is older than public.search_items"
		return out, nil
	}
	done := true
	if fill {
		if err := pool.QueryRow(ctx, `select coalesce(bool_and(done), false) from public.search_items_fill`).Scan(&done); err != nil {
			return out, err
		}
	}
	if !done {
		out.Unjudged = "public.search_items_fill is not done, so items stored before the server had search_items may still lack their rows"
	}
	var err error
	if out.Eligible, err = copySearchExpectedCounts(ctx, pool); err != nil {
		return out, err
	}
	if out.Rows, err = copySearchActualCounts(ctx, pool); err != nil {
		return out, err
	}
	rows, err := pool.Query(ctx, `select kind,count(distinct item_id) from public.search_items_queue group by kind`)
	if err != nil {
		return out, err
	}
	out.Queued, err = collectCopySearchCounts(rows)
	return out, err
}

// difference names each kind whose rows differ from its eligible items by more than its queue
// explains. Once the fill is done, the server's triggers queue an item at every write that can add
// or take its row, and one item has one row, so a queue of n items explains n rows and no more.
// Counts are compared, since every kind can lose the same share of its rows and keep its share.
func (b copySearchBefore) difference() string {
	if b.Unjudged != "" {
		return ""
	}
	var apart []string
	for _, kind := range slices.Sorted(maps.Keys(b.Rows)) {
		rows, eligible, queued := b.Rows[kind], b.Eligible[kind], b.Queued[kind]
		if max(rows-eligible, eligible-rows) > queued {
			apart = append(apart, fmt.Sprintf("%s: %d rows of %d items, %d of them queued", kind, rows, eligible, queued))
		}
	}
	return strings.Join(apart, "; ")
}

func checkCopySearchBefore(ctx context.Context, pool *store.Pool, out io.Writer) error {
	before, err := readCopySearchBefore(ctx, pool)
	if err != nil {
		return fmt.Errorf("count search_items before the multiply: %w", err)
	}
	if err := json.NewEncoder(out).Encode(before); err != nil {
		return err
	}
	if apart := before.difference(); apart != "" {
		return errors.New("the rows of search_items are not the database's live items, and its queue does not explain it: " + apart)
	}
	return nil
}

func collectCopySearchCounts(rows pgx.Rows) (map[string]int64, error) {
	defer rows.Close()
	counts := map[string]int64{"issue": 0, "document": 0, "comment": 0, "ask": 0, "message": 0}
	for rows.Next() {
		var kind string
		var count int64
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		counts[kind] = count
	}
	return counts, rows.Err()
}
