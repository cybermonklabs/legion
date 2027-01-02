-- 20270102110027_verification_owe_ci_head_evidence.up.sql
--
-- An advance of a head's CI evidence generation marks owed to the verification writer the issue of
-- each pull request whose current or former head it is: CI intake advances the generation of each
-- head whose record changed (cievents.MarkOwed), in the transaction that writes the record, and the
-- writer reads the record at each head of an issue's pull requests.
--
-- The triggers fire once for each statement and read its rows, so a batch of heads marks each issue
-- in key order.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on ci_head_evidence alone, which stops its writes
-- and no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_ci_head_evidence_insert after insert on ci_head_evidence
  referencing new table as next_evidence
  for each statement execute function verification_owe_on_ci_head_evidence();
create trigger verification_owe_ci_head_evidence_update after update on ci_head_evidence
  referencing new table as next_evidence
  for each statement execute function verification_owe_on_ci_head_evidence();
