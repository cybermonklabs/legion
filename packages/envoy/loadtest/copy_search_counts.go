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
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
// ought to have a row and those whose writes are still queued. Rows that lag
// their items refuse nothing, since the copy's search_items is written anew from the items.
type copySearchBefore struct {
	// Uncounted says why nothing was counted, "" where it was.
	Uncounted string           `json:"uncounted,omitempty"`
	Rows      map[string]int64 `json:"rows,omitempty"`
	Eligible  map[string]int64 `json:"eligible,omitempty"`
	Queued    map[string]int64 `json:"queued,omitempty"`
}

func readCopySearchBefore(ctx context.Context, pool *store.Pool) (copySearchBefore, error) {
	var out copySearchBefore
	var table bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.search_items') is not null`).Scan(&table); err != nil {
		return out, err
	}
	if !table {
		out.Uncounted = "the database's server is older than public.search_items"
		return out, nil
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

// unfilled names each kind that search_items holds and the copy's fill writes no row of. After the
// multiply nothing can tell: copy-fills counts the kinds that it writes, and passes one that it lacks.
func (b copySearchBefore) unfilled() string {
	filled := map[string]bool{}
	for _, source := range copySearchSources(versions.HeadForm) {
		filled[source.kind] = true
	}
	var kinds []string
	for _, kind := range slices.Sorted(maps.Keys(b.Rows)) {
		if !filled[kind] {
			kinds = append(kinds, fmt.Sprintf("%s (%d rows)", kind, b.Rows[kind]))
		}
	}
	return strings.Join(kinds, ", ")
}

func checkCopySearchBefore(ctx context.Context, pool *store.Pool, out io.Writer) error {
	before, err := readCopySearchBefore(ctx, pool)
	if err != nil {
		return fmt.Errorf("count search_items before the multiply: %w", err)
	}
	if err := json.NewEncoder(out).Encode(before); err != nil {
		return err
	}
	if kinds := before.unfilled(); kinds != "" {
		return errors.New("search_items holds a kind that the copy does not fill, so the copy would lack that part of production's search: " + kinds)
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
