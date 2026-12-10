-- 20261206090020_check_states_owe_pull_request_heads.up.sql
--
-- A pull request head row inserted, moved to another head, opened, closed, merged, given to
-- another issue, renamed or deleted marks the check states owed of the issue it belonged to, the
-- issue it belongs to now, the issue of every row of the pull request under another spelling of
-- its repository, and the issues that hold the pull request by a link where it was or is open or
-- merged, or where an insert displaces such a row (check_states_owe_head,
-- 20261206090012_check_states): the open heads are the heads a state is computed at, and the open
-- and merged heads are where a result stands.
--
-- The update trigger fires only where repo, number, head_sha, state or issue_key moved: every
-- writer of the row names each column in its `do update set` on each write, a read-through
-- included, so a trigger on the columns alone would fire on each read, and the settle's own reads
-- would mark the issue again for ever. So an update of ci_read_sha, ci_record_expires_at,
-- ci_gave_up_sha, closed_at, opened_at or head_before_sha alone marks nothing, nor does one of the
-- title, the URL or the times of a read.
--
-- Its own migration, so the transaction holds pull_request_heads' SHARE ROW EXCLUSIVE alone, for
-- the catalog write, which the census admits as catalog-only. The census answers 0.
create trigger check_states_owe_head_insert after insert on pull_request_heads
  for each row execute function check_states_owe_head();
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key))
  execute function check_states_owe_head();
create trigger check_states_owe_head_delete after delete on pull_request_heads
  for each row execute function check_states_owe_head();
