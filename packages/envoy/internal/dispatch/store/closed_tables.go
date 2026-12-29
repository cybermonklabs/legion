package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const openToRequestsSQL = `select held.relname::text from pg_catalog.pg_class held
	where held.relnamespace = 'public'::regnamespace and held.relkind in ('r', 'p') and held.relname = any($1::text[])
		and (has_any_column_privilege('` + RequestRole + `', held.oid, 'select, insert, update') or has_table_privilege('` + RequestRole + `', held.oid, 'delete'))
	order by held.relname collate "C"`

// tablesLeftOpen names each table that no request may use and on which RequestRole still has a right. No policy judges
// such a table, so a request could read what its viewer may not see.
func tablesLeftOpen(classes RowSecurityList) rowSecurityCondition {
	return func(ctx context.Context, q Queryer) ([]string, error) {
		var closed []string
		for name, table := range classes {
			if table.Class == RowSecurityServer && !table.View && (!table.Requests || table.ClosedLater != "") {
				closed = append(closed, name)
			}
		}
		rows, err := q.Query(ctx, openToRequestsSQL, closed)
		if err != nil {
			return nil, fmt.Errorf("read which tables requests have a right on: %w", err)
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var name string
			if err := row.Scan(&name); err != nil {
				return "", err
			}
			open := "a request can read or write every row of " + name
			if why := classes[name].ClosedLater; why != "" {
				open += ", which stands open because " + why
			}
			return open, nil
		})
	}
}
