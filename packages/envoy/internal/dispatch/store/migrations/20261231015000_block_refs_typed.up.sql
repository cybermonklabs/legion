-- pgmigrate:non-transactional
-- 20261231015000_block_refs_typed.up.sql: the index through which an edit finds the typed links of
-- its document (refs.ReadTypedIndex): decided_by, from_ask and shaped.
--
-- An edit whose document owes its block index reads these links while it holds the owner's lock. A
-- document of 1 MiB can hold 90,000 mentions beside a few of them, and without this index the read
-- passes every one.
--
-- The predicate lists the kinds of refs.typedKinds, and the read names them as literals, so that the
-- plan Postgres makes for every value can prove that the index serves it. A mention writes no entry.
create index concurrently if not exists block_refs_typed
    on block_refs (artifact_id) where kind in ('decided_by', 'from_ask', 'shaped');
