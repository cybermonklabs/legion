-- pgmigrate:non-transactional
-- The index behind merge_bot_claim_candidates, which finds the pull requests whose text names an issue. That function reads
-- the claims until a later release lets it read pull_request_heads, and that release stops if this index is not built.
--
-- It is built concurrently because each webhook of a pull request writes pull_request_heads. Where the table is larger than
-- the migrate step builds in place, the background job builds it (store/background-index-builds.md).
create index concurrently if not exists pull_request_heads_named_issue
    on public.pull_request_heads (named_issue_key, lower(repo)) where named_issue_key <> '';
