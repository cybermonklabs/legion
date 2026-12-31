-- pgmigrate:non-transactional
-- 20261231015001_graph_nodes_typed_address.up.sql: the index through which a write of a document finds
-- the decisions and the readings that the store may place in it (refs.unheldTypedNodes).
--
-- The write asks for them while it holds the owner's lock. Their addresses begin with the document's
-- own and "#", and only a comparison byte by byte makes a prefix one range of an index, hence the
-- collation. Without this index the read passes the decisions and readings of every document.
--
-- The read names the kind and the supertags as literals, so that the plan Postgres makes for every
-- value can prove that the index serves it. A block of another supertag writes no entry.
create index concurrently if not exists graph_nodes_typed_address
    on graph_nodes (id collate "C") where kind = 'block' and supertag in ('decision', 'reading');
