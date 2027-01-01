-- 20270101120001_issue_external_links_item_statistics.up.sql: a search for the links of a pull request finds them by the index
-- issue_external_links_item. PostgreSQL uses no statistics of an index that holds only some rows, as this one does, so it
-- takes the addresses for 200 different ones and goes through every link. These statistics say that nearly each link has an
-- address of its own. They need a first analyze; autovacuum keeps them after that.
--
-- Neither statement holds back a read or a write of the links.
set local lock_timeout = '500ms';
create statistics public.issue_external_links_item_values
    on (substring(lower(url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'))
    from public.issue_external_links;
analyze public.issue_external_links;
