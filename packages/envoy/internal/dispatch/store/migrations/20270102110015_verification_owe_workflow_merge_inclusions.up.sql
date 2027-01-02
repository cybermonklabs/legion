-- 20270102110015_verification_owe_workflow_merge_inclusions.up.sql
--
-- A merge inclusion marks the issue of the report that it judges owed to the verification writer
-- where it comes, goes, or a column moves.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_merge_inclusions alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_merge_inclusions_insert after insert on workflow_merge_inclusions
  for each row execute function verification_owe_on_workflow_merge_inclusions();
create trigger verification_owe_workflow_merge_inclusions_update after update on workflow_merge_inclusions
  for each row when ((old.repo, old.reported_sha, old.head_sha, old.merge_sha, old.included, old.accepted_attempt,
      old.repository_id, old.pull_number, old.accepted_report, old.pull_request_id)
    is distinct from (new.repo, new.reported_sha, new.head_sha, new.merge_sha, new.included, new.accepted_attempt,
      new.repository_id, new.pull_number, new.accepted_report, new.pull_request_id))
  execute function verification_owe_on_workflow_merge_inclusions();
create trigger verification_owe_workflow_merge_inclusions_delete after delete on workflow_merge_inclusions
  for each row execute function verification_owe_on_workflow_merge_inclusions();
