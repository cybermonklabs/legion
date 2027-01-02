-- 20270102110006_verification_owe_artifact_versions.up.sql
--
-- A version of an issue's Verification document marks the issue owed to the verification writer
-- where it comes, goes, moves to another document or number, or its stored text is rewritten: the
-- writer reads the checks of the newest version, or of the approved one. A version whose text moves
-- to its stored form (markdown set to null) keeps its text and marks nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifact_versions alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_artifact_versions_insert after insert on artifact_versions
  for each row execute function verification_owe_on_verification_document();
create trigger verification_owe_artifact_versions_update after update on artifact_versions
  for each row when ((old.id, old.artifact_id, old.number) is distinct from (new.id, new.artifact_id, new.number)
    or new.markdown is not null and old.markdown is distinct from new.markdown)
  execute function verification_owe_on_verification_document();
create trigger verification_owe_artifact_versions_delete after delete on artifact_versions
  for each row execute function verification_owe_on_verification_document();
