-- The head and base of the last mergeability read, beside mergeable_read_at. The previous release
-- writes mergeable_read_at without them, so during a roll a row it read last keeps the head and base
-- of the last read this release made.
alter table pull_request_window_facts add column mergeable_read_head text, add column mergeable_read_base_ref text;
