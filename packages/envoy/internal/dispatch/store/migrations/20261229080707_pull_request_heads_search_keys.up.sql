-- pgmigrate:non-transactional
-- The index through which the save of an issue is to find the pull requests whose heads name it or an issue beneath it.
-- The code that searches ships after this index, because the save waits for that search, and without the index each key costs a
-- read of the whole table. The index holds hashes, because a pull request can name a key that is too long for an index entry,
-- and no pending list, which a search would read whole.
create index concurrently if not exists pull_request_heads_search_keys
    on public.pull_request_heads using gin (public.item_search_hashes(item_claim_issue_keys || commit_keys || commit_trailer_keys))
    with (fastupdate = off);
