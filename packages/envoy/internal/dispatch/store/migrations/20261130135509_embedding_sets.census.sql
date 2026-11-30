-- 20261130135509 creates seven tables, which hold no row at this schema, indexes on them, functions,
-- replaces four (the two issue triggers' and the two enqueue functions of embeddings), and creates
-- triggers on embedding_set_rows, document_block_versions, comment_block_state, message_block_state
-- and ask_block_state, which run only on later writes, and a nullable column of server_processes
-- with no default: no existing row is read, refused or rewritten. It cannot name the new tables,
-- which do not exist when the census is taken.
select 0;
