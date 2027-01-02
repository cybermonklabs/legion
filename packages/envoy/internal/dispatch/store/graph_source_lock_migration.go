//go:build testhooks

package store

import "fmt"

const graphSourceLocks = "20270102010004_graph_source_locks"

const graphSourceLockSignature = `public.dispatch_lock_graph_inputs(
  node_kinds text[], node_ids text[], node_projects text[],
  tuple_from_kinds text[], tuple_from_ids text[], tuple_kinds text[],
  tuple_to_kinds text[], tuple_to_ids text[],
  message_ids uuid[], message_to_kinds text[], message_to_ids text[]
)`

// GraphSourceLockMigration renders the function that locks the sources of a batch of graph rows and of the references of
// messages before the first of them is written, and its grants.
func GraphSourceLockMigration() (RowSecurityMigration, error) {
	body, err := RowSecurityLockBodySQL(RowSecurityClasses, []RowSecurityLockInput{
		{
			Table: "graph_nodes",
			Rows: `select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)`,
		},
		{
			Table: "graph_tuples",
			Rows: `select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)`,
		},
		{
			Table: "message_block_refs",
			Rows: `select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)`,
		},
	})
	if err != nil {
		return RowSecurityMigration{}, err
	}
	up := fmt.Sprintf(`create or replace function `+graphSourceLockSignature+` returns void
language plpgsql volatile security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $graph_locks$
%s
$graph_locks$;
revoke all on function %s from public;
grant execute on function %s to dispatch_app;
do $reader_grant$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function %s from dispatch_reader;
  end if;
end
$reader_grant$;
`, body, graphSourceLockIdentity, graphSourceLockIdentity, graphSourceLockIdentity)
	return RowSecurityMigration{Name: graphSourceLocks, Up: up,
		Down: "drop function " + graphSourceLockIdentity + ";\n" + forgetsVersion(graphSourceLocks)}, nil
}
