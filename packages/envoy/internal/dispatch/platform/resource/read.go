package resource

import (
	"context"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// Rows are all the rows of a list in SQL. From is the statement from its from to the end of its where, with
// its Arguments, and Select is the select before it, whose row Scan reads. Place is where a row stands in
// the list's order, whose columns From names.
type Rows[T any] struct {
	Select, From string
	Arguments    []any
	Scan         pgx.RowToFunc[T]
	Place        func(T) keyset.Place
}

// Querier is a connection, a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Read answers the rows of page, the address of the next page, and the number of all rows. Its two
// statements agree where q is one snapshot.
func Read[T any](ctx context.Context, q Querier, page PlacePage, rows Rows[T]) (items []T, next *string, total int, err error) {
	if err := q.QueryRow(ctx, "select count(*) "+rows.From, rows.Arguments...).Scan(&total); err != nil {
		return nil, nil, 0, err
	}
	behind, place := page.Behind(len(rows.Arguments) + 1)
	read, err := q.Query(ctx, rows.Select+" "+rows.From+" and "+behind+" order by "+page.Order.Terms()+" limit "+strconv.Itoa(page.Fetch()),
		slices.Concat(rows.Arguments, place)...)
	if err != nil {
		return nil, nil, 0, err
	}
	if items, err = pgx.CollectRows(read, rows.Scan); err != nil {
		return nil, nil, 0, err
	}
	items, next = keyset.Cut(page.Page, items, rows.Place)
	return items, next, total, nil
}
