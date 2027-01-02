-- 20270102140001_check_scope_owe_artifacts.up.sql
--
-- A document that comes or goes, and a write of a document's role, issue or slug, mark the check
-- scope of each issue whose Verification document it can make or end, before and after the change
-- (check_scope_owe_document_role). The removal of an empty verification.md with no role is such a
-- delete.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifacts alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its own.
--
-- The way back is an image rollback alone: the release before settles these marks as any other.
-- The update trigger fires on a change of the role, the issue or the slug alone: a fill or a
-- propagation of the row-security keys (subject_project, owner, parties and the writer and recipient
-- columns) changes no Verification document and marks nothing.
set local lock_timeout = '3s';

create trigger check_scope_owe_document_role after insert or delete on artifacts
  for each row execute function check_scope_owe_document_role();
create trigger check_scope_owe_document_role_update after update of role, issue_key, slug on artifacts
  for each row when ((old.role, old.issue_key, old.slug) is distinct from (new.role, new.issue_key, new.slug))
  execute function check_scope_owe_document_role();
