package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// builtInRowKeysSQL gives the rows that migrations wrote before the tables had stamps their keys. A new
// database holds them when it reaches this migration, and its first fill runs only after the last one.
// The nodes come first, because a value takes its keys from its node.
func builtInRowKeysSQL(classes RowSecurityList) string {
	const kinds = `('attribute', 'constraint', 'lens_kind', 'supertag')`
	return `update public.graph_nodes t set id = id
where t.kind in ` + kinds + ` and t.made_by ->> 'kind' = 'system'
    and (` + classes.unfilledRow("graph_nodes", "t") + `);
update public.graph_tuples t set seq = seq
where t.from_kind in ` + kinds + ` and t.who ->> 'kind' = 'system'
    and (` + classes.unfilledRow("graph_tuples", "t") + `);
`
}

// RowSecurityStoredKeysSQL refuses a database in which a row that anybody stored still lacks its keys.
// It asks the rows and not key_fills, because a new database has no finished fill.
func RowSecurityStoredKeysSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	sql.WriteString(builtInRowKeysSQL(classes))
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if !table.installed() {
			continue
		}
		unfilled := classes.unfilledRow(name, "t")
		if len(table.CustomKeyColumns) != 0 {
			if !slices.Equal(table.CustomKeyColumns, searchRecordKeyColumns) {
				return "", fmt.Errorf("row security: %s has key columns of its own, and none of them says that its row is filled", name)
			}
			unfilled = "t.maker_key is null or t.filter_project_keys is null"
		}
		fmt.Fprintf(&sql, `do $$
begin
    if exists (select from %s t where %s) then
        raise exception '%s holds a row without its keys, so nothing was changed'
            using errcode = 'object_not_in_prerequisite_state',
                hint = 'Let the key fill of the release before this one finish, then start this release again.';
    end if;
end
$$;
`, pgx.Identifier{"public", name}.Sanitize(), unfilled, name)
	}
	return sql.String(), nil
}
