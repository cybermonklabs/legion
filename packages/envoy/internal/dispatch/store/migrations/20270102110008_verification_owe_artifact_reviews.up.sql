-- 20270102110008_verification_owe_artifact_reviews.up.sql
--
-- A review of an issue's Verification document marks the issue owed to the verification writer
-- where it comes, goes, or a column that decides the standing approval moves
-- (docs.StandingDesignVersionSQL).
--
-- The update trigger leaves out the reason, the ask, the content digest and the row-security keys.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifact_reviews alone, which stops its writes
-- and no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_artifact_reviews_insert after insert on artifact_reviews
  for each row execute function verification_owe_on_verification_document();
create trigger verification_owe_artifact_reviews_update after update on artifact_reviews
  for each row when ((old.id, old.artifact_id, old.version, old.state, old.actor, old.created_at, old.event_seq, old.kind,
      old.carries_version, old.parent_issue_key, old.recorded_at)
    is distinct from (new.id, new.artifact_id, new.version, new.state, new.actor, new.created_at, new.event_seq, new.kind,
      new.carries_version, new.parent_issue_key, new.recorded_at))
  execute function verification_owe_on_verification_document();
create trigger verification_owe_artifact_reviews_delete after delete on artifact_reviews
  for each row execute function verification_owe_on_verification_document();
