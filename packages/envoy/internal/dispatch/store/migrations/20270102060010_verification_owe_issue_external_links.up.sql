-- 20270102060010_verification_owe_issue_external_links.up.sql
--
-- An issue link that names a pull request or an imported issue marks owed to the verification
-- writer the link's issue and the issue that owns that pull request.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on issue_external_links alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_issue_external_links_insert after insert on issue_external_links
  for each row execute function verification_owe_on_issue_external_links();
create trigger verification_owe_issue_external_links_update after update on issue_external_links
  for each row when ((old.issue_key, old.url) is distinct from (new.issue_key, new.url))
  execute function verification_owe_on_issue_external_links();
create trigger verification_owe_issue_external_links_delete after delete on issue_external_links
  for each row execute function verification_owe_on_issue_external_links();
