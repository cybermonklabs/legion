-- 20261208100000_object_nodes_owed.up.sql
-- The queue of the issues and documents that owe a node, which the block-index tick's object pass
-- reads in place of every issue and document (graphcensus.WriteOwedObjectNodes), and the triggers
-- on issues and artifacts that fill it.
--
-- Why it exists. An issue and a document are nodes of the store (kind `issue`, its id the issue's
-- key; kind `artifact`, its id the document's ref_key), and every writer of this release states
-- the row's node in the transaction that inserts the row, before the row (api's createIssueFrom,
-- docs' QueueNewArtifact, the seed's writers). A build before this one inserts the row with no
-- node, and so does a fixture loader no request reaches. Without a queue the object pass finds
-- such a row by testing every issue and every document for its node, an anti-join of the two
-- tables to graph_nodes on every pass: 1.617 s at production-10x with nothing to write.
--
-- What fills it. An `after insert` trigger on each table queues the new row's address - the
-- issue's key, the document's ref_key - where no node that is not gone and names a project or
-- parties stands there: the pass's own test of a row owed its node (graphcensus' unmarked). The
-- trigger on artifacts also queues the row where document_nodes_owed (20261207024210) holds its
-- address, since the node that stands there is then the removed row's, which the pass states gone
-- and live again for the new row (graphcensus' unmarkedDocument, ownLiveStatement). Before either
-- test the artifacts trigger leaves out an address above graphstore.MaxAddressBytes (1,024 bytes),
-- which no writer gives a node. A key already queued takes the insert's enqueued_at (`do update`),
-- and the insert holds that queue row's lock until its transaction ends. Every build's insert fires
-- the triggers, since they are the
-- database's: a row a build before this one inserts with no node is queued, during a roll and
-- after a rollback alike. A writer of this build states the node first, so its insert queues
-- nothing. 20261208100001 queues the rows that stand before this migration.
--
-- What drains it. The pass reads the queue in key order, joins each key to its row and tests it
-- whole, writes each owed node in its bounded batches and deletes the queue row of each node it
-- writes in the transaction that writes it. It deletes a queue row that owes nothing - no row
-- stands at the key, or the row's own node stands, or a document address queued by hand is past the
-- store's bound, which has no node - only where the row still holds the enqueued_at its batch
-- read, as the orphan sweep deletes its rows: an insert that queues the key again meanwhile holds
-- the row, so the delete waits for it, and once it commits finds enqueued_at moved and leaves the
-- row. A row whose node the store holds in another project keeps its queue row (the kept test of
-- graphcensus' queuing). Where the row's own node stands there, not gone, the row is marked
-- (graphcensus' unmarked, unmarkedDocument), so the pass's read leaves it out before it reaches
-- writableRows: the pass neither writes it nor answers it in Moved, and the census names the
-- mismatch (class differs). So with nothing owed and no such row the pass reads one empty table.
--
-- No foreign key, as document_nodes_owed has none: a `references` makes the pre-deploy census size
-- the table it points at (internal/pgmigrate/touched.go), and a key outlives a row the release
-- before deletes. Each trigger reads one key of graph_nodes' primary key, and the one on artifacts
-- one of document_nodes_owed's too.
--
-- The table and the functions come first and the triggers last, since creating a table or a
-- plpgsql function writes the catalog and locks no existing table. CREATE TRIGGER takes SHARE ROW
-- EXCLUSIVE on its table, not ACCESS EXCLUSIVE: it waits for every writer of the table and holds
-- each one's write back until the transaction commits, and no read waits for it. Every statement
-- is a set of the lock timeout, a create table, a create function or a create trigger, which the
-- pre-deploy census exempts from its table-size limit (internal/pgmigrate/exempt.go,
-- tableSizeExemption): none of them reads a row of issues or artifacts, so the time the locks are
-- held does not grow with either table.
--
-- The transaction holds issues' lock while it waits for artifacts': a live writer can take them in
-- the other order, since an upload inserts its document's row and then appends its event, which
-- updates the issue's row. The half-second bound is 20261109022248's, for the reason it gives: a
-- lock this migration cannot take at once fails it with 55P03 having applied nothing, before
-- either side's deadlock check runs, and the runner applies it again
-- (pgmigrate.LockTimeoutAttempts), rather than holding every writer of issues behind it.
set local lock_timeout = '500ms';

create table object_nodes_owed (
  -- The node's kind: `issue` for an issue's row, `artifact` for a document's.
  kind text not null check (kind in ('issue', 'artifact')),
  -- The node's id: the issue's key, or the document's ref_key, `<owner>/<slug>`.
  key text not null,
  -- When the key was last queued: clock_timestamp() rather than now(), so two inserts at one
  -- address in one transaction queue it at two moments, and the pass's delete tells a row it read
  -- from one an insert queued again.
  enqueued_at timestamptz not null default clock_timestamp(),
  primary key (kind, key)
);

create or replace function issue_node_owe() returns trigger language plpgsql as $$
begin
  if not exists (select 1 from graph_nodes n where n.kind = 'issue' and n.id = new.key
                   and n.state <> 'gone' and (n.project_key is not null or n.parties is not null)) then
    insert into object_nodes_owed (kind, key) values ('issue', new.key)
      on conflict (kind, key) do update set enqueued_at = excluded.enqueued_at;
  end if;
  return null;
end $$;

create or replace function artifact_node_owe() returns trigger language plpgsql as $$
begin
  if octet_length(new.ref_key) <= 1024
     and (not exists (select 1 from graph_nodes n where n.kind = 'artifact' and n.id = new.ref_key
                        and n.state <> 'gone' and (n.project_key is not null or n.parties is not null))
          or exists (select 1 from document_nodes_owed o where o.ref_key = new.ref_key)) then
    insert into object_nodes_owed (kind, key) values ('artifact', new.ref_key)
      on conflict (kind, key) do update set enqueued_at = excluded.enqueued_at;
  end if;
  return null;
end $$;

create trigger issues_object_nodes_owed after insert on issues
  for each row execute function issue_node_owe();
create trigger artifacts_object_nodes_owed after insert on artifacts
  for each row execute function artifact_node_owe();
