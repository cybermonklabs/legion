-- 20261226211207_pull_request_incomplete_stamp.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261226211207 serving, after the down files of 20261226211209 and 20261226211208
-- and before those of 20261226211206, 20261226211205 and 20261226211204: it restores the schema
-- that stood before the up file, with pull_request_heads_whole_read as 20261226211205 left it, and
-- none of the stamp's trigger, its function or its three columns. It deletes the migration's
-- version row last, so the next boot of a release that carries it applies it again.
--
-- The function's body is a standard string, its quotes doubled, rather than a dollar quote, so the
-- comment it holds is restored with it: a reader of a file's statements (pgmigrate.Statements)
-- blanks every comment in a dollar quote, as PL/pgSQL's, and none in a string.
drop trigger pull_request_heads_whole_read_stamp on pull_request_heads;
drop function pull_request_heads_whole_read_stamp();

create or replace function pull_request_heads_whole_read() returns trigger language plpgsql as '
begin
  if tg_op = ''UPDATE'' and new.attribution_whole_read_at is not distinct from old.attribution_whole_read_at then
    if (new.head_sha, new.base_ref) is distinct from (old.head_sha, old.base_ref) then
      new.attribution_whole_read_at := null;
      new.attribution_commit_trailer_keys := null;
      new.attribution_commit_keys := null;
      new.attribution_commit_keys_head := null;
      new.attribution_history_decided := null;
    elsif (new.issue_key, new.attribution_source, new.attribution_complete)
          is distinct from (old.issue_key, old.attribution_source, old.attribution_complete) then
      new.attribution_whole_read_at := null;
    end if;
  end if;
  -- The row an upsert proposes is no insert where its key is stored: its conflict arm writes it as
  -- an update, which this trigger judges then, and the arm reads the proposed row as excluded.
  if new.attribution_complete and new.attribution_whole_read_at is null
     and new.attribution_source not in (''branch'', ''external_link'', ''github_issue_link'')
     and (tg_op = ''UPDATE''
          or not exists (select from pull_request_heads stored where stored.repo = new.repo and stored.number = new.number))
  then
    new.attribution_complete := false;
    new.attribution_rule := least(new.attribution_rule, 18);
  end if;
  return new;
end ';

alter table pull_request_heads
  drop column attribution_incomplete_by,
  drop column attribution_incomplete_cause,
  drop column attribution_incomplete_at;

delete from schema_migrations where version = 20261226211207;
