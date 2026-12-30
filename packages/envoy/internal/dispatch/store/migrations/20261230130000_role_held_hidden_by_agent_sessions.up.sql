-- access.SessionClause asks agent_sessions about a session from this release on (dispatch_session_visible). The question
-- whether hidden sessions alone hold a role asks the same, or a role could show whose holders the same reader does not see.
create or replace function public.dispatch_role_held_hidden(asked text, reader jsonb) returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce(not bool_or(public.dispatch_session_visible(holder.to_id, reader)), false)
    from public.graph_tuples holder
   where holder.from_kind = 'role' and holder.from_id = asked and holder.kind = 'held_by'
     and holder.to_kind = 'session' and holder.asserted
     and not exists (
       select from public.graph_tuples later
        where later.from_kind = holder.from_kind and later.from_id = holder.from_id
          and later.kind = holder.kind and later.to_kind = holder.to_kind
          and later.to_id = holder.to_id and later.seq > holder.seq)
$$;
