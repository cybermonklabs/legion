-- pgmigrate:non-transactional
-- 20261219040001_graph_nodes_author_reserved.up.sql — the index the term picker's live read of the
-- nodes reserved for their author takes.
--
-- A pick (api's pickRelatedTerms) takes off its counts each row of search_items whose node is
-- reserved for an author other than its reader, read live from graph_nodes. No searchable kind takes
-- such a node in production, so the read finds none there; graph_nodes holds a row for every block
-- of every document, so without this index that read is a scan of the whole table for those few
-- rows. The index holds them alone: it is partial on `visibility = 'author'`, the literal the read
-- binds, and keyed on the primary key's columns, which the read joins search_items' node by.
--
-- It is built concurrently, apart from 20261219040000's transaction, because graph_nodes is written
-- inside persons' writes and a plain build would hold them for as long as it scans the table. It is
-- a performance index: no constraint and no later migration depends on it, and a build of the
-- release before reads and writes graph_nodes as it did. A failed concurrent build leaves an
-- INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again
-- on the next attempt.
create index concurrently if not exists graph_nodes_author_reserved
    on graph_nodes (kind, id) where visibility = 'author';
