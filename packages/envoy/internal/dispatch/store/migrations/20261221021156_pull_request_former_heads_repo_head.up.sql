-- pgmigrate:non-transactional
-- 20261221021156_pull_request_former_heads_repo_head.up.sql
--
-- The index behind the read of the pull requests whose former head is one commit of one
-- repository: an equality on lower(repo) and head_sha. A CI target or selection report stored at a
-- commit marks the check states owed of each open pull request that commit is a head or a former
-- head of, and reads pull_request_former_heads so. pull_request_former_heads_spelled
-- (lower(repo), number) serves the reads of one pull request's former heads, not this one.
--
-- It is built `concurrently`, outside the runner's transaction, because every push to an open pull
-- request writes pull_request_former_heads: a concurrent build takes SHARE UPDATE EXCLUSIVE, which
-- no ordinary read or write waits on. A failed build leaves an INVALID index of this name, which
-- the runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists pull_request_former_heads_repo_head
    on pull_request_former_heads (lower(repo), head_sha);
