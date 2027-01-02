-- Drops the function that only the trigger of the dropped table project_rank_orders called. drop function locks the
-- function alone.
--
-- No .down.sql: no release at or above the rollback floor names this function.

-- squawk-ignore ban-drop-function
drop function public.delivery_rank_setting_revision();
