-- 20270102110007_verification_owe_document_blocks.up.sql
--
-- A check block of an issue's Verification document marks the issue owed to the verification writer
-- where it comes, goes, or its document, id, type, text or changed version moves: the check states
-- read the type, text and changed version (20261206090019), and the live index finds a check by its
-- document and id.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on document_blocks alone, which stops its writes
-- and no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_document_blocks_insert after insert on document_blocks
  for each row when (new.type = 'check') execute function verification_owe_on_verification_document();
create trigger verification_owe_document_blocks_update after update on document_blocks
  for each row when ((old.type = 'check' or new.type = 'check')
    and (old.artifact_id, old.block_id, old.type, old.text_sha256, old.changed_version)
    is distinct from (new.artifact_id, new.block_id, new.type, new.text_sha256, new.changed_version))
  execute function verification_owe_on_verification_document();
create trigger verification_owe_document_blocks_delete after delete on document_blocks
  for each row when (old.type = 'check') execute function verification_owe_on_verification_document();
