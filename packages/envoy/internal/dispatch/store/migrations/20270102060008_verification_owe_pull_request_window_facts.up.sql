-- 20270102060008_verification_owe_pull_request_window_facts.up.sql
--
-- The merge window's facts of a pull request mark its issue owed to the verification writer where
-- pull_request_head_in_repo's answer changes with the head unchanged, and the pull requests stacked
-- on its head branch where the repository proof of its head changes. The update trigger fires only
-- where a column either reads moves; the trigger function compares the answers before and after.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on pull_request_window_facts alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_pull_request_window_facts_insert after insert on pull_request_window_facts
  for each row execute function verification_owe_on_pull_request_window_facts();
create trigger verification_owe_pull_request_window_facts_update after update on pull_request_window_facts
  for each row when ((old.repo, old.number, old.head_sha, old.event_at, old.cross_repository)
    is distinct from (new.repo, new.number, new.head_sha, new.event_at, new.cross_repository))
  execute function verification_owe_on_pull_request_window_facts();
create trigger verification_owe_pull_request_window_facts_delete after delete on pull_request_window_facts
  for each row execute function verification_owe_on_pull_request_window_facts();
