-- 20261122100114_refs_item_tuples_owed.up.sql
--
-- The refs rows out of an item that an older build wrote and the block-index tick's catch-up owes:
--   refs_item_tuples_owed   one row, under the refs row's own key, for each refs row out of a
--                           comment, a message or an ask that a build before this release
--                           inserted, which the tick's citation passes read and delete once they
--                           have stated the row's citation and given it its row of ref_tuples_stored
--                           (graphcensus's writeCitations, inboxwrite's queueMarkCitations), as the
--                           backfill's own run of those passes does.
--
-- The block-index tick runs the backfill's citation passes, one batch a tick, over the refs rows
-- out of a comment, a message or an ask a build before this release wrote after the backfill
-- (graphcensus.CatchUpOwedRows), on every tick that owes the object pass. Each reads, in key order,
-- the rows of its item kind with no row of ref_tuples_stored (20261116135959), and the primary key
-- of refs holds every row of the kind, so each such tick read every citation of each kind to find
-- the few owed. Every row this release writes for an item whose node is held carries its row of
-- ref_tuples_stored from its own insert, where its far end fits the store's bound, and when this
-- release writes a refs row for an item whose node is not yet held (refs.Replacement.Queue) it
-- queues that row here too; the trigger below queues each row an older build inserts in the
-- statement that inserts it, and the tick reads this queue in key order through its primary key
-- instead, which stays near empty. A document's rows are none of it: no writer of this release
-- states a document's citation as a tuple, so every one of them has no row of ref_tuples_stored,
-- and a queue of them would hold most of refs. The backfill reads refs whole, as it always has, and
-- takes each queued row it marks off the queue.
--
-- The trigger's WHEN is the marker triggers' own (20261116150000, 20261116160000, 20261116170000):
-- every connection of this release's pool carries dispatch.store_marker_writer `on`
-- (store.StoreMarkerWriterSetting), so this release's writers, which mark each row themselves,
-- never call the function, and the function keeps the same test, so a trigger that calls it
-- without the WHEN still queues only an older build's row. It queues a row out of an item alone.
-- A repeat of a row already queued is kept once, and the key cascades a deleted refs row's queue row
-- with it. It writes only the queue, which no other writer takes a lock of before a refs row, so it
-- adds to that build's insert one step after the refs row it inserts, as the tick's catch-up takes
-- the refs rows of its batch before it deletes their queue rows.
--
-- The table is new and holds no row. Its foreign key and `create trigger` each take SHARE ROW
-- EXCLUSIVE on refs for their catalogue writes and hold it until the migration commits, at once,
-- since no other statement of the migration waits on anything: the lock waits only for the writers
-- of refs, and for no reader, and holds off each writer queued behind it for that write alone. No
-- statement takes ACCESS EXCLUSIVE on refs, and none takes a lock of another table but the new one,
-- so the migration closes no cycle with a write of refs of the release still serving. Half a second
-- bounds the wait, as 20261116150000 bounds its own: past it the migration fails with 55P03 having
-- applied nothing, the writes go on, and the runner applies it again
-- (pgmigrate.LockTimeoutAttempts). The release before this one never reads the table; each item
-- row it inserts into refs writes one more row through the trigger, and rolling back past this
-- migration is an image rollback alone, after which the queue fills with the rows of the build
-- rolled back to until this release serves again and drains it.
set local lock_timeout = '500ms';

-- kept for one release: inbox-roll-catch-up
create table refs_item_tuples_owed (
  from_kind text not null,
  from_id text not null,
  to_kind text not null,
  to_id text not null,
  primary key (from_kind, from_id, to_kind, to_id),
  foreign key (from_kind, from_id, to_kind, to_id)
    references refs (from_kind, from_id, to_kind, to_id) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create function refs_item_tuples_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on'
     and new.from_kind in ('comment', 'message', 'ask') then
    insert into public.refs_item_tuples_owed (from_kind, from_id, to_kind, to_id)
    values (new.from_kind, new.from_id, new.to_kind, new.to_id)
    on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create trigger refs_item_tuples_owed after insert on refs
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on'
        and new.from_kind in ('comment', 'message', 'ask'))
  execute function refs_item_tuples_owed_by_older_writer();
