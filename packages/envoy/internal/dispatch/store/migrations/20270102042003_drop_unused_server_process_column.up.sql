-- Drops the version of Legion's state intake that each process registered.
--
-- The drop changes the catalog alone and rewrites no row. The column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names this column.
set local lock_timeout = '500ms';

alter table public.server_processes
  -- legion-envoy-v9990.0.0 does not use server_processes.legion_state_intake.
  -- squawk-ignore ban-drop-column
  drop column legion_state_intake;
