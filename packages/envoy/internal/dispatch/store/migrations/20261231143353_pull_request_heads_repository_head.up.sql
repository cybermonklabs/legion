-- pgmigrate:non-transactional
-- 20261231143353_pull_request_heads_repository_head.up.sql
--
-- The index behind the merge-through join's arm by GitHub's repository id
-- (store.pullRequestMergeTargets): the pull requests whose head is a given commit, by the id of the
-- pull request's repository. A rename keeps a repository's id while its later rows carry the new
-- name, so a joiner is found by the name or by the id, and pull_request_heads_repo_head serves the
-- name alone.
--
-- It is built `concurrently`, outside the runner's transaction, because pull_request_heads is the
-- table every pull request write writes: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists pull_request_heads_repository_head
    on pull_request_heads (pull_repository_id, head_sha);
