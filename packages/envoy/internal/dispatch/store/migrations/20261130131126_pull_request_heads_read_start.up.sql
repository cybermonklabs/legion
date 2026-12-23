-- 20261130131126_pull_request_heads_read_start.up.sql
--
-- Of two answers of GitHub for one pull request that carry the same updated_at second, the trigger
-- as this migration wrote it kept the one whose read of GitHub began later: GitHub's updated_at is
-- whole seconds, so it cannot order two answers of one second, and the order the reads began in
-- did. 20261130131128 replaced that rule: the trigger now compares github_read_order, which no
-- statement of the server writes, so it skips no update. github_read_at is read here as the
-- moment the read of GitHub whose answer the row holds began.
--
-- pull_request_heads_older_read (20261130131124) is replaced by a body that owes a read in the
-- same two cases as before, and then skips an update of a marked row by a marked write of the
-- same event_at whose read began before the row's (new.github_read_at < old.github_read_at): the
-- update writes nothing, so that answer replaces nothing, and an answer of the stored second that
-- differs in a fact GitHub answers still owes a read, whichever of the two the row keeps. A read
-- that began later can still be answered with the older state, where its request reached GitHub
-- first, so no order decides two answers of one second for certain, and the owed read is the
-- repair. The rule is the trigger's and not a `where` of the writer's statement, because a row
-- the `where` refuses fires no trigger, so nothing could owe the read of the answer it refused.
--
-- An update that names no github_read_at leaves it as it was, which is never earlier than
-- itself, so the skip never takes it, and it is left to pull_request_heads_unread_write as
-- before. Postgres fires the triggers of one event in the order of their names, so this one runs
-- before pull_request_heads_unread_write, and an update it skips fires no trigger after it.
--
-- `create or replace function` locks no table: it takes the function's own catalogue row, and the
-- trigger that calls it runs the new body from its next statement. It reads no row.
-- Rolling back past this migration is an image rollback
-- alone: the release before this migration writes no github_read_at, so the skip never takes its
-- writes.
-- replaces: 20261130131126_pull_request_heads_read_start.up.sql sha256:b6972e093a86bc9babd0055257a44b004fb2dc21c0b3532de0bc7dc6364225d0
-- replaces: 20261130131126_pull_request_heads_read_start.up.sql sha256:72a0996b2ad456dd58b307172b955291b893932c262981664520775b179053b8
create or replace function pull_request_heads_older_read() returns trigger language plpgsql as $$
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
  if old.event_at = new.event_at and new.github_read_at < old.github_read_at then
    return null;
  end if;
  return new;
end $$;
