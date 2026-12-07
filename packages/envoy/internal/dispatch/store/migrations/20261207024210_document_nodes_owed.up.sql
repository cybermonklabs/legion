-- 20261207024210_document_nodes_owed.up.sql
-- The queue of the addresses the block-index tick's orphan sweep owes a read
-- (graphcensus.OrphanedDocumentNodes), and the trigger on artifacts that fills it.
--
-- Why it exists. A document is the one kind of the four object kinds whose row a build deletes,
-- and only an issue's document is removable. This build's removal states the document's node gone
-- in the transaction that deletes the row (api's removeArtifact). The release before this one
-- writes no node and states none gone, so a document it removes after this build wrote the node
-- leaves the node live behind no row: an orphan, which the sweep states gone as this build's
-- removal states it (graphcensus.StateOrphanedGone). Without a queue the sweep finds such a node
-- by reading every live document node on each object pass, which at a real server start on
-- production-10x took 1,254.574 ms with no orphan to find
-- (dispatch://INFRA-7740/comment/9a8baaff-3eec-4cf8-a69d-f8f3fbf43787).
--
-- What fills it. An `after delete` trigger on artifacts inserts the deleted row's ref_key, the
-- address of its node, where the row names an issue (issue_key not null). It reads no row: the
-- address is in the row the trigger is handed. Every build's delete fires it, the release
-- before's included, since the trigger is the database's, as 20261206140100's relay fires on the
-- deletes that release sends. A delete of an address already owed owes it again (`do update`):
-- it moves the row's enqueued_at to the delete's moment and holds the row's lock until its
-- transaction ends, so a sweep that reads the address meanwhile cannot delete the row under it
-- (below). 20261207024211 owes the orphans that stood before this migration.
--
-- What drains it. The sweep reads every row, since the queue holds only what is owed, probes each
-- address through graph_nodes' primary key, answers at most its bound of the addresses whose node
-- is an orphan, in ref_key order, and deletes each row it read whose address is no orphan - the
-- store holds no node there, or holds it gone, or a row stands at the address - where the row
-- still holds the enqueued_at the sweep read. A removal that owes the address again while the
-- sweep reads holds the row's lock, so the sweep's delete waits for it, and once it commits the
-- delete's recheck finds the moved enqueued_at and leaves the row; a removal that committed first
-- the sweep reads as it stands, an orphan. So no removal's row is lost to a read that saw the
-- address before it. StateOrphanedGone deletes the row of the address it states gone, or leaves,
-- in its own transaction, under the issue's owner lock and the node's. This build's removal
-- deletes the row its own delete owed, in its transaction, in a statement after the delete (the
-- batch that appends artifact.removed): the trigger inserts at the end of the delete's statement,
-- so a delete of the row in that statement would run before the insert and leave the row. So the
-- queue holds only the removals of builds that state nothing, and with nothing owed the sweep
-- reads one empty table.
--
-- No foreign key, as 20261201082432's search_items_queue has none: a `references` makes the
-- pre-deploy census size the table it points at (internal/pgmigrate/touched.go), and the row is
-- owed exactly when the row it would point at is gone.
--
-- A row trigger, as 20261201082432's are: it owes the one address it is handed, a row of the queue
-- it inserts or owes again, and reads no other table.
--
-- Its own migration, so the transaction holds artifacts' lock alone: create trigger takes SHARE
-- ROW EXCLUSIVE, which waits for every writer of artifacts and holds each one's write back until
-- it commits, for milliseconds, bounded by the runner's lock timeout and tried again, as every
-- trigger migration's is. The table and the function come first and the trigger last, since
-- creating a table or a plpgsql function writes the catalog and locks no existing table. Every
-- statement is a create table, a create function or a create trigger, which the pre-deploy census
-- exempts from its table-size limit (internal/pgmigrate/exempt.go, tableSizeExemption): none of
-- them reads a row of artifacts, so the time it holds the lock does not grow with the table.
create table document_nodes_owed (
  -- The address of the document node owed a read: the deleted row's ref_key, `<issue key>/<slug>`.
  ref_key text primary key,
  -- When the address was last owed: clock_timestamp() rather than now(), so two deletes of the
  -- address in one transaction owe it at two moments, and the sweep's delete tells a row it read
  -- from one a removal owed again.
  enqueued_at timestamptz not null default clock_timestamp()
);

create or replace function document_nodes_owe() returns trigger language plpgsql as $$
begin
  if old.issue_key is not null then
    insert into document_nodes_owed (ref_key) values (old.ref_key)
      on conflict (ref_key) do update set enqueued_at = excluded.enqueued_at;
  end if;
  return null;
end $$;

create trigger artifacts_document_nodes_owed after delete on artifacts
  for each row execute function document_nodes_owe();
