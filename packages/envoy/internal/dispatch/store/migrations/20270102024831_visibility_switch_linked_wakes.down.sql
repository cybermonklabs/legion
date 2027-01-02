-- Restores both functions as 20261231211518_baseline.up.sql made them, and drops the rows that only the newer release reads.
-- Run it only once no process serves a build that reads them: a switch is then told to the switched project alone.
create or replace function public.delivery_rank_visibility_revision() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform delivery_rank_advance_project(new.key);
  return null;
end $$;

create or replace function public.delivery_rank_commit_inputs() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  owner_key text;
begin
  for owner_key in
    with claimed as (
      update delivery_rank_order_wakes set advanced = true where writer = new.writer and not advanced
      returning project_key
    ) select project_key from claimed order by project_key
  loop
    perform delivery_rank_advance_project(owner_key);
  end loop;
  if found then
    perform pg_notify('dispatch_rank_orders', '');
  end if;
  return null;
end $$;

delete from delivery_rank_order_wakes where writer <= 0;
