-- 20261130180342 creates seven tables, which hold no row at this schema, an index on one of them,
-- the functions the triggers run and three functions nothing calls yet, and four triggers on each
-- of graph_nodes, issues, issue_links, artifacts, document_blocks, block_refs, comment_blocks,
-- comment_block_refs, message_blocks, message_block_refs, ask_blocks, ask_block_refs, refs and
-- graph_tuples, which run only on later writes: no existing row is read, refused or rewritten. It
-- cannot name the new tables, which do not exist when the census is taken.
select 0;
