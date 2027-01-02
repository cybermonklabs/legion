-- 20270102110019_verification_owe_issue_links.up.sql
--
-- An issue's blocker link marks the issue that it blocks (issue_key) owed to the verification
-- writer where it comes, goes or moves: a decision under a task plan reads the issue's blockers.
--
-- The update trigger compares the row's own columns alone: a fill or a propagation of its
-- row-security keys changes no decision and marks nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on issue_links alone, which stops its writes and
-- no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_issue_links_insert after insert on issue_links
  for each row execute function verification_owe_on_issue_row();
create trigger verification_owe_issue_links_update after update on issue_links
  for each row when ((old.issue_key, old.kind, old.target_key)
    is distinct from (new.issue_key, new.kind, new.target_key))
  execute function verification_owe_on_issue_row();
create trigger verification_owe_issue_links_delete after delete on issue_links
  for each row execute function verification_owe_on_issue_row();
