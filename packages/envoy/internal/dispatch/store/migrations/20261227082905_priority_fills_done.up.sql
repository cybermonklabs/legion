set local lock_timeout = '500ms';
create or replace function public.dispatch_priority_fills_done()
returns table (
  priority_members_done boolean,
  priority_members_fields_done boolean,
  priority_members_order_done boolean,
  issue_resolved_done boolean
)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if pg_catalog.to_regclass('public.priority_members_fill') is not null then
    select f.done into priority_members_done from public.priority_members_fill f;
  end if;
  if pg_catalog.to_regclass('public.priority_members_fields_fill') is not null then
    select f.done into priority_members_fields_done from public.priority_members_fields_fill f;
  end if;
  if pg_catalog.to_regclass('public.priority_members_order_fill') is not null then
    select f.done into priority_members_order_done from public.priority_members_order_fill f;
  end if;
  if pg_catalog.to_regclass('public.issue_resolved_fill') is not null then
    select f.done into issue_resolved_done from public.issue_resolved_fill f;
  end if;
  return next;
end
$$;
revoke all on function public.dispatch_priority_fills_done() from public, dispatch_row_limited;
grant execute on function public.dispatch_priority_fills_done() to dispatch_app;
do $reader_grant$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_priority_fills_done() from dispatch_reader;
  end if;
end
$reader_grant$;
