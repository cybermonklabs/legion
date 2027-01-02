-- pgmigrate:non-transactional
-- 20270102005539_pull_request_heads_merged_repository_merge_commit.up.sql
--
-- The index behind the reads of what a merged pull request delivered
-- (store.AttributedPullRequestMergeSourcesJoin): which issues an event of its merge wakes, and which
-- blockers that merge delivered. Both start at one pull request and take, step by step, the pull requests
-- that merged as its head commit, in the repository with the same GitHub id. So each step is one search
-- here, however many pull requests the repository has merged.
--
-- On a database whose pull_request_heads is larger than the run builds in place, the run records the build
-- as owed, and the background job of a process whose roles include `worker` builds it once the process
-- serves (store/background-index-builds.md). Until then a step reads more rows and its answer is the same.
--
-- It is built `concurrently`, outside the runner's transaction, because every pull request write writes
-- pull_request_heads: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write
-- waits on.
create index concurrently if not exists pull_request_heads_merged_repository_merge_commit
    on pull_request_heads (pull_repository_id, merge_commit_sha) where state = 'merged';
