-- 20270102110022_verification_owe_handoffs.up.sql
--
-- A handoff's body or version marks the issue of each report that names it owed to the verification
-- writer: a decision reads them through the report. An insert needs no trigger, since a report
-- names a handoff that exists (workflow_run_reports_handoff_id_fkey), and a delete removes the
-- reports that name it, whose own triggers mark their issue (20270102060012).
--
-- The update trigger leaves out project_key, a row-security key, and the rest of the row, which no
-- decision reads.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on handoffs alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its
-- own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_handoffs_update after update on handoffs
  for each row when ((old.body, old.version) is distinct from (new.body, new.version))
  execute function verification_owe_on_handoffs();
