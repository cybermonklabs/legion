-- 20270102083000_delivery_rank_order_writes.up.sql: what each write of an issue leaves to the publisher of the delivery orders.
--
-- A write reads the projects whose order it moves and stages them in delivery_rank_order_wakes. It locks none of them, so
-- it misses a project that a link adds which commits before the write does. Its transaction therefore leaves its issues
-- here (seeds) with the projects that it staged. The publisher (api/issues/rank_order.go) reads the projects of the seeds
-- again once the write has committed, stages those that are missing, and deletes the row. So it does not matter whether the
-- server that wrote is still there.
--
-- The release before this one leaves no row here and reads none. A row that waits when it publishes the orders stays until
-- a process of this release does.
create table public.delivery_rank_order_writes (
  id bigint generated always as identity primary key,
  seeds jsonb not null,
  staged text[] not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, seeds, staged) on public.delivery_rank_order_writes to dispatch_reader;
  end if;
end
$$;
