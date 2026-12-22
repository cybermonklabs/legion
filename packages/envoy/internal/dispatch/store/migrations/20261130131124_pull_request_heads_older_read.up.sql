-- 20261130131124_pull_request_heads_older_read.up.sql
--
-- Owes a pull request a read of GitHub (pull_request_reads_owed, reason 'failure') where an update
-- of its pull_request_heads row leaves facts that no read of GitHub has the last word on.
--
-- The trigger pull_request_heads_older_read owes the read on two kinds of update:
--   * one that marks the row (sets github_read_at) over an unmarked row whose event_at is later
--     than the update's own, so the row then holds an answer older than the time it replaced;
--   * one of the same event_at that changes the head (head_sha, head_ref), the base, the state,
--     the title or the URL of a row marked before or after it: GitHub's updated_at is whole
--     seconds, so two answers of one second say nothing of which is the newer.
-- The issue (issue_key, attribution_source) is not one of those facts: it is Dispatch's judgement
-- of them, not an answer of GitHub's. A trigger, and not a part of a writer's statement, because
-- only the update sees the row it replaces (OLD): a CTE reads the statement's snapshot, which a
-- concurrent write may have changed.
--
-- pull_request_heads_unread_write (20261130131122) is replaced by the same body that also owes the
-- read in the update that takes the mark away. Postgres fires the triggers of one event in the
-- order of their names, so pull_request_heads_older_read runs before
-- pull_request_heads_unread_write and sees the mark the update keeps: an update of both kinds owes
-- twice, and the second owe holds the later revision. Each owe gives the owed row a new revision
-- (the column's default) and keeps its reads.
--
-- `create function` and `create or replace function` lock no table: the latter takes the
-- function's own catalogue row, and the trigger that calls it runs the new body from its next
-- statement. `create trigger` takes SHARE ROW EXCLUSIVE on pull_request_heads until the commit, so
-- a write of a head row waits for that moment while a read does not, and it reads no row.
-- Both triggers as this migration writes them do nothing on an update whose old and new
-- github_read_at are both null; 20261130131128 replaces pull_request_heads_older_read with a body
-- that also skips an update of the same event_at whose github_read_order falls, whatever
-- github_read_at holds. The release before this migration names neither github_read_at nor
-- pull_request_reads_owed in its statements. Rolling back past this migration is an image rollback
-- alone.
-- replaces: 20261130131124_pull_request_heads_older_read.up.sql sha256:0747143861ef02764e50227bf502f8cd6dab8ce6cc124a33e4b13321acead9a4
-- replaces: 20261130131124_pull_request_heads_older_read.up.sql sha256:d6d1e4fb12377d331e87efc464a6f5ed7a4acf6983d73dfc2f8f23c819657ab4
create function pull_request_heads_older_read() returns trigger language plpgsql as $$
begin
  if (new.github_read_at is not null and old.github_read_at is null and old.event_at > new.event_at)
     or (coalesce(new.github_read_at, old.github_read_at) is not null
         and old.event_at = new.event_at
         and (new.head_sha, new.head_ref, new.base_ref, new.state, new.title, new.url)
             is distinct from
             (old.head_sha, old.head_ref, old.base_ref, old.state, old.title, old.url))
  then
    insert into pull_request_reads_owed (repo, number, reason) values (new.repo, new.number, 'failure')
    on conflict (repo, number) do update
      set reason = excluded.reason, owed_at = excluded.owed_at, revision = excluded.revision;
  end if;
  return new;
end $$;

create trigger pull_request_heads_older_read before update on pull_request_heads
  for each row execute function pull_request_heads_older_read();

create or replace function pull_request_heads_unread_write() returns trigger language plpgsql as $$
begin
  if old.github_read_at is not null
     and new.github_read_at is not distinct from old.github_read_at
     and (new.head_sha, new.head_ref, new.base_ref, new.state, new.issue_key,
          new.attribution_source, new.title, new.url, new.event_at)
         is distinct from
         (old.head_sha, old.head_ref, old.base_ref, old.state, old.issue_key,
          old.attribution_source, old.title, old.url, old.event_at)
  then
    new.github_read_at := null;
    new.checked_at := null;
    new.attribution_rule := 0;
    insert into pull_request_reads_owed (repo, number, reason) values (new.repo, new.number, 'failure')
    on conflict (repo, number) do update
      set reason = excluded.reason, owed_at = excluded.owed_at, revision = excluded.revision;
  end if;
  return new;
end $$;
