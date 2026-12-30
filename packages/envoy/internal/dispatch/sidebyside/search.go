package sidebyside

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	searchItems     = "search_items"
	searchOrderWait = time.Minute
)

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
// written since the last search, it rewrites search_items in order, without its dead rows, and reads
// its statistics afresh.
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
		if err := orderSearchItems(ctx, q); err != nil {
			return fmt.Errorf("order %s: %w", searchItems, err)
		}
	}
	o.kept = true
	return nil
}

// orderSearchItems rewrites the table until no dead row of it is left, which a transaction still open can
// keep. The flush sends the server's statistics the rows that this session killed before n_dead_tup is read:
// ANALYZE has already taken them off, so without it the count reads zero while a dead row stands.
func orderSearchItems(ctx context.Context, q Querier) error {
	ctx, cancel := context.WithTimeout(ctx, searchOrderWait)
	defer cancel()
	for {
		if _, err := q.Exec(ctx, `
			begin;
			set local client_min_messages = warning;
			set local max_parallel_maintenance_workers = 0;
			create index side_by_side_order on public.search_items (written_at, kind, issue_key, name, md5(text));
			cluster public.search_items using side_by_side_order;
			drop index public.side_by_side_order;
			analyze public.search_items;
			commit;
			select pg_stat_force_next_flush()`); err != nil {
			return err
		}
		rows, err := q.Query(ctx, `select n_dead_tup from pg_stat_user_tables where relid = 'public.search_items'::regclass`)
		if err != nil {
			return fmt.Errorf("count its dead rows: %w", err)
		}
		dead, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
		if err != nil {
			return fmt.Errorf("count its dead rows: %w", err)
		}
		if dead == 0 {
			return nil
		}
		if _, err := q.Exec(ctx, `select pg_sleep(0.01)`); err != nil {
			return fmt.Errorf("wait for the transactions that may still read %d dead rows: %w", dead, err)
		}
	}
}
