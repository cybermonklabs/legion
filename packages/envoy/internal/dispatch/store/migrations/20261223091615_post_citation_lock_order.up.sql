-- Extend the released comment index's lock hook to message indexing. Its first state insert
-- precedes either writer's deletion of stale citations. PostgreSQL keeps the installed comment
-- trigger attached to this function by identity when the function is renamed.
alter function public.dispatch_share_existing_comment_citation_sessions() rename to dispatch_share_existing_post_citation_sessions;
create or replace function public.dispatch_share_existing_post_citation_sessions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare kinds text[]; ids text[];
begin
  if tg_table_name = 'message_block_state' then
    select array_agg(r.to_kind), array_agg(r.to_id) into kinds, ids
    from public.message_block_refs r where r.message_id = new.message_id;
  else
    select array_agg(r.to_kind), array_agg(r.to_id) into kinds, ids
    from public.comment_block_refs r where r.comment_id = new.comment_id;
  end if;
  if kinds is not null then
    perform public.dispatch_share_item_session_keys(kinds, ids);
  end if;
  return new;
end $$;
create trigger message_block_state_citation_order before insert on public.message_block_state
  for each row when (pg_trigger_depth() = 0) execute function public.dispatch_share_existing_post_citation_sessions();
