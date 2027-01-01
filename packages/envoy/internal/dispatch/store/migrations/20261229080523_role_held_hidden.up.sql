-- A role is hidden from a reader where every session that holds it is. The policy of graph_tuples hides what names a hidden
-- session, so to dispatch_app a role that only hidden sessions hold and a role that nobody holds look the same. This
-- function runs as the tables' owner and says of the one role that it is given whether the first is so for the reader.
-- It asks session_clause_visible, which every other read of this release asks about a session (access.SessionClause), or a
-- role could show whose holders the same reader does not see.
create function public.dispatch_role_held_hidden(asked text, reader jsonb) returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce(not bool_or(public.session_clause_visible(holder.to_id, reader, record.filled)), false)
    from (select exists (select from public.session_projects_filled) as filled) record
    cross join public.graph_tuples holder
   where holder.from_kind = 'role' and holder.from_id = asked and holder.kind = 'held_by'
     and holder.to_kind = 'session' and holder.asserted
     and not exists (
       select from public.graph_tuples later
        where later.from_kind = holder.from_kind and later.from_id = holder.from_id
          and later.kind = holder.kind and later.to_kind = holder.to_kind
          and later.to_id = holder.to_id and later.seq > holder.seq)
$$;
revoke all on function public.dispatch_role_held_hidden(text, jsonb) from public;
grant execute on function public.dispatch_role_held_hidden(text, jsonb) to dispatch_app;
