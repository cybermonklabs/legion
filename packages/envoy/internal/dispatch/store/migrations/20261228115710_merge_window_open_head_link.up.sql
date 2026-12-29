-- pgmigrate:non-transactional
-- The window's legacy attribution looks up unassigned open heads by their exact GitHub URL.
create index concurrently if not exists merge_window_open_head_link
    on pull_request_heads (lower('https://github.com/' || repo || '/pull/' || number::text))
    where issue_key is null and state = 'open';
