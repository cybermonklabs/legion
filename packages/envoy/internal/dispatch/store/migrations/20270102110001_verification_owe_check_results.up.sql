-- 20270102110001_verification_owe_check_results.up.sql
--
-- A check result marks the issue whose check it records owed to the verification writer where it
-- comes, goes, or a column of its own moves, as a CI supersession moves ci_superseded.
--
-- The update trigger compares the row's own columns alone: a fill or a propagation of its
-- row-security keys changes no decision and marks nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_results alone, which stops its writes
-- and no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_check_results_insert after insert on check_results
  for each row execute function verification_owe_on_check_results();
create trigger verification_owe_check_results_update after update on check_results
  for each row when ((old.id, old.issue_key, old.check_issue_key, old.check_artifact_id, old.check_block_id, old.check_version,
      old.check_sha256, old.role, old.surface, old.run, old.observed, old.commit_sha, old.negative_control,
      old.failed, old.skipped, old.excluded, old.verdict, old.screenshots, old.session, old.actor,
      old.created_at, old.event_seq, old.commit_repo, old.check_subject, old.check_program, old.carried_from,
      old.ci_absent, old.ci_superseded, old.ci_superseding_run_id, old.recorded_at, old.run_branch)
    is distinct from (new.id, new.issue_key, new.check_issue_key, new.check_artifact_id, new.check_block_id, new.check_version,
      new.check_sha256, new.role, new.surface, new.run, new.observed, new.commit_sha, new.negative_control,
      new.failed, new.skipped, new.excluded, new.verdict, new.screenshots, new.session, new.actor,
      new.created_at, new.event_seq, new.commit_repo, new.check_subject, new.check_program, new.carried_from,
      new.ci_absent, new.ci_superseded, new.ci_superseding_run_id, new.recorded_at, new.run_branch))
  execute function verification_owe_on_check_results();
create trigger verification_owe_check_results_delete after delete on check_results
  for each row execute function verification_owe_on_check_results();
