-- 20270101054100_graph_supertags_work_records.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as, once no node of these
-- types is left. The last statement deletes the migration's version row, so the next boot of a
-- release that carries it applies it again.
delete from public.graph_tuples where from_kind = 'supertag'
  and from_id in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step');
delete from public.graph_nodes where kind = 'supertag'
  and id in ('attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step');
delete from schema_migrations where version = 20270101054100;
