-- 20261230052450_pull_request_heads_whole_read_facts.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261230052450 serving, before the down files of 20261230052449, 20261230052448,
-- 20261230052447 and 20261230052446: it drops pull_request_heads_whole_read_facts
-- and restores pull_request_heads_whole_read as 20261230052448 left it. It locks pull_request_heads
-- alone. It deletes the migration's version row last, so the next boot of a release that carries it
-- applies it again.
--
-- The function's body is a standard string, its quotes doubled, rather than a dollar quote, so the
-- comment it holds is restored with it: a reader of a file's statements (pgmigrate.Statements)
-- blanks every comment in a dollar quote, as PL/pgSQL's, and none in a string.
drop trigger pull_request_heads_whole_read_facts on pull_request_heads;

create or replace function pull_request_heads_whole_read() returns trigger language plpgsql as '
begin
  if tg_op = ''UPDATE'' and new.attribution_whole_read_at is not distinct from old.attribution_whole_read_at then
    if (new.head_sha, new.base_ref) is distinct from (old.head_sha, old.base_ref) then
      new.attribution_whole_read_at := null;
      new.attribution_commit_trailer_keys := null;
      new.attribution_commit_keys := null;
      new.attribution_commit_keys_head := null;
      new.attribution_history_repo := null;
      new.attribution_history_base := null;
      new.attribution_history_decided := null;
    elsif (new.issue_key, new.attribution_source, new.attribution_complete)
          is distinct from (old.issue_key, old.attribution_source, old.attribution_complete) then
      new.attribution_whole_read_at := null;
    end if;
  end if;
  if new.attribution_complete and new.attribution_whole_read_at is null
     and new.attribution_source not in (''branch'', ''external_link'', ''github_issue_link'', ''task_binding'')
     and (tg_op = ''UPDATE''
          or not exists (select from pull_request_heads stored where stored.repo = new.repo and stored.number = new.number))
  then
    new.attribution_complete := false;
    new.attribution_rule := least(new.attribution_rule, 20);
    new.attribution_incomplete_by := null;
    new.attribution_incomplete_cause := ''judged before the whole commit-history read'';
    new.attribution_incomplete_at := now();
  end if;
  return new;
end ';

delete from schema_migrations where version = 20261230052450;
