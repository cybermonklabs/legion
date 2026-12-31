-- pgmigrate:non-transactional
-- 20261231015001_graph_nodes_typed_address.up.sql: the index through which a write of a document finds
-- the decisions and the readings that the store may place in it (refs.unheldTypedNodes).
--
-- The write asks for them while it holds the owner's lock. Their addresses begin with the document's
-- own and "#", and only a comparison byte by byte makes a prefix one range of an index. The operator
-- class text_pattern_ops gives that range and still serves an equality, which a read of one node by
-- its address needs where it names the two supertags: an index in the collation "C" is as small, so
-- Postgres takes it for that read too, and passes all of it. Without this index the read of a
-- document passes the decisions and readings of every document.
--
-- The kind is a column and no condition of the index. As a condition it would leave the read the range
-- alone to look up, and with no statistics of the table Postgres then takes the primary key for the
-- kind alone and passes every block. The read names the supertags as literals, so that the plan
-- Postgres makes for every value can prove that the index serves it. A node of another supertag
-- writes no entry.
create index concurrently if not exists graph_nodes_typed_address
    on graph_nodes (kind, id text_pattern_ops) where supertag in ('decision', 'reading');
