-- The fill of a server of the release before walks issue_links again, from its first row.
update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name = 'issue_links';
