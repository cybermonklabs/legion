package sidebyside

import (
	"context"
	"fmt"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"
)

const searchItems = "search_items"

var searchReads = regexp.MustCompile(`^/api/v[12]/(search|search/results|search-results)(\?|$)`)

// SearchOrder keeps a database's search_items in the order its items were written, which the
// recorder and both sides share. A search takes the best items of a kind from an index, and where
// more items score alike than it takes, the index takes those that lie first in the table: each
// server's own writes and vacuums decide where an item lies. In one order, every server takes the
// same, and a head that scores, filters or orders otherwise still answers otherwise.
type SearchOrder struct{ kept bool }

// Wrote notes the rows a server wrote.
func (o *SearchOrder) Wrote(tables ...string) {
	o.kept = o.kept && !slices.Contains(tables, searchItems)
}

// Before readies the database for a request to target: where the request searches and an item was
// written since the last search, it rewrites search_items in order and reads its statistics afresh.
func (o *SearchOrder) Before(ctx context.Context, q Querier, target string) error {
	if o.kept || !searchReads.MatchString(target) {
		return nil
	}
	rows, err := q.Query(ctx, `select to_regclass('public.`+searchItems+`') is not null`)
	if err != nil {
		return fmt.Errorf("look for %s: %w", searchItems, err)
	}
	held, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool])
	if err != nil {
		return fmt.Errorf("look for %s: %w", searchItems, err)
	}
	if held {
		if _, err := q.Exec(ctx, `
			begin;
			set local client_min_messages = warning;
			set local max_parallel_maintenance_workers = 0;
			create index side_by_side_order on public.search_items (written_at, kind, issue_key, name, md5(text));
			cluster public.search_items using side_by_side_order;
			drop index public.side_by_side_order;
			analyze public.search_items;
			commit`); err != nil {
			return fmt.Errorf("order %s: %w", searchItems, err)
		}
	}
	o.kept = true
	return nil
}
