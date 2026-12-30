-- pgmigrate:non-transactional
-- The index through which a moved issue finds the pull requests whose delivery rows that name it or an issue beneath it
-- (refresh_issue_pull_request_item_claims). The save of the issue waits for that search. It holds hashes, because words can name
-- a key that is too long for an index entry, and no pending list, which a search would read whole.
--
-- The build is concurrent, since each event of a pull request writes the table. A failed build leaves an INVALID index of this
-- name, which the runner drops and builds again on the next attempt.
create index concurrently if not exists delivery_pull_requests_search_keys
    on public.delivery_pull_requests using gin (public.item_search_hashes(item_claim_issue_keys || attribution_title_keys || attribution_branch_keys
        || attribution_commit_keys || attribution_body_trailer_keys || attribution_commit_trailer_keys || attribution_title_only_keys))
    with (fastupdate = off);
