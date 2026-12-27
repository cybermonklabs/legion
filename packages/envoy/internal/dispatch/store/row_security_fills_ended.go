package store

import (
	"cmp"
	"strings"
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

// keyFillsEndedSQL refuses a database that holds work while one of its key fills has not ended. After its end no row can
// lose its keys, since each write stamps its row. A new database has no ended fill, and no row but the built-in ones.
func keyFillsEndedSQL() string {
	var fills []string
	for _, fill := range rowSecurityKeyFills() {
		fills = append(fills, "'"+cmp.Or(fill.progress, fill.table)+"'")
	}
	return `do $$
declare
    unfinished text;
begin
    if exists (select from public.projects) or exists (select from public.issues)
        or exists (select from public.events) or exists (select from public.agent_sessions) then
        select fill.name into unfinished
        from unnest(array[` + strings.Join(fills, ", ") + `]) fill(name)
        where not exists (select from public.key_fills done where done.table_name = fill.name and done.done_at is not null)
        order by fill.name limit 1;
        if unfinished is not null then
            raise exception 'the key fill of % has not ended, so nothing was changed', unfinished
                using errcode = 'object_not_in_prerequisite_state',
                    hint = 'Let the release before this one finish its key fill, then start this release again.';
        end if;
    end if;
end
$$;
`
}
