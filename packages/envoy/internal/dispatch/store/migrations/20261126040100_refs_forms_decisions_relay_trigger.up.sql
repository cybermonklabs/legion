-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:2915c466d8cf4094d05071660ca0b9cd58b597fa119c87f7b96f4bcbcb2f35e0
-- 20261126040100_refs_forms_decisions_relay_trigger.up.sql
-- Every delete from refs_forms_owed (20261117025900) relays each row it removes into
-- refs_decisions_forms_owed (20261126040000), whoever sends the delete.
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
-- (refs.queueSettleSourceOwed, ItemIndexing.queueRecordIndexed, refs.ForgetDocument): a statement
-- trigger fires at the end of its statement, so a delete of the relayed row in the statement that
-- relays it would run before the relay and leave the row for good.
--
-- A statement trigger over the deleted rows rather than a row trigger, as 20261117025906's: a
-- write settles one row, and the orphan sweep thousands, and the statement inserts once. A
-- statement that deletes no row inserts nothing.
-- Only the rows of a source that still exists are relayed, by the predicate of the orphan sweep
-- (refs.sweepOrphans: an issue message needs its issue), as 20261117025907-20261117025910 owe only
-- an owner that exists: a gone source owes no text, and the sweep's own delete from
-- refs_forms_owed relays nothing. The removal of a document deletes its row of refs_forms_owed
-- before the document's own row (refs.ForgetDocument, in the release before too), so the relay
-- writes a row for it that this release clears in the same transaction and the release before
-- leaves, which the drain settles as a document that is gone.
-- The insert keeps an owed row's enqueued_at (`do nothing`): a delete re-reads no text, it only
-- says the text is owed, and every path that sends it holds the row its source's writers hold (the
-- source row, or a document's owner row), so a drain that listed the row earlier either ran after
-- this delete committed and indexes the text as it stands, or ran before it and settled the row,
-- which this insert then writes again (20261117025906's reasoning).
--
-- Its own migration, so the transaction holds refs_forms_owed's lock alone: create trigger takes
-- SHARE ROW EXCLUSIVE, which waits for every writer of the table and holds each one's write back
-- until it commits, for milliseconds. Both builds' writes of a text insert into that table
-- (20261117025901-20261117025904), so the wait is bounded by the runner's lock timeout and tried
-- again, as every trigger migration's is. It touches no row.
-- kept for one release: decisions-ref-repair
--
-- Migration `20261126040100_refs_forms_decisions_relay_trigger` relays each row a delete from
-- `refs_forms_owed` removes into `refs_decisions_forms_owed`, whoever sends the delete, through
-- one statement trigger over the deleted rows (`refs_decisions_forms_relay`) that keeps a row
-- already owed as it stands.
-- Only the row of a source that still exists is relayed, by the orphan sweep's predicate (an issue
-- message needs its issue), so a gone source owes nothing and the sweep's own delete relays
-- nothing.
-- The release before settles `refs_forms_owed` in every transaction that indexes a source's whole
-- text, and the relay turns that settle into the debt here.
-- This release settles it the same way and clears the row the relay wrote in a statement of its
-- own after the delete from `refs_forms_owed` (`refs.queueSettleSourceOwed`,
-- `ItemIndexing.queueRecordIndexed`, `refs.ForgetDocument` and `rebuild-refs`' orphan sweep):
-- a statement trigger fires when its statement ends, so a delete of the relayed row beside the
-- first delete, as a common table expression of one statement, runs first and leaves the row for
-- good (`TestAClearOfTheRelayedRowBesideItsDeleteLeavesTheRowOwed`).
-- So only a settle by a build that does not clear this queue leaves a source owed in it, and a
-- write of this release costs one statement more and the insert and the delete of one row.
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
-- `rebuild-refs` settles nothing for a source it re-indexes, and so leaves what the queue holds
-- for it, as it does for `refs_forms_owed`.
-- A removal by the release before relays a row for a document whose own row it deletes right
-- after, which the drain settles as gone, and the orphan sweep clears too.
-- After a rollback to the release before the relay keeps writing a row for each source that
-- release settles, which the next release drains.
-- The relay and the deletes after it come out once no build that settles `refs_forms_owed` without
-- clearing this queue can be in the fleet.
-- `create trigger` takes `SHARE ROW EXCLUSIVE` on `refs_forms_owed`, which both builds' writes of
-- a text insert into, so the migration waits for each writer of the table, within the runner's
-- lock timeout, and is tried again;
-- it holds that table's lock alone, for milliseconds, and touches no row; its census answers `0`.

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
