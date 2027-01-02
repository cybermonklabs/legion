package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

type unjudgedRelation struct {
	Name, Root    string
	AsItsReader   bool
	RootProtected bool
}

// unjudgedRelationsSQL names each relation on which RequestRole has a right and whose own row security is off, with the
// table that it is a partition of. PostgreSQL shows a request no row of a table with row security and no policy.
const unjudgedRelationsSQL = `select c.relname::text, coalesce(root.relname::text, ''),
		c.relkind = 'v' and coalesce((select option_value::boolean from pg_catalog.pg_options_to_table(c.reloptions) where option_name = 'security_invoker'), false),
		coalesce(root.relrowsecurity, false)
	from pg_catalog.pg_class c
	left join pg_catalog.pg_inherits held on held.inhrelid = c.oid and c.relispartition
	left join pg_catalog.pg_class root on root.oid = held.inhparent
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relrowsecurity
		and (has_any_column_privilege('` + RequestRole + `', c.oid, 'select, insert, update') or has_table_privilege('` + RequestRole + `', c.oid, 'delete'))
	order by c.relname collate "C"`

// tablesLeftOpen names each relation that a request may read or write and whose rows no policy judges, one sentence for
// each reason. It asks the catalogue, so it also finds a relation that classes does not know. partitionsLeftOpen names the
// partitions of a table that has policies.
func tablesLeftOpen(classes RowSecurityList) rowSecurityCondition {
	return func(ctx context.Context, q Queryer) ([]string, error) {
		rows, err := q.Query(ctx, unjudgedRelationsSQL)
		if err != nil {
			return nil, fmt.Errorf("read which tables requests have a right on: %w", err)
		}
		relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[unjudgedRelation])
		if err != nil {
			return nil, fmt.Errorf("read which tables requests have a right on: %w", err)
		}
		var reasons []string
		open := map[string][]string{}
		for _, relation := range relations {
			reason := classes.whyOpen(relation)
			if reason == "" {
				continue
			}
			if len(open[reason]) == 0 {
				reasons = append(reasons, reason)
			}
			open[reason] = append(open[reason], relation.Name)
		}
		sentences := make([]string, len(reasons))
		for i, reason := range reasons {
			sentences[i] = "a request can read or write every row of " + strings.Join(open[reason], ", ") + ", " + reason
		}
		return sentences, nil
	}
}

// whyOpen says why nobody may turn row security on while a request reaches relation, and nothing where that shows no
// row that a policy would hide.
func (l RowSecurityList) whyOpen(relation unjudgedRelation) string {
	table, classed := l[relation.Name]
	if !classed {
		table, classed = l[relation.Root]
	}
	switch {
	case relation.RootProtected:
		return ""
	case !classed:
		return "and no class says whose they are"
	case table.ClosedLater != "":
		return "because " + table.ClosedLater
	case table.Class == RowSecurityOpen:
		return "and nobody has decided yet whose they are"
	case relation.AsItsReader, table.Class == RowSecurityNone, table.Class == RowSecurityServer && table.Requests:
		return ""
	case table.Class == RowSecurityServer, table.Closed != "":
		return "and no request may use them"
	default:
		return "and no policy judges whose they are"
	}
}
