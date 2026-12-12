-- 20261203001005_refs_one_source_insert_trigger.up.sql
-- Every insert into refs owes refs_one_source_owed (20261203001000) each source whose edges it
-- wrote. A build that predates the one-source rule writes back the edge of a key in code, of an
-- ask block's question and options, and of an ask opener's answer whenever it re-indexes a text
-- with the rule it knows, and not every such re-index is a write of the source row the four
-- trigger migrations before this one watch: its drain of a refs_grammar_owed `scope` row
-- re-indexes each comment, ask and issue message of a document's scope that writes a `#id`
-- (refs.ReindexScopeSource), its drain of refs_forms_owed re-indexes a text no write changed,
-- and its block-index pass re-indexes a document this build left owed a block index
-- (docs.Service.indexOwedDocument), each from text no write changed. Each of those writes the
-- edges of this rule back with an insert into refs, so a trigger on it sees them all. Its block
-- re-index writes the edges the blocks hold with an insert of its own, which inserts no refs row
-- where the text already names the target elsewhere; the four migrations after this one owe the
-- same on an insert into each block table (20261203001006-20261203001009).
--
-- The watch is on the insert, where refs_forms_owed's is on the delete (20261117025906): the
-- forms an older build cannot read are edges it deletes, and the readings this rule changes are
-- edges it writes back. An edge writer of any build keeps an edge that already stands as its
-- row - refs/refs.go and refs/item_blocks.go insert with `on conflict do nothing`, and
-- refs/block_nodes.go updates only a standing row's to_types - so an edit by an older build that
-- moves an indexed bare key into a code span of the same block writes no new edge row and
-- deletes none either: the source trigger of that write (20261203001001-20261203001004) is what
-- owes it.
--
-- This build settles a source's row only once it has indexed the whole text, its blocks too, in
-- the transaction that settles it, after every insert that index made: refs.replaceRefs settles
-- after the block re-index the same write made before it, an ask's parts settle after its
-- question (refs.IndexAskParts), a gone source's re-index (refs.reindexText) and a document's
-- removal (refs.ForgetDocument) settle after their delete, and rebuild-refs' orphan sweep
-- settles the sources it found gone in the sweep's own transaction (refs.RebuildAll). A write
-- that leaves the source's blocks for later - rebuild-refs' re-index of each source, a document
-- version with no rendering - settles nothing of this table, and the source stays owed until
-- this build's own block index of it.
--
-- A statement trigger over the inserted rows rather than a row trigger: a write's re-index
-- inserts its edges in one statement (refs.replaceRefs), and the source it owes is the same for
-- every row that statement inserts, so one insert per statement owes it once, where a row
-- trigger would insert once per edge. A statement that inserts no row inserts nothing here.
-- The insert keeps an owed row's enqueued_at (`do nothing`): an edge insert re-reads no text, it
-- only says the text is owed, and each path that writes an edge holds the row its source's
-- writers hold (the source row, or a document's owner row), so a drain that listed the row
-- earlier either ran after this insert committed and indexes the text as it stands, or ran
-- before it and settled the row, which this insert then writes again.
-- Only the queue's four source kinds are owed, and only an id in the one spelling a source's
-- `id::text` writes, the canonical lowercase uuid (refs.canonicalUUID's rule): a refs row a test
-- writes for a synthetic source carries an id that is no uuid and owes nothing, and the filter
-- reads the id before the cast, so such a row is passed over rather than refused. The inserted
-- rows are made distinct before that filter and that cast, so a statement that wrote a hundred
-- edges of one source reads its kind, tests its id and casts it once.
-- Its own migration, so the transaction holds refs' lock alone, for milliseconds
-- (20261117025906's precedent).
create or replace function refs_one_source_owe_added() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id)
  select owed.from_kind, owed.from_id::uuid
  from (select distinct from_kind, from_id from added) as owed
  where owed.from_kind in ('comment', 'ask', 'message', 'artifact')
    and owed.from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger refs_one_source_owed_insert after insert on refs
  referencing new table as added
  for each statement execute function refs_one_source_owe_added();
