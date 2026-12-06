-- 20261206090024_check_states_owe_pull_request_former_heads.up.sql
--
-- A former head inserted or deleted marks the check states owed of the issues that hold its open
-- pull request, attributed or linked (check_states_owe_former_head and
-- check_states_owe_pull_request, 20261206090012_check_states): the settler computes the states at
-- each former head of an open pull request, so a push that records one, a reopen or a close that
-- prunes them, and the copy of a renamed row's former heads (check_states_rekey_former_heads) each
-- change what it computes. A former head of a pull request whose winning row is not open marks
-- nothing; the close that deletes them marks through the row's own trigger
-- (20261206090020_check_states_owe_pull_request_heads), as does a rename, whose cascade moves the
-- former heads to the new name.
--
-- Its own migration, so the transaction holds pull_request_former_heads' SHARE ROW EXCLUSIVE alone,
-- for the catalog write, which the census admits as catalog-only. The census answers 0.
create trigger check_states_owe_former_head after insert or delete on pull_request_former_heads
  for each row execute function check_states_owe_former_head();
