package resource

import (
	"context"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// Rows are all the rows of a list in SQL. From is the statement from its from to the end of its where, with
// its Arguments, and names the columns of the list's order. Read adds the place of a page to it with an and, so
// a where that holds an or stands in brackets: without them, a later page repeats rows. Select is the select
// before it. Scan gets a row of Select's columns alone, and reads it with the row's Scan.
type Rows[T any] struct {
	Select, From string
	Arguments    []any
	Scan         pgx.RowToFunc[T]
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type placedRow[T any] struct {
	row   T
	place keyset.Place
}

type rowBeforePlace struct {
	pgx.CollectableRow
	place *[]*string
}

func (r rowBeforePlace) Scan(columns ...any) error {
	return r.CollectableRow.Scan(slices.Concat(columns, []any{r.place})...)
}

func (r rowBeforePlace) FieldDescriptions() []pgconn.FieldDescription {
	return withoutLast(r.CollectableRow.FieldDescriptions())
}

func (r rowBeforePlace) RawValues() [][]byte { return withoutLast(r.CollectableRow.RawValues()) }

func (r rowBeforePlace) Values() ([]any, error) {
	values, err := r.CollectableRow.Values()
	if err != nil {
		return nil, err
	}
	return withoutLast(values), nil
}

func withoutLast[T any](columns []T) []T { return columns[:len(columns)-1] }

// Read answers the rows of page, the address of the next page, and the number of all rows. Its two
// statements agree where q is one snapshot.
func Read[T any](ctx context.Context, q queryer, page PlacePage, rows Rows[T]) (items []T, next *string, total int, err error) {
	if err := q.QueryRow(ctx, "select count(*) "+rows.From, rows.Arguments...).Scan(&total); err != nil {
		return nil, nil, 0, err
	}
	behind, place := page.Behind(len(rows.Arguments) + 1)
	read, err := q.Query(ctx, rows.Select+", "+page.Order.Place()+" "+rows.From+" and "+behind+" order by "+page.Order.Terms()+" limit "+strconv.Itoa(page.Fetch()),
		slices.Concat(rows.Arguments, place)...)
	if err != nil {
		return nil, nil, 0, err
	}
	placed, err := pgx.CollectRows(read, func(row pgx.CollectableRow) (placedRow[T], error) {
		var values []*string
		item, err := rows.Scan(rowBeforePlace{row, &values})
		if err != nil {
			return placedRow[T]{}, err
		}
		place, err := page.Order.ReadPlace(values)
		return placedRow[T]{item, place}, err
	})
	if err != nil {
		return nil, nil, 0, err
	}
	placed, next = keyset.Cut(page.Page, placed, func(row placedRow[T]) keyset.Place { return row.place })
	items = make([]T, len(placed))
	for index, row := range placed {
		items[index] = row.row
	}
	return items, next, total, nil
}
