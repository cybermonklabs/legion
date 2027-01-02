-- 20270101054600_graph_work_record_trigger_functions.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as, once the two migrations
-- after it are rolled back: their triggers call these functions. The last statement deletes the
-- migration's version row, so the next boot of a release that carries it applies it again.
drop function if exists public.graph_priority_members_recompute(), public.graph_priority_members_exclusive(),
  public.graph_step_link(), public.graph_step_node(), public.graph_merge_window_rows();
delete from schema_migrations where version = 20270101054600;
