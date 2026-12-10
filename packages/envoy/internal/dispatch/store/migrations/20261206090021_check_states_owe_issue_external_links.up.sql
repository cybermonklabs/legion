-- 20261206090021_check_states_owe_issue_external_links.up.sql
--
-- A link naming a pull request (https://github.com/<owner>/<repo>/pull/<n>, the form delivery's
-- linkedPullRequestTerms reads) inserted, changed or deleted marks the check states of its issue
-- owed, before and after the write (check_states_owe_external_link, 20261206090012_check_states):
-- such a link makes the pull request one of the issue's heads where the issue does not resolve to
-- its repository. A link naming anything else marks nothing. The update trigger fires only where
-- the URL or the issue moved.
--
-- Its own migration, so the transaction holds issue_external_links' SHARE ROW EXCLUSIVE alone, for
-- the catalog write, which the census admits as catalog-only. The census answers 0.
create trigger check_states_owe_external_link_write after insert or delete on issue_external_links
  for each row execute function check_states_owe_external_link();
create trigger check_states_owe_external_link_update after update on issue_external_links
  for each row when ((old.url, old.issue_key) is distinct from (new.url, new.issue_key))
  execute function check_states_owe_external_link();
