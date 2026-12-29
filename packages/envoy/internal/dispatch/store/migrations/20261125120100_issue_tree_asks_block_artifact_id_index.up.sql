-- pgmigrate:non-transactional
-- replaces: 20261125120100_issue_tree_asks_block_artifact_id_index.up.sql sha256:8c4a32a284170ed7cb62d3ed408a2d6392991eb158094122b80c8a3bad4582fe
-- replaces: 20261125120100_issue_tree_asks_block_artifact_id_index.up.sql sha256:3fdd6a72929e4854e398cd784ef0d7530a49391211c12ed97889bbed9be74721
-- 20261125120100_issue_tree_asks_block_artifact_id_index.up.sql - the asks whose block a document
-- holds, by that document.
create index concurrently if not exists asks_block_artifact_id
    on asks (block_artifact_id);
