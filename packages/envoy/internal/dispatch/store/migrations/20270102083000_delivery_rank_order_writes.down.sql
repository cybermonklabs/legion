-- 20270102083000_delivery_rank_order_writes.down.sql
--
-- The rollback an operator runs by hand, once every process of this release has stopped: its writes of issues need the
-- table. The release before neither writes nor reads it.
drop table public.delivery_rank_order_writes;
delete from public.schema_migrations where version = 20270102083000;
