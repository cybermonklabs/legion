-- pgmigrate:non-transactional
-- 20270102130000_pull_request_heads_merged_into.up.sql
--
-- The index behind the merge-target walk of verification_landed_owners (20270102130001): the
-- merged pull requests of a repository whose merge commit is one commit. A merge-target chain
-- (store.PullRequestMergeTargetJoin) steps from such a pull request to the pull request of the
-- same base whose head is that commit, so the walk steps back, from a pull request to the ones
-- that merged into it, by this index. Only rows with a merge commit hold an entry.
--
-- It is built `concurrently`, outside the runner's transaction, because pull_request_heads is the
-- table every pull request write writes: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A large table or a spent build budget moves the build to the
-- background index job, and until it is built each step reads the repository's pull requests by
-- another index. The runner or the job drops a leftover INVALID index before it builds again.
create index concurrently if not exists pull_request_heads_merged_into
    on pull_request_heads (lower(repo), merge_commit_sha) where merge_commit_sha <> '';
