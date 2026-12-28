-- pgmigrate:non-transactional
-- Claim candidates and direct journal entries name an open head by repository and number.
create index concurrently if not exists merge_window_open_head_number
    on pull_request_heads (lower(repo), number) where state = 'open';
