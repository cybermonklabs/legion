-- 20261230052446_pull_request_heads_whole_read.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261230052446 serving, after the down files of 20261230052450, 20261230052449,
-- 20261230052448 and 20261230052447: 20261230052448 and 20261230052450 replace this migration's
-- trigger function and add their own triggers to pull_request_heads, and their down files drop
-- those triggers and restore that function, so this file run before them would fail on
-- pull_request_heads_whole_read_facts or leave 20261230052448's objects and version row. It
-- restores pull_request_heads as it stood before the up file, with check_states_owe_head_update as
-- 20261206090020 left it, and none of the trigger, its function, the check constraint or the added
-- columns. Once the trigger is gone, it sets rule 13 on each incomplete row of an at-risk source,
-- so the release before's reconcile, which offers an open or merged row with no read_via of a rule
-- below 20 whether or not it is stamped read, offers each such open or merged one again, and it
-- clears the read time of each incomplete merged row with a read_via: neither of that release's
-- head selects takes a row with a read_via, and its parent pull requests step reads a merged one
-- only while it holds no read time. It locks pull_request_heads alone, so it never holds one
-- table's lock while it waits for another's, and a writer of the release before that runs beside it
-- closes no lock cycle with it. It deletes the migration's version row last, so the next boot of a
-- release that carries it applies it again.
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
  drop column attribution_history_repo,
  drop column attribution_history_base,
  drop column attribution_history_decided;

update pull_request_heads set attribution_rule = 13
where not attribution_complete and attribution_source not in ('branch', 'external_link', 'github_issue_link', 'task_binding');

update pull_request_heads set checked_at = null
where not attribution_complete and state = 'merged' and read_via is not null;

delete from schema_migrations where version = 20261230052446;
