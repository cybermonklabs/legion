-- 20270102060002_verification_owe_check_state_sets.up.sql
--
-- A set of check states marks its issue owed to the verification writer, before and after any
-- change of the row.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_state_sets alone, which stops its writes
-- and no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The update trigger compares the row's own columns alone: a fill or a propagation of its
-- row-security keys (project_key, the target and copied parties) changes no decision and marks nothing.
set local lock_timeout = '3s';

create trigger verification_owe_check_state_sets_insert after insert on check_state_sets
  for each row execute function verification_owe_on_check_state_sets();
create trigger verification_owe_check_state_sets_update after update on check_state_sets
  for each row when ((old.issue_key, old.repo, old.head_sha, old.check_artifact_id, old.checks, old.pull_requests, old.event_seq, old.verification_serial, old.pull_checks)
    is distinct from (new.issue_key, new.repo, new.head_sha, new.check_artifact_id, new.checks, new.pull_requests, new.event_seq, new.verification_serial, new.pull_checks))
  execute function verification_owe_on_check_state_sets();
create trigger verification_owe_check_state_sets_delete after delete on check_state_sets
  for each row execute function verification_owe_on_check_state_sets();
