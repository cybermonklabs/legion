-- pgmigrate:non-transactional
-- 20261231115826_pull_request_heads_merged_repository_head_ref.up.sql
--
-- The index behind the results read's landing of a branch by the GitHub id of the issue's
-- repository (delivery.LandingOf): the merged rows whose head was a branch, by the id of the pull
-- request's repository. A rename keeps a repository's id while its later rows carry the new name,
-- so the read takes a landing by the name or by the id, and pull_request_heads_merged_head_ref
-- serves the name alone.
--
-- It is built `concurrently`, outside the runner's transaction, because pull_request_heads is the
-- table every pull request write writes: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists pull_request_heads_merged_repository_head_ref
    on pull_request_heads (pull_repository_id, head_ref) where state = 'merged';
