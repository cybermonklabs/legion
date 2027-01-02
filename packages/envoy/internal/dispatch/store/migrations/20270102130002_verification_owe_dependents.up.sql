-- 20270102130002_verification_owe_dependents.up.sql
--
-- A mark of an issue in verification_owed marks owed, in the same transaction, every issue whose
-- decision reads that issue, transitively (verification_owe_dependents, 20270102130001). The insert
-- trigger fires on each new mark. The update trigger fires where verification_owe marks an issue
-- that is already owed (its upsert raises the row's gen) or a row comes to name another issue; the
-- writer's own updates of a kept mark (its due time and failures) mark nothing. The table has no
-- row-security keys, so no key fill or propagation writes it.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on verification_owed alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_dependents_insert after insert on verification_owed
  for each row execute function verification_owe_dependents();
create trigger verification_owe_dependents_update after update of issue_key, gen on verification_owed
  for each row when (old.issue_key is distinct from new.issue_key or old.gen is distinct from new.gen)
  execute function verification_owe_dependents();
