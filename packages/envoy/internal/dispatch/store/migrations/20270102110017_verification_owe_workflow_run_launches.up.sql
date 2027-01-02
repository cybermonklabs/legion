-- 20270102110017_verification_owe_workflow_run_launches.up.sql
--
-- A task run's launch marks its issue owed to the verification writer where a column that a
-- decision reads moves, beside the columns of 20270102060013: its session, retirement and end among
-- them.
--
-- It leaves out team_lifecycle_event_id, task, kind, place and start_no, which no decision reads,
-- and project_key, a row-security key.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_run_launches alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_run_launches_read after update on workflow_run_launches
  for each row when ((old.run_id, old.launch, old.session, old.retired, old.agent_key, old.end_result, old.readiness_revision,
      old.execution_model, old.ended_at, old.scope_end, old.review_base, old.binding_id,
      old.review_comparison, old.durable_reports)
    is distinct from (new.run_id, new.launch, new.session, new.retired, new.agent_key, new.end_result, new.readiness_revision,
      new.execution_model, new.ended_at, new.scope_end, new.review_base, new.binding_id,
      new.review_comparison, new.durable_reports))
  execute function verification_owe_on_workflow_run_launches();
