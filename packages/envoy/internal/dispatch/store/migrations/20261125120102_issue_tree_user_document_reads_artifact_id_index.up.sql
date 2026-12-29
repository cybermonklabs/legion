-- pgmigrate:non-transactional
-- replaces: 20261125120102_issue_tree_user_document_reads_artifact_id_index.up.sql sha256:e9d8a516ede485f74e216581fc2f169e4bd87ed0dee65ffe2d665691399d8674
-- replaces: 20261125120102_issue_tree_user_document_reads_artifact_id_index.up.sql sha256:cdfac21a5aa40cfc1f008757ea1fbba9440ac1957b7a048642604800899e4642
-- 20261125120102_issue_tree_user_document_reads_artifact_id_index.up.sql - the read marks of a
-- document, by that document.
create index concurrently if not exists user_document_reads_artifact_id
    on user_document_reads (artifact_id);
