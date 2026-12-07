-- 20261130131128_pull_request_heads_read_order.up.sql
--
-- Of two answers of GitHub for one pull request that carry the same updated_at second, the one
-- whose read took the later place in the order of reads is kept. The place is a value of one
-- sequence, which only rises, and no longer a clock of the process that read.
--
--   github_read_order  the place the read whose answer the row holds took: a value of
--                      pull_request_reads_owed_revision_seq (20261130131123), taken with one
--                      statement, nextval, just before the read's request goes out. Null on every
--                      row stored before this migration, and left as it was by an update that
--                      names no github_read_order.
--
-- 20261130131126 ordered the two answers by github_read_at, the clock of each process that read.
-- A stored read start ahead of a reader's clock, from two replicas whose clocks differ or a clock
-- that stepped back, then made every later read look earlier, and the row kept the older head for
-- as long as the gap. A sequence gives every read of every process one order, whatever any clock
-- says. The sequence is the one the owed reads' revisions already come from, so every owe and
-- every read take their places in one order, and the migration makes no relation: a CREATE
-- SEQUENCE is a statement the census does not read as catalog-only, which would take its catalog
-- reads away from every later migration of the same deploy. github_read_at stays the time a
-- reader sees, and orders nothing.
--
-- pull_request_heads_older_read (20261130131126) is replaced by a body that owes a read in the
-- same two cases as before, and then skips an update of the same event_at whose read took an
-- earlier place than the stored row's. A row with no place is never skipped onto, since
-- `new < null` is never true, and an update that names no github_read_order leaves the place as
-- it was, which is never earlier than itself. Such an update of a row a read wrote clears
-- github_read_at and keeps the place (pull_request_heads_unread_write), and owes a read in the
-- same statement, so an answer of the same second whose read took an earlier place than the one
-- the row keeps is skipped there, over a row no read of GitHub wrote, while the owed read stays.
-- A read that took the later place can still be answered with the older state, where its request
-- reached GitHub first, or where its first request failed and a later try was answered, so two
-- answers of one second that differ in a fact GitHub answers owe a read whichever of the two the
-- row keeps.
--
-- The migration runs in one transaction, and its first statement takes pull_request_heads' ACCESS
-- EXCLUSIVE lock, which it holds until it commits, so every read and write of a head row waits
-- for the whole migration: the column is nullable with no default, which writes the catalog
-- alone and rewrites no row. The runner's lock_timeout bounds the migration's wait behind a
-- writer. `create or replace function` takes the function's own catalogue row. The migration
-- refuses and rewrites no row. The release before this migration reads neither the column nor the
-- sequence, so it rolls beside this one. Rolling back past this migration is an image rollback
-- alone: the function then orders by a column no write of that release sets, so it never skips.
alter table pull_request_heads add column github_read_order bigint;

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
  if old.event_at = new.event_at and new.github_read_order < old.github_read_order then
    return null;
  end if;
  return new;
end $$;
