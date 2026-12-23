-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:44f417a0d0ee8b54555f541339ac18c16a27b86253dca24fe3578163d0663e06
-- 20261206140100_refs_forms_store_relay_trigger.up.sql
-- Every delete from refs_forms_owed (20261117025900) relays each row it removes whose source still
-- exists into refs_store_forms_owed (20261206140000), whoever sends the delete.
-- The release before this one settles a row of refs_forms_owed as soon as it has re-indexed the
-- text with the grammar it knows (refs.queueSettleSourceOwed and ItemIndexing.queueRecordIndexed
-- in that release), which is a delete from that table, and deletes the row 20261126040100's relay
-- writes into refs_decisions_forms_owed in the statement after it. Every transaction in which that
-- release indexes a source's whole text ends in that delete. A text holding `dispatch://lens/<uuid>`
-- or another address of a node the store names by its own id, which that build reads as no
-- reference, then has those edges deleted and its rows of both queues deleted in the same
-- transaction, so nothing says the text was re-indexed without them. The relay is what does: that
-- release knows nothing of refs_store_forms_owed, so it never clears the row the relay writes
-- there, and the row stays owed until a build that reads these forms has indexed the text itself.
-- This release deletes from refs_forms_owed too, in every transaction that indexes a source's
-- whole text, and clears the row the relay wrote in a statement of its own after that delete
-- (refs.queueSettleSourceOwed, ItemIndexing.queueRecordIndexed): a statement
-- trigger fires at the end of its statement, so a delete of the relayed row in the statement that
-- relays it would run before the relay and leave the row for good.
--
-- A statement trigger over the deleted rows, as 20261126040100's is, rather than a row trigger, for
-- its reasons: a write settles one row, and the orphan sweep thousands, and the statement inserts
-- once. A statement that deletes no row inserts nothing.
-- Only the rows of a source that still exists are relayed, by 20261126040100's predicate, which is
-- the orphan sweep's (refs.sweepOrphans: an issue message needs its issue): a gone source owes no
-- text, and the sweep's own delete from refs_forms_owed relays nothing. A document's removal
-- deletes its row of refs_forms_owed before the document's own row, as the release before this
-- one did too (refs.ForgetDocument), so the relay writes a row for it. This release clears that
-- row in the same transaction; the release before leaves it, and the drain settles it as a
-- document that is gone.
-- The insert keeps an owed row's enqueued_at (`do nothing`), for 20261126040100's reasons.
--
-- Its own migration, so the transaction holds refs_forms_owed's lock alone: create trigger takes
-- SHARE ROW EXCLUSIVE, which waits for every writer of the table and holds each one's write back
-- until it commits, for milliseconds. Both builds' writes of a text insert into that table
-- (20261117025901-20261117025904). This migration sets no lock_timeout of its own, so the runner's
-- lock timeout (pgmigrate.LockTimeout) bounds that wait, and a timed-out attempt is tried again
-- while the run's retry budget allows (pgmigrate.RetryLockTimeouts). It touches no row.
-- kept for one release: store-forms-ref-repair
--
-- This release clears the row in the statement that follows its delete from `refs_forms_owed` in
-- every transaction that indexes a source's whole text, the one that clears the Decisions page's
-- queues, as one more delete of that statement (`refs.queueSettleSourceOwed` and
-- `ItemIndexing.queueRecordIndexed`), so a write of this release costs no statement more, only
-- the insert and the delete of one row; `rebuild-refs`' orphan sweep clears the rows of every gone
-- source. A physical document removal clears the store-forms queue in the statement that clears
-- the reference backoff and the other relayed queues, so it adds no statement there either
-- (refs.ForgetDocument). The shared settlement order is described in refs/refs.go and
-- refs/item_blocks.go.
-- The duty that drains `refs_forms_owed` drains this queue too, one pass in each tick after the
-- live queue of the Decisions page and before its bootstrap queue, with a cursor, a memo of the
-- documents it found live ahead and a log line of its own (`queue=refs_store_forms_owed`), and it
-- indexes each document with this build's own pass (`docs.drainFormsDocument`).
-- At this release the duty's lease, `refs-forms-store` (`docs.RefsFormsLease`), differed from
-- `refs-forms-decisions` and `refs-forms`, the leases of older builds that predate this queue.
-- A process of either older build served a period of its own forms duty without draining it.
-- Under a shared name, this build's process would have found that period served and skipped its
-- pass. So in a roll forward or back, the queue would have waited while such a process kept
-- serving each period first.
-- After a rollback to either older build the relay keeps writing a row for each source that
-- build settles, which a build that reads the store forms drains.
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:05ac619f399f213016365f861a54fbc4fa6667a9eb83d2004c8ba5b59120c250
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:4e7c8993d3611a94fc0cecee7073d372e9cb27c351b236e318af253ade7d8fe1
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:0cc8796e0c012655effc2af5fdac1480ad2356172a69a541a05a82f12dbe8176
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:a1e960325d727563e45f84d0c615c7ad3d499437692ef122640151b8ac8a34aa
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:37daeb3b4858f8a718d4c9b47271a079a3fa311a9ec272c0e4cc22869cebf524

create or replace function refs_store_forms_relay() returns trigger language plpgsql as $$
begin
  insert into refs_store_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger refs_forms_owed_store_relay after delete on refs_forms_owed
  referencing old table as gone
  for each statement execute function refs_store_forms_relay();
