-- Drops two tables that no server from the rollback floor on reads or writes: how far the fill of the graph was, and the
-- old setting of a project's delivery order. The trigger delivery_rank_setting_revision goes with its table, and then the
-- function that only this trigger called.
--
-- Nothing else locks them, so the wait for each lock ends at once. No foreign key reaches another table.
--
-- No .down.sql: no server at or above the rollback floor names these places.
set local lock_timeout = '500ms';

-- legion-envoy-v9990.0.0 does not use graph_backfill_horizon.
-- squawk-ignore ban-drop-table
drop table public.graph_backfill_horizon;

-- legion-envoy-v9990.0.0 does not use project_rank_orders.
-- squawk-ignore ban-drop-table
drop table public.project_rank_orders;

-- squawk-ignore ban-drop-function
drop function public.delivery_rank_setting_revision();
