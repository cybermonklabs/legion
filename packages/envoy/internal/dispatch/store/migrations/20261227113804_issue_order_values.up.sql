-- Add nullable order keys without rewriting existing issues. Boot fills old rows in
-- bounded batches. New issue_resolved rows also get their keys during the fill.
set local lock_timeout = '500ms';

alter table issue_resolved
  add column rank text collate "C",
  add column created_at timestamptz,
  add column updated_at timestamptz,
  add column project_key text,
  add column status text;

create function issue_order_on_insert() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  select i.rank, i.created_at, i.updated_at, i.project_key, i.status
    into new.rank, new.created_at, new.updated_at, new.project_key, new.status
  from public.issues i where i.key = new.issue_key;
  return new;
end $$;

create trigger issue_order_on_insert before insert on issue_resolved
  for each row execute function issue_order_on_insert();

create function issue_order_refresh(keys text[]) returns void language sql as $$
  update public.issue_resolved r
     set rank = i.rank, created_at = i.created_at, updated_at = i.updated_at,
         project_key = i.project_key, status = i.status
    from public.issues i
   where r.issue_key = i.key and i.key = any(keys)
     and (r.rank, r.created_at, r.updated_at, r.project_key, r.status)
         is distinct from (i.rank, i.created_at, i.updated_at, i.project_key, i.status)
$$;

create function issue_order_on_change() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.priority_members_trigger_lock('issue_order_on_change', false);
  perform public.issue_order_refresh(array[new.key]);
  return null;
end $$;

revoke execute on function public.issue_order_on_insert() from public;
revoke execute on function public.issue_order_on_change() from public;
revoke execute on function public.issue_order_refresh(text[]) from public;
