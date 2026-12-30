package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const openToRequestsSQL = `select held.relname::text from pg_catalog.pg_class held
	where held.relnamespace = 'public'::regnamespace and held.relkind in ('r', 'p', 'v', 'm') and held.relname = any($1::text[])
		and (has_any_column_privilege('` + RequestRole + `', held.oid, 'select, insert, update') or has_table_privilege('` + RequestRole + `', held.oid, 'delete'))
	order by held.relname collate "C"`

// tablesLeftOpen names each table that no request may use and on which RequestRole still has a right, and each table or
// view with such a right whose class nobody has decided. No policy judges their rows, so a request could read what its
// viewer may not see.
func tablesLeftOpen(classes RowSecurityList) rowSecurityCondition {
	return func(ctx context.Context, q Queryer) ([]string, error) {
		var unjudged []string
		for name, table := range classes {
			closed := table.Class == RowSecurityServer && !table.View && (!table.Requests || table.ClosedLater != "")
			if closed || table.Class == RowSecurityOpen {
				unjudged = append(unjudged, name)
			}
		}
		rows, err := q.Query(ctx, openToRequestsSQL, unjudged)
		if err != nil {
			return nil, fmt.Errorf("read which tables requests have a right on: %w", err)
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var name string
			if err := row.Scan(&name); err != nil {
				return "", err
			}
			open := "a request can read or write every row of " + name
			if classes[name].Class == RowSecurityOpen {
				open += ", and nobody has decided yet whose rows it holds"
			}
			if why := classes[name].ClosedLater; why != "" {
				open += ", which stands open because " + why
			}
			return open, nil
		})
	}
}
