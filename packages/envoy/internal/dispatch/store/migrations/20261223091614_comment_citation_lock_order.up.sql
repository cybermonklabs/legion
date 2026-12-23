-- The released comment index attempts to insert its state before it deletes an old block
-- citation and inserts its replacement. A session placement takes the session key exclusively
-- before updating citations. If the index first locks an old citation row, placement can wait
-- on that row while the replacement insert waits on the session key.
--
-- Share the session keys of this comment's existing targets at the index's initial state
-- insert (including ON CONFLICT DO NOTHING), before it locks any citation row. Targets with
-- no old citation for this comment cannot have a row for placement to wait on. The replacement
-- insert still locks and reads its own targets, and placement still re-reads all citations.
create function public.dispatch_share_existing_comment_citation_sessions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  kinds text[];
  ids text[];
begin
  select array_agg(r.to_kind), array_agg(r.to_id) into kinds, ids
  from public.comment_block_refs r where r.comment_id = new.comment_id;
  if kinds is not null then
    perform public.dispatch_share_item_session_keys(kinds, ids);
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_share_existing_comment_citation_sessions() from public;
grant execute on function public.dispatch_share_existing_comment_citation_sessions() to dispatch_app;

-- A nested state insert only raises the owed marker; the index has its own direct insert.
create trigger comment_block_state_citation_order before insert on public.comment_block_state
  for each row when (pg_trigger_depth() = 0)
  execute function public.dispatch_share_existing_comment_citation_sessions();
