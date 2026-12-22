-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:2915c466d8cf4094d05071660ca0b9cd58b597fa119c87f7b96f4bcbcb2f35e0
-- 20261126040100_refs_forms_decisions_relay_trigger.up.sql
-- Every delete from refs_forms_owed (20261117025900), whoever sends it, relays each row it removes
-- whose source still exists into refs_decisions_forms_owed (20261126040000).
-- The release before this one settles a row of refs_forms_owed as soon as it has re-indexed the
-- text with the grammar it knows (refs.queueSettleSourceOwed and ItemIndexing.queueRecordIndexed
-- in that release), which is a delete from that table. A text holding `dispatch://CORE-45/decisions`
-- or the Decisions page's link, which that build reads as no reference and as the issue's retired
-- document, then has the issue's edge deleted and its row of refs_forms_owed deleted in the same
-- transaction, so nothing says the text was re-indexed without the edge. The relay is what does:
-- the row that build deletes is owed here, until a build that reads the page has indexed the text
-- itself.
-- This release deletes from refs_forms_owed too, in every transaction that indexes a source's
-- whole text, and clears the row the relay wrote in a statement of its own after that delete
-- (refs.queueSettleSourceOwed, ItemIndexing.queueRecordIndexed): a statement
-- trigger fires at the end of its statement, so a delete of the relayed row in the statement that
-- relays it would run before the relay and leave the row for good.
-- The trigger is refs_forms_owed_decisions_relay; refs_decisions_forms_relay is its function.
-- TestAClearOfTheRelayedRowBesideItsDeleteLeavesTheRowOwed pins the separate-statement order.
-- A write of this release costs one statement more and the insert and delete of one row.
--
-- A statement trigger over the deleted rows rather than a row trigger, as 20261117025906's: a
-- write settles one row, and the orphan sweep thousands, and the statement inserts once. A
-- statement that deletes no row inserts nothing.
-- Only the rows of a source that still exists are relayed, by the predicate of the orphan sweep
-- (refs.sweepOrphans: an issue message needs its issue), as 20261117025907-20261117025910 owe only
-- an owner that exists: a gone source owes no text, and the sweep's own delete from
-- refs_forms_owed relays nothing. The removal of a document deletes its row of refs_forms_owed
-- before the document's own row, as the release before did (refs.ForgetDocument), so the relay
-- writes a row for it. ForgetDocument clears that row in its next statement, in the same
-- transaction; the release before left it, and the drain settled it as a document that was gone.
-- The insert keeps an owed row's enqueued_at (`do nothing`): a delete re-reads no text, it only
-- says the text is owed. A write or a drain that indexes the source deletes the row under the
-- source's owner lock (store.LockOwner), the lock every writer of the text takes, so a drain that
-- listed the row earlier either ran after this delete committed and indexes the text as it stands,
-- or ran before it and settled the row, which this insert then writes again (20261117025906's
-- reasoning). The forms drain's settle of a retired document, or of one with no markdown version,
-- holds no lock (docs.drainFormsDocument), and the drain's pass over this queue settles the
-- relayed row as gone.
--
-- Its own migration, so the transaction holds refs_forms_owed's lock alone: create trigger takes
-- SHARE ROW EXCLUSIVE, which waits for every writer of the table and holds each one's write back
-- until it commits, for milliseconds. Both builds' writes of a text insert into that table
-- (20261117025901-20261117025904), so the wait is bounded by the runner's lock timeout and tried
-- again, as every trigger migration's is. It touches no row.
-- kept for one release: decisions-ref-repair
-- The drain of this queue indexes each such document with this build's own pass, at the version it
-- stands at (`docs.drainFormsDocument`), so it also states the typed facts of a version the
-- release before indexed: that release accepts a `decision`, a `reading` or an ask's `shaped` in a
-- document that already holds that element, tags each block's node `block`, writes none of their
-- values or typed tuples, and deletes the `decided_by` and `from_ask` rows of every decision it
-- re-indexes.
-- The pass gives each such node its type's supertag, values and tuples, and moves an ask's
-- `shaped` row and tuple from the ask block's node to the ask's node
-- (`TestATypedFactABuildWithoutTheTypedNodePassLeftOutIsStatedByTheDrain`, and the two-build
-- `TestADecisionBlockABuildWithoutTheTypedNodePassAddedGetsItsNodeFromThisBuildsTick`).
-- It names the author of a decision or a reading no write recorded, as that release records the
-- authors of ask blocks alone, by the one writer of the first version that holds the block where
-- that writer is a session (`docs.blockAuthors`); a block whose first version several people
-- wrote, or one person, takes none, since that writer is not always the block's author and a
-- person named so would make the decision theirs, which waits for nobody's review.
-- After a rollback to the release before the relay keeps writing a row for each source that
-- release settles, which the next release drains.
-- The relay and the deletes after it come out once no build that settles `refs_forms_owed` without
-- clearing this queue can be in the fleet.
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:6e999a39fa463b55bf734556b966549191dd97784f6aac6b3566d0eb32995fad
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:5b7d16ec15cf1ff08186383e517bd0a2c2e1f3db7e0a36664ac873708a298419
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:c455d64ff97de78f1017a5ce85b7b0cb8d54d6748d0039225bbf8765cb11c848
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:20b8f512a161ed9f6d07999b4dc386b4c4c53487886ace9817ab7f708f9ea18e

create or replace function refs_decisions_forms_relay() returns trigger language plpgsql as $$
begin
  insert into refs_decisions_forms_owed (kind, id)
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
-- kept for one release: decisions-ref-repair
create trigger refs_forms_owed_decisions_relay after delete on refs_forms_owed
  referencing old table as gone
  for each statement execute function refs_decisions_forms_relay();
