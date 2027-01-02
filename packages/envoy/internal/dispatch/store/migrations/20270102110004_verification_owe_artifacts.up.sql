-- 20270102110004_verification_owe_artifacts.up.sql
--
-- A document that plays, or played, an issue's Verification role marks that issue owed to the
-- verification writer where it comes, goes, or its issue, role or slug moves.
--
-- The update trigger compares those columns alone: a fill or a propagation of the row-security keys
-- (project_key, owner, parties, the writer columns) changes no decision and marks nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifacts alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its
-- own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_artifacts_insert after insert on artifacts
  for each row when (new.issue_key is not null and (new.role = 'verification' or new.role is null and new.slug = 'verification-md')) execute function verification_owe_on_artifacts();
create trigger verification_owe_artifacts_update after update on artifacts
  for each row when ((old.issue_key, old.role, old.slug)
    is distinct from (new.issue_key, new.role, new.slug))
  execute function verification_owe_on_artifacts();
create trigger verification_owe_artifacts_delete after delete on artifacts
  for each row when (old.issue_key is not null and (old.role = 'verification' or old.role is null and old.slug = 'verification-md')) execute function verification_owe_on_artifacts();
