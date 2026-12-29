-- pgmigrate:non-transactional
-- replaces: 20261125120103_issue_tree_write_suggestions_source_artifact_id_index.up.sql sha256:e97cdf11b0502e59f7d8232b66a952c660fdcaceba4e6ac6babb78d2234c32c2
-- replaces: 20261125120103_issue_tree_write_suggestions_source_artifact_id_index.up.sql sha256:438ed11289447eac4d77be1b0db215a7e7d4c2210a878b6bf5bd83cf56b06f3d
-- 20261125120103_issue_tree_write_suggestions_source_artifact_id_index.up.sql - the suggestions
-- offered on a project document's ask, by that document.
create index concurrently if not exists write_suggestions_source_artifact_id
    on write_suggestions (source_artifact_id);
