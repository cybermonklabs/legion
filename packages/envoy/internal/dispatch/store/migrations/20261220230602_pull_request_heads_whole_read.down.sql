-- 20261220230602_pull_request_heads_whole_read.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261220230602 serving, after the down files of 20261221041105 and 20261220230603:
-- 20261221041105 replaces this migration's trigger function and adds its own trigger and columns
-- to pull_request_heads, and its down file restores that function, so this file run before it
-- would leave 20261221041105's objects and version row, and the next boot would apply this
-- migration again and skip 20261221041105. It restores pull_request_heads as it stood before the
-- up file, with check_states_owe_head_update as 20261206090020 left it, and none of the trigger,
-- its function, the check constraint or the added columns. Once the trigger is gone, it sets rule
-- 13 on each incomplete row of an at-risk source, so the release before's reconcile, which offers
-- an open or merged row of a rule below 14 whether or not it is stamped read, offers each open or
-- merged one again. It locks pull_request_heads alone, so it never holds one table's lock while it
-- waits for another's, and a writer of the release before that runs beside it closes no lock
-- cycle with it. It deletes the migration's version row last, so the next boot of a release that
-- carries it applies it again.
drop trigger pull_request_heads_whole_read on pull_request_heads;
drop function pull_request_heads_whole_read();

drop trigger check_states_owe_head_update on pull_request_heads;
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key))
  execute function check_states_owe_head();

alter table pull_request_heads
  drop constraint pull_request_heads_commit_keys_check,
  drop column attribution_whole_read_at,
  drop column attribution_commit_trailer_keys,
  drop column attribution_commit_keys,
  drop column attribution_commit_keys_head,
  drop column attribution_history_decided;

update pull_request_heads set attribution_rule = 13
where not attribution_complete and attribution_source not in ('branch', 'external_link', 'github_issue_link');

delete from schema_migrations where version = 20261220230602;
