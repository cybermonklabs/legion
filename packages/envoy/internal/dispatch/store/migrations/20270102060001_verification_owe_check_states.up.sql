-- 20270102060001_verification_owe_check_states.up.sql
--
-- A check state marks its issue owed to the verification writer, before and after any change of the
-- row.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_states alone, which stops its writes and
-- no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The update trigger compares the row's own columns alone: a fill or a propagation of its
-- row-security keys (project_key, the target and copied parties) changes no decision and marks nothing.
set local lock_timeout = '3s';

create trigger verification_owe_check_states_insert after insert on check_states
  for each row execute function verification_owe_on_check_states();
create trigger verification_owe_check_states_update after update on check_states
  for each row when ((old.issue_key, old.repo, old.head_sha, old.check_block_id, old.check_artifact_id, old.check_version, old.state, old.reason, old.roles, old.ci_case, old.event_seq, old.ci_result_id, old.ci_log_url, old.ci_job_name)
    is distinct from (new.issue_key, new.repo, new.head_sha, new.check_block_id, new.check_artifact_id, new.check_version, new.state, new.reason, new.roles, new.ci_case, new.event_seq, new.ci_result_id, new.ci_log_url, new.ci_job_name))
  execute function verification_owe_on_check_states();
create trigger verification_owe_check_states_delete after delete on check_states
  for each row execute function verification_owe_on_check_states();
