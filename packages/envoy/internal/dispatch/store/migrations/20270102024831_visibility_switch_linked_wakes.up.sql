-- 20270102024831_visibility_switch_linked_wakes.up.sql: a switch of a project's visibility is owed to the projects that its issues are linked to.
--
-- delivery_rank_order_wakes holds three kinds of row, by writer:
--   above 0: a transaction that moved the project's order. Its commit counts the order and sets advanced.
--   below 0: a transaction that switched the project's visibility. The projects linked to it are not found yet.
--   0: a project linked to one that was switched. Its daemon is told a new number and no order, so that it reads its
--      issues again.
--
-- The switch writes only its own row. The publisher of the orders (api/issues/rank_order.go) finds the linked projects
-- once the switch has committed, so it sees each link that committed before or during the switch, and a switch takes no lock
-- on another project's number.
--
-- This replaces two functions and takes no lock on a table. In the two new kinds advanced stays false, so the release before
-- this one leaves those rows for a process of this release.
create or replace function public.delivery_rank_visibility_revision() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform delivery_rank_advance_project(new.key);
  insert into delivery_rank_order_wakes (writer, project_key) values (-txid_current(), new.key) on conflict do nothing;
  perform pg_notify('dispatch_rank_orders', '');
  return null;
end $$;

create or replace function public.delivery_rank_commit_inputs() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  owner_key text;
begin
  if new.writer <= 0 then
    return null;
  end if;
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
